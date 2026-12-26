package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/model"
	"norn/v2/api/store"
)

var ErrLifecycleIntentConflict = errors.New("lifecycle intent or idempotency binding conflicts")
var lifecycleTargetID = regexp.MustCompile(`^tgt_[0-9a-f]{64}$`)

type LifecycleIntentRequest struct {
	TargetID       string          `json:"targetId"`
	Actor          string          `json:"actor"`
	IdempotencyKey string          `json:"idempotencyKey"`
	Action         operator.Action `json:"action"`
	SourceCommit   string          `json:"sourceCommit"`
}

func (s *V3OperationStore) lifecycleIntentKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/operations/" + id
}

type lifecyclePlanMaterial struct {
	OperationID     string                        `json:"operationId"`
	Revision        uint64                        `json:"revision"`
	Plan            operator.Plan                 `json:"plan"`
	Review          *operator.PlanReview          `json:"review,omitempty"`
	LifecycleReview *operator.LifecyclePlanReview `json:"lifecycleReview,omitempty"`
}
type lifecyclePlanProof struct {
	Material  lifecyclePlanMaterial     `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) lifecyclePlanProofKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/plan-proofs/" + id
}

func (s *V3OperationStore) GetFleetLifecycleIntent(ctx context.Context, id string) (operator.Operation, error) {
	var result operator.Operation
	if s == nil || uuid.Validate(id) != nil {
		return result, operator.ErrInvalid
	}
	response, err := s.kv.Get(ctx, s.lifecycleIntentKey(id))
	if err != nil {
		return result, err
	}
	if len(response.Kvs) == 0 {
		return result, ErrNotFound
	}
	if len(response.Kvs) != 1 || json.Unmarshal(response.Kvs[0].Value, &result) != nil || result.Validate() != nil || result.ID != id || result.Authority != s.authority {
		return operator.Operation{}, ErrLifecycleIntentConflict
	}
	index, err := s.kv.Get(ctx, s.operationAcceptanceIndexKey(id))
	if err != nil {
		return operator.Operation{}, err
	}
	if len(index.Kvs) != 1 {
		return operator.Operation{}, ErrLifecycleIntentConflict
	}
	acceptanceKey := string(index.Kvs[0].Value)
	loaded, err := s.loadAcceptance(ctx, acceptanceKey)
	if err != nil {
		return operator.Operation{}, err
	}
	identity := loaded.record.Identity
	accepted, err := s.replay(ctx, acceptanceKey, loaded, identity, loaded.record.Accepted.Intent.Fingerprint)
	if err != nil {
		return operator.Operation{}, err
	}
	var signed struct {
		Semantics struct {
			Action       operator.Action `json:"action"`
			SourceCommit string          `json:"sourceCommit"`
			TargetID     string          `json:"targetId"`
		} `json:"semantics"`
	}
	if json.Unmarshal(accepted.Intent.RequestCanonicalBytes, &signed) != nil || accepted.Operation.ID != id || !accepted.Intent.AcceptedAt.Equal(result.CreatedAt) || identity.Kind != "fleet.lifecycle.intent" || identity.Resource != result.TargetID || identity.Actor.Subject != result.Actor || signed.Semantics.TargetID != result.TargetID || signed.Semantics.SourceCommit != result.SourceCommit || signed.Semantics.Action != result.Action {
		return operator.Operation{}, ErrLifecycleIntentConflict
	}
	switch result.Phase {
	case operator.Requested:
		if result.Revision != 1 {
			return operator.Operation{}, ErrLifecycleIntentConflict
		}
		proofRows, err := s.kv.Get(ctx, s.lifecyclePlanProofKey(id))
		if err != nil {
			return operator.Operation{}, err
		}
		if len(proofRows.Kvs) != 0 {
			return operator.Operation{}, ErrLifecycleIntentConflict
		}
	case operator.Planned:
		proofRows, err := s.kv.Get(ctx, s.lifecyclePlanProofKey(id))
		if err != nil {
			return operator.Operation{}, err
		}
		var proof lifecyclePlanProof
		if result.Revision != 2 || len(proofRows.Kvs) != 1 || json.Unmarshal(proofRows.Kvs[0].Value, &proof) != nil || proof.Material.OperationID != id || proof.Material.Revision != result.Revision || result.Plan == nil || proof.Material.Plan != *result.Plan {
			return operator.Operation{}, ErrLifecycleIntentConflict
		}
		if proof.Material.Review != nil && (result.Action != operator.ReconcileExternal || proof.Material.Review.ValidateExternalRemovalReview(*result.Plan) != nil) {
			return operator.Operation{}, ErrLifecycleIntentConflict
		}
		if proof.Material.LifecycleReview != nil && (proof.Material.Review != nil || proof.Material.LifecycleReview.Validate(*result.Plan, result.Action) != nil) {
			return operator.Operation{}, ErrLifecycleIntentConflict
		}
		if proof.Material.LifecycleReview != nil {
			selection, err := s.readLifecyclePlanSelectionProof(ctx, id)
			if err != nil || selection.OperationID != id || selection.TargetID != result.TargetID || selection.SourceCommit != result.SourceCommit || selection.Action != result.Action || selection.PlanRunID != proof.Material.LifecycleReview.PlanRunID {
				return operator.Operation{}, ErrLifecycleIntentConflict
			}
		}
		material, err := json.Marshal(proof.Material)
		if err != nil {
			return operator.Operation{}, err
		}
		if err := s.signer.Verify(ctx, proof.Signature, material); err != nil {
			return operator.Operation{}, &store.AcceptanceSignatureError{Err: err}
		}
	default:
		// Approval, attempts and terminal transitions have no durable verifier yet.
		return operator.Operation{}, ErrLifecycleIntentConflict
	}
	return result, nil
}

// RecordFleetLifecyclePlan records one immutable plan by revision. Plan
// authenticity and review happen outside this method; it grants no execution.
func (s *V3OperationStore) RecordFleetLifecyclePlan(ctx context.Context, id string, expectedRevision uint64, plan operator.Plan) (operator.Operation, error) {
	return s.recordFleetLifecyclePlan(ctx, id, expectedRevision, plan, nil, nil)
}

func (s *V3OperationStore) recordFleetLifecyclePlan(ctx context.Context, id string, expectedRevision uint64, plan operator.Plan, review *operator.PlanReview, lifecycleReview *operator.LifecyclePlanReview) (operator.Operation, error) {
	var zero operator.Operation
	if review != nil && review.ValidateExternalRemovalReview(plan) != nil {
		return zero, operator.ErrInvalid
	}
	if s == nil || uuid.Validate(id) != nil || expectedRevision == 0 {
		return zero, operator.ErrInvalid
	}
	key := s.lifecycleIntentKey(id)
	response, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(response.Kvs) != 1 {
		return zero, ErrNotFound
	}
	current, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if current.Revision != expectedRevision {
		return zero, ErrLifecycleIntentConflict
	}
	if lifecycleReview != nil && (review != nil || lifecycleReview.Validate(plan, current.Action) != nil) {
		return zero, operator.ErrInvalid
	}
	var selectionRevision int64
	var verificationRevision, claimRevision int64
	var verificationGeneration uint64
	if lifecycleReview != nil {
		selectionRows, err := s.kv.Get(ctx, s.lifecyclePlanSelectionKey(id))
		if err != nil {
			return zero, err
		}
		if len(selectionRows.Kvs) != 1 {
			return zero, ErrLifecycleIntentConflict
		}
		selection, err := s.ReadLifecyclePlanSelection(ctx, id)
		if err != nil || selection.PlanRunID != lifecycleReview.PlanRunID {
			return zero, ErrLifecycleIntentConflict
		}
		selectionRevision = selectionRows.Kvs[0].ModRevision
		requestKey, claimKey := s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id)
		rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(claimKey)).Commit()
		if err != nil {
			return zero, err
		}
		if len(rows.Responses) != 2 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleIntentConflict
		}
		verification, err := s.ReadLifecyclePlanVerification(ctx, id)
		if err != nil || verification.Status != "dispatch_unconfirmed" || verification.Diagnostic != nil || verification.Claim == nil || verification.Claim.AttemptID != lifecycleReview.VerificationAttemptID || verification.Request.PlanRunID != lifecycleReview.PlanRunID {
			return zero, ErrLifecycleIntentConflict
		}
		verificationRevision = rows.Responses[0].GetResponseRange().Kvs[0].ModRevision
		claimRevision = rows.Responses[1].GetResponseRange().Kvs[0].ModRevision
		verificationGeneration = verification.Claim.Generation
	}
	targetKey := s.fleetTargetKey(current.TargetID)
	targetRows, err := s.kv.Get(ctx, targetKey)
	if err != nil {
		return zero, err
	}
	if len(targetRows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	target, err := s.GetFleetTarget(ctx, current.TargetID)
	if err != nil {
		return zero, err
	}
	if target == nil || target.ProviderAccount != plan.Account || target.StateBackend == "" {
		return zero, ErrLifecycleIntentConflict
	}
	next, err := current.RecordPlan(plan)
	if err != nil {
		return zero, err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return zero, err
	}
	material := lifecyclePlanMaterial{OperationID: id, Revision: next.Revision, Plan: plan, Review: review, LifecycleReview: lifecycleReview}
	materialRaw, err := json.Marshal(material)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, materialRaw)
	if err != nil {
		return zero, err
	}
	proofRaw, err := json.Marshal(lifecyclePlanProof{Material: material, Signature: signature})
	if err != nil {
		return zero, err
	}
	proofKey := s.lifecyclePlanProofKey(id)
	compares := []clientv3.Cmp{clientv3.Compare(clientv3.ModRevision(key), "=", response.Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(proofKey), "=", 0), clientv3.Compare(clientv3.ModRevision(targetKey), "=", targetRows.Kvs[0].ModRevision)}
	if lifecycleReview != nil {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(s.lifecyclePlanSelectionKey(id)), "=", selectionRevision))
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(s.lifecyclePlanVerificationKey(id)), "=", verificationRevision), clientv3.Compare(clientv3.ModRevision(s.lifecyclePlanVerificationClaimKey(id)), "=", claimRevision))
		compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.lifecyclePlanVerificationRetryKey(id, verificationGeneration+1)), "=", 0))
		compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.lifecyclePlanVerificationDiagnosticKey(id, lifecycleReview.VerificationAttemptID)), "=", 0))
	}
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(key, string(raw)), clientv3.OpPut(proofKey, string(proofRaw))).Commit()
	if err != nil {
		return zero, err
	}
	if !result.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return next, nil
}

// RecordVerifiedExternalRemovalPlan is a verifier-only inert publication. It
// does not approve the plan, reserve a target, or authorize provider effects.
// The protected caller must validate the actual saved plan and independent
// state/provider evidence before using this method.
func (s *V3OperationStore) RecordVerifiedExternalRemovalPlan(ctx context.Context, id string, expectedRevision uint64, plan operator.Plan, review operator.PlanReview) (operator.Operation, error) {
	current, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return operator.Operation{}, err
	}
	if current.Action != operator.ReconcileExternal {
		return operator.Operation{}, ErrLifecycleIntentConflict
	}
	target, err := s.GetFleetTarget(ctx, current.TargetID)
	if err != nil {
		return operator.Operation{}, err
	}
	if target == nil || target.Provider != "digitalocean" || target.ProviderAccount != plan.Account {
		return operator.Operation{}, ErrLifecycleIntentConflict
	}
	return s.recordFleetLifecyclePlan(ctx, id, expectedRevision, plan, &review, nil)
}

// RecordVerifiedLifecyclePlan records a review prepared from independently
// verified plan artifacts. It does not approve or dispatch a provider effect.
func (s *V3OperationStore) RecordVerifiedLifecyclePlan(ctx context.Context, id string, expectedRevision uint64, plan operator.Plan, review operator.LifecyclePlanReview) (operator.Operation, error) {
	return s.recordFleetLifecyclePlan(ctx, id, expectedRevision, plan, nil, &review)
}

// ReadLifecyclePlanReview verifies the signed, exact-plan review for general
// lifecycle actions. No review is inferred from a plan digest alone.
func (s *V3OperationStore) ReadLifecyclePlanReview(ctx context.Context, id string) (operator.LifecyclePlanReview, error) {
	var zero operator.LifecyclePlanReview
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if op.Phase != operator.Planned || op.Plan == nil {
		return zero, ErrNotFound
	}
	rows, err := s.kv.Get(ctx, s.lifecyclePlanProofKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecyclePlanProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.OperationID != id || proof.Material.Revision != op.Revision || proof.Material.Plan != *op.Plan {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	if proof.Material.LifecycleReview == nil {
		return zero, ErrNotFound
	}
	if proof.Material.Review != nil || proof.Material.LifecycleReview.Validate(*op.Plan, op.Action) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	return *proof.Material.LifecycleReview, nil
}

// ReadFleetLifecyclePlanReview verifies the exact signed plan proof again.
// Missing reviews are not inferred from a plan digest.
func (s *V3OperationStore) ReadFleetLifecyclePlanReview(ctx context.Context, id string) (operator.PlanReview, error) {
	var zero operator.PlanReview
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if op.Phase != operator.Planned || op.Plan == nil {
		return zero, ErrNotFound
	}
	rows, err := s.kv.Get(ctx, s.lifecyclePlanProofKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecyclePlanProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.OperationID != id || proof.Material.Revision != op.Revision || proof.Material.Plan != *op.Plan {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	if proof.Material.Review == nil {
		return zero, ErrNotFound
	}
	if op.Action != operator.ReconcileExternal || proof.Material.Review.ValidateExternalRemovalReview(*op.Plan) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	return *proof.Material.Review, nil
}

// CreateSignedFleetLifecycleIntent atomically journals an inert lifecycle
// request with the authority's signed acceptance. It must be called only with
// an actor and audit context derived from the authenticated server principal.
func (s *V3OperationStore) CreateSignedFleetLifecycleIntent(ctx context.Context, r LifecycleIntentRequest, actor store.OperationActor, audit store.AcceptanceAuditContext) (operator.Operation, bool, error) {
	var zero operator.Operation
	if s == nil || s.policy.ReplayTTL > 0 || actor.Issuer == "" || actor.Subject == "" || r.Actor != actor.Subject || !lifecycleTargetID.MatchString(r.TargetID) || r.IdempotencyKey == "" || len(r.IdempotencyKey) > 200 || strings.TrimSpace(r.IdempotencyKey) != r.IdempotencyKey {
		return zero, false, operator.ErrInvalid
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	op := operator.Operation{SchemaVersion: operator.Schema, ID: uuid.NewString(), TargetID: r.TargetID, Authority: s.authority, Actor: r.Actor, Action: r.Action, SourceCommit: r.SourceCommit, Phase: operator.Requested, Revision: 1, CreatedAt: now}
	if op.Validate() != nil {
		return zero, false, operator.ErrInvalid
	}
	ledger := model.Operation{ID: op.ID, Kind: "fleet.lifecycle.intent", Ref: r.TargetID, Status: model.OperationSucceeded, Source: "lifecycle-control-api", Message: "lifecycle request recorded; no plan or provider effect", StartedAt: now, UpdatedAt: now, FinishedAt: &now, MaxAttempts: 1}
	input := store.OperationAcceptance{Identity: store.OperationRequestIdentity{Authority: s.authority, Actor: actor, Kind: ledger.Kind, Resource: r.TargetID, Key: r.IdempotencyKey}, Operation: ledger, Audit: audit, Semantics: map[string]interface{}{"action": string(r.Action), "sourceCommit": r.SourceCommit, "targetId": r.TargetID}}
	var err error
	input.Fingerprint, err = store.CanonicalOperationRequestFingerprint(input)
	if err != nil {
		return zero, false, err
	}
	input, err = s.normalize(input)
	if err != nil {
		return zero, false, err
	}
	acceptanceKey := s.acceptanceKey(input.Identity)
	for tries := 0; tries < 3; tries++ {
		existing, err := s.loadAcceptance(ctx, acceptanceKey)
		if err == nil {
			accepted, err := s.replay(ctx, acceptanceKey, existing, input.Identity, input.Fingerprint)
			if err != nil {
				return zero, false, err
			}
			current, err := s.GetFleetLifecycleIntent(ctx, accepted.Operation.ID)
			if err != nil {
				return zero, false, err
			}
			if current.TargetID != r.TargetID || current.Actor != r.Actor || current.Action != r.Action || current.SourceCommit != r.SourceCommit {
				return zero, false, ErrLifecycleIntentConflict
			}
			return current, true, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return zero, false, err
		}
		identityID, intentID := uuid.NewString(), uuid.NewString()
		intent, err := store.SealOperationAcceptance(ctx, s.signer, input, identityID, intentID, now)
		if err != nil {
			return zero, false, err
		}
		accepted := store.AcceptedOperation{Operation: input.Operation, RequestIdentityID: identityID, AcceptanceIntentID: intentID, Intent: intent}
		acceptanceRaw, err := json.Marshal(v3Acceptance{Identity: input.Identity, Accepted: accepted})
		if err != nil {
			return zero, false, err
		}
		ledgerRaw, err := json.Marshal(v3Record{Operation: input.Operation})
		if err != nil {
			return zero, false, err
		}
		opRaw, err := json.Marshal(op)
		if err != nil {
			return zero, false, err
		}
		txn, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.CreateRevision(acceptanceKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.opKey(op.ID)), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecycleIntentKey(op.ID)), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.fleetTargetKey(r.TargetID)), ">", 0)).Then(clientv3.OpPut(acceptanceKey, string(acceptanceRaw)), clientv3.OpPut(s.opKey(op.ID), string(ledgerRaw)), clientv3.OpPut(s.operationKindIndexKey(ledger.Kind, now, op.ID), op.ID), clientv3.OpPut(s.operationAcceptanceIndexKey(op.ID), acceptanceKey), clientv3.OpPut(s.lifecycleIntentKey(op.ID), string(opRaw))).Commit()
		if err != nil {
			return zero, false, &store.AcceptanceIndeterminateError{Err: err}
		}
		if txn.Succeeded {
			return op, false, nil
		}
		target, err := s.kv.Get(ctx, s.fleetTargetKey(r.TargetID))
		if err != nil {
			return zero, false, err
		}
		if len(target.Kvs) != 1 {
			return zero, false, ErrLifecycleIntentConflict
		}
	}
	return zero, false, ErrLifecycleIntentConflict
}
