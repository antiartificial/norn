// Package launchjournal provides a bounded, single-host state journal for
// local guided-launch rehearsals. It contains no rollout or HTTP logic.
package launchjournal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	maxStateSize = 1 << 20
	maxAppLength = 63
	lockRetry    = 5 * time.Millisecond
)

var (
	ErrNotFound = errors.New("launch journal state not found")
	ErrInvalid  = errors.New("invalid launch journal input")
	ErrCorrupt  = errors.New("corrupt launch journal state")
	ErrTooLarge = errors.New("launch journal state exceeds size limit")
)

// State is the durable orchestration state for one server-generated app ID.
type State struct {
	ActiveRevision  string                     `json:"activeRevision"`
	ActiveOperation string                     `json:"activeOperation"`
	Pending         string                     `json:"pending"`
	Results         map[string]json.RawMessage `json:"results"`
	Latest          map[string]string          `json:"latest"`
}

// Update exclusively loads, modifies, and atomically publishes an app's
// state. A callback error or canceled context leaves the published state
// unchanged.
func Update(ctx context.Context, dir, app string, fn func(*State) error) error {
	if ctx == nil || fn == nil || !validDir(dir) || !validApp(app) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create launch journal directory: %w", err)
	}

	lock, err := acquire(ctx, filepath.Join(dir, app+".lock"), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer release(lock)

	state, err := readFile(filepath.Join(dir, app+".json"))
	if errors.Is(err, ErrNotFound) {
		state = emptyState()
	} else if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := fn(&state); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	normalize(&state)
	return publish(dir, app, state)
}

// Read returns the latest complete state for app. It never returns partial or
// malformed state and initializes nil maps in successfully decoded records.
func Read(dir, app string) (State, error) {
	if !validDir(dir) || !validApp(app) {
		return State{}, ErrInvalid
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return State{}, ErrNotFound
	} else if err != nil {
		return State{}, fmt.Errorf("inspect launch journal directory: %w", err)
	}

	lock, err := acquire(context.Background(), filepath.Join(dir, app+".lock"), syscall.LOCK_SH)
	if err != nil {
		return State{}, err
	}
	defer release(lock)
	return readFile(filepath.Join(dir, app+".json"))
}

func acquire(ctx context.Context, path string, mode int) (*os.File, error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open launch journal lock: %w", err)
	}
	for {
		err = syscall.Flock(int(lock.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = lock.Close()
			return nil, fmt.Errorf("lock launch journal: %w", err)
		}
		timer := time.NewTimer(lockRetry)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			_ = lock.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func release(lock *os.File) {
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	_ = lock.Close()
}

func readFile(path string) (State, error) {
	file, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, ErrNotFound
	}
	if err != nil {
		return State{}, fmt.Errorf("open launch journal state: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return State{}, fmt.Errorf("inspect launch journal state: %w", err)
	}
	if info.Size() > maxStateSize {
		return State{}, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStateSize+1))
	if err != nil {
		return State{}, fmt.Errorf("read launch journal state: %w", err)
	}
	if len(data) > maxStateSize {
		return State{}, ErrTooLarge
	}

	var state State
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return State{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if err := ensureEOF(decoder); err != nil {
		return State{}, err
	}
	normalize(&state)
	return state, nil
}

func ensureEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("%w: trailing JSON value", ErrCorrupt)
		}
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	return nil
}

func publish(dir, app string, state State) error {
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode launch journal state: %w", err)
	}
	if len(data) > maxStateSize {
		return ErrTooLarge
	}

	temporary, err := os.CreateTemp(dir, "."+app+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create launch journal temporary file: %w", err)
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		_ = temporary.Close()
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return fmt.Errorf("protect launch journal temporary file: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		return fmt.Errorf("write launch journal temporary file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync launch journal temporary file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close launch journal temporary file: %w", err)
	}
	if err := os.Rename(temporaryPath, filepath.Join(dir, app+".json")); err != nil {
		return fmt.Errorf("publish launch journal state: %w", err)
	}
	removeTemporary = false

	directory, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open launch journal directory: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync launch journal directory: %w", err)
	}
	return nil
}

func emptyState() State {
	return State{Results: make(map[string]json.RawMessage), Latest: make(map[string]string)}
}

func normalize(state *State) {
	if state.Results == nil {
		state.Results = make(map[string]json.RawMessage)
	}
	if state.Latest == nil {
		state.Latest = make(map[string]string)
	}
}

func validDir(dir string) bool {
	return dir != "" && filepath.Clean(dir) != "."
}

func validApp(app string) bool {
	if len(app) == 0 || len(app) > maxAppLength || app[0] == '-' || app[len(app)-1] == '-' {
		return false
	}
	for _, char := range app {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' {
			return false
		}
	}
	return true
}
