// Package launchdispatch serializes explicitly authorized local launch work.
// It is a local durability boundary only; it does not grant authorization or
// select an execution target.
package launchdispatch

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
	"unicode/utf8"

	"norn/v2/api/internal/launchcheckpoint"
)

const (
	ledgerVersion = 1
	maxLedgerSize = 1 << 20
	maxKeyLength  = 4096
)

var (
	ErrBusy     = errors.New("launch dispatch busy")
	ErrConflict = errors.New("launch dispatch conflict")
	ErrInvalid  = errors.New("invalid launch dispatch input")
	ErrCorrupt  = errors.New("corrupt launch dispatch ledger")

	bindingPattern  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

type ledger struct {
	Version int              `json:"version"`
	Pending string           `json:"pending,omitempty"`
	Entries map[string]entry `json:"entries"`
}

type entry struct {
	Binding string                 `json:"binding"`
	Kind    string                 `json:"kind"`
	Status  string                 `json:"status"`
	State   launchcheckpoint.State `json:"state"`
	Error   string                 `json:"error,omitempty"`
}

type replayError string

func (e replayError) Error() string { return string(e) }

// Do performs one new dispatch attempt. It durably records the attempt before
// calling run. An unfinished attempt is never blindly dispatched again; an
// operator must use Recover with an explicit recovery attempt.
func Do(ctx context.Context, dir, key, binding string, run func() (launchcheckpoint.State, error)) (launchcheckpoint.State, error) {
	return execute(ctx, dir, key, binding, "dispatch", false, run)
}

// Recover performs an explicit, replay-safe reconciliation attempt. It may be
// used to resolve an interrupted dispatch or when no attempt is pending but the
// observed checkpoint requires attention.
func Recover(ctx context.Context, dir, key, binding string, run func() (launchcheckpoint.State, error)) (launchcheckpoint.State, error) {
	return execute(ctx, dir, key, binding, "recover", true, run)
}

// Resolve records an authoritative terminal result for an exact pending
// dispatch. The caller is responsible for matching the result to trusted queue
// state before calling Resolve; this function only closes the local dispatch
// durability boundary and never invokes execution or recovery work.
func Resolve(dir, key, binding string, terminal launchcheckpoint.State) error {
	if !validDir(dir) || !validKey(key) || !bindingPattern.MatchString(binding) || !validTerminal(terminal) {
		return ErrInvalid
	}
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: dispatch is not pending", ErrConflict)
		}
		return fmt.Errorf("inspect launch dispatch directory: %w", err)
	}

	lock, err := acquire(dir)
	if err != nil {
		return err
	}
	defer release(lock)

	state, err := readLedger(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: dispatch is not pending", ErrConflict)
	}
	if err != nil {
		return err
	}
	record, ok := state.Entries[key]
	if !ok || record.Binding != binding || record.Kind != "dispatch" {
		return fmt.Errorf("%w: dispatch identity does not match", ErrConflict)
	}
	if record.Status == "complete" {
		if record.Error == "" && record.State == terminal {
			return nil
		}
		return fmt.Errorf("%w: dispatch was already resolved", ErrConflict)
	}
	if record.Status != "pending" || state.Pending != key {
		return fmt.Errorf("%w: dispatch is no longer pending", ErrConflict)
	}

	record.Status = "complete"
	record.State = terminal
	record.Error = ""
	state.Entries[key] = record
	state.Pending = ""
	return publish(dir, state)
}

// Pending reports whether an attempt needs explicit recovery.
func Pending(dir string) (bool, error) {
	if !validDir(dir) {
		return false, ErrInvalid
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("inspect launch dispatch directory: %w", err)
	}

	lock, err := acquire(dir)
	if err != nil {
		return false, err
	}
	defer release(lock)

	state, err := readLedger(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return state.Pending != "", nil
}

func execute(ctx context.Context, dir, key, binding, kind string, recovery bool, run func() (launchcheckpoint.State, error)) (launchcheckpoint.State, error) {
	if ctx == nil || run == nil || !validDir(dir) || !validKey(key) || !bindingPattern.MatchString(binding) {
		return launchcheckpoint.State{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return launchcheckpoint.State{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return launchcheckpoint.State{}, fmt.Errorf("create launch dispatch directory: %w", err)
	}

	lock, err := acquire(dir)
	if err != nil {
		return launchcheckpoint.State{}, err
	}
	defer release(lock)

	state, err := readLedger(dir)
	if errors.Is(err, fs.ErrNotExist) {
		state = ledger{Version: ledgerVersion, Entries: make(map[string]entry)}
	} else if err != nil {
		return launchcheckpoint.State{}, err
	}

	if prior, ok := state.Entries[key]; ok {
		if prior.Binding != binding || prior.Kind != kind {
			return launchcheckpoint.State{}, fmt.Errorf("%w: idempotency key was used for another attempt", ErrConflict)
		}
		if prior.Status == "interrupted" {
			return launchcheckpoint.State{}, fmt.Errorf("%w: recovery attempt was superseded", ErrConflict)
		}
		if prior.Status == "complete" || prior.Error != "" {
			return replay(prior)
		}
		if prior.Status != "pending" || state.Pending != key {
			return launchcheckpoint.State{}, fmt.Errorf("%w: invalid pending entry", ErrCorrupt)
		}
		if !recovery {
			return launchcheckpoint.State{}, fmt.Errorf("%w: dispatch outcome requires explicit recovery", ErrConflict)
		}
		// A recovery callback is reconciliation by contract. If the process
		// stopped before recording its result, repeating this still-current
		// attempt is the safe path. Superseded recovery keys never run again.
	} else {
		if state.Pending != "" && !recovery {
			return launchcheckpoint.State{}, fmt.Errorf("%w: another attempt requires explicit recovery", ErrConflict)
		}
		if state.Pending != "" {
			interrupted := state.Entries[state.Pending]
			interrupted.Status = "interrupted"
			state.Entries[state.Pending] = interrupted
		}
		state.Entries[key] = entry{Binding: binding, Kind: kind, Status: "pending"}
		state.Pending = key
		if err := publish(dir, state); err != nil {
			return launchcheckpoint.State{}, err
		}
	}

	if err := ctx.Err(); err != nil {
		return launchcheckpoint.State{}, err
	}
	result, runErr := run()

	current := state.Entries[key]
	current.State = result
	if runErr != nil {
		current.Error = runErr.Error()
		state.Entries[key] = current
		if err := publish(dir, state); err != nil {
			return launchcheckpoint.State{}, errors.Join(runErr, err)
		}
		return result, runErr
	}
	current.Status = "complete"
	state.Entries[key] = current
	state.Pending = ""
	if err := publish(dir, state); err != nil {
		// The callback completed but its result was not durably acknowledged.
		// The previously published pending entry deliberately forces recovery.
		return launchcheckpoint.State{}, err
	}
	return result, nil
}

func replay(record entry) (launchcheckpoint.State, error) {
	if record.Error != "" {
		return record.State, replayError(record.Error)
	}
	return record.State, nil
}

func acquire(dir string) (*os.File, error) {
	path := filepath.Join(dir, "ledger.lock")
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open launch dispatch lock: %w", err)
	}
	info, err := lock.Stat()
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("inspect launch dispatch lock: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = lock.Close()
		return nil, fmt.Errorf("%w: lock is not a regular file", ErrCorrupt)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrBusy
		}
		return nil, fmt.Errorf("lock launch dispatch ledger: %w", err)
	}
	return lock, nil
}

func release(lock *os.File) {
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	_ = lock.Close()
}

func readLedger(dir string) (ledger, error) {
	path := filepath.Join(dir, "ledger.json")
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return ledger{}, fs.ErrNotExist
	}
	if errors.Is(err, syscall.ELOOP) {
		return ledger{}, fmt.Errorf("%w: ledger is a symbolic link", ErrCorrupt)
	}
	if err != nil {
		return ledger{}, fmt.Errorf("open launch dispatch ledger: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return ledger{}, fmt.Errorf("inspect launch dispatch ledger: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxLedgerSize {
		return ledger{}, fmt.Errorf("%w: invalid ledger file", ErrCorrupt)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxLedgerSize+1))
	if err != nil {
		return ledger{}, fmt.Errorf("read launch dispatch ledger: %w", err)
	}
	if len(data) > maxLedgerSize || len(bytes.TrimSpace(data)) == 0 {
		return ledger{}, fmt.Errorf("%w: invalid ledger data", ErrCorrupt)
	}
	var state ledger
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return ledger{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return ledger{}, fmt.Errorf("%w: trailing ledger data", ErrCorrupt)
	}
	if err := validateLedger(state); err != nil {
		return ledger{}, err
	}
	return state, nil
}

func validateLedger(state ledger) error {
	if state.Version != ledgerVersion || state.Entries == nil {
		return fmt.Errorf("%w: unsupported ledger shape", ErrCorrupt)
	}
	if state.Pending != "" {
		pending, ok := state.Entries[state.Pending]
		if !ok || pending.Status != "pending" {
			return fmt.Errorf("%w: invalid pending entry", ErrCorrupt)
		}
	}
	pendingEntries := 0
	for key, record := range state.Entries {
		if !validKey(key) || !bindingPattern.MatchString(record.Binding) {
			return fmt.Errorf("%w: invalid entry identity", ErrCorrupt)
		}
		if record.Kind != "dispatch" && record.Kind != "recover" {
			return fmt.Errorf("%w: invalid entry kind", ErrCorrupt)
		}
		if record.Status != "pending" && record.Status != "complete" && record.Status != "interrupted" {
			return fmt.Errorf("%w: invalid entry status", ErrCorrupt)
		}
		if record.Status == "pending" {
			pendingEntries++
			if state.Pending != key {
				return fmt.Errorf("%w: unreferenced pending entry", ErrCorrupt)
			}
		}
		if record.Status == "complete" && record.Error != "" {
			return fmt.Errorf("%w: completed entry contains an error", ErrCorrupt)
		}
	}
	if (state.Pending == "") != (pendingEntries == 0) || pendingEntries > 1 {
		return fmt.Errorf("%w: invalid pending entries", ErrCorrupt)
	}
	return nil
}

func publish(dir string, state ledger) error {
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode launch dispatch ledger: %w", err)
	}
	if len(data) > maxLedgerSize {
		return fmt.Errorf("%w: ledger exceeds size limit", ErrInvalid)
	}
	temporary, err := os.CreateTemp(dir, ".ledger-*.tmp")
	if err != nil {
		return fmt.Errorf("create launch dispatch temporary file: %w", err)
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
		return fmt.Errorf("protect launch dispatch temporary file: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		return fmt.Errorf("write launch dispatch temporary file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync launch dispatch temporary file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close launch dispatch temporary file: %w", err)
	}
	if err := os.Rename(temporaryPath, filepath.Join(dir, "ledger.json")); err != nil {
		return fmt.Errorf("publish launch dispatch ledger: %w", err)
	}
	removeTemporary = false
	directory, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open launch dispatch directory: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync launch dispatch directory: %w", err)
	}
	return nil
}

func validDir(dir string) bool {
	return dir != "" && filepath.Clean(dir) != "."
}

func validKey(key string) bool {
	return len(key) > 0 && len(key) <= maxKeyLength && utf8.ValidString(key)
}

func validTerminal(state launchcheckpoint.State) bool {
	if state.AttemptID == "" || !revisionPattern.MatchString(state.AttemptRevision) || state.UpdatedAt.IsZero() ||
		state.Pending != (launchcheckpoint.Target{}) || state.Retiring != (launchcheckpoint.Target{}) ||
		!validTarget(state.Active) {
		return false
	}
	switch state.Stage {
	case "verified", "rolled-back":
		return state.Active != (launchcheckpoint.Target{})
	case "blocked":
		return state.Active == (launchcheckpoint.Target{})
	default:
		return false
	}
}

func validTarget(target launchcheckpoint.Target) bool {
	if target == (launchcheckpoint.Target{}) {
		return true
	}
	if !revisionPattern.MatchString(target.Revision) || !digestPattern.MatchString(target.Digest) ||
		(target.Endpoint == "" && target.Worker == "") {
		return false
	}
	if target.Endpoint == "" {
		return target.Port == 0
	}
	return target.Port >= 20000 && target.Port <= 49999
}
