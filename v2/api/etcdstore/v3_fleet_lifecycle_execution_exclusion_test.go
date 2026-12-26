package etcdstore

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func reviewedExecutionExclusionFixture(t *testing.T, identity lifecycle.TargetIdentity, key string) (*etcdExecutorHarness, operator.Operation, LifecycleApprovalChallenge, LifecycleApprovalReviewSelection) {
	t.Helper()
	h := newEtcdExecutorHarness(t)
	ctx := h.ctx()
	target, err := h.s.RegisterFleetTarget(ctx, identity, []string{"cluster:" + key}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, ctx, LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: key, Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(ctx, op.ID, 123, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestLifecyclePlanVerification(ctx, op.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	claim, err := h.s.ClaimLifecyclePlanVerification(ctx, op.ID, "verifier")
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("b", 64)
	plan := operator.Plan{
		Digest: hash, Account: target.ProviderAccount, SourceCommit: op.SourceCommit,
		State:                operator.StateVersion{Lineage: uuid.NewString(), Serial: 3, BackendVersion: "v1", SnapshotSHA256: hash},
		ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash, SourceManifestSHA256: hash,
	}
	review := operator.LifecyclePlanReview{
		SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: hash, Action: operator.Change,
		PlanRunID: 123, VerificationAttemptID: claim.Claim.AttemptID, Outcome: "no_changes",
		Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{}, DatabaseAddresses: []string{},
	}
	if _, err = h.s.RecordVerifiedLifecyclePlan(ctx, op.ID, 1, plan, review); err != nil {
		t.Fatal(err)
	}
	challenge, _, err := h.s.RequestLifecycleApprovalChallenge(ctx, op.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	selection, _, err := h.s.SelectLifecycleApprovalReview(ctx, op.ID, 456, 0, "operator")
	if err != nil {
		t.Fatal(err)
	}
	evidence := LifecycleApprovalReviewEvidence{
		ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: selection.ReviewRunID,
		RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9,
		WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("d", 64),
		SourceCommit: op.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond),
	}
	if _, err = h.s.RecordLifecycleApprovalReview(ctx, op.ID, evidence); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("malformed qualification accepted review: %v", err)
	}
	return h, op, challenge, selection
}

func TestLifecycleExecutionExcludesProviderNoneAndContainedTargets(t *testing.T) {
	tests := []struct {
		name     string
		identity lifecycle.TargetIdentity
	}{
		{
			name: "provider none",
			identity: lifecycle.TargetIdentity{
				Provider: "none", ProviderAccount: "isolated-loopback", StateBackend: "s3://fixture/provider-none.tfstate",
			},
		},
		{
			name: "contained URI",
			identity: lifecycle.TargetIdentity{
				Provider: "digitalocean", ProviderAccount: "account", StateBackend: "contained://qualification/" + uuid.NewString(),
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h, op, challenge, selection := reviewedExecutionExclusionFixture(t, test.identity, "execution-exclusion-"+strings.ReplaceAll(test.name, " ", "-"))
			ctx := h.ctx()
			if _, _, err := h.s.RequestLifecycleExecution(ctx, op.ID, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("ordinary execution request accepted: %v", err)
			}
			stored, err := h.s.kv.Get(ctx, h.s.lifecycleExecutionRequestKey(op.ID))
			if err != nil || len(stored.Kvs) != 0 {
				t.Fatalf("rejected request persisted: rows=%d err=%v", len(stored.Kvs), err)
			}

			requestedAt := time.Now().UTC().Truncate(time.Microsecond)
			item := LifecycleExecutionRequest{
				SchemaVersion: "norn.fleet-lifecycle-execution-request/v1", OperationID: op.ID,
				TargetID: challenge.Binding.TargetID, Action: challenge.Binding.Action, PlanDigest: challenge.Binding.Plan.Digest,
				ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: selection.ReviewRunID,
				RequestedBy: "operator", RequestedAt: requestedAt,
			}
			raw, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			signature, err := h.s.signer.Sign(ctx, raw)
			if err != nil {
				t.Fatal(err)
			}
			proof, err := json.Marshal(lifecycleExecutionRequestProof{Material: item, Signature: signature})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = h.s.kv.Put(ctx, h.s.lifecycleExecutionRequestKey(op.ID), string(proof)); err != nil {
				t.Fatal(err)
			}
			if _, err = h.s.ReadLifecycleExecutionRequest(ctx, op.ID); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("ordinary execution request consumed: %v", err)
			}
			if _, err = h.s.ClaimLifecycleExecution(ctx, op.ID, "controller"); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("ordinary execution request claimed: %v", err)
			}
			claims, err := h.s.kv.Get(ctx, h.s.lifecycleExecutionClaimKey(op.ID))
			if err != nil || len(claims.Kvs) != 0 {
				t.Fatalf("rejected claim persisted: rows=%d err=%v", len(claims.Kvs), err)
			}
		})
	}
}
