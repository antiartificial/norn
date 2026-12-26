package etcdstore

import (
	"context"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/internal/containedreview"
)

// CheckContainedPlanningScope allows only the pinned provider-free install.
// Normal handlers still enforce managed identity, transition and revision rules.
func (s *V3OperationStore) CheckContainedPlanningScope(ctx context.Context, id string, challenge bool, allowed map[string]bool) (context.Context, error) {
	if s == nil || !canonicalContainedID(id) || !containedreview.ValidPin(s.containedReviewPin) {
		return nil, ErrLifecycleIntentConflict
	}
	intentKey := s.lifecycleIntentKey(id)
	initial, err := s.kv.Get(ctx, intentKey)
	if err != nil || len(initial.Kvs) != 1 {
		return nil, ErrLifecycleIntentConflict
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil || op.ID != id || op.Validate() != nil || op.Action != operator.Install || op.SourceCommit != containedLifecycleSourceCommit {
		return nil, ErrLifecycleIntentConflict
	}
	targetKey := s.fleetTargetKey(op.TargetID)
	before, err := s.kv.Get(ctx, targetKey)
	if err != nil || len(before.Kvs) != 1 {
		return nil, ErrLifecycleIntentConflict
	}
	ctx = context.WithValue(ctx, containedPlanningKey{}, []clientv3.Cmp{
		clientv3.Compare(clientv3.ModRevision(intentKey), "=", initial.Kvs[0].ModRevision),
		clientv3.Compare(clientv3.ModRevision(targetKey), "=", before.Kvs[0].ModRevision)})
	target, err := s.GetFleetTarget(ctx, op.TargetID)
	if err != nil || target == nil || target.TargetID != op.TargetID || target.Provider != containedLifecycleProvider || target.ProviderAccount != containedLifecycleAccount || !allowed[target.StateBackend] || !validContainedBackend(target.StateBackend) || target.StateBackend == "contained://qualification/"+id {
		return nil, ErrLifecycleIntentConflict
	}
	identity := lifecycle.TargetIdentity{Provider: target.Provider, ProviderAccount: target.ProviderAccount, StateBackend: target.StateBackend}
	normalized, key, err := lifecycle.CanonicalTarget(identity)
	if err != nil || normalized != identity || key != op.TargetID {
		return nil, ErrLifecycleIntentConflict
	}
	if !challenge {
		if op.Phase != operator.Requested || op.Plan != nil {
			return nil, ErrLifecycleIntentConflict
		}
		return ctx, nil
	}
	p := op.Plan
	if op.Phase != operator.Planned || p == nil || p.SourceCommit != op.SourceCommit || p.Account != target.ProviderAccount || !p.State.Absent || p.TeardownOverlaySHA256 != "" || p.SourceManifestSHA256 != containedSourceManifest || p.DatabaseScopeSHA256 != containedEmptyDatabaseScope {
		return nil, ErrLifecycleIntentConflict
	}
	review, err := s.ReadLifecyclePlanReview(ctx, id)
	if err != nil || review.Validate(*p, op.Action) != nil || review.Outcome != "changes" || len(review.Resources) != 0 || len(review.DatabaseAddresses) != 0 || len(review.Outputs) != 1 || review.Outputs[0] != (operator.LifecycleReviewOutput{Name: "proof", BeforeJSON: "null", AfterJSON: `"isolated"`}) || review.ReviewSHA256 != containedReviewHash(review.PlanRunID, review.VerificationAttemptID) {
		return nil, ErrLifecycleIntentConflict
	}
	v, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil || v.Status != "review_recorded" || v.Claim == nil || v.Claim.Generation != 1 || v.Claim.AttemptID != review.VerificationAttemptID || v.Retry != nil || v.ClaimedRetry != nil || v.Diagnostic != nil {
		return nil, ErrLifecycleIntentConflict
	}
	return ctx, nil
}

type containedPlanningKey struct{}

func planningConditions(ctx context.Context, normal ...clientv3.Cmp) []clientv3.Cmp {
	extra, _ := ctx.Value(containedPlanningKey{}).([]clientv3.Cmp)
	return append(normal, extra...)
}
