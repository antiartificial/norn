package etcdstore

// A pre-dispatch marker is historical intent, not proof of delivery or effect.
import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleExecutionDispatch struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	TargetID          string    `json:"targetId"`
	AttemptID         string    `json:"attemptId"`
	PlanDigest        string    `json:"planDigest"`
	BindingSHA256     string    `json:"bindingSha256"`
	WriterGeneration  int64     `json:"writerGeneration"`
	RecordedBy        string    `json:"recordedBy"`
	RecordedAt        time.Time `json:"recordedAt"`
	DeliveryConfirmed bool      `json:"deliveryConfirmed"`
	AuthorizesApply   bool      `json:"authorizesApply"`
}
type lifecycleExecutionDispatchProof struct {
	Material  LifecycleExecutionDispatch `json:"material"`
	Signature store.AcceptanceSignature  `json:"signature"`
}

func (s *V3OperationStore) lifecycleExecutionDispatchKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/execution-dispatches/" + id
}
func (s *V3OperationStore) ReadLifecycleExecutionDispatch(ctx context.Context, id string) (LifecycleExecutionDispatch, error) {
	var zero LifecycleExecutionDispatch
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleExecutionDispatchKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleExecutionDispatchProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.fleet-lifecycle-execution-dispatch/v1" || v.OperationID != id || !lifecycleTargetID.MatchString(v.TargetID) || uuid.Validate(v.AttemptID) != nil || !lifecycleSHA.MatchString(v.PlanDigest) || !lifecycleSHA.MatchString(v.BindingSHA256) || v.WriterGeneration < 1 || !validLifecycleDispatcher(v.RecordedBy) || v.RecordedAt.IsZero() || v.DeliveryConfirmed || v.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	request, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	admission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil {
		return zero, err
	}
	if request.Claim == nil || request.Claim.AttemptID != v.AttemptID || request.Claim.ClaimedBy != v.RecordedBy || request.Request.TargetID != v.TargetID || request.Request.PlanDigest != v.PlanDigest || v.RecordedAt.Before(request.Claim.ClaimedAt) || admission.TargetID != v.TargetID || admission.PlanDigest != v.PlanDigest || admission.BindingSHA256 != v.BindingSHA256 || admission.WriterGeneration != v.WriterGeneration || v.RecordedAt.Before(admission.RecordedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}
func (s *V3OperationStore) RecordLifecycleExecutionDispatch(ctx context.Context, id, actor string) (LifecycleExecutionDispatch, error) {
	var zero LifecycleExecutionDispatch
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, operator.ErrInvalid
	}
	request, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	admission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil {
		return zero, err
	}
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if request.Claim == nil || request.Claim.ClaimedBy != actor || request.Status != "dispatch_unconfirmed" || !request.ReviewCurrent || admission.OperationID != id || admission.TargetID != request.Request.TargetID || admission.PlanDigest != request.Request.PlanDigest || admission.FenceGeneration != reservation.FenceGeneration || admission.AuthorityEpoch != reservation.AuthorityEpoch || !admission.BackendFenceHeld || admission.AuthorizesApply || !admission.JournalExpiresAt.After(now) {
		return zero, ErrLifecycleIntentConflict
	}
	keys := []string{s.lifecycleExecutionRequestKey(id), s.lifecycleExecutionClaimKey(id), s.reviewedLifecycleAdmissionKey(id), s.reviewedLifecycleReservationKey(id), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.reviewedLifecycleEffectStartKey(id), s.lifecycleExecutionDispatchKey(id)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, ErrLifecycleIntentConflict
	}
	for i, row := range snapshot.Responses {
		n := len(row.GetResponseRange().Kvs)
		if (i < 6 && n != 1) || (i >= 6 && n != 0) {
			return zero, ErrLifecycleIntentConflict
		}
	}
	check, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil || check.Claim == nil || *check.Claim != *request.Claim || check.Request != request.Request || !check.ReviewCurrent {
		return zero, ErrLifecycleIntentConflict
	}
	freshAdmission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil || freshAdmission != admission {
		return zero, ErrLifecycleIntentConflict
	}
	freshReservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || freshReservation != reservation {
		return zero, ErrLifecycleIntentConflict
	}
	v := LifecycleExecutionDispatch{SchemaVersion: "norn.fleet-lifecycle-execution-dispatch/v1", OperationID: id, TargetID: request.Request.TargetID, AttemptID: request.Claim.AttemptID, PlanDigest: request.Request.PlanDigest, BindingSHA256: admission.BindingSHA256, WriterGeneration: admission.WriterGeneration, RecordedBy: actor, RecordedAt: now}
	if now.Before(admission.RecordedAt) || now.Before(request.Claim.ClaimedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleExecutionDispatchProof{Material: v, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys))
	for i, key := range keys {
		if i < 6 {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
		} else {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		}
	}
	tx, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.lifecycleExecutionDispatchKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}
