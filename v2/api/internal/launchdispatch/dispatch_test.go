package launchdispatch

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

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

func binding(fill byte) string {
	digest := make([]byte, 64)
	for i := range digest {
		digest[i] = fill
	}
	return "sha256:" + string(digest)
}
