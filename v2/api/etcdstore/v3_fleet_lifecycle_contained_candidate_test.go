package etcdstore

import (
	"testing"
	"time"
)

func TestContainedDecisionBindsIndependentRequest(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleQueueFixture(t, h, "candidate-identity", containedReviewScopeIdentity(), true)
	e := containedReviewScopeEvidence(f)
	denial := LifecycleApprovalDenialEvidence{
		Decision: "deny", RequestRunID: 455, ReviewRunID: e.ReviewRunID, ChallengeSHA256: e.ChallengeSHA256,
		RepositoryID: e.RepositoryID, EnvironmentID: e.EnvironmentID, ReviewerID: e.ReviewerID,
		WorkflowSHA256: e.WorkflowSHA256, TranscriptSHA256: e.TranscriptSHA256, SourceCommit: e.SourceCommit, ObservedAt: e.ObservedAt,
	}
	for name, evidence := range map[string]any{"approve": e, "deny": denial} {
		t.Run(name, func(t *testing.T) {
			manual := signedFixtureReview(t, h.ctx(), h.s, f.operation.ID, evidence)
			manualProof := manual.Value(containedReceiptKey{}).(string)
			if _, err := bindContainedDecision(h.s.containedReviewPin, manualProof, f.challenge, 455, evidence, e.ObservedAt); err == nil {
				t.Fatal("manual proof accepted for automatic selection")
			}
			ctx := signedCandidateReview(t, h.ctx(), h.s, f.operation.ID, evidence)
			proof := ctx.Value(containedReceiptKey{}).(string)
			if verifyReviewAttestation(h.s.containedReviewPin, proof, f.operation.ID, evidence) || verifyScopedReview(h.s.containedReviewPin, proof, f.operation.ID, "wrong", evidence) {
				t.Fatal("candidate proof accepted for wrong target or manual route")
			}
			bind := func(req uint64, now time.Time, ev any) (containedDecisionBinding, error) {
				return bindContainedDecision(h.s.containedReviewPin, proof, f.challenge, req, ev, now)
			}
			got, err := bind(455, e.ObservedAt, evidence)
			if err != nil || got.Decision != name || got.RequestRunID != 455 || got.ReviewRunID != 456 || got.OperationID != f.operation.ID || got.TargetID != f.operation.TargetID || got.Attestation != proof || !lifecycleSHA.MatchString(got.EvidenceSHA256) {
				t.Fatal("valid decision not bound", err)
			}
			for _, id := range []uint64{0, 454, 456, 1 << 53} {
				if _, err := bind(id, e.ObservedAt, evidence); err == nil {
					t.Fatal("unrelated request accepted")
				}
			}
			if _, err := bind(455, e.ObservedAt.Add(121*time.Second), evidence); err == nil {
				t.Fatal("expired evidence accepted")
			}
			opposite := any(denial)
			if name == "deny" {
				opposite = e
			}
			if _, err := bind(455, e.ObservedAt, opposite); err == nil {
				t.Fatal("opposite decision accepted")
			}
		})
	}
}
