package launchrun

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchjournal"
	"norn/v2/api/internal/launchreview"
)

const (
	firstRevision  = "0123456789abcdef0123456789abcdef01234567"
	secondRevision = "abcdef0123456789abcdef0123456789abcdef01"
)

func testReview(id, revision string) launchreview.Review {
	return launchreview.Review{
		ID: id,
		Scenario: c.Scenario{
			Plan: c.Plan{
				Intent: c.Intent{
					Name:        "sample",
					Source:      "https://example.invalid/sample.git",
					Revision:    revision,
					Environment: "local",
					Workloads:   []c.Workload{{Name: "jobs", Kind: "worker"}},
				},
				SpecYAML: "name: sample\nrepo:\n  url: https://example.invalid/sample.git\n  branch: " + revision + "\n  autoDeploy: false\nprocesses:\n  jobs: {}\ndeploy: false\n",
			},
			Readiness: c.Report{Status: "ready", Findings: []c.Finding{}},
		},
	}
}

func testLab(dir, operation string, review launchreview.Review, reviews map[string]launchreview.Review) Lab {
	return Lab{
		Dir:       dir,
		Owner:     "owner",
		Operation: operation,
		Review:    review,
		Load: func(operation string) (launchreview.Review, error) {
			review, ok := reviews[operation]
			if !ok {
				return launchreview.Review{}, errors.New("review not found")
			}
			return review, nil
		},
	}
}

func run(t *testing.T, lab Lab, key, mode string) Result {
	t.Helper()
	result, err := lab.Run(context.Background(), key, mode)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestInterruptedFirstAttemptHasNoRecoveryClaim(t *testing.T) {
	dir := t.TempDir()
	review := testReview("review-1", firstRevision)
	first := testLab(dir, "operation-1", review, nil)
	if got := run(t, first, "interrupt", "interrupted"); got.Status != "interrupted" || got.ActiveRevision != "" {
		t.Fatalf("interrupted result = %+v", got)
	}

	next := testLab(dir, "operation-2", review, map[string]launchreview.Review{"operation-1": review})
	blocked := run(t, next, "blocked", "failed-canary")
	if blocked.Status != "blocked" || blocked.ActiveRevision != "" {
		t.Fatalf("blocked result = %+v", blocked)
	}
	joined := strings.Join(blocked.Events, " ")
	if !strings.Contains(joined, "no previous verified revision") || strings.Contains(joined, "Recovered") || strings.Contains(joined, "Verified the preserved") {
		t.Fatalf("first-run recovery events = %q", joined)
	}

	retry := run(t, next, "blocked", "failed-canary")
	if retry.UpdatedAt != blocked.UpdatedAt {
		t.Fatalf("retry changed immutable result: %q != %q", retry.UpdatedAt, blocked.UpdatedAt)
	}
	if _, err := next.Run(context.Background(), "blocked", "healthy"); err == nil || !strings.Contains(err.Error(), "key conflict") {
		t.Fatalf("conflicting retry error = %v", err)
	}
}

func TestInterruptedAttemptVerifiesPreviousCheckpoint(t *testing.T) {
	dir := t.TempDir()
	baseReview := testReview("review-base", firstRevision)
	candidateReview := testReview("review-candidate", secondRevision)
	reviews := map[string]launchreview.Review{"operation-base": baseReview}
	base := testLab(dir, "operation-base", baseReview, reviews)
	if got := run(t, base, "base", "healthy"); got.Status != "verified" {
		t.Fatalf("base result = %+v", got)
	}

	candidate := testLab(dir, "operation-candidate", candidateReview, reviews)
	run(t, candidate, "interrupt", "interrupted")
	recovered := run(t, candidate, "recover", "healthy")
	if recovered.Status != "verified" || recovered.ActiveRevision != secondRevision || !strings.Contains(strings.Join(recovered.Events, " "), "Verified the preserved local checkpoint") {
		t.Fatalf("recovered result = %+v", recovered)
	}
}

func TestInconsistentInterruptedCheckpointIsRejectedAtomically(t *testing.T) {
	dir := t.TempDir()
	review := testReview("review-1", firstRevision)
	interrupted := testLab(dir, "operation-1", review, nil)
	run(t, interrupted, "interrupt", "interrupted")
	if err := launchjournal.Update(context.Background(), dir, interrupted.scope(), func(state *launchjournal.State) error {
		state.ActiveOperation = "operation-without-revision"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	next := testLab(dir, "operation-2", review, nil)
	if _, err := next.Run(context.Background(), "next", "healthy"); err == nil || !strings.Contains(err.Error(), "state mismatch") {
		t.Fatalf("inconsistent checkpoint error = %v", err)
	}
	state, err := launchjournal.Read(dir, interrupted.scope())
	if err != nil {
		t.Fatal(err)
	}
	if state.Pending != "operation-1" || state.Latest["operation-2"] != "" {
		t.Fatalf("rejected recovery mutated state: %+v", state)
	}
}

func TestFailedRollbackCanRetryWithoutPartialResult(t *testing.T) {
	dir := t.TempDir()
	baseReview := testReview("review-base", firstRevision)
	candidateReview := testReview("review-candidate", secondRevision)
	base := testLab(dir, "operation-base", baseReview, map[string]launchreview.Review{"operation-base": baseReview})
	run(t, base, "base", "healthy")

	candidate := testLab(dir, "operation-candidate", candidateReview, nil)
	candidate.Load = func(string) (launchreview.Review, error) {
		return launchreview.Review{}, errors.New("rollback unavailable")
	}
	if _, err := candidate.Run(context.Background(), "failed", "failed-canary"); err == nil || err.Error() != "rollback unavailable" {
		t.Fatalf("rollback error = %v", err)
	}
	if _, err := candidate.Latest(); err == nil {
		t.Fatal("failed rollback published a latest result")
	}

	candidate.Load = func(string) (launchreview.Review, error) { return baseReview, nil }
	if got := run(t, candidate, "failed", "failed-canary"); got.Status != "rolled-back" || got.ActiveRevision != firstRevision {
		t.Fatalf("retried rollback = %+v", got)
	}
}

func TestConcurrentIdenticalRetriesPublishOneImmutableResult(t *testing.T) {
	dir := t.TempDir()
	review := testReview("review-1", firstRevision)
	lab := testLab(dir, "operation-1", review, nil)
	const count = 12
	results := make(chan Result, count)
	errors := make(chan error, count)
	var group sync.WaitGroup
	for range count {
		group.Add(1)
		go func() {
			defer group.Done()
			result, err := lab.Run(context.Background(), "same-key", "healthy")
			results <- result
			errors <- err
		}()
	}
	group.Wait()
	close(results)
	close(errors)
	for err := range errors {
		if err != nil {
			t.Fatal(err)
		}
	}
	var updatedAt string
	for result := range results {
		if result.Status != "verified" {
			t.Fatalf("concurrent result = %+v", result)
		}
		if updatedAt == "" {
			updatedAt = result.UpdatedAt
		} else if result.UpdatedAt != updatedAt {
			t.Fatalf("concurrent retry was not immutable: %q != %q", result.UpdatedAt, updatedAt)
		}
	}
}

func TestRecoveryLoadHonorsContextDeadline(t *testing.T) {
	dir := t.TempDir()
	baseReview := testReview("review-base", firstRevision)
	candidateReview := testReview("review-candidate", secondRevision)
	base := testLab(dir, "operation-base", baseReview, map[string]launchreview.Review{"operation-base": baseReview})
	run(t, base, "base", "healthy")

	blockedLoad := make(chan struct{})
	candidate := testLab(dir, "operation-candidate", candidateReview, nil)
	candidate.Load = func(string) (launchreview.Review, error) {
		<-blockedLoad
		return baseReview, nil
	}
	run(t, candidate, "interrupt", "interrupted")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := candidate.Run(ctx, "recover", "healthy"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline error = %v", err)
	}
	close(blockedLoad)
	state, err := launchjournal.Read(dir, candidate.scope())
	if err != nil {
		t.Fatal(err)
	}
	if state.Pending != "operation-candidate" || state.Latest["operation-candidate"] == "" {
		t.Fatalf("deadline mutated interrupted checkpoint: %+v", state)
	}
}
