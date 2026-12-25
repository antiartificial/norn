package launchexec

import (
	"bufio"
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

	cp "norn/v2/api/internal/launchcheckpoint"
)

const (
	maxEventCount = 512
	maxEventSize  = 4096
	maxEventsSize = 1 << 20
)

var (
	eventRevisionPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	eventOperationPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

// Event is a durable checkpoint transition from an isolated guest fixture.
// It is historical execution evidence, not a live health observation.
type Event struct {
	PreviousActiveRevision string    `json:"previousActiveRevision,omitempty"`
	PendingRevision        string    `json:"pendingRevision,omitempty"`
	ResultingRevision      string    `json:"resultingRevision,omitempty"`
	Operation              string    `json:"operation"`
	Stage                  string    `json:"stage"`
	Timestamp              time.Time `json:"timestamp"`
	ReasonCode             string    `json:"reasonCode,omitempty"`
	RecoveryAttempts       int       `json:"recoveryAttempts"`
}

// Events returns isolated guest checkpoint history newest first. The records
// are past observations and do not assert current runtime health.
func Events(dir, app string) ([]Event, error) {
	var events []Event
	err := cp.WithLease(context.Background(), dir, app, func() error {
		var err error
		events, err = readEvents(dir, app)
		return err
	})
	if err != nil {
		return nil, err
	}
	for left, right := 0, len(events)-1; left < right; left, right = left+1, right-1 {
		events[left], events[right] = events[right], events[left]
	}
	return events, nil
}

func readEvents(dir, app string) ([]Event, error) {
	path := filepath.Join(dir, app+".events.jsonl")
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return []Event{}, nil
	}
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errors.New("invalid launch event trail")
		}
		return nil, fmt.Errorf("open launch event trail: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect launch event trail: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxEventsSize {
		return nil, errors.New("invalid launch event trail")
	}

	events := make([]Event, 0)
	scanner := bufio.NewScanner(io.LimitReader(file, maxEventsSize+1))
	scanner.Buffer(make([]byte, 1024), maxEventSize)
	for scanner.Scan() {
		if len(events) == maxEventCount {
			return nil, errors.New("invalid launch event trail")
		}
		var event Event
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&event); err != nil {
			return nil, errors.New("invalid launch event trail")
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) || validateEvent(event) != nil {
			return nil, errors.New("invalid launch event trail")
		}
		events = append(events, event)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read launch event trail: %w", err)
	}
	return events, nil
}

func appendEvent(dir, app string, event Event) error {
	if err := validateEvent(event); err != nil {
		return err
	}
	existing, err := readEvents(dir, app)
	if err != nil {
		return err
	}
	// The app lease serializes writers. Replace a bounded window atomically
	// so a crash cannot leave a partial JSON line or permanently fill the log.
	if len(existing) >= maxEventCount {
		existing = existing[len(existing)-maxEventCount+1:]
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, entry := range append(existing, event) {
		start := buf.Len()
		if err := enc.Encode(entry); err != nil || buf.Len()-start > maxEventSize || buf.Len() > maxEventsSize {
			return errors.New("invalid launch event")
		}
	}
	if info, e := os.Lstat(filepath.Join(dir, app+".events.jsonl")); e == nil && info.Mode().Perm()&0200 == 0 {
		return errors.New("event trail is read-only")
	}
	file, err := os.CreateTemp(dir, ".events-*")
	if err != nil {
		return fmt.Errorf("create launch event trail: %w", err)
	}
	defer os.Remove(file.Name())
	if _, err = buf.WriteTo(file); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if e := errors.Join(err, closeErr); e != nil {
		return fmt.Errorf("write launch event trail: %w", e)
	}
	if err = os.Rename(file.Name(), filepath.Join(dir, app+".events.jsonl")); err != nil {
		return fmt.Errorf("publish launch event trail: %w", err)
	}
	directory, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open launch event directory: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync launch event directory: %w", err)
	}
	return nil
}

func validateEvent(event Event) error {
	if !eventOperationPattern.MatchString(event.Operation) || event.Timestamp.IsZero() || event.Timestamp.Location() != time.UTC || event.RecoveryAttempts < 0 {
		return errors.New("invalid launch event")
	}
	for _, revision := range []string{event.PreviousActiveRevision, event.PendingRevision, event.ResultingRevision} {
		if revision != "" && !eventRevisionPattern.MatchString(revision) {
			return errors.New("invalid launch event")
		}
	}
	switch event.Stage {
	case "starting", "verifying", "promoting", "verified", "rolled-back", "blocked", "attention":
	default:
		return errors.New("invalid launch event")
	}
	switch event.ReasonCode {
	case "", "candidate_start_failed", "worker_canary_failed", "endpoint_verification_failed", "rollback_verification_failed", "candidate_cleanup_failed", "interrupted_attempt", "audit_recovered":
	default:
		return errors.New("invalid launch event")
	}
	return nil
}

func eventFor(previous, pending, resulting cp.Target, stage, reason string, recoveryAttempts int) Event {
	operation := pending.OperationID
	if operation == "" {
		operation = resulting.OperationID
	}
	return Event{
		PreviousActiveRevision: previous.Revision,
		PendingRevision:        pending.Revision,
		ResultingRevision:      resulting.Revision,
		Operation:              operation,
		Stage:                  stage,
		Timestamp:              time.Now().UTC(),
		ReasonCode:             reason,
		RecoveryAttempts:       recoveryAttempts,
	}
}

func eventMatchesState(event Event, state cp.State) bool {
	operation := state.Pending.OperationID
	if operation == "" {
		operation = state.Active.OperationID
	}
	if event.Stage != state.Stage || event.ResultingRevision != state.Active.Revision {
		return false
	}
	if state.Pending == (cp.Target{}) {
		return true
	}
	return event.Operation == operation && event.PendingRevision == state.Pending.Revision
}

func recoveryAttempts(events []Event, operation string) int {
	max := 0
	for _, event := range events {
		if event.Operation == operation && event.RecoveryAttempts > max {
			max = event.RecoveryAttempts
		}
	}
	return max
}
