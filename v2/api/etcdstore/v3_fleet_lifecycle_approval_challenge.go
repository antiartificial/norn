package etcdstore

// A lifecycle approval challenge fixes what a reviewer is asked to inspect.
// It is not an approval, execution capability, or current-state observation.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleApprovalBinding struct {
	SchemaVersion         string                   `json:"schemaVersion"`
	OperationID           string                   `json:"operationId"`
	TargetID              string                   `json:"targetId"`
	Target                lifecycle.TargetIdentity `json:"target"`
	Action                operator.Action          `json:"action"`
	SourceCommit          string                   `json:"sourceCommit"`
	PlanRunID             uint64                   `json:"planRunId"`
	VerificationAttemptID string                   `json:"verificationAttemptId"`
	Plan                  operator.Plan            `json:"plan"`
}
type LifecycleApprovalChallenge struct {
	SchemaVersion                  string                   `json:"schemaVersion"`
	Binding                        LifecycleApprovalBinding `json:"binding"`
	BindingJSON                    string                   `json:"bindingJson"`
	BindingSHA256                  string                   `json:"bindingSha256"`
	RequestedBy                    string                   `json:"requestedBy"`
	RequestedAt                    time.Time                `json:"requestedAt"`
	RequiresFreshStateVerification bool                     `json:"requiresFreshStateVerification"`
	Approved                       bool                     `json:"approved"`
	AuthorizesApply                bool                     `json:"authorizesApply"`
}
type lifecycleApprovalChallengeProof struct {
	Material  LifecycleApprovalChallenge `json:"material"`
	Signature store.AcceptanceSignature  `json:"signature"`
}

func lifecycleReviewHasUnknownActions(review operator.LifecyclePlanReview) bool {
	for _, resource := range review.Resources {
		if resource.Change == "unknown" {
			return true
		}
	}
	return false
}
func (s *V3OperationStore) lifecycleApprovalChallengeKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/approval-challenges/" + id
}
func lifecycleApprovalBindingDigest(b LifecycleApprovalBinding) (string, error) {
	// Hash the UTF-8 bytes of Go encoding/json marshaling of this struct in
	// declaration order. The authority exposes those exact bytes separately.
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
func (s *V3OperationStore) ReadLifecycleApprovalChallenge(ctx context.Context, id string) (LifecycleApprovalChallenge, error) {
	var zero LifecycleApprovalChallenge
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleApprovalChallengeKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var p lifecycleApprovalChallengeProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || p.Material.SchemaVersion != "norn.fleet-lifecycle-approval-challenge/v1" || p.Material.Binding.SchemaVersion != "norn.fleet-lifecycle-approval-binding/v1" || p.Material.Binding.OperationID != id || !validLifecycleDispatcher(p.Material.RequestedBy) || p.Material.RequestedAt.IsZero() || !p.Material.RequiresFreshStateVerification || p.Material.Approved || p.Material.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(p.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	bindingRaw, err := json.Marshal(p.Material.Binding)
	if err != nil || string(bindingRaw) != p.Material.BindingJSON {
		return zero, ErrLifecycleIntentConflict
	}
	digest, err := lifecycleApprovalBindingDigest(p.Material.Binding)
	if err != nil || digest != p.Material.BindingSHA256 {
		return zero, ErrLifecycleIntentConflict
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	selection, err := s.ReadLifecyclePlanSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	review, err := s.ReadLifecyclePlanReview(ctx, id)
	if err != nil {
		return zero, err
	}
	verification, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil {
		return zero, err
	}
	target, err := s.GetFleetTarget(ctx, op.TargetID)
	if err != nil {
		return zero, err
	}
	b := p.Material.Binding
	if op.Phase != operator.Planned || op.Plan == nil || op.Action == operator.ReconcileExternal || b.TargetID != op.TargetID || b.Action != op.Action || b.SourceCommit != op.SourceCommit || b.Plan != *op.Plan || target == nil || b.Target != (lifecycle.TargetIdentity{Provider: target.Provider, ProviderAccount: target.ProviderAccount, StateBackend: target.StateBackend}) || target.ProviderAccount != op.Plan.Account || b.PlanRunID != selection.PlanRunID || b.VerificationAttemptID != review.VerificationAttemptID || review.PlanRunID != b.PlanRunID || lifecycleReviewHasUnknownActions(review) || verification.Status != "review_recorded" || verification.Claim == nil || verification.Claim.AttemptID != b.VerificationAttemptID {
		return zero, ErrLifecycleIntentConflict
	}
	return p.Material, nil
}

func (s *V3OperationStore) RequestLifecycleApprovalChallenge(ctx context.Context, id, actor string) (LifecycleApprovalChallenge, bool, error) {
	var zero LifecycleApprovalChallenge
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	existing, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err == nil {
		return existing, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if op.Phase != operator.Planned || op.Plan == nil || op.Action == operator.ReconcileExternal {
		return zero, false, ErrLifecycleIntentConflict
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id), s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.fleetTargetKey(op.TargetID)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(rows.Responses) != len(keys) {
		return zero, false, ErrLifecycleIntentConflict
	}
	for _, row := range rows.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, false, ErrLifecycleIntentConflict
		}
	}
	checked, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if checked.Revision != op.Revision || checked.Phase != op.Phase || checked.TargetID != op.TargetID || checked.Plan == nil || *checked.Plan != *op.Plan {
		return zero, false, ErrLifecycleIntentConflict
	}
	selection, err := s.ReadLifecyclePlanSelection(ctx, id)
	if err != nil {
		return zero, false, err
	}
	review, err := s.ReadLifecyclePlanReview(ctx, id)
	if err != nil {
		return zero, false, err
	}
	verification, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil {
		return zero, false, err
	}
	target, err := s.GetFleetTarget(ctx, op.TargetID)
	if err != nil {
		return zero, false, err
	}
	if target == nil || target.ProviderAccount != op.Plan.Account || lifecycleReviewHasUnknownActions(review) || review.PlanRunID != selection.PlanRunID || verification.Status != "review_recorded" || verification.Claim == nil || verification.Claim.AttemptID != review.VerificationAttemptID || verification.Request.PlanRunID != selection.PlanRunID {
		return zero, false, ErrLifecycleIntentConflict
	}
	binding := LifecycleApprovalBinding{SchemaVersion: "norn.fleet-lifecycle-approval-binding/v1", OperationID: id, TargetID: op.TargetID,
		Target: lifecycle.TargetIdentity{Provider: target.Provider, ProviderAccount: target.ProviderAccount, StateBackend: target.StateBackend},
		Action: op.Action, SourceCommit: op.SourceCommit, PlanRunID: selection.PlanRunID, VerificationAttemptID: review.VerificationAttemptID, Plan: *op.Plan}
	digest, err := lifecycleApprovalBindingDigest(binding)
	if err != nil {
		return zero, false, err
	}
	bindingRaw, err := json.Marshal(binding)
	if err != nil {
		return zero, false, err
	}
	challenge := LifecycleApprovalChallenge{SchemaVersion: "norn.fleet-lifecycle-approval-challenge/v1", Binding: binding, BindingJSON: string(bindingRaw), BindingSHA256: digest, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond), RequiresFreshStateVerification: true}
	raw, err := json.Marshal(challenge)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(lifecycleApprovalChallengeProof{Material: challenge, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	key := s.lifecycleApprovalChallengeKey(id)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
	txn, err := s.kv.Txn(ctx).If(planningConditions(ctx, compares...)...).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		existing, e := s.ReadLifecycleApprovalChallenge(ctx, id)
		if e == nil {
			return existing, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return challenge, false, nil
}
