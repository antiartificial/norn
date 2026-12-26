package launchcheckpoint

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const (
	testRevision = "0123456789abcdef0123456789abcdef01234567"
	testDigest   = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func TestReadMissingReturnsZero(t *testing.T) {
	got, err := Read(filepath.Join(t.TempDir(), "missing"), "orders")
	if err != nil || got != (State{}) {
		t.Fatalf("Read missing = %#v, %v; want zero, nil", got, err)
	}
}

func TestUpdatePersistsAndReloads(t *testing.T) {
	dir := t.TempDir()
	target := Target{OperationID: "operation-1", Revision: testRevision, Digest: testDigest, Endpoint: "orders-api", Worker: "orders-worker", Port: 23456}
	if err := Update(context.Background(), dir, "orders", func(state *State) error {
		state.Pending = target
		state.Stage = "starting"
		state.Reason = "authorized local execution"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if got.Pending != target || got.Stage != "starting" || got.Reason != "authorized local execution" || got.UpdatedAt.IsZero() {
		t.Fatalf("unexpected checkpoint: %#v", got)
	}
	if info, err := os.Stat(filepath.Join(dir, "orders.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("state permissions = %v, %v; want 0600", info, err)
	}
}

func TestUpdateRejectsInvalidStateWithoutPublishing(t *testing.T) {
	dir := t.TempDir()
	if err := Update(context.Background(), dir, "orders", func(state *State) error {
		state.Stage = "blocked"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want, err := Read(dir, "orders")
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		change func(*State)
	}{
		{"stage", func(state *State) { state.Stage = "running" }},
		{"revision", func(state *State) { state.Pending = validTarget(); state.Pending.Revision = "ABC" }},
		{"digest", func(state *State) { state.Pending = validTarget(); state.Pending.Digest = "sha256:ABC" }},
		{"role", func(state *State) {
			state.Pending = validTarget()
			state.Pending.Endpoint = ""
			state.Pending.Worker = ""
			state.Pending.Port = 0
		}},
		{"endpoint-port-low", func(state *State) { state.Pending = validTarget(); state.Pending.Port = 19999 }},
		{"endpoint-port-high", func(state *State) { state.Pending = validTarget(); state.Pending.Port = 50000 }},
		{"worker-port", func(state *State) { state.Pending = validTarget(); state.Pending.Endpoint = "" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Update(context.Background(), dir, "orders", func(state *State) error {
				tt.change(state)
				return nil
			})
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("Update error = %v; want ErrInvalid", err)
			}
			got, readErr := Read(dir, "orders")
			if readErr != nil || got != want {
				t.Fatalf("invalid update changed state: %#v, %v; want %#v", got, readErr, want)
			}
		})
	}
}

func TestWorkerOnlyTargetRequiresZeroPort(t *testing.T) {
	dir := t.TempDir()
	worker := validTarget()
	worker.Endpoint = ""
	worker.Port = 0
	if err := Update(context.Background(), dir, "orders", func(state *State) error {
		state.Pending = worker
		state.Stage = "starting"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir, "orders")
	if err != nil || got.Pending != worker {
		t.Fatalf("worker checkpoint = %#v, %v; want %#v", got.Pending, err, worker)
	}
}

func TestConcurrentUpdatesAreSerialized(t *testing.T) {
	dir := t.TempDir()
	const updates = 24
	if err := Update(context.Background(), dir, "orders", func(state *State) error {
		state.Pending = validTarget()
		state.Pending.Port = 20000
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, updates)
	for range updates {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- Update(context.Background(), dir, "orders", func(state *State) error {
				state.Pending.Port++
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := Read(dir, "orders")
	if err != nil {
		t.Fatal(err)
	}
	if got.Pending.Port != 20000+updates {
		t.Fatalf("serialized value = %d; want %d", got.Pending.Port, 20000+updates)
	}
}

func TestLeaseIsExclusiveButDoesNotBlockUpdate(t *testing.T) {
	dir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- WithLease(context.Background(), dir, "orders", func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	called := false
	err := WithLease(ctx, dir, "orders", func() error { called = true; return nil })
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("contended lease = %v, called=%t; want deadline, false", err, called)
	}
	if err := Update(context.Background(), dir, "orders", func(state *State) error {
		state.Stage = "starting"
		return nil
	}); err != nil {
		t.Fatalf("checkpoint update blocked by execution lease: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProcessDeathReleasesLeaseAndStateSurvivesRestart(t *testing.T) {
	if os.Getenv("NORN_LAUNCHCHECKPOINT_HELPER") == "1" {
		dir := os.Getenv("NORN_LAUNCHCHECKPOINT_DIR")
		if err := Update(context.Background(), dir, "orders", func(state *State) error {
			state.Active = validTarget()
			state.Stage = "verified"
			return nil
		}); err != nil {
			os.Exit(2)
		}
		lock, err := acquire(context.Background(), filepath.Join(dir, "orders.lease.lock"), syscallLockExclusive)
		if err != nil {
			os.Exit(3)
		}
		_ = lock
		os.Exit(0)
	}

	dir := t.TempDir()
	command := exec.Command(os.Args[0], "-test.run=TestProcessDeathReleasesLeaseAndStateSurvivesRestart")
	command.Env = append(os.Environ(), "NORN_LAUNCHCHECKPOINT_HELPER=1", "NORN_LAUNCHCHECKPOINT_DIR="+dir)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("helper failed: %v: %s", err, output)
	}

	got, err := Read(dir, "orders")
	if err != nil || got.Stage != "verified" || got.Active != validTarget() {
		t.Fatalf("state after restart = %#v, %v", got, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := WithLease(ctx, dir, "orders", func() error { return nil }); err != nil {
		t.Fatalf("lease remained held after process death: %v", err)
	}
}

// Kept local so the helper test does not need platform-specific imports in its
// subprocess branch.
const syscallLockExclusive = 2

func validTarget() Target {
	return Target{OperationID: "operation-1", Revision: testRevision, Digest: testDigest, Endpoint: "orders-api", Worker: "orders-worker", Port: 23456}
}

func TestReadPriorCheckpointPreservesActiveTarget(t *testing.T) {
	dir := t.TempDir()
	legacy := `{"active":{"operationId":"original","revision":"` + testRevision + `","digest":"` + testDigest + `","endpoint":"orders-api","worker":"orders-worker","port":23456},"pending":{},"stage":"verified","updatedAt":"2026-12-24T12:00:00Z"}`
	if err := os.WriteFile(filepath.Join(dir, "orders.json"), []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	state, err := Read(dir, "orders")
	if err != nil {
		t.Fatal(err)
	}
	want := Target{OperationID: "original", Revision: testRevision, Digest: testDigest, Endpoint: "orders-api", Worker: "orders-worker", Port: 23456}
	if state.Active != want || state.Stage != "verified" || state.Pending != (Target{}) || state.Retiring != (Target{}) || state.AttemptID != "" || state.AttemptRevision != "" {
		t.Fatalf("unexpected migrated state: %+v", state)
	}
}
