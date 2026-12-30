package labretire

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"norn/v2/api/internal/launchfence"
)

func localFixture(t *testing.T, untilCutoff time.Duration) localLab {
	t.Helper()
	now := time.Now().UTC()
	l := localLab{t.TempDir(), Schedule{Run: run, Region: region, Cutoff: now.Add(untilCutoff), CleanupReserve: time.Minute, ApprovalExpires: now.Add(time.Hour)}}
	if err := l.prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	return l
}

func readCheckpoint(t *testing.T, l localLab) SupervisorState {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(l.dir, "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	var state SupervisorState
	if err = json.Unmarshal(b, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestRunLocal(t *testing.T) {
	if err := RunLocal(t.Context(), "fixture-run"); err != nil {
		t.Fatal(err)
	}
	if err := RunLocal(t.Context(), "../foreign"); err == nil {
		t.Fatal("unsafe label accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := RunLocal(ctx, run); !errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected cancellation: %v", err)
	}
}

type faultExecutor struct {
	localLab
	skip, interrupt string
	reads           int
}

func (e *faultExecutor) remove(ctx context.Context, name string) (bool, error) {
	if name == e.skip {
		return false, nil
	}
	ok, err := e.localLab.remove(ctx, name)
	if ok && e.interrupt == name {
		return false, context.Canceled
	}
	return ok, err
}
func (e *faultExecutor) observe() (BackendObservation, error) {
	o, err := e.localLab.observe()
	if o.zero() {
		e.reads++
	}
	if e.interrupt == "second read" && e.reads == 2 {
		return BackendObservation{}, context.Canceled
	}
	return o, err
}

func TestLocalCrashAfterEachEffect(t *testing.T) {
	for _, step := range []string{"workload", "management", "backend", "second read"} {
		t.Run(step, func(t *testing.T) {
			l := localFixture(t, 2*time.Minute)
			gone := make(chan struct{})
			close(gone)
			if err := l.drive(t.Context(), &faultExecutor{localLab: l, interrupt: step}, gone, Retired); !errors.Is(err, context.Canceled) {
				t.Fatalf("missing interruption: %v", err)
			}
			state := readCheckpoint(t, l)
			if state.Trigger != "owner-absent" || state.Phase == Retired {
				t.Fatal(state)
			}
			if step == "second read" && state.FirstZeroRead == "" {
				t.Fatal("missing first inventory checkpoint")
			}
			if owner, err := launchfence.Owner(l.dir); err != nil || owner != "" {
				t.Fatalf("not fenced: %q %v", owner, err)
			}
			// A restarted driver has no owner signal and must not wait for another trigger.
			if err := l.drive(t.Context(), l, nil, Retired); err != nil {
				t.Fatal(err)
			}
			final := readCheckpoint(t, l)
			if final.Phase != Retired || final.Breached {
				t.Fatal(final)
			}
			if err := l.drive(t.Context(), l, nil, Retired); err != nil || readCheckpoint(t, l) != final {
				t.Fatalf("non-idempotent replay: %v", err)
			}
		})
	}
}

func TestLocalDeadlineAndOrdering(t *testing.T) {
	l := localFixture(t, time.Minute+50*time.Millisecond)
	if ok, err := l.remove(t.Context(), "workload"); ok || err == nil {
		t.Fatal("removed while unfenced")
	}
	if err := l.drive(t.Context(), &faultExecutor{localLab: l, skip: "workload"}, nil, Retired); err == nil {
		t.Fatal("accepted skipped job")
	}
	state := readCheckpoint(t, l)
	if state.Phase != Retiring || state.Trigger != "cleanup-reserve" || state.LastTick.Before(l.schedule.Cutoff.Add(-l.schedule.CleanupReserve)) {
		t.Fatal(state)
	}
	if ok, err := l.remove(t.Context(), "management"); ok || err == nil {
		t.Fatal("removed management before workload")
	}
	if err := l.drive(t.Context(), l, nil, Cleaning); err != nil {
		t.Fatal(err)
	}
	if err := l.drive(t.Context(), &faultExecutor{localLab: l, skip: "backend"}, nil, Retired); err == nil {
		t.Fatal("accepted skipped backend cleanup")
	}
	if err := os.WriteFile(filepath.Join(l.dir, "inventory", "unexpected"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := l.drive(t.Context(), l, nil, Retired); err == nil || readCheckpoint(t, l).Phase != Cleaning {
		t.Fatal("accepted residual inventory")
	}
	if _, err := os.Stat(filepath.Join(l.dir, "inventory", "backend")); err != nil {
		t.Fatal(err)
	}
}

func TestLocalCutoffBreachPersists(t *testing.T) {
	l := localFixture(t, -time.Minute)
	for range 2 {
		if err := l.drive(t.Context(), l, nil, Retired); err == nil {
			t.Fatal("missed cutoff reported as success")
		}
		if got := readCheckpoint(t, l); got.Phase != Retired || !got.Breached {
			t.Fatal(got)
		}
	}
}

func TestLocalCheckpointScope(t *testing.T) {
	l := localFixture(t, 2*time.Minute)
	l.schedule.Run = "other"
	if err := l.drive(t.Context(), l, nil, Retired); err == nil {
		t.Fatal("accepted changed run")
	}
	if owner, err := launchfence.Owner(l.dir); err != nil || owner == "" {
		t.Fatalf("unexpected fence change: %q %v", owner, err)
	}
}

type badProof struct{ localLab }

func (b badProof) proofs() (Proof, Proof, error) {
	f, m, err := b.localLab.proofs()
	m.Reads[1].Complete = false
	return f, m, err
}

func TestRejectBeforeBackendRemoval(t *testing.T) {
	for _, step := range []string{"invalid proof", "invalid after restart", "residual after restart"} {
		t.Run(step, func(t *testing.T) {
			l := localFixture(t, time.Minute)
			var driver localExecutor = badProof{l}
			if step != "invalid proof" {
				if err := l.drive(t.Context(), l, nil, Cleaning); err != nil {
					t.Fatal(err)
				}
			}
			if step == "residual after restart" {
				if err := os.WriteFile(filepath.Join(l.dir, "inventory", "unexpected"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				driver = l
			}
			if err := l.drive(t.Context(), driver, nil, Retired); err == nil {
				t.Fatal("accepted invalid proof or inventory")
			}
			if _, err := os.Stat(filepath.Join(l.dir, "inventory", "backend")); err != nil {
				t.Fatalf("backend lost before verification: %v", err)
			}
		})
	}
}

func TestLocalRevivedWriterCannotProveRetirement(t *testing.T) {
	l := localFixture(t, time.Minute)
	if err := l.drive(t.Context(), l, nil, Retired); err != nil {
		t.Fatal(err)
	}
	if err := launchfence.Set(t.Context(), l.dir, "norn-lab-shared-0000000000000002-w"); err != nil {
		t.Fatal(err)
	}
	if err := l.drive(t.Context(), l, nil, Retired); err == nil {
		t.Fatal("retired checkpoint accepted a revived writer")
	}
}
