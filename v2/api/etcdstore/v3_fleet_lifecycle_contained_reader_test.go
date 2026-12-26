package etcdstore

import (
	"context"
	"encoding/json"
	"norn/v2/api/internal/containedinspector"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func TestContainedLifecycleBindingAuthenticatedReadback(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	ctx := h.ctx()
	backend := "contained://qualification/" + uuid.NewString()
	target, err := h.s.RegisterFleetTarget(ctx, lifecycle.TargetIdentity{Provider: "none", ProviderAccount: "isolated-loopback", StateBackend: backend}, []string{"cluster:isolated-readback"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, ctx, LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "isolated-readback", Action: operator.Install, SourceCommit: containedLifecycleSourceCommit})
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
	hash := containedReviewHash(123, claim.Claim.AttemptID)
	plan := operator.Plan{Digest: strings.Repeat("a", 64), Account: target.ProviderAccount, SourceCommit: op.SourceCommit, State: operator.StateVersion{Absent: true}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: containedEmptyDatabaseScope, SourceManifestSHA256: containedSourceManifest}
	review := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: hash, Action: operator.Install, PlanRunID: 123, VerificationAttemptID: claim.Claim.AttemptID, Outcome: "changes", Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{{Name: "proof", BeforeJSON: "null", AfterJSON: `"isolated"`}}, DatabaseAddresses: []string{}}
	if _, err = h.s.RecordVerifiedLifecyclePlan(ctx, op.ID, 1, plan, review); err != nil {
		t.Fatal(err)
	}
	challenge, _, err := h.s.RequestLifecycleApprovalChallenge(ctx, op.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecycleApprovalReview(ctx, op.ID, 456, 0, "operator"); err != nil {
		t.Fatal(err)
	}
	regular, _, err := h.s.ListLifecycleApprovalReviewSelections(ctx, "")
	if err != nil || len(regular) != 0 {
		t.Fatalf("contained selection reached provider queue: %v", err)
	}
	isolated, _, err := h.s.listLifecycleApprovalSelections(ctx, "", true)
	if err != nil || len(isolated) != 1 || isolated[0].OperationID != op.ID {
		t.Fatalf("contained selection missing: %v", err)
	}
	evidence := LifecycleApprovalReviewEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 456, RepositoryID: containedLifecycleRepositoryID, EnvironmentID: containedLifecycleEnvironmentID, ReviewerID: containedLifecycleReviewerID, WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("d", 64), SourceCommit: op.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if _, err = h.s.RecordLifecycleApprovalReview(signedFixtureReview(t, ctx, h.s, op.ID, evidence), op.ID, evidence); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.readContainedLifecycleBinding(ctx, op.ID); err == nil {
		t.Fatal("accepted missing reservation")
	}
	if _, _, err = h.s.RequestLifecycleExecution(ctx, op.ID, "operator"); err != ErrLifecycleIntentConflict {
		t.Fatalf("attested qualification entered ordinary execution: %v", err)
	}
	if _, err = h.s.ReserveReviewedLifecycleFence(ctx, op.ID); err != ErrLifecycleReservationConflict {
		t.Fatal("generic verifier reserved a contained target", err)
	}
	if _, err = h.s.reserveContainedFence(ctx, op.ID); err != nil {
		t.Fatal(err)
	}
	binding, err := h.s.readContainedLifecycleBinding(ctx, op.ID)
	if err != nil {
		t.Fatal(err)
	}
	if binding.StateBackend != backend || binding.OperationID != op.ID {
		t.Fatal("binding scope changed")
	}
	raw, _ := json.Marshal(binding)
	digest, err := binding.Digest()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("binding-vector %s %s", raw, digest)
	a := ContainedAttempt{Binding: binding, InvocationID: uuid.NewString(), ExecutorID: uuid.NewString(), GatewayHolder: uuid.NewString(), GatewayGeneration: 1, GatewaySHA256: "350a80ec0e7f94a8c3825bce3a2c7076b839b531e4724e57eb2847373182bfae", ExpiresAt: time.Now().UTC().Truncate(time.Microsecond).Add(45 * time.Second)}
	a.PreflightSHA256, err = a.preflightDigest()
	if err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*ContainedAttempt){
		"executor":   func(b *ContainedAttempt) { b.ExecutorID = uuid.NewString() },
		"invocation": func(b *ContainedAttempt) { b.InvocationID = uuid.NewString() },
		"holder":     func(b *ContainedAttempt) { b.GatewayHolder = uuid.NewString() },
		"generation": func(b *ContainedAttempt) { b.GatewayGeneration++ },
		"precision":  func(b *ContainedAttempt) { b.ExpiresAt = b.ExpiresAt.Add(time.Nanosecond) },
		"expiry":     func(b *ContainedAttempt) { b.ExpiresAt = b.ExpiresAt.Add(time.Microsecond) },
		"manifest":   func(b *ContainedAttempt) { b.GatewaySHA256 = strings.Repeat("1", 64) },
	} {
		changed := a
		change(&changed)
		if _, err := changed.grantDigest(); err == nil {
			t.Fatalf("preflight accepted changed %s", name)
		}
	}
	admitted := time.Now().UTC().Truncate(time.Microsecond)
	inspection := containedInspection{a.ExecutorID, a.PreflightSHA256, func(_ context.Context, g containedinspector.Grant, started bool) (containedinspector.Snapshot, error) {
		return containedinspector.Snapshot{Grant: g, AdmittedAt: admitted, ObservedAt: time.Now().UTC().Truncate(time.Microsecond), ExpiresAt: admitted.Add(120 * time.Second)}, nil
	}}
	for _, bad := range []containedInspection{{}, localContainedInspection(nil, a.ExecutorID, a.PreflightSHA256),
		{uuid.NewString(), a.PreflightSHA256, inspection.read},
		{a.ExecutorID, strings.Repeat("e", 64), inspection.read},
		{a.ExecutorID, a.PreflightSHA256, func(ctx context.Context, g containedinspector.Grant, started bool) (containedinspector.Snapshot, error) {
			g.Generation++
			return inspection.read(ctx, g, started)
		}},
	} {
		if _, err = h.s.recordContainedPhase(ctx, op.ID, containedAdmissionSchema, a, bad); err == nil {
			t.Fatal("unverified inspector facts accepted")
		}
	}
	if _, err = h.s.recordContainedPhase(ctx, op.ID, containedStartSchema, a, inspection); err == nil {
		t.Fatal("missing admission")
	}
	invalid := a
	invalid.ExpiresAt = time.Now().UTC().Add(2 * time.Minute)
	if _, err = h.s.recordContainedPhase(ctx, op.ID, containedAdmissionSchema, invalid, inspection); err == nil {
		t.Fatal("unbounded admission")
	}
	if _, err = h.s.recordContainedPhase(ctx, op.ID, containedAdmissionSchema, a, inspection); err != nil {
		t.Fatal("admission", err)
	}
	if _, err = h.s.recordContainedPhase(ctx, op.ID, containedAdmissionSchema, a, inspection); err == nil {
		t.Fatal("duplicate admission")
	}
	changed := a
	changed.ExecutorID = uuid.NewString()
	if _, err = h.s.recordContainedPhase(ctx, op.ID, containedStartSchema, changed, inspection); err == nil {
		t.Fatal("substituted executor")
	}
	for _, key := range []string{h.s.lifecycleExecutionWithdrawalKey(op.ID), h.s.lifecycleRetiredExecutionClaimKey(op.ID),
		h.s.lifecycleExecutionPreflightKey(op.ID), h.s.lifecycleExecutionPreflightDetailKey(op.ID),
		h.s.reviewedLifecycleTerminalKey(op.ID), h.s.reviewedLifecycleInterruptionInspectionCurrentKey(op.ID)} {
		if _, err = h.s.kv.Put(ctx, key, "{}"); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.recordContainedPhase(ctx, op.ID, containedStartSchema, a, inspection); err == nil {
			t.Fatalf("provider artifact accepted: %s", key)
		}
		if _, err = h.s.kv.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, e := h.s.recordContainedPhase(ctx, op.ID, containedStartSchema, a, inspection)
			results <- e
		}()
	}
	first, second := <-results, <-results
	if (first == nil) == (second == nil) {
		t.Fatalf("expected one winner: %v %v", first, second)
	}
	receipt, err := h.s.readContainedPhase(ctx, op.ID, containedStartSchema)
	if err != nil || receipt.Attempt != a || receipt.AuthorizesApply || receipt.ReleasesFence {
		t.Fatalf("bad contained receipt: %v", err)
	}
	if _, err = h.s.recordContainedPhase(ctx, op.ID, containedObservedSchema, a, inspection); err == nil {
		t.Fatal("pre-start inspector snapshot accepted as post-start")
	}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("grant-vector %s", encoded)
	altered := receipt
	altered.Attempt.GatewayHolder = uuid.NewString()
	if altered.valid(op.ID, containedStartSchema) {
		t.Fatal("substituted gateway holder")
	}
	if _, err = h.s.ReadReviewedLifecycleEffectStart(ctx, op.ID); err != ErrNotFound {
		t.Fatalf("contained start reached provider reader: %v", err)
	}
	key := h.s.containedPhaseKey(op.ID, containedStartSchema)
	row, err := h.s.kv.Get(ctx, key)
	if err != nil || len(row.Kvs) != 1 {
		t.Fatal("missing start")
	}
	var proof containedPhaseProof
	if err = json.Unmarshal(row.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.Attempt.ExecutorID = uuid.NewString()
	proof.Material.Attempt.PreflightSHA256, err = proof.Material.Attempt.preflightDigest()
	if err != nil {
		t.Fatal(err)
	}
	proof.Material.GrantSHA256, err = proof.Material.Attempt.grantDigest()
	if err != nil {
		t.Fatal(err)
	}
	proof.Material.Gateway.Grant.SHA256 = proof.Material.GrantSHA256
	if !proof.Material.valid(op.ID, containedStartSchema) {
		t.Fatal("tamper must preserve structural validity")
	}
	forged, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Put(ctx, key, string(forged)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.readContainedPhase(ctx, op.ID, containedStartSchema); err == nil {
		t.Fatal("accepted altered signed executor")
	}
	if _, err = h.s.recordContainedPhase(ctx, op.ID, containedStartSchema, a, inspection); err == nil {
		t.Fatal("overwrote corrupt start")
	}
	if _, err = h.s.kv.Put(ctx, h.s.lifecycleApprovalReviewObservationKey(op.ID, 456), "{}"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.readContainedLifecycleBinding(ctx, op.ID); err == nil {
		t.Fatal("accepted corrupt signed review")
	}
	if _, err = h.s.readContainedPhase(ctx, op.ID, containedAdmissionSchema); err == nil {
		t.Fatal("phase accepted corrupt archived review")
	}
}
