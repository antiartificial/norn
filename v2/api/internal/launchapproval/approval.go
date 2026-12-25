// Package launchapproval provides the durable, local approval state machine
// for guided-launch rehearsals. It does not enqueue or deploy workloads.
package launchapproval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	statusPending   = "pending"
	statusApproved  = "approved"
	statusRejected  = "rejected"
	statusCancelled = "cancelled"
	statusRehearsed = "rehearsed"

	maxFieldLength = 4096
	maxKeyLength   = 200
)

var (
	ErrNotFound  = errors.New("launch approval not found")
	ErrConflict  = errors.New("launch approval conflict")
	ErrForbidden = errors.New("launch approval forbidden")
	ErrInvalid   = errors.New("invalid launch approval input")
	ErrCorrupt   = errors.New("corrupt launch approval state")
)

// Receipt is the public state of one guided-launch approval.
type Receipt struct {
	ReviewID    string `json:"reviewId"`
	Digest      string `json:"digest"`
	Status      string `json:"status"`
	Requester   string `json:"requester"`
	Decider     string `json:"decider,omitempty"`
	OperationID string `json:"operationId,omitempty"`
	UpdatedAt   string `json:"updatedAt"`
}

// Input describes one authenticated action. Admin is authorization evidence
// supplied by the embedding API; it is required only for approve and reject.
type Input struct {
	ReviewID string
	Digest   string
	Action   string
	Actor    string
	Key      string
	Admin    bool
}

type storedState struct {
	Receipt Receipt                     `json:"receipt"`
	Replays map[string]idempotencyEntry `json:"replays"`
}

type idempotencyEntry struct {
	Fingerprint string  `json:"fingerprint"`
	Receipt     Receipt `json:"receipt"`
}

// Apply validates and durably applies one approval action. The validate
// callback is invoked before request, approve, and submit transitions and is
// responsible for enforcing that the review still targets the local lab.
// Cancellation deliberately does not revalidate because it only closes an
// existing request. The rehearse callback is invoked only for a valid submit
// transition and must be an idempotent local rehearsal for the review ID so a
// process-crash retry is safe. Apply itself never enqueues or deploys anything.
func Apply(ctx context.Context, dir string, in Input, validate func(context.Context) error, rehearse func(context.Context) (string, error)) (Receipt, error) {
	if err := validateInput(dir, in); err != nil {
		return Receipt{}, err
	}
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}

	lock, unlock, err := lockReview(ctx, dir, in.ReviewID)
	if err != nil {
		return Receipt{}, err
	}
	defer func() {
		unlock()
		_ = lock.Close()
	}()
	if err := ctx.Err(); err != nil {
		return Receipt{}, err
	}

	state, err := readState(dir, in.ReviewID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Receipt{}, err
	}
	fingerprint := inputFingerprint(in)
	if err == nil {
		if replay, ok := state.Replays[in.Key]; ok {
			if replay.Fingerprint != fingerprint {
				return Receipt{}, fmt.Errorf("%w: idempotency key was used for another action", ErrConflict)
			}
			return replay.Receipt, nil
		}
	}

	var next Receipt
	switch in.Action {
	case "request":
		if err == nil {
			return Receipt{}, fmt.Errorf("%w: review was already requested", ErrConflict)
		}
		if validate == nil {
			return Receipt{}, fmt.Errorf("%w: validation is unavailable", ErrInvalid)
		}
		if validationErr := validate(ctx); validationErr != nil {
			return Receipt{}, fmt.Errorf("validate launch review: %w", validationErr)
		}
		if err := ctx.Err(); err != nil {
			return Receipt{}, err
		}
		next = Receipt{ReviewID: in.ReviewID, Digest: in.Digest, Status: statusPending, Requester: in.Actor, UpdatedAt: now()}
		state = storedState{Replays: make(map[string]idempotencyEntry)}

	case "approve", "reject":
		if err != nil {
			return Receipt{}, ErrNotFound
		}
		if state.Receipt.Digest != in.Digest {
			return Receipt{}, fmt.Errorf("%w: digest does not match requested review", ErrConflict)
		}
		if !in.Admin {
			return Receipt{}, fmt.Errorf("%w: an admin must decide the review", ErrForbidden)
		}
		if in.Actor == state.Receipt.Requester {
			return Receipt{}, fmt.Errorf("%w: requester cannot decide own review", ErrForbidden)
		}
		if state.Receipt.Status != statusPending {
			return Receipt{}, fmt.Errorf("%w: review is not pending", ErrConflict)
		}
		if in.Action == "approve" {
			if validate == nil {
				return Receipt{}, fmt.Errorf("%w: validation is unavailable", ErrInvalid)
			}
			if validationErr := validate(ctx); validationErr != nil {
				return Receipt{}, fmt.Errorf("validate launch review: %w", validationErr)
			}
			if err := ctx.Err(); err != nil {
				return Receipt{}, err
			}
		}
		next = state.Receipt
		next.Decider = in.Actor
		next.UpdatedAt = now()
		if in.Action == "approve" {
			next.Status = statusApproved
		} else {
			next.Status = statusRejected
		}

	case "cancel":
		if err != nil {
			return Receipt{}, ErrNotFound
		}
		if state.Receipt.Digest != in.Digest {
			return Receipt{}, fmt.Errorf("%w: digest does not match requested review", ErrConflict)
		}
		if in.Actor != state.Receipt.Requester {
			return Receipt{}, fmt.Errorf("%w: only the requester may cancel", ErrForbidden)
		}
		if state.Receipt.Status != statusPending && state.Receipt.Status != statusApproved {
			return Receipt{}, fmt.Errorf("%w: review cannot be cancelled", ErrConflict)
		}
		next = state.Receipt
		next.Status = statusCancelled
		next.UpdatedAt = now()

	case "submit":
		if err != nil {
			return Receipt{}, ErrNotFound
		}
		if state.Receipt.Digest != in.Digest {
			return Receipt{}, fmt.Errorf("%w: digest does not match requested review", ErrConflict)
		}
		if in.Actor != state.Receipt.Requester {
			return Receipt{}, fmt.Errorf("%w: only the requester may submit", ErrForbidden)
		}
		if state.Receipt.Status != statusApproved {
			return Receipt{}, fmt.Errorf("%w: review is not approved", ErrConflict)
		}
		if validate == nil {
			return Receipt{}, fmt.Errorf("%w: validation is unavailable", ErrInvalid)
		}
		if validationErr := validate(ctx); validationErr != nil {
			return Receipt{}, fmt.Errorf("validate launch review: %w", validationErr)
		}
		if err := ctx.Err(); err != nil {
			return Receipt{}, err
		}
		if rehearse == nil {
			return Receipt{}, fmt.Errorf("%w: rehearsal is unavailable", ErrInvalid)
		}
		operationID, rehearsalErr := rehearse(ctx)
		if rehearsalErr != nil {
			return Receipt{}, fmt.Errorf("rehearse launch review: %w", rehearsalErr)
		}
		if err := ctx.Err(); err != nil {
			return Receipt{}, err
		}
		if strings.TrimSpace(operationID) == "" || len(operationID) > maxFieldLength {
			return Receipt{}, fmt.Errorf("%w: rehearsal returned an invalid operation ID", ErrInvalid)
		}
		next = state.Receipt
		next.Status = statusRehearsed
		next.OperationID = operationID
		next.UpdatedAt = now()
	}

	state.Receipt = next
	state.Replays[in.Key] = idempotencyEntry{Fingerprint: fingerprint, Receipt: next}
	if err := writeState(dir, in.ReviewID, state); err != nil {
		return Receipt{}, err
	}
	return next, nil
}

// Load returns the current durable receipt for id.
func Load(dir, id string) (Receipt, error) {
	if err := validateIdentity(dir, id); err != nil {
		return Receipt{}, err
	}
	// writeState publishes via atomic rename. Readers can observe the last
	// committed receipt during a slow validation without taking the writer lock.
	state, err := readState(dir, id)
	if err != nil {
		return Receipt{}, err
	}
	return state.Receipt, nil
}

func validateInput(dir string, in Input) error {
	if err := validateIdentity(dir, in.ReviewID); err != nil {
		return err
	}
	if !bounded(in.Digest, maxFieldLength) || !bounded(in.Actor, maxFieldLength) || !bounded(in.Key, maxKeyLength) {
		return ErrInvalid
	}
	switch in.Action {
	case "request", "approve", "reject", "cancel", "submit":
		return nil
	default:
		return fmt.Errorf("%w: unknown action", ErrInvalid)
	}
}

func validateIdentity(dir, id string) error {
	if strings.TrimSpace(dir) == "" || !bounded(id, maxFieldLength) {
		return ErrInvalid
	}
	return nil
}

func bounded(value string, limit int) bool {
	return value != "" && len(value) <= limit && strings.TrimSpace(value) == value
}

func inputFingerprint(in Input) string {
	encoded, _ := json.Marshal(struct {
		ReviewID string `json:"reviewId"`
		Digest   string `json:"digest"`
		Action   string `json:"action"`
		Actor    string `json:"actor"`
	}{in.ReviewID, in.Digest, in.Action, in.Actor})
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

func storageName(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func lockReview(ctx context.Context, dir, id string) (*os.File, func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("create launch approval directory: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, storageName(id)+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, nil, fmt.Errorf("open launch approval lock: %w", err)
	}
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = lock.Close()
			return nil, nil, fmt.Errorf("lock launch approval: %w", err)
		}
		select {
		case <-wait.Done():
			_ = lock.Close()
			return nil, nil, wait.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return lock, func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }, nil
}

func readState(dir, id string) (storedState, error) {
	data, err := os.ReadFile(filepath.Join(dir, storageName(id)+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return storedState{}, ErrNotFound
	}
	if err != nil {
		return storedState{}, fmt.Errorf("read launch approval: %w", err)
	}
	var state storedState
	if err := json.Unmarshal(data, &state); err != nil || !validStoredState(id, state) {
		return storedState{}, ErrCorrupt
	}
	return state, nil
}

func validStoredState(id string, state storedState) bool {
	receipt := state.Receipt
	if !validReceipt(id, receipt) || state.Replays == nil {
		return false
	}
	for key, replay := range state.Replays {
		if !bounded(key, maxKeyLength) || len(replay.Fingerprint) != sha256.Size*2 {
			return false
		}
		if _, err := hex.DecodeString(replay.Fingerprint); err != nil || !validReceipt(id, replay.Receipt) {
			return false
		}
	}
	return true
}

func validReceipt(id string, receipt Receipt) bool {
	if receipt.ReviewID != id || !bounded(receipt.Digest, maxFieldLength) || !bounded(receipt.Requester, maxFieldLength) {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, receipt.UpdatedAt); err != nil {
		return false
	}
	switch receipt.Status {
	case statusPending:
		return receipt.Decider == "" && receipt.OperationID == ""
	case statusApproved, statusRejected:
		return bounded(receipt.Decider, maxFieldLength) && receipt.Decider != receipt.Requester && receipt.OperationID == ""
	case statusCancelled:
		return receipt.OperationID == "" && (receipt.Decider == "" || bounded(receipt.Decider, maxFieldLength) && receipt.Decider != receipt.Requester)
	case statusRehearsed:
		return bounded(receipt.Decider, maxFieldLength) && receipt.Decider != receipt.Requester && bounded(receipt.OperationID, maxFieldLength)
	default:
		return false
	}
}

func writeState(dir, id string, state storedState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("encode launch approval: %w", err)
	}
	temporary, err := os.CreateTemp(dir, storageName(id)+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create launch approval temporary file: %w", err)
	}
	temporaryName := temporary.Name()
	removeTemporary := true
	defer func() {
		_ = temporary.Close()
		if removeTemporary {
			_ = os.Remove(temporaryName)
		}
	}()
	if err := temporary.Chmod(0o600); err != nil {
		return fmt.Errorf("protect launch approval temporary file: %w", err)
	}
	if _, err := temporary.Write(data); err != nil {
		return fmt.Errorf("write launch approval temporary file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync launch approval temporary file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close launch approval temporary file: %w", err)
	}
	if err := os.Rename(temporaryName, filepath.Join(dir, storageName(id)+".json")); err != nil {
		return fmt.Errorf("publish launch approval: %w", err)
	}
	removeTemporary = false
	directory, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open launch approval directory: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync launch approval directory: %w", err)
	}
	return nil
}

func now() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}
