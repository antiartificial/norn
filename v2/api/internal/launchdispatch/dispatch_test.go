package launchdispatch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"norn/v2/api/internal/launchcheckpoint"
)

const testBinding = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestDoPersistsAndReplaysResult(t *testing.T) {
	dir := t.TempDir()
	want := launchcheckpoint.State{Stage: "verified", Reason: "local_dispatch_verified"}
	var calls atomic.Int32
	run := func() (launchcheckpoint.State, error) {
		calls.Add(1)
		return want, nil
	}

	for range 2 {
		got, err := Do(context.Background(), dir, "attempt-1", testBinding, run)
		if err != nil || got != want {
			t.Fatalf("Do = %#v, %v; want %#v, nil", got, err, want)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("callback calls = %d; want 1", calls.Load())
	}
	pending, err := Pending(dir)
	if err != nil || pending {
		t.Fatalf("Pending = %t, %v; want false, nil", pending, err)
	}
	if info, err := os.Stat(filepath.Join(dir, "ledger.json")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("ledger permissions = %v, %v; want 0600", info, err)
	}
}

func TestDoReplaysErrorAndRequiresRecovery(t *testing.T) {
	dir := t.TempDir()
	want := launchcheckpoint.State{Stage: "attention", Reason: "reply_uncertain"}
	wantErr := errors.New("transport uncertain")
	var calls atomic.Int32
	run := func() (launchcheckpoint.State, error) {
		calls.Add(1)
		return want, wantErr
	}

	got, err := Do(context.Background(), dir, "dispatch-1", testBinding, run)
	if got != want || !errors.Is(err, wantErr) {
		t.Fatalf("first Do = %#v, %v", got, err)
	}
	got, err = Do(context.Background(), dir, "dispatch-1", testBinding, run)
	if got != want || err == nil || err.Error() != wantErr.Error() {
		t.Fatalf("replayed Do = %#v, %v", got, err)
	}
	if calls.Load() != 1 {
		t.Fatalf("callback calls = %d; want 1", calls.Load())
	}
	pending, err := Pending(dir)
	if err != nil || !pending {
		t.Fatalf("Pending = %t, %v; want true, nil", pending, err)
	}

	recovered := launchcheckpoint.State{Stage: "verified", Reason: "reconciled"}
	got, err = Recover(context.Background(), dir, "recover-1", binding('a'), func() (launchcheckpoint.State, error) {
		return recovered, nil
	})
	if err != nil || got != recovered {
		t.Fatalf("Recover = %#v, %v; want %#v, nil", got, err, recovered)
	}
	pending, err = Pending(dir)
	if err != nil || pending {
		t.Fatalf("Pending after recovery = %t, %v; want false, nil", pending, err)
	}
}

func TestInterruptedProcessLeavesStalePendingForExplicitRecovery(t *testing.T) {
	if os.Getenv("NORN_LAUNCHDISPATCH_HELPER") == "1" {
		dir := os.Getenv("NORN_LAUNCHDISPATCH_DIR")
		_, _ = Do(context.Background(), dir, "lost-dispatch", testBinding, func() (launchcheckpoint.State, error) {
			os.Exit(0)
			return launchcheckpoint.State{}, nil
		})
		os.Exit(2)
	}

	dir := t.TempDir()
	command := exec.Command(os.Args[0], "-test.run=TestInterruptedProcessLeavesStalePendingForExplicitRecovery")
	command.Env = append(os.Environ(), "NORN_LAUNCHDISPATCH_HELPER=1", "NORN_LAUNCHDISPATCH_DIR="+dir)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("helper failed: %v: %s", err, output)
	}
	pending, err := Pending(dir)
	if err != nil || !pending {
		t.Fatalf("Pending after interruption = %t, %v; want true, nil", pending, err)
	}
	called := false
	if _, err := Do(context.Background(), dir, "new-dispatch", binding('b'), func() (launchcheckpoint.State, error) {
		called = true
		return launchcheckpoint.State{}, nil
	}); !errors.Is(err, ErrConflict) || called {
		t.Fatalf("new Do = %v, called=%t; want ErrConflict, false", err, called)
	}
	want := launchcheckpoint.State{Stage: "interrupted", Reason: "recovered_after_restart"}
	got, err := Recover(context.Background(), dir, "recovery", binding('c'), func() (launchcheckpoint.State, error) {
		return want, nil
	})
	if err != nil || got != want {
		t.Fatalf("Recover = %#v, %v; want %#v, nil", got, err, want)
	}
}

func TestInterruptedRecoveryCallbackResumesAndReplays(t *testing.T) {
	if os.Getenv("NORN_LAUNCHDISPATCH_RECOVERY_HELPER") == "1" {
		dir := os.Getenv("NORN_LAUNCHDISPATCH_DIR")
		_, _ = Recover(context.Background(), dir, "recovery", binding('d'), func() (launchcheckpoint.State, error) {
			os.Exit(23)
			return launchcheckpoint.State{}, nil
		})
		os.Exit(24)
	}

	dir := t.TempDir()
	if _, err := Do(context.Background(), dir, "dispatch", testBinding, func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{Stage: "attention"}, errors.New("outcome uncertain")
	}); err == nil {
		t.Fatal("Do error = nil; want uncertain outcome")
	}

	command := exec.Command(os.Args[0], "-test.run=^TestInterruptedRecoveryCallbackResumesAndReplays$")
	command.Env = append(os.Environ(), "NORN_LAUNCHDISPATCH_RECOVERY_HELPER=1", "NORN_LAUNCHDISPATCH_DIR="+dir)
	if output, err := command.CombinedOutput(); err == nil {
		t.Fatalf("helper unexpectedly succeeded: %s", output)
	} else if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 23 {
		t.Fatalf("helper exit = %v: %s; want 23", err, output)
	}

	pending, err := Pending(dir)
	if err != nil || !pending {
		t.Fatalf("Pending after interrupted recovery = %t, %v; want true, nil", pending, err)
	}
	want := launchcheckpoint.State{Stage: "verified", Reason: "recovered_after_restart"}
	var calls atomic.Int32
	for range 2 {
		got, err := Recover(context.Background(), dir, "recovery", binding('d'), func() (launchcheckpoint.State, error) {
			calls.Add(1)
			return want, nil
		})
		if err != nil || got != want {
			t.Fatalf("Recover = %#v, %v; want %#v, nil", got, err, want)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("resumed callback calls = %d; want 1", calls.Load())
	}
}

func TestSupersededRecoveryCannotRunAgain(t *testing.T) {
	dir := t.TempDir()
	if _, err := Recover(context.Background(), dir, "old-recovery", binding('e'), func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{}, errors.New("uncertain")
	}); err == nil {
		t.Fatal("first Recover error = nil; want uncertain outcome")
	}
	if _, err := Recover(context.Background(), dir, "new-recovery", binding('f'), func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{Stage: "verified"}, nil
	}); err != nil {
		t.Fatal(err)
	}

	called := false
	if _, err := Recover(context.Background(), dir, "old-recovery", binding('e'), func() (launchcheckpoint.State, error) {
		called = true
		return launchcheckpoint.State{}, nil
	}); !errors.Is(err, ErrConflict) || called {
		t.Fatalf("superseded Recover = %v, called=%t; want ErrConflict, false", err, called)
	}
}

func TestConcurrentAttemptReturnsBusy(t *testing.T) {
	dir := t.TempDir()
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := Do(context.Background(), dir, "first", testBinding, func() (launchcheckpoint.State, error) {
			close(entered)
			<-release
			return launchcheckpoint.State{Stage: "verified"}, nil
		})
		done <- err
	}()
	<-entered

	called := false
	_, err := Do(context.Background(), dir, "second", binding('d'), func() (launchcheckpoint.State, error) {
		called = true
		return launchcheckpoint.State{}, nil
	})
	if !errors.Is(err, ErrBusy) || called {
		t.Fatalf("concurrent Do = %v, called=%t; want ErrBusy, false", err, called)
	}
	if _, err := Pending(dir); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent Pending = %v; want ErrBusy", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestConflictingReplayIsRejected(t *testing.T) {
	dir := t.TempDir()
	if _, err := Do(context.Background(), dir, "same", testBinding, func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{Stage: "verified"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	called := false
	if _, err := Do(context.Background(), dir, "same", binding('e'), func() (launchcheckpoint.State, error) {
		called = true
		return launchcheckpoint.State{}, nil
	}); !errors.Is(err, ErrConflict) || called {
		t.Fatalf("conflicting Do = %v, called=%t; want ErrConflict, false", err, called)
	}
}

func TestRecoverCanRunWithoutPendingAndReplays(t *testing.T) {
	dir := t.TempDir()
	want := launchcheckpoint.State{Stage: "attention", Reason: "checked"}
	var calls atomic.Int32
	for range 2 {
		got, err := Recover(context.Background(), dir, "attention-check", testBinding, func() (launchcheckpoint.State, error) {
			calls.Add(1)
			return want, nil
		})
		if err != nil || got != want {
			t.Fatalf("Recover = %#v, %v; want %#v, nil", got, err, want)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("callback calls = %d; want 1", calls.Load())
	}
}

func TestResolveCompletesExactPendingDispatchAndReplays(t *testing.T) {
	dir := t.TempDir()
	wantErr := errors.New("response was lost")
	if _, err := Do(context.Background(), dir, "dispatch", testBinding, func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{Stage: "attention"}, wantErr
	}); !errors.Is(err, wantErr) {
		t.Fatalf("Do error = %v; want %v", err, wantErr)
	}
	terminal := terminalState("verified")
	for range 2 {
		if err := Resolve(dir, "dispatch", testBinding, terminal); err != nil {
			t.Fatalf("Resolve = %v; want nil", err)
		}
	}
	state, err := readLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	record := state.Entries["dispatch"]
	if state.Pending != "" || record.Status != "complete" || record.Error != "" || record.State != terminal {
		t.Fatalf("resolved ledger = %#v", state)
	}
}

func TestResolveRejectsConflictsAndRecovery(t *testing.T) {
	dir := t.TempDir()
	if _, err := Do(context.Background(), dir, "dispatch", testBinding, func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{}, errors.New("uncertain")
	}); err == nil {
		t.Fatal("Do error = nil; want failure")
	}
	terminal := terminalState("verified")
	for name, args := range map[string][2]string{
		"wrong key":     {"other", testBinding},
		"wrong binding": {"dispatch", binding('a')},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Resolve(dir, args[0], args[1], terminal); !errors.Is(err, ErrConflict) {
				t.Fatalf("Resolve = %v; want ErrConflict", err)
			}
		})
	}

	if _, err := Recover(context.Background(), dir, "recovery", binding('b'), func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{}, errors.New("still uncertain")
	}); err == nil {
		t.Fatal("Recover error = nil; want failure")
	}
	if err := Resolve(dir, "dispatch", testBinding, terminal); !errors.Is(err, ErrConflict) {
		t.Fatalf("Resolve stale dispatch = %v; want ErrConflict", err)
	}
	if err := Resolve(dir, "recovery", binding('b'), terminal); !errors.Is(err, ErrConflict) {
		t.Fatalf("Resolve recovery = %v; want ErrConflict", err)
	}
}

func TestResolveRejectsMalformedTerminalWithoutChangingLedger(t *testing.T) {
	dir := t.TempDir()
	if _, err := Do(context.Background(), dir, "dispatch", testBinding, func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{}, errors.New("uncertain")
	}); err == nil {
		t.Fatal("Do error = nil; want failure")
	}
	before, err := os.ReadFile(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}

	valid := terminalState("verified")
	cases := map[string]launchcheckpoint.State{
		"nonterminal":        func() launchcheckpoint.State { s := valid; s.Stage = "attention"; return s }(),
		"missing attempt":    func() launchcheckpoint.State { s := valid; s.AttemptID = ""; return s }(),
		"bad revision":       func() launchcheckpoint.State { s := valid; s.AttemptRevision = "bad"; return s }(),
		"pending remains":    func() launchcheckpoint.State { s := valid; s.Pending = s.Active; return s }(),
		"retiring remains":   func() launchcheckpoint.State { s := valid; s.Retiring = s.Active; return s }(),
		"verified no active": func() launchcheckpoint.State { s := valid; s.Active = launchcheckpoint.Target{}; return s }(),
		"blocked baseline":   func() launchcheckpoint.State { s := valid; s.Stage = "blocked"; return s }(),
	}
	for name, state := range cases {
		t.Run(name, func(t *testing.T) {
			if err := Resolve(dir, "dispatch", testBinding, state); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Resolve = %v; want ErrInvalid", err)
			}
		})
	}
	after, err := os.ReadFile(filepath.Join(dir, "ledger.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("failed Resolve changed ledger")
	}
}

func TestResolveUsesLedgerLock(t *testing.T) {
	dir := t.TempDir()
	if _, err := Do(context.Background(), dir, "dispatch", testBinding, func() (launchcheckpoint.State, error) {
		return launchcheckpoint.State{}, errors.New("uncertain")
	}); err == nil {
		t.Fatal("Do error = nil; want failure")
	}
	lock, err := os.OpenFile(filepath.Join(dir, "ledger.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	if err := Resolve(dir, "dispatch", testBinding, terminalState("verified")); !errors.Is(err, ErrBusy) {
		t.Fatalf("Resolve = %v; want ErrBusy", err)
	}
}

func TestResolveAcceptsRollbackAndBlockedWithoutBaseline(t *testing.T) {
	for _, stage := range []string{"rolled-back", "blocked"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := Do(context.Background(), dir, "dispatch", testBinding, func() (launchcheckpoint.State, error) {
				return launchcheckpoint.State{}, errors.New("uncertain")
			}); err == nil {
				t.Fatal("Do error = nil; want failure")
			}
			if err := Resolve(dir, "dispatch", testBinding, terminalState(stage)); err != nil {
				t.Fatalf("Resolve = %v; want nil", err)
			}
		})
	}
}

func terminalState(stage string) launchcheckpoint.State {
	revision := "0123456789abcdef0123456789abcdef01234567"
	state := launchcheckpoint.State{
		AttemptID:       "operation-1",
		AttemptRevision: revision,
		Stage:           stage,
		UpdatedAt:       time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC),
	}
	if stage != "blocked" {
		state.Active = launchcheckpoint.Target{
			OperationID: "baseline-operation",
			Revision:    revision,
			Digest:      testBinding,
			Endpoint:    "orders-api",
			Worker:      "orders-worker",
			Port:        23456,
		}
	}
	return state
}

func binding(fill byte) string {
	digest := make([]byte, 64)
	for i := range digest {
		digest[i] = fill
	}
	return "sha256:" + string(digest)
}
