package etcdstore

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"testing"

	"norn/v2/api/internal/containedreview"
)

// Fixtures use a disposable collector and fixed synthetic request/decision IDs.
func signedFixtureReview(t *testing.T, ctx context.Context, s *V3OperationStore, id string, e any) context.Context {
	t.Helper()
	return signedReviewForTarget(t, ctx, s, id, "", e)
}
func signedCandidateReview(t *testing.T, ctx context.Context, s *V3OperationStore, id string, e any) context.Context {
	t.Helper()
	c, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return signedReviewForTarget(t, ctx, s, id, c.Binding.TargetID, e)
}
func signedReviewForTarget(t *testing.T, ctx context.Context, s *V3OperationStore, id, target string, e any) context.Context {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s.containedReviewPin = hex.EncodeToString(pub)
	decision := "approve"
	if _, ok := e.(LifecycleApprovalDenialEvidence); ok {
		decision = "deny"
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	version := "v1"
	msg := containedreview.Message(id, decision, 455, 456, raw)
	if target != "" {
		version = "v2"
		msg = containedreview.CandidateMessage(id, target, decision, 455, 456, raw)
	}
	sig := ed25519.Sign(key, msg)
	return WithContainedReviewAttestation(ctx, version+".455."+s.containedReviewPin+"."+hex.EncodeToString(sig))
}
