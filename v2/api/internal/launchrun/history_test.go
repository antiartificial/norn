package launchrun

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"norn/v2/api/internal/launchjournal"
)

func historyResult(review, operation, revision, status, updatedAt string) Result {
	return Result{
		ReviewID:    review,
		OperationID: operation,
		Revision:    revision,
		Mode:        "healthy",
		Status:      status,
		UpdatedAt:   updatedAt,
	}
}

func putHistoryResults(t *testing.T, lab Lab, results ...Result) {
	t.Helper()
	if err := launchjournal.Update(context.Background(), lab.Dir, lab.scope(), func(state *launchjournal.State) error {
		for i, result := range results {
			data, err := json.Marshal(result)
			if err != nil {
				return err
			}
			state.Results[string(rune('a'+i))] = data
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryMissingJournalIsEmpty(t *testing.T) {
	lab := testLab(t.TempDir(), "operation-1", testReview("review-1", firstRevision), nil)
	results, err := lab.History(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if results == nil || len(results) != 0 {
		t.Fatalf("missing history = %#v", results)
	}
}

func TestHistoryReturnsNewestMatchingResultsWithinLimit(t *testing.T) {
	lab := testLab(t.TempDir(), "operation-1", testReview("review-1", firstRevision), nil)
	putHistoryResults(t, lab,
		historyResult("review-1", "operation-1", firstRevision, "old", "2026-12-24T10:00:00Z"),
		historyResult("another-review", "operation-1", firstRevision, "wrong-review", "2026-12-24T13:00:00Z"),
		historyResult("review-1", "another-operation", firstRevision, "wrong-operation", "2026-12-24T14:00:00Z"),
		historyResult("review-1", "operation-1", secondRevision, "wrong-revision", "2026-12-24T15:00:00Z"),
		historyResult("review-1", "operation-1", firstRevision, "new", "2026-12-24T12:00:00Z"),
	)

	results, err := lab.History(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Status != "new" {
		t.Fatalf("limited history = %+v", results)
	}

	results, err = lab.History(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Status != "new" || results[1].Status != "old" {
		t.Fatalf("matching history = %+v", results)
	}
}

func TestHistoryTraversesRolloverWithoutDuplicateReplay(t *testing.T) {
	lab := testLab(t.TempDir(), "operation-1", testReview("review-1", firstRevision), nil)
	old := historyResult("review-1", "operation-1", firstRevision, "old", "2026-12-24T10:00:00Z")
	newest := historyResult("review-1", "operation-1", firstRevision, "new", "2026-12-24T12:00:00Z")
	oldData, _ := json.Marshal(old)
	page := launchjournal.State{Results: map[string]json.RawMessage{"old": oldData}, Latest: map[string]string{}}
	id, err := pageID(lab.scope(), page)
	if err != nil {
		t.Fatal(err)
	}
	if err := launchjournal.Update(context.Background(), lab.Dir, id, func(state *launchjournal.State) error {
		*state = page
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	newData, _ := json.Marshal(newest)
	if err := launchjournal.Update(context.Background(), lab.Dir, lab.scope(), func(state *launchjournal.State) error {
		state.Previous = id
		state.Results["retained-old"] = oldData
		state.Results["new"] = newData
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	results, err := lab.History(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 2 || results[0].Status != "new" || results[1].Status != "old" {
		t.Fatalf("rollover history = %+v", results)
	}
}

func TestHistoryDoesNotCrossOwnerScope(t *testing.T) {
	dir := t.TempDir()
	review := testReview("review-1", firstRevision)
	alice := testLab(dir, "operation-1", review, nil)
	alice.Owner = "alice"
	bob := testLab(dir, "operation-1", review, nil)
	bob.Owner = "bob"
	putHistoryResults(t, alice, historyResult("review-1", "operation-1", firstRevision, "alice", "2026-12-24T10:00:00Z"))
	putHistoryResults(t, bob, historyResult("review-1", "operation-1", firstRevision, "bob", "2026-12-24T11:00:00Z"))

	results, err := alice.History(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Status != "alice" {
		t.Fatalf("alice history = %+v", results)
	}
}

func TestHistoryRejectsRolloverPageFromAnotherOwner(t *testing.T) {
	dir := t.TempDir()
	review := testReview("review-1", firstRevision)
	alice := testLab(dir, "operation-1", review, nil)
	alice.Owner = "alice"
	bob := testLab(dir, "operation-1", review, nil)
	bob.Owner = "bob"
	bobResult, err := json.Marshal(historyResult("review-1", "operation-1", firstRevision, "bob", "2026-12-24T11:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	bobPage := launchjournal.State{Results: map[string]json.RawMessage{"bob": bobResult}, Latest: map[string]string{}}
	bobPageID, err := pageID(bob.scope(), bobPage)
	if err != nil {
		t.Fatal(err)
	}
	if err := launchjournal.Update(context.Background(), dir, bobPageID, func(state *launchjournal.State) error {
		*state = bobPage
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := launchjournal.Update(context.Background(), dir, alice.scope(), func(state *launchjournal.State) error {
		state.Previous = bobPageID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := alice.History(context.Background(), 100); !errors.Is(err, launchjournal.ErrCorrupt) {
		t.Fatalf("foreign rollover error = %v", err)
	}
}

func TestHistoryHonorsContextAndRejectsBadMatchingTimestamp(t *testing.T) {
	lab := testLab(t.TempDir(), "operation-1", testReview("review-1", firstRevision), nil)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := lab.History(cancelled, 100); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled history error = %v", err)
	}

	putHistoryResults(t, lab, historyResult("review-1", "operation-1", firstRevision, "bad", "not-a-time"))
	if _, err := lab.History(context.Background(), 100); !errors.Is(err, launchjournal.ErrCorrupt) {
		t.Fatalf("invalid timestamp error = %v", err)
	}
}

func TestHistoryCapsLimitAtOneHundred(t *testing.T) {
	lab := testLab(t.TempDir(), "operation-1", testReview("review-1", firstRevision), nil)
	results := make([]Result, 101)
	base := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for i := range results {
		results[i] = historyResult("review-1", "operation-1", firstRevision, "saved", base.Add(time.Duration(i)*time.Second).Format(time.RFC3339Nano))
	}
	putHistoryResults(t, lab, results...)

	history, err := lab.History(context.Background(), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 100 {
		t.Fatalf("history length = %d", len(history))
	}
}
