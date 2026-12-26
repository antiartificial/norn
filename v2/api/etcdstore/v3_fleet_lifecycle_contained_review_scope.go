package etcdstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

// CheckContainedReviewScope authenticates the inert, provider-free review
// scope. It neither requires nor creates a reservation or contained execution
// phase, so the same check is safe for review publication and historical
// readback.
func (s *V3OperationStore) CheckContainedReviewScope(ctx context.Context, id string) error {
	return s.checkContainedReviewScope(ctx, id, true)
}

// Before the first selection, require both current and historical selections
// to be absent. A writer must also fence this snapshot in its transaction.
func (s *V3OperationStore) checkContainedReviewScope(ctx context.Context, id string, selected bool) error {
	if s == nil || uuid.Validate(id) != nil {
		return operator.ErrInvalid
	}

	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return err
	}
	target, err := s.GetFleetTarget(ctx, op.TargetID)
	if err != nil {
		return err
	}
	planReview, err := s.ReadLifecyclePlanReview(ctx, id)
	if err != nil {
		return err
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return err
	}
	readSelection := func() (LifecycleApprovalReviewSelection, error) {
		item, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
		if selected {
			return item, err
		}
		if errors.Is(err, ErrNotFound) {
			return LifecycleApprovalReviewSelection{}, nil
		}
		if err == nil {
			err = ErrLifecycleIntentConflict
		}
		return LifecycleApprovalReviewSelection{}, err
	}
	selection, err := readSelection()
	if err != nil {
		return err
	}
	verification, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil {
		return err
	}

	if op.Validate() != nil || op.Action != operator.Install || op.Plan == nil ||
		op.SourceCommit != containedLifecycleSourceCommit || op.Plan.SourceCommit != containedLifecycleSourceCommit ||
		op.Plan.Account != containedLifecycleAccount || !op.Plan.State.Absent ||
		op.Plan.SourceManifestSHA256 != containedSourceManifest || op.Plan.DatabaseScopeSHA256 != containedEmptyDatabaseScope ||
		op.Plan.TeardownOverlaySHA256 != "" || target == nil {
		return ErrLifecycleIntentConflict
	}

	stateBackend := target.StateBackend
	wantTarget := lifecycle.TargetIdentity{
		Provider:        containedLifecycleProvider,
		ProviderAccount: containedLifecycleAccount,
		StateBackend:    stateBackend,
	}
	canonicalTarget, targetID, err := lifecycle.CanonicalTarget(wantTarget)
	if err != nil || canonicalTarget != wantTarget ||
		target.Provider != wantTarget.Provider || target.ProviderAccount != wantTarget.ProviderAccount ||
		target.StateBackend != wantTarget.StateBackend || op.TargetID != targetID ||
		!validContainedBackend(stateBackend) || stateBackend == "contained://qualification/"+op.ID {
		return ErrLifecycleIntentConflict
	}

	wantOutput := operator.LifecycleReviewOutput{Name: "proof", BeforeJSON: "null", AfterJSON: `"isolated"`}
	if planReview.Validate(*op.Plan, op.Action) != nil || planReview.Outcome != "changes" ||
		len(planReview.Resources) != 0 || len(planReview.DatabaseAddresses) != 0 ||
		len(planReview.Outputs) != 1 || planReview.Outputs[0] != wantOutput ||
		planReview.ReviewSHA256 != containedReviewHash(planReview.PlanRunID, planReview.VerificationAttemptID) {
		return ErrLifecycleIntentConflict
	}

	bindingJSON, err := json.Marshal(challenge.Binding)
	if err != nil {
		return err
	}
	challengeDigest, err := lifecycleApprovalBindingDigest(challenge.Binding)
	if err != nil {
		return err
	}
	if challenge.SchemaVersion != "norn.fleet-lifecycle-approval-challenge/v1" ||
		challenge.Binding.SchemaVersion != "norn.fleet-lifecycle-approval-binding/v1" ||
		challenge.Binding.OperationID != op.ID || challenge.Binding.TargetID != targetID ||
		challenge.Binding.Target != wantTarget || challenge.Binding.Action != operator.Install ||
		challenge.Binding.SourceCommit != containedLifecycleSourceCommit || challenge.Binding.Plan != *op.Plan ||
		challenge.Binding.PlanRunID != planReview.PlanRunID ||
		challenge.Binding.VerificationAttemptID != planReview.VerificationAttemptID ||
		challenge.BindingJSON != string(bindingJSON) || challenge.BindingSHA256 != challengeDigest ||
		!validLifecycleDispatcher(challenge.RequestedBy) || challenge.RequestedAt.IsZero() ||
		!challenge.RequiresFreshStateVerification || challenge.Approved || challenge.AuthorizesApply {
		return ErrLifecycleIntentConflict
	}

	if selected && (selection.SchemaVersion != "norn.fleet-lifecycle-approval-review-selection/v1" ||
		selection.OperationID != op.ID || selection.TargetID != targetID ||
		selection.ChallengeSHA256 != challengeDigest || !validLifecycleReviewID(selection.ReviewRunID) ||
		selection.ReplacesReviewRunID != 0 || !validLifecycleDispatcher(selection.RequestedBy) ||
		selection.RequestedAt.Before(challenge.RequestedAt) || selection.AuthorizesApply) {
		return ErrLifecycleIntentConflict
	}
	if verification.Status != "review_recorded" || verification.AuthorizesApply ||
		verification.Claim == nil || verification.Claim.Generation != 1 ||
		verification.Claim.AttemptID != planReview.VerificationAttemptID ||
		verification.Request.PlanRunID != planReview.PlanRunID ||
		verification.Retry != nil || verification.ClaimedRetry != nil || verification.Diagnostic != nil {
		return ErrLifecycleIntentConflict
	}

	checkedChallenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || checkedChallenge != challenge {
		return ErrLifecycleIntentConflict
	}
	checkedSelection, err := readSelection()
	if err != nil || checkedSelection != selection {
		return ErrLifecycleIntentConflict
	}
	return nil
}

// ListContainedReviewSelections returns only pending selections in the
// contained lane and authenticates the complete contained scope for each one.
func (s *V3OperationStore) ListContainedReviewSelections(ctx context.Context, cursor string) ([]LifecycleApprovalReviewSelection, string, error) {
	items, next, err := s.listLifecycleApprovalSelections(ctx, cursor, true)
	if err != nil {
		return nil, "", err
	}
	for _, item := range items {
		if err := s.CheckContainedReviewScope(ctx, item.OperationID); err != nil {
			return nil, "", err
		}
	}
	return items, next, nil
}
