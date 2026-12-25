package launchapproval

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestApprovalLifecycleSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	validateCalls := 0
	validate := func(context.Context) error {
		validateCalls++
		return nil
	}

	pending := apply(t, ctx, dir, Input{ReviewID: "review-1", Digest: "sha256:one", Action: "request", Actor: "operator", Key: "request-1"}, validate, nil)
	assertReceipt(t, pending, "pending", "operator", "", "")
	if _, err := time.Parse(time.RFC3339Nano, pending.UpdatedAt); err != nil {
		t.Fatalf("updatedAt is not RFC3339: %v", err)
	}

	approved := apply(t, ctx, dir, Input{ReviewID: "review-1", Digest: "sha256:one", Action: "approve", Actor: "admin", Key: "approve-1", Admin: true}, validate, nil)
	assertReceipt(t, approved, "approved", "operator", "admin", "")

	rehearseCalls := 0
	rehearsed := apply(t, ctx, dir, Input{ReviewID: "review-1", Digest: "sha256:one", Action: "submit", Actor: "operator", Key: "submit-1"}, validate, func(context.Context) (string, error) {
		rehearseCalls++
		return "local-operation-1", nil
	})
	assertReceipt(t, rehearsed, "rehearsed", "operator", "admin", "local-operation-1")
	if validateCalls != 3 || rehearseCalls != 1 {
		t.Fatalf("validate calls = %d, rehearse calls = %d", validateCalls, rehearseCalls)
	}

	loaded, err := Load(dir, "review-1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded != rehearsed {
		t.Fatalf("loaded receipt = %#v, want %#v", loaded, rehearsed)
	}
}

func TestDecisionAuthorizationAndTransitions(t *testing.T) {
	ctx := context.Background()
	validate := func(context.Context) error { return nil }
	tests := []struct {
		name  string
		input Input
		want  error
	}{
		{"non-admin approval", Input{ReviewID: "r", Digest: "d", Action: "approve", Actor: "other", Key: "a"}, ErrForbidden},
		{"self approval", Input{ReviewID: "r", Digest: "d", Action: "approve", Actor: "requester", Key: "a", Admin: true}, ErrForbidden},
		{"self rejection", Input{ReviewID: "r", Digest: "d", Action: "reject", Actor: "requester", Key: "a", Admin: true}, ErrForbidden},
		{"digest mismatch", Input{ReviewID: "r", Digest: "different", Action: "approve", Actor: "other", Key: "a", Admin: true}, ErrConflict},
		{"request twice", Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "another"}, ErrConflict},
		{"submit pending", Input{ReviewID: "r", Digest: "d", Action: "submit", Actor: "requester", Key: "s"}, ErrConflict},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}, validate, nil)
			if _, err := Apply(ctx, dir, test.input, validate, func(context.Context) (string, error) { return "op", nil }); !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
			loaded, err := Load(dir, "r")
			if err != nil || loaded.Status != "pending" {
				t.Fatalf("failed action changed state: %#v, %v", loaded, err)
			}
		})
	}
}

func TestRejectIsTerminalAndDoesNotValidate(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	calls := 0
	validate := func(context.Context) error { calls++; return nil }
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}, validate, nil)
	rejected := apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "reject", Actor: "admin", Key: "reject", Admin: true}, validate, nil)
	if rejected.Status != "rejected" || calls != 1 {
		t.Fatalf("rejected = %#v, validation calls = %d", rejected, calls)
	}
	if _, err := Apply(ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "submit", Actor: "requester", Key: "submit"}, validate, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("submit rejected review error = %v", err)
	}
}

func TestCancelPendingRequiresRequesterAndOriginalDigest(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	validate := func(context.Context) error { return nil }
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}, validate, nil)

	for _, test := range []struct {
		name  string
		input Input
		want  error
	}{
		{"different actor", Input{ReviewID: "r", Digest: "d", Action: "cancel", Actor: "other", Key: "cancel-other"}, ErrForbidden},
		{"different digest", Input{ReviewID: "r", Digest: "different", Action: "cancel", Actor: "requester", Key: "cancel-digest"}, ErrConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := Apply(ctx, dir, test.input, nil, nil); !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}

	cancelled := apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "cancel", Actor: "requester", Key: "cancel"}, nil, nil)
	assertReceipt(t, cancelled, "cancelled", "requester", "", "")
	if _, err := Apply(ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "submit", Actor: "requester", Key: "submit"}, validate, func(context.Context) (string, error) {
		t.Fatal("cancelled review ran rehearsal")
		return "", nil
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("submit cancelled review error = %v", err)
	}
	if _, err := Apply(ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "approve", Actor: "admin", Key: "approve", Admin: true}, validate, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("approve cancelled review error = %v", err)
	}
}

func TestCancelApprovedSurvivesRestartAndLostReply(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	validate := func(context.Context) error { return nil }
	apply(t, ctx, dir, Input{ReviewID: "cancelled", Digest: "d1", Action: "request", Actor: "requester", Key: "request-1"}, validate, nil)
	apply(t, ctx, dir, Input{ReviewID: "cancelled", Digest: "d1", Action: "approve", Actor: "admin", Key: "approve-1", Admin: true}, validate, nil)
	apply(t, ctx, dir, Input{ReviewID: "untouched", Digest: "d2", Action: "request", Actor: "requester", Key: "request-2"}, validate, nil)

	cancel := Input{ReviewID: "cancelled", Digest: "d1", Action: "cancel", Actor: "requester", Key: "cancel-1"}
	original := apply(t, ctx, dir, cancel, nil, nil)
	assertReceipt(t, original, "cancelled", "requester", "admin", "")

	// A new Apply call represents a retry after the successful response was lost.
	replayed := apply(t, ctx, dir, cancel, func(context.Context) error {
		t.Fatal("cancel replay called validation")
		return nil
	}, func(context.Context) (string, error) {
		t.Fatal("cancel replay ran rehearsal")
		return "", nil
	})
	if replayed != original {
		t.Fatalf("replay = %#v, want original %#v", replayed, original)
	}
	loaded, err := Load(dir, "cancelled")
	if err != nil || loaded != original {
		t.Fatalf("loaded cancelled receipt = %#v, %v", loaded, err)
	}
	untouched, err := Load(dir, "untouched")
	if err != nil || untouched.Status != "pending" {
		t.Fatalf("other review was changed: %#v, %v", untouched, err)
	}
}

func TestIdempotencyReplayReturnsOriginalResponse(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	var validateCalls atomic.Int32
	validate := func(context.Context) error { validateCalls.Add(1); return nil }
	request := Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "same"}
	original := apply(t, ctx, dir, request, validate, nil)
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "approve", Actor: "admin", Key: "approve", Admin: true}, validate, nil)

	replayed := apply(t, ctx, dir, request, func(context.Context) error {
		t.Fatal("replay called validation")
		return nil
	}, nil)
	if replayed != original {
		t.Fatalf("replay = %#v, want original %#v", replayed, original)
	}
	if validateCalls.Load() != 2 {
		t.Fatalf("validation calls = %d", validateCalls.Load())
	}
	conflict := request
	conflict.Action = "submit"
	if _, err := Apply(ctx, dir, conflict, validate, func(context.Context) (string, error) { return "op", nil }); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused key error = %v", err)
	}
}

func TestLostSubmitReplyReplaysDurableReceipt(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	validate := func(context.Context) error { return nil }
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}, validate, nil)
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "approve", Actor: "admin", Key: "approve", Admin: true}, validate, nil)

	var rehearsalCalls atomic.Int32
	submit := Input{ReviewID: "r", Digest: "d", Action: "submit", Actor: "requester", Key: "submit"}
	original := apply(t, ctx, dir, submit, validate, func(context.Context) (string, error) {
		rehearsalCalls.Add(1)
		return "operation", nil
	})

	// Retrying through a new Apply call models a process that persisted the
	// transition but lost its response before the caller received it.
	replayed := apply(t, ctx, dir, submit, func(context.Context) error {
		t.Fatal("submit replay called validation")
		return nil
	}, func(context.Context) (string, error) {
		t.Fatal("submit replay ran another rehearsal")
		return "", nil
	})
	if replayed != original {
		t.Fatalf("replay = %#v, want original %#v", replayed, original)
	}
	if rehearsalCalls.Load() != 1 {
		t.Fatalf("rehearsal calls = %d, want 1", rehearsalCalls.Load())
	}
}

func TestValidationAndRehearsalFailuresDoNotAdvance(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	validationFailure := errors.New("source changed")
	if _, err := Apply(ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}, func(context.Context) error {
		return validationFailure
	}, nil); !errors.Is(err, validationFailure) {
		t.Fatalf("request validation error = %v", err)
	}
	if _, err := Load(dir, "r"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("failed request persisted state: %v", err)
	}

	validate := func(context.Context) error { return nil }
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}, validate, nil)
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "approve", Actor: "admin", Key: "approve", Admin: true}, validate, nil)
	rehearsalFailure := errors.New("lab failed")
	if _, err := Apply(ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "submit", Actor: "requester", Key: "submit"}, validate, func(context.Context) (string, error) {
		return "", rehearsalFailure
	}); !errors.Is(err, rehearsalFailure) {
		t.Fatalf("rehearsal error = %v", err)
	}
	loaded, err := Load(dir, "r")
	if err != nil || loaded.Status != "approved" || loaded.OperationID != "" {
		t.Fatalf("failed rehearsal changed state: %#v, %v", loaded, err)
	}
}

func TestConcurrentReplayRunsCallbacksOnce(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	var calls atomic.Int32
	validate := func(context.Context) error {
		calls.Add(1)
		time.Sleep(10 * time.Millisecond)
		return nil
	}
	in := Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}
	start := make(chan struct{})
	results := make(chan Receipt, 2)
	errorsFound := make(chan error, 2)
	var group sync.WaitGroup
	for range 2 {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			receipt, err := Apply(ctx, dir, in, validate, nil)
			results <- receipt
			errorsFound <- err
		}()
	}
	close(start)
	group.Wait()
	close(results)
	close(errorsFound)
	for err := range errorsFound {
		if err != nil {
			t.Fatal(err)
		}
	}
	var first *Receipt
	for result := range results {
		result := result
		if first == nil {
			first = &result
		} else if result != *first {
			t.Fatalf("concurrent replay differed: %#v != %#v", result, *first)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("validation calls = %d, want 1", calls.Load())
	}
}

func TestConcurrentCancelAndSubmitAreSerialized(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	validate := func(context.Context) error { return nil }
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}, validate, nil)
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "approve", Actor: "admin", Key: "approve", Admin: true}, validate, nil)

	rehearsalStarted := make(chan struct{})
	releaseRehearsal := make(chan struct{})
	submitResult := make(chan error, 1)
	go func() {
		_, err := Apply(ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "submit", Actor: "requester", Key: "submit"}, validate, func(context.Context) (string, error) {
			close(rehearsalStarted)
			<-releaseRehearsal
			return "operation", nil
		})
		submitResult <- err
	}()
	<-rehearsalStarted

	cancelResult := make(chan error, 1)
	go func() {
		_, err := Apply(ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "cancel", Actor: "requester", Key: "cancel"}, nil, nil)
		cancelResult <- err
	}()
	close(releaseRehearsal)
	if err := <-submitResult; err != nil {
		t.Fatalf("submit error = %v", err)
	}
	if err := <-cancelResult; !errors.Is(err, ErrConflict) {
		t.Fatalf("concurrent cancel error = %v, want conflict", err)
	}
	loaded, err := Load(dir, "r")
	if err != nil || loaded.Status != "rehearsed" || loaded.OperationID != "operation" {
		t.Fatalf("final receipt = %#v, %v", loaded, err)
	}
}

func TestConcurrentConflictingDecisionsHaveOneWinner(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	validate := func(context.Context) error { return nil }
	apply(t, ctx, dir, Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "requester", Key: "request"}, validate, nil)

	start := make(chan struct{})
	results := make(chan error, 2)
	for _, action := range []string{"approve", "reject"} {
		action := action
		go func() {
			<-start
			_, err := Apply(ctx, dir, Input{ReviewID: "r", Digest: "d", Action: action, Actor: action + "-admin", Key: action, Admin: true}, validate, nil)
			results <- err
		}()
	}
	close(start)
	var successes, conflicts int
	for range 2 {
		switch err := <-results; {
		case err == nil:
			successes++
		case errors.Is(err, ErrConflict):
			conflicts++
		default:
			t.Fatalf("decision error = %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes = %d, conflicts = %d", successes, conflicts)
	}
	loaded, err := Load(dir, "r")
	if err != nil || loaded.Status != "approved" && loaded.Status != "rejected" {
		t.Fatalf("final receipt = %#v, %v", loaded, err)
	}
}

func TestStorageIsScopedAndTamperingIsRejected(t *testing.T) {
	dir := t.TempDir()
	validate := func(context.Context) error { return nil }
	apply(t, context.Background(), dir, Input{ReviewID: "../review/a", Digest: "d", Action: "request", Actor: "operator", Key: "request"}, validate, nil)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("storage entries = %d, want state and lock", len(entries))
	}
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("review ID escaped into directory %q", entry.Name())
		}
	}

	path := filepath.Join(dir, storageName("../review/a")+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	receipt := state["receipt"].(map[string]any)
	receipt["status"] = "deployed"
	data, _ = json.Marshal(state)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, "../review/a"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("tampered state error = %v", err)
	}
}

func TestInputValidationAndMissingReview(t *testing.T) {
	ctx := context.Background()
	valid := Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "a", Key: "k"}
	tests := []Input{
		{ReviewID: "", Digest: "d", Action: "request", Actor: "a", Key: "k"},
		{ReviewID: "r", Digest: "", Action: "request", Actor: "a", Key: "k"},
		{ReviewID: "r", Digest: "d", Action: "unknown", Actor: "a", Key: "k"},
		{ReviewID: "r", Digest: "d", Action: "request", Actor: "", Key: "k"},
		{ReviewID: "r", Digest: "d", Action: "request", Actor: "a", Key: ""},
	}
	for _, input := range tests {
		if _, err := Apply(ctx, t.TempDir(), input, func(context.Context) error { return nil }, nil); !errors.Is(err, ErrInvalid) {
			t.Fatalf("input %#v error = %v", input, err)
		}
	}
	if _, err := Apply(ctx, t.TempDir(), Input{ReviewID: "missing", Digest: "d", Action: "approve", Actor: "admin", Key: "k", Admin: true}, func(context.Context) error { return nil }, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing approval error = %v", err)
	}
	if _, err := Apply(ctx, "", valid, func(context.Context) error { return nil }, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty directory error = %v", err)
	}
}

func apply(t *testing.T, ctx context.Context, dir string, in Input, validate func(context.Context) error, rehearse func(context.Context) (string, error)) Receipt {
	t.Helper()
	receipt, err := Apply(ctx, dir, in, validate, rehearse)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func assertReceipt(t *testing.T, receipt Receipt, status, requester, decider, operationID string) {
	t.Helper()
	if receipt.ReviewID == "" || receipt.Digest == "" || receipt.Status != status || receipt.Requester != requester || receipt.Decider != decider || receipt.OperationID != operationID || receipt.UpdatedAt == "" {
		t.Fatalf("unexpected receipt: %#v", receipt)
	}
}

func TestStatusRemainsReadableAndContendingWriterTimesOut(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	in := Input{ReviewID: "r", Digest: "d", Action: "request", Actor: "operator", Key: "request"}
	original, err := Apply(ctx, dir, in, func(context.Context) error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	lock, unlock, err := lockReview(ctx, dir, "r")
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	defer unlock()
	if got, e := Load(dir, "r"); e != nil || got != original {
		t.Fatal(got, e)
	}
	wait, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	in.Key = "cancel"
	in.Action = "cancel"
	if _, err := Apply(wait, dir, in, nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if got, e := Load(dir, "r"); e != nil || got != original {
		t.Fatal(got, e)
	}
}
