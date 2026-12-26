package etcdstore

// This internal one-shot marker fences a proposed external-removal effect in
// the Norn authority. It is not a provider capability: authentication is
// enforced by the dedicated verifier route, and PostgreSQL's independent
// journal and verifier still gate the executor. A lost response is never replayed.

import (
	"context"
	"encoding/json"
	"regexp"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

var lifecycleSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

type LifecycleEffectStart struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	TargetID        string    `json:"targetId"`
	FenceGeneration int64     `json:"fenceGeneration"`
	AuthorityEpoch  int64     `json:"authorityEpoch"`
	PlanDigest      string    `json:"planDigest"`
	BindingSHA256   string    `json:"bindingSha256"`
	PreflightSHA256 string    `json:"preflightSha256"`
	RecordedAt      time.Time `json:"recordedAt"`
	ExpiresAt       time.Time `json:"expiresAt"`
}
type lifecycleEffectStartProof struct {
	Material  LifecycleEffectStart      `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) lifecycleEffectStartKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/effect-starts/" + id
}

// RecordExternalRemovalEffectStart must be invoked only by a separately
// authenticated verifier after it validates the exact approval and preflight.
// It atomically pins the verified reservation, target, operation, plan proof,
// fence and epoch and records a single non-replayable marker. It does not
// call a provider or replace the backend's own one-shot journal.
func (s *V3OperationStore) RecordExternalRemovalEffectStart(ctx context.Context, id, bindingSHA, preflightSHA string, expires time.Time) (LifecycleEffectStart, error) {
	var zero LifecycleEffectStart
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || !lifecycleSHA.MatchString(bindingSHA) || !lifecycleSHA.MatchString(preflightSHA) || !expires.After(now) || expires.After(now.Add(time.Minute)) {
		return zero, operator.ErrInvalid
	}
	reservationKey, operationKey, proofKey, approvalKey := s.lifecycleReservationKey(id), s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.externalRemovalApprovalKey(id)
	requestKey := s.externalRemovalApprovalRequestKey(id)
	first, err := s.kv.Txn(ctx).Then(clientv3.OpGet(reservationKey), clientv3.OpGet(operationKey), clientv3.OpGet(proofKey), clientv3.OpGet(approvalKey), clientv3.OpGet(requestKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(first.Responses) != 5 || len(first.Responses[0].GetResponseRange().Kvs) != 1 || len(first.Responses[1].GetResponseRange().Kvs) != 1 || len(first.Responses[2].GetResponseRange().Kvs) != 1 || len(first.Responses[3].GetResponseRange().Kvs) != 1 || len(first.Responses[4].GetResponseRange().Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	approval, err := s.ReadExternalRemovalApproval(ctx, id)
	if err != nil || approval.Evidence.BindingSHA256 != bindingSHA || approval.Evidence.PreflightSHA256 != preflightSHA ||
		now.Before(approval.RecordedAt) || !approval.Evidence.ExpiresAt.After(now) || expires.After(approval.Evidence.ExpiresAt) {
		return zero, ErrLifecycleReservationConflict
	}
	request, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil || !lifecycleSHA.MatchString(request.Binding.SpacesWriterKeySHA256) || !lifecycleSHA.MatchString(request.Binding.SourceManifestSHA256) || request.ApprovalBindingSHA256 != approval.Evidence.ApprovalBindingSHA256 {
		return zero, ErrLifecycleReservationConflict
	}
	bound, err := request.Binding.canonicalDigest(approval.Evidence.OwnerApprovalSHA256)
	if err != nil || bound != bindingSHA {
		return zero, ErrLifecycleReservationConflict
	}
	if approval.TargetID != reservation.TargetID || approval.FenceGeneration != reservation.FenceGeneration ||
		approval.AuthorityEpoch != reservation.AuthorityEpoch || approval.Evidence.Plan.Digest != reservation.PlanDigest {
		return zero, ErrLifecycleReservationConflict
	}
	fenceKey, epochKey, targetKey := s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID)
	second, err := s.kv.Txn(ctx).Then(clientv3.OpGet(fenceKey), clientv3.OpGet(epochKey), clientv3.OpGet(targetKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(second.Responses) != 3 || len(second.Responses[0].GetResponseRange().Kvs) != 1 || len(second.Responses[1].GetResponseRange().Kvs) != 1 || len(second.Responses[2].GetResponseRange().Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	// Check again after collecting compare revisions; otherwise a change
	// between a prior validation and revision capture could be admitted.
	checked, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checked != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	m := LifecycleEffectStart{SchemaVersion: "norn.fleet-lifecycle-effect-start/v1", OperationID: id, TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch, PlanDigest: reservation.PlanDigest, BindingSHA256: bindingSHA, PreflightSHA256: preflightSHA, RecordedAt: now, ExpiresAt: expires.UTC()}
	raw, err := json.Marshal(m)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	signed, err := json.Marshal(lifecycleEffectStartProof{Material: m, Signature: signature})
	if err != nil {
		return zero, err
	}
	keys := []string{reservationKey, operationKey, proofKey, approvalKey, requestKey, fenceKey, epochKey, targetKey}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		var revision int64
		if i < 5 {
			revision = first.Responses[i].GetResponseRange().Kvs[0].ModRevision
		} else {
			revision = second.Responses[i-5].GetResponseRange().Kvs[0].ModRevision
		}
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", revision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.lifecycleEffectStartKey(id)), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.externalRemovalExecutionWithdrawalKey(id)), "=", 0))
	if !time.Now().UTC().Before(expires) {
		return zero, ErrLifecycleReservationConflict
	}
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.lifecycleEffectStartKey(id), string(signed))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return m, nil
}

// ReadExternalRemovalEffectStart is evidence that a start was recorded. It
// never restores permission to execute, even when the first response was lost.
func (s *V3OperationStore) ReadExternalRemovalEffectStart(ctx context.Context, id string) (LifecycleEffectStart, error) {
	var zero LifecycleEffectStart
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleEffectStartKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof lifecycleEffectStartProof
	var sentinel externalRemovalExecutionWithdrawalProof
	if json.Unmarshal(rows.Kvs[0].Value, &sentinel) == nil && sentinel.Material.SchemaVersion == "norn.external-removal-execution-withdrawal/v1" {
		if _, err = s.ReadExternalRemovalExecutionWithdrawal(ctx, id); err != nil {
			return zero, err
		}
		return zero, ErrNotFound
	}
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.fleet-lifecycle-effect-start/v1" || proof.Material.OperationID != id || !lifecycleSHA.MatchString(proof.Material.BindingSHA256) || !lifecycleSHA.MatchString(proof.Material.PreflightSHA256) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return proof.Material, nil
}
