// Package launchcheckpoint stores the durable local checkpoint for an
// explicitly authorized guided-launch execution. It contains no execution or
// transition policy.
package launchcheckpoint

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
	"regexp"
	"syscall"
	"time"
)

const (
	maxStateSize = 1 << 20
	maxAppLength = 63
	lockRetry    = 5 * time.Millisecond
	maxLockWait  = 2 * time.Second
)

var (
	ErrInvalid = errors.New("invalid launch checkpoint")
	ErrCorrupt = errors.New("corrupt launch checkpoint")

	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Target identifies one containerized execution target.
type Target struct {
	OperationID string `json:"operationId,omitempty"`
	Revision    string `json:"revision,omitempty"`
	Digest      string `json:"digest,omitempty"`
	Endpoint    string `json:"endpoint,omitempty"`
	Worker      string `json:"worker,omitempty"`
	Port        int    `json:"port,omitempty"`
}

// State is the durable execution checkpoint for one app. Transition policy is
// deliberately owned by the caller.
type State struct {
	// Retain the attempted operation even after rollback clears Pending.
	AttemptID       string    `json:"attemptId,omitempty"`
	AttemptRevision string    `json:"attemptRevision,omitempty"`
	Retiring        Target    `json:"retiring,omitempty"`
	Active          Target    `json:"active"`
	Pending         Target    `json:"pending"`
	Stage           string    `json:"stage,omitempty"`
	UpdatedAt       time.Time `json:"updatedAt"`
	Reason          string    `json:"reason,omitempty"`
}

// Update serializes a short read-modify-publish operation for app. Callback,
// validation, or context errors leave the previously published state intact.
func Update(ctx context.Context, dir, app string, fn func(*State) error) error {
	if ctx == nil || fn == nil || !validDir(dir) || !validApp(app) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create launch checkpoint directory: %w", err)
	}

	lock, err := acquire(ctx, filepath.Join(dir, app+".lock"), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer release(lock)

	state, err := readFile(filepath.Join(dir, app+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		state = State{}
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
	if err := validateState(state, false); err != nil {
		return err
	}
	state.UpdatedAt = time.Now().UTC()
	return publish(dir, app, state)
}

// Read returns the last complete checkpoint for app. Missing state is the zero
// State and a nil error.
func Read(dir, app string) (State, error) {
	if !validDir(dir) || !validApp(app) {
		return State{}, ErrInvalid
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return State{}, nil
	} else if err != nil {
		return State{}, fmt.Errorf("inspect launch checkpoint directory: %w", err)
	}

	lock, err := acquire(context.Background(), filepath.Join(dir, app+".lock"), syscall.LOCK_SH)
	if err != nil {
		return State{}, err
	}
	defer release(lock)

	state, err := readFile(filepath.Join(dir, app+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, nil
	}
	return state, err
}

// WithLease holds app's execution lease for the entire callback. Its lock is
// intentionally separate from Update's short checkpoint lock.
func WithLease(ctx context.Context, dir, app string, fn func() error) error {
	if ctx == nil || fn == nil || !validDir(dir) || !validApp(app) {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create launch checkpoint directory: %w", err)
	}
	lock, err := acquire(ctx, filepath.Join(dir, app+".lease.lock"), syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer release(lock)
	if err := ctx.Err(); err != nil {
		return err
	}
	return fn()
}

func acquire(ctx context.Context, path string, mode int) (*os.File, error) {
	waitCtx, cancel := context.WithTimeout(ctx, maxLockWait)
	defer cancel()

	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open launch checkpoint lock: %w", err)
	}
	info, err := lock.Stat()
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("inspect launch checkpoint lock: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = lock.Close()
		return nil, fmt.Errorf("%w: lock is not a regular file", ErrCorrupt)
	}

	for {
		if err := waitCtx.Err(); err != nil {
			_ = lock.Close()
			return nil, err
		}
		err = syscall.Flock(int(lock.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			if err := waitCtx.Err(); err != nil {
				release(lock)
				return nil, err
			}
			return lock, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			_ = lock.Close()
			return nil, fmt.Errorf("lock launch checkpoint: %w", err)
		}
		timer := time.NewTimer(lockRetry)
		select {
		case <-waitCtx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			_ = lock.Close()
			return nil, waitCtx.Err()
		case <-timer.C:
		}
	}
}

func release(lock *os.File) {
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	_ = lock.Close()
}

func readFile(path string) (State, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return State{}, fs.ErrNotExist
		}
		if errors.Is(err, syscall.ELOOP) {
			return State{}, fmt.Errorf("%w: state is a symbolic link", ErrCorrupt)
		}
		return State{}, fmt.Errorf("open launch checkpoint: %w", err)
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		return State{}, fmt.Errorf("inspect launch checkpoint: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxStateSize {
		return State{}, fmt.Errorf("%w: invalid state file", ErrCorrupt)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxStateSize+1))
	if err != nil {
		return State{}, fmt.Errorf("read launch checkpoint: %w", err)
	}
	if len(data) > maxStateSize || len(bytes.TrimSpace(data)) == 0 {
		return State{}, fmt.Errorf("%w: invalid state data", ErrCorrupt)
	}

	var state State
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return State{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return State{}, fmt.Errorf("%w: trailing state data", ErrCorrupt)
	}
	if err := validateState(state, true); err != nil {
		return State{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	return state, nil
}

func publish(dir, app string, state State) error {
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode launch checkpoint: %w", err)
	}
	if len(data) > maxStateSize {
		return fmt.Errorf("%w: state exceeds size limit", ErrInvalid)
	}
	temporary, err := os.CreateTemp(dir, "."+app+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create launch checkpoint temporary file: %w", err)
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
		return fmt.Errorf("protect launch checkpoint temporary file: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		return fmt.Errorf("write launch checkpoint temporary file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync launch checkpoint temporary file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close launch checkpoint temporary file: %w", err)
	}
	if err := os.Rename(temporaryPath, filepath.Join(dir, app+".json")); err != nil {
		return fmt.Errorf("publish launch checkpoint: %w", err)
	}
	removeTemporary = false

	directory, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open launch checkpoint directory: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync launch checkpoint directory: %w", err)
	}
	return nil
}

func validateState(state State, requireTimestamp bool) error {
	switch state.Stage {
	case "", "starting", "verifying", "promoting", "verified", "rolled-back", "blocked", "interrupted", "attention":
	default:
		return fmt.Errorf("%w: invalid stage", ErrInvalid)
	}
	if requireTimestamp && state.UpdatedAt.IsZero() {
		return fmt.Errorf("%w: missing update time", ErrInvalid)
	}
	if err := validateTarget(state.Retiring); err != nil {
		return ErrInvalid
	}
	if err := validateTarget(state.Active); err != nil {
		return fmt.Errorf("%w: invalid active target: %v", ErrInvalid, err)
	}
	if err := validateTarget(state.Pending); err != nil {
		return fmt.Errorf("%w: invalid pending target: %v", ErrInvalid, err)
	}
	return nil
}

func validateTarget(target Target) error {
	if target == (Target{}) {
		return nil
	}
	if !revisionPattern.MatchString(target.Revision) {
		return errors.New("revision must be 40 lowercase hexadecimal characters")
	}
	if !digestPattern.MatchString(target.Digest) {
		return errors.New("digest must be sha256 followed by 64 lowercase hexadecimal characters")
	}
	if target.Endpoint == "" && target.Worker == "" {
		return errors.New("endpoint or worker is required")
	}
	if target.Endpoint == "" {
		if target.Port != 0 {
			return errors.New("port must be zero without an endpoint")
		}
	} else if target.Port < 20000 || target.Port > 49999 {
		return errors.New("endpoint port must be between 20000 and 49999")
	}
	return nil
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
