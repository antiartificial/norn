package launchjournal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestUpdatePersistsAcrossRead(t *testing.T) {
	dir := t.TempDir()
	err := Update(context.Background(), dir, "toy-app", func(state *State) error {
		if state.Results == nil || state.Latest == nil {
			t.Fatal("new state maps were not initialized")
		}
		state.ActiveRevision = "rev-1"
		state.ActiveOperation = "operation-1"
		state.Pending = "rev-2"
		state.Results["operation-1"] = json.RawMessage(`{"status":"verified"}`)
		state.Latest["review-1"] = "operation-1"
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	state, err := Read(dir, "toy-app")
	if err != nil {
		t.Fatal(err)
	}
	if state.ActiveRevision != "rev-1" || state.ActiveOperation != "operation-1" || state.Pending != "rev-2" {
		t.Fatalf("read state = %#v", state)
	}
	if string(state.Results["operation-1"]) != `{"status":"verified"}` || state.Latest["review-1"] != "operation-1" {
		t.Fatalf("read maps = %#v, %#v", state.Results, state.Latest)
	}
}

func TestConcurrentUpdatesAreSerialized(t *testing.T) {
	dir := t.TempDir()
	const updates = 40
	start := make(chan struct{})
	errorsFound := make(chan error, updates)
	var group sync.WaitGroup
	for range updates {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			errorsFound <- Update(context.Background(), dir, "toy-app", func(state *State) error {
				current, _ := strconv.Atoi(state.Latest["count"])
				state.Latest["count"] = strconv.Itoa(current + 1)
				return nil
			})
		}()
	}
	close(start)
	group.Wait()
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatal(err)
		}
	}
	state, err := Read(dir, "toy-app")
	if err != nil {
		t.Fatal(err)
	}
	if state.Latest["count"] != strconv.Itoa(updates) {
		t.Fatalf("count = %q, want %d", state.Latest["count"], updates)
	}
}

func TestCallbackErrorAndCancellationDoNotPublish(t *testing.T) {
	dir := t.TempDir()
	setRevision(t, dir, "rev-1")

	callbackErr := errors.New("rehearsal interrupted")
	if err := Update(context.Background(), dir, "toy-app", func(state *State) error {
		state.ActiveRevision = "unpublished-error"
		return callbackErr
	}); !errors.Is(err, callbackErr) {
		t.Fatalf("callback error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	if err := Update(ctx, dir, "toy-app", func(state *State) error {
		state.ActiveRevision = "unpublished-cancel"
		cancel()
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled update error = %v", err)
	}
	state, err := Read(dir, "toy-app")
	if err != nil || state.ActiveRevision != "rev-1" {
		t.Fatalf("failed updates changed state: %#v, %v", state, err)
	}
}

func TestCanceledLockWaitDoesNotRunCallback(t *testing.T) {
	dir := t.TempDir()
	locked := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan error, 1)
	go func() {
		firstDone <- Update(context.Background(), dir, "toy-app", func(state *State) error {
			close(locked)
			<-release
			state.ActiveRevision = "rev-1"
			return nil
		})
	}()
	<-locked

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	called := false
	err := Update(ctx, dir, "toy-app", func(*State) error {
		called = true
		return nil
	})
	close(release)
	firstErr := <-firstDone
	if !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("canceled lock wait error = %v, callback called = %v", err, called)
	}
	if firstErr != nil {
		t.Fatal(firstErr)
	}
}

func TestInterruptedTemporaryFileIsIgnored(t *testing.T) {
	dir := t.TempDir()
	setRevision(t, dir, "rev-1")
	if err := os.WriteFile(filepath.Join(dir, ".toy-app-interrupted.tmp"), []byte(`{"activeRevision":"partial`), 0o600); err != nil {
		t.Fatal(err)
	}
	state, err := Read(dir, "toy-app")
	if err != nil || state.ActiveRevision != "rev-1" {
		t.Fatalf("temporary file affected read: %#v, %v", state, err)
	}
}

func TestAbruptProcessDeathReleasesLockAndPreservesState(t *testing.T) {
	dir := t.TempDir()
	setRevision(t, dir, "rev-1")
	ready := filepath.Join(dir, "child-ready")

	cmd := exec.Command(os.Args[0], "-test.run=^TestLaunchJournalLockHolder$")
	cmd.Env = append(os.Environ(),
		"NORN_LAUNCH_JOURNAL_HELPER=1",
		"NORN_LAUNCH_JOURNAL_DIR="+dir,
		"NORN_LAUNCH_JOURNAL_READY="+ready,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatalf("lock holder did not become ready; stdout=%q stderr=%q", stdout.String(), stderr.String())
		}
		time.Sleep(lockRetry)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	called := false
	if err := Update(ctx, dir, "toy-app", func(*State) error {
		called = true
		return nil
	}); !errors.Is(err, context.DeadlineExceeded) || called {
		t.Fatalf("contended update error = %v, callback called = %v", err, called)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("abruptly killed lock holder exited successfully")
	}

	state, err := Read(dir, "toy-app")
	if err != nil || state.ActiveRevision != "rev-1" {
		t.Fatalf("abrupt death changed published state: %#v, %v", state, err)
	}
	if err := Update(context.Background(), dir, "toy-app", func(state *State) error {
		state.ActiveRevision = "rev-2"
		return nil
	}); err != nil {
		t.Fatalf("restart update: %v", err)
	}
	state, err = Read(dir, "toy-app")
	if err != nil || state.ActiveRevision != "rev-2" {
		t.Fatalf("state after restart = %#v, %v", state, err)
	}
}

func TestLaunchJournalLockHolder(t *testing.T) {
	if os.Getenv("NORN_LAUNCH_JOURNAL_HELPER") != "1" {
		return
	}
	dir := os.Getenv("NORN_LAUNCH_JOURNAL_DIR")
	ready := os.Getenv("NORN_LAUNCH_JOURNAL_READY")
	if err := Update(context.Background(), dir, "toy-app", func(state *State) error {
		if err := os.WriteFile(ready, []byte("ready"), 0o600); err != nil {
			return err
		}
		state.ActiveRevision = "must-not-publish"
		// A bare select can trigger Go deadlock detection before the parent kills us.
		time.Sleep(time.Minute)
		return errors.New("parent did not terminate lock holder")
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMalformedAndOversizedStateFailClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "toy-app.json")
	for _, input := range []string{`{"activeRevision":`, `null`, `[]`} {
		if err := os.WriteFile(path, []byte(input), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(dir, "toy-app"); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("input %q read error = %v", input, err)
		}
	}
	called := false
	if err := Update(context.Background(), dir, "toy-app", func(*State) error {
		called = true
		return nil
	}); !errors.Is(err, ErrCorrupt) || called {
		t.Fatalf("update error = %v, callback called = %v", err, called)
	}

	if err := os.WriteFile(path, make([]byte, maxStateSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, "toy-app"); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized read error = %v", err)
	}
}

func TestAmbiguousAndNonRegularStateFailClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "toy-app.json")
	duplicate := `{"activeRevision":"trusted","activeRevision":"shadowed"}`
	if err := os.WriteFile(path, []byte(duplicate), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, "toy-app"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("duplicate-key read error = %v", err)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if _, err := Read(dir, "toy-app"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("FIFO read error = %v", err)
	}
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("FIFO read blocked for %s", elapsed)
	}
}

func TestMissingStateAndInputValidation(t *testing.T) {
	if _, err := Read(t.TempDir(), "toy-app"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing read error = %v", err)
	}
	for _, app := range []string{"", "Toy-App", "-toy", "toy-", "toy_app", "../toy"} {
		if err := Update(context.Background(), t.TempDir(), app, func(*State) error { return nil }); !errors.Is(err, ErrInvalid) {
			t.Fatalf("app %q error = %v", app, err)
		}
	}
	if err := Update(context.Background(), t.TempDir(), "toy-app", func(state *State) error {
		state.Results["too-large"] = json.RawMessage(`"` + strings.Repeat("x", maxStateSize) + `"`)
		return nil
	}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversized update error = %v", err)
	}
}

func setRevision(t *testing.T, dir, revision string) {
	t.Helper()
	if err := Update(context.Background(), dir, "toy-app", func(state *State) error {
		state.ActiveRevision = revision
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
