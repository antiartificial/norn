package etcdstore

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func containedLifecycleFixture(t *testing.T) containedLifecycleQualification {
	t.Helper()
	const operationID = "01234567-89ab-4cde-8123-456789abcdef"
	hash := strings.Repeat("a", 64)
	stateBackend := "contained://qualification/1b6c1ee3-b4e4-4262-bd0a-dcc8aebdc786"
	target := lifecycle.TargetIdentity{Provider: containedLifecycleProvider, ProviderAccount: containedLifecycleAccount, StateBackend: stateBackend}
	_, targetID, err := lifecycle.CanonicalTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	plan := operator.Plan{
		Digest: hash, Account: containedLifecycleAccount, SourceCommit: containedLifecycleSourceCommit,
		State: operator.StateVersion{Absent: true}, ResourceReviewSHA256: strings.Repeat("b", 64),
		DatabaseScopeSHA256: strings.Repeat("c", 64), SourceManifestSHA256: strings.Repeat("d", 64),
	}
	op := operator.Operation{
		SchemaVersion: operator.Schema, ID: operationID, TargetID: targetID, Authority: "contained-qualification",
		Actor: "contained-gateway", Action: operator.Install, SourceCommit: containedLifecycleSourceCommit,
		Phase: operator.Planned, Revision: 2, CreatedAt: time.Unix(1700000000, 0).UTC(), Plan: &plan,
	}
	approvalBinding := LifecycleApprovalBinding{
		SchemaVersion: "norn.fleet-lifecycle-approval-binding/v1", OperationID: operationID, TargetID: targetID,
		Target: target, Action: operator.Install, SourceCommit: containedLifecycleSourceCommit, PlanRunID: 41,
		VerificationAttemptID: uuid.MustParse("12345678-1234-4abc-8def-123456789abc").String(), Plan: plan,
	}
	bindingJSON, err := json.Marshal(approvalBinding)
	if err != nil {
		t.Fatal(err)
	}
	challengeDigest, err := lifecycleApprovalBindingDigest(approvalBinding)
	if err != nil {
		t.Fatal(err)
	}
	requestedAt := time.Unix(1700000010, 0).UTC()
	observedAt := requestedAt.Add(time.Second)
	return containedLifecycleQualification{
		Operation: op,
		Target:    target,
		Challenge: LifecycleApprovalChallenge{
			SchemaVersion: "norn.fleet-lifecycle-approval-challenge/v1", Binding: approvalBinding,
			BindingJSON: string(bindingJSON), BindingSHA256: challengeDigest, RequestedBy: "contained-gateway",
			RequestedAt: requestedAt, RequiresFreshStateVerification: true,
		},
		Selection: LifecycleApprovalReviewSelection{
			SchemaVersion: "norn.fleet-lifecycle-approval-review-selection/v1", OperationID: operationID,
			TargetID: targetID, ChallengeSHA256: challengeDigest, ReviewRunID: 42, RequestedBy: "contained-gateway", RequestedAt: requestedAt,
		},
		Reservation: ReviewedLifecycleReservation{
			SchemaVersion: "norn.reviewed-lifecycle-reservation/v1", OperationID: operationID, TargetID: targetID,
			PlanDigest: hash, ChallengeSHA256: challengeDigest, ReviewRunID: 42, NonceSHA256: strings.Repeat("e", 64),
			FenceGeneration: 7, AuthorityEpoch: 11, ReservedAt: observedAt,
		},
		Review: LifecycleApprovalReviewObservation{
			SchemaVersion: "norn.fleet-lifecycle-approval-review-observation/v1", OperationID: operationID, TargetID: targetID,
			Evidence: LifecycleApprovalReviewEvidence{
				ChallengeSHA256: challengeDigest, ReviewRunID: 42, RepositoryID: containedLifecycleRepositoryID,
				EnvironmentID: containedLifecycleEnvironmentID, ReviewerID: containedLifecycleReviewerID,
				WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("f", 64),
				SourceCommit: containedLifecycleSourceCommit, ObservedAt: observedAt,
			},
			RecordedAt: observedAt, RequiresFreshStateVerification: true,
		},
	}
}

func TestContainedLifecycleBindingPositiveAndDigestVector(t *testing.T) {
	binding, err := newContainedLifecycleBinding(containedLifecycleFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 10 {
		t.Fatalf("binding has %d JSON fields, want 10: %s", len(fields), raw)
	}
	if _, ok := fields["schemaVersion"]; ok {
		t.Fatal("version leaked into digest material")
	}
	digest, err := binding.Digest()
	if err != nil {
		t.Fatal(err)
	}
	const want = "3338d5da446385522b8530f182c7db3f784a6832fd081554e0703143185461e1"
	t.Logf("binding-vector %s %s", raw, digest)
	if digest != want {
		t.Fatalf("digest = %s, want %s", digest, want)
	}
}

func TestContainedLifecycleBindingRejectsCrossScopeAndUnverifiedInputs(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*containedLifecycleQualification)
	}{
		{"provider", func(q *containedLifecycleQualification) { q.Target.Provider = "digitalocean" }},
		{"account", func(q *containedLifecycleQualification) { q.Operation.Plan.Account = "work" }},
		{"state backend", func(q *containedLifecycleQualification) { q.Target.StateBackend += "-other" }},
		{"target", func(q *containedLifecycleQualification) { q.Operation.TargetID = "tgt_" + strings.Repeat("0", 64) }},
		{"source revision", func(q *containedLifecycleQualification) { q.Operation.SourceCommit = strings.Repeat("0", 40) }},
		{"not install", func(q *containedLifecycleQualification) { q.Operation.Action = operator.Change }},
		{"state present", func(q *containedLifecycleQualification) {
			q.Operation.Plan.State = operator.StateVersion{Lineage: uuid.NewString(), BackendVersion: "v1", SnapshotSHA256: strings.Repeat("1", 64)}
		}},
		{"manifest absent", func(q *containedLifecycleQualification) { q.Operation.Plan.SourceManifestSHA256 = "" }},
		{"challenge", func(q *containedLifecycleQualification) { q.Challenge.BindingSHA256 = strings.Repeat("1", 64) }},
		{"reservation scope", func(q *containedLifecycleQualification) { q.Reservation.OperationID = uuid.NewString() }},
		{"repository", func(q *containedLifecycleQualification) { q.Review.Evidence.RepositoryID++ }},
		{"environment", func(q *containedLifecycleQualification) { q.Review.Evidence.EnvironmentID++ }},
		{"reviewer", func(q *containedLifecycleQualification) { q.Review.Evidence.ReviewerID++ }},
		{"workflow", func(q *containedLifecycleQualification) { q.Review.Evidence.WorkflowSHA256 = strings.Repeat("2", 64) }},
		{"selected run", func(q *containedLifecycleQualification) { q.Selection.ReviewRunID++ }},
		{"authority epoch", func(q *containedLifecycleQualification) { q.Reservation.AuthorityEpoch = 0 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			q := containedLifecycleFixture(t)
			test.mutate(&q)
			if _, err := newContainedLifecycleBinding(q); err == nil {
				t.Fatal("invalid qualification accepted")
			}
		})
	}
}

func TestContainedLifecycleBindingDigestRejectsNonCanonicalMaterial(t *testing.T) {
	binding, err := newContainedLifecycleBinding(containedLifecycleFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name   string
		mutate func(*ContainedLifecycleBinding)
	}{
		{"backend", func(b *ContainedLifecycleBinding) { b.Backend += "/other" }},
		{"state backend", func(b *ContainedLifecycleBinding) { b.StateBackend += "/other" }},
		{"source", func(b *ContainedLifecycleBinding) { b.SourceCommit = strings.Repeat("0", 40) }},
		{"plan", func(b *ContainedLifecycleBinding) { b.PlanDigest = "invalid" }},
		{"review run", func(b *ContainedLifecycleBinding) { b.ReviewRunID = 0 }},
		{"fence", func(b *ContainedLifecycleBinding) { b.FenceGeneration = 0 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			changed := binding
			test.mutate(&changed)
			if _, err := changed.Digest(); err == nil {
				t.Fatal("non-canonical binding hashed")
			}
		})
	}
}
