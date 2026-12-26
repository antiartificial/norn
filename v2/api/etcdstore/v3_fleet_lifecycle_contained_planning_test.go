package etcdstore

import (
	"github.com/google/uuid"
	"norn/v2/api/fleet/operator"
	"strings"
	"testing"
)

func TestContainedPlanningPinsTargetAndFencesWrites(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	ctx := h.ctx()
	identity := containedReviewScopeIdentity()
	target, err := h.s.RegisterFleetTarget(ctx, identity, []string{"cluster:planning"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, ctx, LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "planning", Action: operator.Install, SourceCommit: containedLifecycleSourceCommit})
	if err != nil {
		t.Fatal(err)
	}
	h.s.containedReviewPin = strings.Repeat("ab", 32)
	if _, err = h.s.CheckContainedPlanningScope(ctx, op.ID, false, map[string]bool{containedReviewScopeIdentity().StateBackend: true}); err == nil {
		t.Fatal("accepted unrelated installation")
	}
	pins := map[string]bool{identity.StateBackend: true}
	key := h.s.fleetTargetKey(target.TargetID)
	rewrite := func() {
		rows, e := h.s.kv.Get(ctx, key)
		if e != nil || len(rows.Kvs) != 1 {
			t.Fatal("target unavailable")
		}
		if _, e = h.s.kv.Put(ctx, key, string(rows.Kvs[0].Value)); e != nil {
			t.Fatal(e)
		}
	}
	scoped, err := h.s.CheckContainedPlanningScope(ctx, op.ID, false, pins)
	if err != nil {
		t.Fatal(err)
	}
	rewrite()
	if _, _, err = h.s.SelectLifecyclePlanRun(scoped, op.ID, 123, "operator"); err == nil {
		t.Fatal("stale selection")
	}
	scoped, err = h.s.CheckContainedPlanningScope(ctx, op.ID, false, pins)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, e := h.s.SelectLifecyclePlanRun(scoped, op.ID, 123, "operator"); e != nil || exists {
		t.Fatal("expected fresh selection", e)
	}
	rewrite()
	if _, _, err = h.s.RequestLifecyclePlanVerification(scoped, op.ID, "operator"); err == nil {
		t.Fatal("stale verification")
	}
	scoped, err = h.s.CheckContainedPlanningScope(ctx, op.ID, false, pins)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, e := h.s.RequestLifecyclePlanVerification(scoped, op.ID, "operator"); e != nil || exists {
		t.Fatal("expected fresh verification", e)
	}
	claim, err := h.s.ClaimLifecyclePlanVerification(ctx, op.ID, "verifier")
	if err != nil {
		t.Fatal(err)
	}
	hash := containedReviewHash(123, claim.Claim.AttemptID)
	plan := operator.Plan{Digest: strings.Repeat("a", 64), Account: target.ProviderAccount, SourceCommit: op.SourceCommit, State: operator.StateVersion{Absent: true}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: containedEmptyDatabaseScope, SourceManifestSHA256: containedSourceManifest}
	review := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: hash, Action: operator.Install, PlanRunID: 123, VerificationAttemptID: claim.Claim.AttemptID, Outcome: "changes", Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{{Name: "proof", BeforeJSON: "null", AfterJSON: `"isolated"`}}, DatabaseAddresses: []string{}}
	if _, err = h.s.RecordVerifiedLifecyclePlan(ctx, op.ID, 1, plan, review); err != nil {
		t.Fatal(err)
	}

	scoped, err = h.s.CheckContainedPlanningScope(ctx, op.ID, true, pins)
	if err != nil {
		t.Fatal(err)
	}
	rewrite()
	if _, _, err = h.s.RequestLifecycleApprovalChallenge(scoped, op.ID, "operator"); err == nil {
		t.Fatal("stale challenge")
	}
	scoped, err = h.s.CheckContainedPlanningScope(ctx, op.ID, true, pins)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists, e := h.s.RequestLifecycleApprovalChallenge(scoped, op.ID, "operator"); e != nil || exists {
		t.Fatal("expected fresh challenge", e)
	}
}
