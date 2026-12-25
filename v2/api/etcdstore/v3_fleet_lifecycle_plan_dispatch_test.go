package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"norn/v2/api/fleet/operator"
)

func TestLifecyclePlanVerificationRequestClaimAndTamper(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("plan-verification")
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "verification", Action: operator.Install, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("unselected request: %v", err)
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 100, "operator"); err != nil {
		t.Fatal(err)
	}
	view, replay, err := h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "operator")
	if err != nil || replay || view.Status != "queued" || view.Request.PlanRunID != 100 || view.AuthorizesApply {
		t.Fatalf("request: %+v %v", view, err)
	}
	if _, replay, err = h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "operator"); err != nil || !replay {
		t.Fatalf("replay: %v %v", replay, err)
	}
	page, next, err := h.s.ListLifecyclePlanVerifications(h.ctx(), "")
	if err != nil || len(page) != 1 || page[0].Request.OperationID != op.ID || next != "" {
		t.Fatalf("queue: %+v %s %v", page, next, err)
	}
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = h.s.ClaimLifecyclePlanVerification(context.Background(), op.ID, "verifier")
		}(i)
	}
	wg.Wait()
	successes := 0
	for _, e := range results {
		if e == nil {
			successes++
		} else if !errors.Is(e, ErrLifecycleIntentConflict) {
			t.Fatalf("claim: %v", e)
		}
	}
	if successes != 1 {
		t.Fatalf("claims: %v", results)
	}
	view, err = h.s.ReadLifecyclePlanVerification(h.ctx(), op.ID)
	if err != nil || view.Status != "dispatch_unconfirmed" || view.Claim == nil || view.Claim.PlanRunID != 100 {
		t.Fatalf("read claim: %+v %v", view, err)
	}
	page, _, err = h.s.ListLifecyclePlanVerifications(h.ctx(), "")
	if err != nil || len(page) != 0 {
		t.Fatalf("claimed queued: %+v %v", page, err)
	}
	first := view.Claim.AttemptID
	view, replay, err = h.s.RetryLifecyclePlanVerification(h.ctx(), op.ID, first, "operator")
	if err != nil || replay || view.Status != "retry_queued" || view.Retry.PreviousAttemptID != first {
		t.Fatalf("retry: %+v %v", view, err)
	}
	if _, replay, err = h.s.RetryLifecyclePlanVerification(h.ctx(), op.ID, first, "operator"); err != nil || !replay {
		t.Fatalf("retry replay: %v %v", replay, err)
	}
	page, _, err = h.s.ListLifecyclePlanVerifications(h.ctx(), "")
	if err != nil || len(page) != 1 || page[0].Status != "retry_queued" {
		t.Fatalf("retry queue: %+v %v", page, err)
	}
	view, err = h.s.ClaimLifecyclePlanVerification(h.ctx(), op.ID, "verifier")
	if err != nil || view.Claim.Generation != 2 || view.Claim.AttemptID == first || view.ClaimedRetry == nil || view.ClaimedRetry.PreviousAttemptID != first || view.ClaimedRetry.Generation != 2 {
		t.Fatalf("replacement claim: %+v %v", view, err)
	}
	view, err = h.s.ReadLifecyclePlanVerification(h.ctx(), op.ID)
	if err != nil || view.ClaimedRetry == nil || view.ClaimedRetry.PreviousAttemptID != first || view.ClaimedRetry.Generation != view.Claim.Generation || view.Retry != nil {
		t.Fatalf("replacement readback: %+v %v", view, err)
	}
	if _, _, err = h.s.RetryLifecyclePlanVerification(h.ctx(), op.ID, first, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("stale retry fenced new claim: %v", err)
	}
	key := h.s.lifecyclePlanVerificationClaimKey(op.ID)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil {
		t.Fatal(err)
	}
	var proof lifecyclePlanVerificationClaimProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.PlanRunID++
	raw, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), key, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecyclePlanVerification(h.ctx(), op.ID); err == nil {
		t.Fatal("forged claim accepted")
	}
}

func TestLifecyclePlanDiagnosticFencesReviewAndOldAttempt(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("plan-diagnostic")
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "diagnostic", Action: operator.Install, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 100, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	claimed, err := h.s.ClaimLifecyclePlanVerification(h.ctx(), op.ID, "verifier")
	if err != nil {
		t.Fatal(err)
	}
	attempt := claimed.Claim.AttemptID
	if _, err = h.s.RecordLifecyclePlanVerificationDiagnostic(h.ctx(), op.ID, attempt, "other", "plan_checks_unqualified"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("wrong claimant: %v", err)
	}
	view, err := h.s.RecordLifecyclePlanVerificationDiagnostic(h.ctx(), op.ID, attempt, "verifier", "plan_checks_unqualified")
	if err != nil || view.Diagnostic == nil || view.Diagnostic.AuthorizesApply || view.Status != "dispatch_unconfirmed" {
		t.Fatalf("diagnostic: %+v %v", view, err)
	}
	again, err := h.s.RecordLifecyclePlanVerificationDiagnostic(h.ctx(), op.ID, attempt, "verifier", "plan_checks_unqualified")
	if err != nil || !again.Diagnostic.RecordedAt.Equal(view.Diagnostic.RecordedAt) {
		t.Fatalf("idempotent diagnostic: %+v %v", again, err)
	}
	if _, err = h.s.RecordLifecyclePlanVerificationDiagnostic(h.ctx(), op.ID, attempt, "verifier", "plan_state_review_required"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("different diagnostic was accepted as a replay: %v", err)
	}
	hash := strings.Repeat("b", 64)
	plan := operator.Plan{Digest: hash, Account: "account", SourceCommit: op.SourceCommit, State: operator.StateVersion{Absent: true}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash}
	review := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: hash, Action: operator.Install, PlanRunID: 100, VerificationAttemptID: attempt, Outcome: "no_changes", Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
	if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("rejected check became a review: %v", err)
	}
	if _, _, err = h.s.RetryLifecyclePlanVerification(h.ctx(), op.ID, attempt, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordLifecyclePlanVerificationDiagnostic(h.ctx(), op.ID, attempt, "verifier", "plan_checks_unqualified"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("late report accepted: %v", err)
	}
	replacement, err := h.s.ClaimLifecyclePlanVerification(h.ctx(), op.ID, "verifier")
	if err != nil || replacement.Diagnostic != nil || replacement.Claim.AttemptID == attempt {
		t.Fatalf("replacement: %+v %v", replacement, err)
	}
	key := h.s.lifecyclePlanVerificationDiagnosticKey(op.ID, replacement.Claim.AttemptID)
	current, err := h.s.RecordLifecyclePlanVerificationDiagnostic(h.ctx(), op.ID, replacement.Claim.AttemptID, "verifier", "plan_inputs_changed")
	if err != nil || current.Diagnostic == nil || current.Diagnostic.Code != "plan_inputs_changed" {
		t.Fatalf("changed input diagnostic: %+v %v", current, err)
	}
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil || len(rows.Kvs) != 1 {
		t.Fatal(err)
	}
	var proof lifecyclePlanVerificationDiagnosticProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.Code = "forged"
	raw, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), key, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecyclePlanVerification(h.ctx(), op.ID); err == nil {
		t.Fatal("tampered diagnostic accepted")
	}
	_ = current
}
