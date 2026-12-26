package etcdstore

import (
	"context"
	"encoding/json"
	"strings"

	"norn/v2/api/internal/containedreview"
)

// The installation supplies the pin. Only this scoped store copy can
// publish a contained observation. Other authority routes keep their store.
func (s *V3OperationStore) WithContainedReviewPin(pin string) *V3OperationStore {
	if s == nil || !containedreview.ValidPin(pin) {
		return nil
	}
	scoped := *s
	scoped.containedReviewPin = pin
	return &scoped
}

type containedReceiptKey struct{}

func WithContainedReviewAttestation(ctx context.Context, proof string) context.Context {
	return context.WithValue(ctx, containedReceiptKey{}, proof)
}

func verifyReviewAttestation(pin, proof, id string, evidence any) bool {
	return verifyScopedReview(pin, proof, id, "", evidence)
}
func verifyScopedReview(pin, proof, id, target string, evidence any) bool {
	var decision string
	var review, request uint64
	switch value := evidence.(type) {
	case LifecycleApprovalReviewEvidence:
		decision = "approve"
		review = value.ReviewRunID
		value.ObservedAt = value.ObservedAt.UTC()
		evidence = value
	case LifecycleApprovalDenialEvidence:
		decision = "deny"
		request = value.RequestRunID
		review = value.ReviewRunID
		value.ObservedAt = value.ObservedAt.UTC()
		evidence = value
	default:
		return false
	}
	raw, err := json.Marshal(evidence)
	if target != "" {
		return err == nil && containedreview.VerifyCandidate(pin, proof, id, target, decision, review, request, raw)
	}
	return err == nil && containedreview.Verify(pin, proof, id, decision, review, request, raw)
}

// Only after verifying the store signature may historical reads use the
// archived public key. Publication always checks the installation pin.
func validArchivedAttestation(ch LifecycleApprovalChallenge, proof, id string, evidence any) bool {
	t := ch.Binding.Target
	if t.Provider != containedLifecycleProvider && !strings.HasPrefix(t.StateBackend, "contained:") {
		return proof == ""
	}
	parts := strings.SplitN(proof, ".", 4)
	if len(parts) == 4 && parts[0] == "v2" {
		return verifyScopedReview(parts[2], proof, id, ch.Binding.TargetID, evidence)
	}
	return len(parts) == 4 && verifyReviewAttestation(parts[2], proof, id, evidence)
}
