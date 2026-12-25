package etcdstore

// Signed historical evidence never grants an effect, retry, or fence release.
import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ReviewedLifecycleInterruptionObservation struct {
	SchemaVersion     string                                `json:"schemaVersion"`
	OperationID       string                                `json:"operationId"`
	TargetID          string                                `json:"targetId"`
	FenceGeneration   int64                                 `json:"fenceGeneration"`
	AuthorityEpoch    int64                                 `json:"authorityEpoch"`
	PlanDigest        string                                `json:"planDigest"`
	InspectedBy       string                                `json:"inspectedBy"`
	Evidence          ReviewedLifecycleInterruptionEvidence `json:"evidence"`
	RecordedAt        time.Time                             `json:"recordedAt"`
	AuthorizesApply   bool                                  `json:"authorizesApply"`
	AuthorizesRetry   bool                                  `json:"authorizesRetry"`
	ReleasesFence     bool                                  `json:"releasesFence"`
	WorkloadReadiness string                                `json:"workloadReadiness"`
}
type reviewedLifecycleInterruptionObservationProof struct {
	Material  ReviewedLifecycleInterruptionObservation `json:"material"`
	Signature store.AcceptanceSignature                `json:"signature"`
}

func (s *V3OperationStore) reviewedLifecycleInterruptionObservationAttemptKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-interruption-inspection-observations/" + id + "/" + attempt
}

func (s *V3OperationStore) RecordReviewedLifecycleInterruptionObservation(ctx context.Context, id, inspector string, e ReviewedLifecycleInterruptionEvidence) (ReviewedLifecycleInterruptionObservation, error) {
	var zero ReviewedLifecycleInterruptionObservation
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(inspector) || uuid.Validate(e.AttemptID) != nil {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
	if err != nil || view.Status != "inspection_unconfirmed" || view.Request.AttemptID != e.AttemptID || view.Claim == nil || view.Claim.ClaimedBy != inspector || e.ObservedAt.Before(view.Claim.ClaimedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	admission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil {
		return zero, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if op.Plan == nil || op.Action == operator.ReconcileExternal || op.ID != id || op.TargetID != reservation.TargetID || op.Plan.Digest != reservation.PlanDigest || admission.TargetID != reservation.TargetID || admission.FenceGeneration != reservation.FenceGeneration || admission.AuthorityEpoch != reservation.AuthorityEpoch || admission.PlanDigest != reservation.PlanDigest || !admission.BackendFenceHeld || admission.AuthorizesApply || view.Request.WriterGeneration != admission.WriterGeneration {
		return zero, ErrLifecycleReservationConflict
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.reviewedLifecycleReservationKey(id), s.reviewedLifecycleAdmissionKey(id), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID), s.reviewedLifecycleInterruptionInspectionCurrentKey(id), s.reviewedLifecycleInterruptionInspectionRequestKey(id, e.AttemptID), s.reviewedLifecycleInterruptionInspectionClaimKey(id, e.AttemptID), s.reviewedLifecycleEffectStartKey(id), s.reviewedLifecycleTerminalKey(id)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for i, row := range rows.Responses {
		n := len(row.GetResponseRange().Kvs)
		if (i < 10 && n != 1) || (i >= 10 && n > 1) {
			return zero, ErrLifecycleReservationConflict
		}
	}
	var start *ReviewedLifecycleEffectStart
	if len(rows.Responses[10].GetResponseRange().Kvs) == 1 {
		value, e2 := s.ReadReviewedLifecycleEffectStart(ctx, id)
		if e2 != nil {
			return zero, e2
		}
		start = &value
		if start.BindingSHA256 != admission.BindingSHA256 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	var terminal *ReviewedLifecycleTerminalReceipt
	if len(rows.Responses[11].GetResponseRange().Kvs) == 1 {
		value, e2 := s.ReadReviewedLifecycleTerminal(ctx, id)
		if e2 != nil {
			return zero, e2
		}
		terminal = &value
		if terminal.Evidence.BindingSHA256 != admission.BindingSHA256 || terminal.TargetID != reservation.TargetID || terminal.FenceGeneration != reservation.FenceGeneration || terminal.AuthorityEpoch != reservation.AuthorityEpoch || terminal.PlanDigest != reservation.PlanDigest {
			return zero, ErrLifecycleReservationConflict
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err = validateReviewedLifecycleInterruption(e, admission.BindingSHA256, admission.WriterGeneration, admission.WriterHolder, op.Plan.State, start, terminal, now); err != nil {
		return zero, err
	}
	if !consistentNewReviewedLifecycleInterruption(e) {
		return zero, ErrLifecycleReservationConflict
	}
	checked, err := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
	if err != nil || checked.Status != "inspection_unconfirmed" || checked.Request != view.Request || checked.Claim == nil || *checked.Claim != *view.Claim {
		return zero, ErrLifecycleReservationConflict
	}
	checkedAdmission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil || checkedAdmission != admission {
		return zero, ErrLifecycleReservationConflict
	}
	checkedReservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || checkedReservation != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	checkedOperation, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil || !reflect.DeepEqual(checkedOperation, op) {
		return zero, ErrLifecycleReservationConflict
	}
	result := ReviewedLifecycleInterruptionObservation{SchemaVersion: "norn.reviewed-lifecycle-interruption-observation/v1", OperationID: id, TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch, PlanDigest: reservation.PlanDigest, InspectedBy: inspector, Evidence: e, RecordedAt: now, WorkloadReadiness: "not_checked"}
	raw, err := json.Marshal(result)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(reviewedLifecycleInterruptionObservationProof{Material: result, Signature: sig})
	if err != nil {
		return zero, err
	}
	cmps := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		values := rows.Responses[i].GetResponseRange().Kvs
		if len(values) == 0 {
			cmps = append(cmps, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else {
			cmps = append(cmps, clientv3.Compare(clientv3.ModRevision(key), "=", values[0].ModRevision))
		}
	}
	attemptKey := s.reviewedLifecycleInterruptionObservationAttemptKey(id, e.AttemptID)
	cmps = append(cmps, clientv3.Compare(clientv3.CreateRevision(attemptKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleInterruptionInspectionFailureKey(id, e.AttemptID)), "=", 0))
	tx, err := s.kv.Txn(ctx).If(cmps...).Then(clientv3.OpPut(attemptKey, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return result, nil
}

func (s *V3OperationStore) ReadReviewedLifecycleInterruptionObservationAttempt(ctx context.Context, id, attempt string) (ReviewedLifecycleInterruptionObservation, error) {
	var zero ReviewedLifecycleInterruptionObservation
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleInterruptionObservationAttemptKey(id, attempt))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var proof reviewedLifecycleInterruptionObservationProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.reviewed-lifecycle-interruption-observation/v1" || v.OperationID != id || v.Evidence.AttemptID != attempt || !lifecycleTargetID.MatchString(v.TargetID) || v.FenceGeneration < 1 || v.AuthorityEpoch < 1 || !lifecycleSHA.MatchString(v.PlanDigest) || !validLifecycleDispatcher(v.InspectedBy) || v.RecordedAt.IsZero() || v.AuthorizesApply || v.AuthorizesRetry || v.ReleasesFence || v.WorkloadReadiness != "not_checked" {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	request, err := s.readReviewedLifecycleInterruptionInspectionRequest(ctx, id, attempt)
	if err != nil {
		return zero, err
	}
	claim, err := s.readReviewedLifecycleInterruptionInspectionClaim(ctx, id, attempt)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	if err != nil || request.TargetID != v.TargetID || request.WriterGeneration != v.Evidence.WriterGeneration || claim.ClaimedBy != v.InspectedBy || v.Evidence.ObservedAt.Before(claim.ClaimedAt) || v.RecordedAt.Before(v.Evidence.ObservedAt.Add(-30*time.Second)) {
		return zero, ErrLifecycleReservationConflict
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil || op.Plan == nil || op.TargetID != v.TargetID || op.Plan.Digest != v.PlanDigest {
		return zero, ErrLifecycleReservationConflict
	}
	admission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil || admission.TargetID != v.TargetID || admission.FenceGeneration != v.FenceGeneration || admission.AuthorityEpoch != v.AuthorityEpoch {
		return zero, ErrLifecycleReservationConflict
	}
	if v.Evidence.AuthorityStartObserved == nil || v.Evidence.AuthorityTerminalObserved == nil {
		return zero, ErrLifecycleReservationConflict
	}
	var start *ReviewedLifecycleEffectStart
	if *v.Evidence.AuthorityStartObserved {
		value, e := s.ReadReviewedLifecycleEffectStart(ctx, id)
		if e != nil {
			return zero, e
		}
		start = &value
	}
	var terminal *ReviewedLifecycleTerminalReceipt
	if *v.Evidence.AuthorityTerminalObserved {
		value, e := s.ReadReviewedLifecycleTerminal(ctx, id)
		if e != nil {
			return zero, e
		}
		terminal = &value
	}
	if err = validateReviewedLifecycleInterruption(v.Evidence, admission.BindingSHA256, admission.WriterGeneration, admission.WriterHolder, op.Plan.State, start, terminal, v.RecordedAt); err != nil {
		return zero, ErrLifecycleReservationConflict
	}
	return v, nil
}
