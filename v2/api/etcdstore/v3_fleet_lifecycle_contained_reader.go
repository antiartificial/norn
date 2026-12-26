package etcdstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

// The qualification root contains exactly one output-only main.tf.
const containedSourceManifest = "fbbdb40f39a8d260a03b1c9a69332c3b03955d7c55e10006bb069f902427cb83"
const containedEmptyDatabaseScope = "cfec9505e45d088b8b8f14db3d3bd709e99965c6e5fa494edd2c8a646e70bc3c"

func containedReviewHash(run uint64, attempt string) string {
	raw, _ := json.Marshal(map[string]any{
		"schemaVersion": "norn.fleet-lifecycle-plan-review/v1", "action": "install", "planRunId": run, "verificationAttemptId": attempt,
		"outcome": "changes", "resources": []string{}, "databaseAddresses": []string{},
		"outputs": []map[string]any{{"name": "proof", "sensitive": false, "beforeJson": "null", "afterJson": `"isolated"`}},
	})
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

// readContainedLifecycleBinding authenticates historical inputs and rechecks
// the held reservation. This read grants no permission to start an effect.
// A writer must separately compare revisions under its own transaction.
func (s *V3OperationStore) readContainedLifecycleBinding(ctx context.Context, id string) (ContainedLifecycleBinding, error) {
	var zero ContainedLifecycleBinding
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	target, err := s.GetFleetTarget(ctx, op.TargetID)
	if err != nil {
		return zero, err
	}
	plan, err := s.ReadLifecyclePlanReview(ctx, id)
	if err != nil {
		return zero, err
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	selection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	review, err := s.ReadLifecycleApprovalReview(ctx, id)
	if err != nil {
		return zero, err
	}
	verification, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil {
		return zero, err
	}
	if op.Plan == nil || op.Plan.SourceManifestSHA256 != containedSourceManifest || op.Plan.DatabaseScopeSHA256 != containedEmptyDatabaseScope ||
		plan.Validate(*op.Plan, op.Action) != nil || plan.Outcome != "changes" || len(plan.Resources) != 0 || len(plan.DatabaseAddresses) != 0 || len(plan.Outputs) != 1 ||
		plan.Outputs[0] != (operator.LifecycleReviewOutput{Name: "proof", BeforeJSON: "null", AfterJSON: `"isolated"`}) ||
		plan.ReviewSHA256 != containedReviewHash(plan.PlanRunID, plan.VerificationAttemptID) ||
		challenge.Binding.PlanRunID != plan.PlanRunID || challenge.Binding.VerificationAttemptID != plan.VerificationAttemptID ||
		verification.Status != "review_recorded" || verification.Claim == nil || verification.Claim.Generation != 1 ||
		verification.Claim.AttemptID != plan.VerificationAttemptID || verification.Retry != nil || verification.ClaimedRetry != nil || verification.Diagnostic != nil ||
		selection.ReplacesReviewRunID != 0 || reservation.ReservedAt.Before(review.RecordedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	checked, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || checked != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	return newContainedLifecycleBinding(containedLifecycleQualification{
		Operation: op, Target: lifecycle.TargetIdentity{Provider: target.Provider, ProviderAccount: target.ProviderAccount, StateBackend: target.StateBackend},
		Challenge: challenge, Selection: selection, Review: review, Reservation: reservation,
	})
}
