package launchjournal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

func TestMalformedAndOversizedStateFailClosed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "toy-app.json")
	if err := os.WriteFile(path, []byte(`{"activeRevision":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(dir, "toy-app"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("malformed read error = %v", err)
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
