package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

// A request is durable operator intent to perform read-only interruption inspection. It is
// not authority to release a fence, and no provider facts come from the caller.
type ReviewedLifecycleInterruptionInspectionRequest struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	TargetID          string    `json:"targetId"`
	AttemptID         string    `json:"attemptId"`
	ReplacesAttemptID string    `json:"replacesAttemptId"`
	WriterGeneration  int64     `json:"writerGeneration"`
	RequestedBy       string    `json:"requestedBy"`
	RequestedAt       time.Time `json:"requestedAt"`
	AuthorizesRelease bool      `json:"authorizesRelease"`
}
type ReviewedLifecycleInterruptionInspectionClaim struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	AttemptID         string    `json:"attemptId"`
	ClaimedBy         string    `json:"claimedBy"`
	ClaimedAt         time.Time `json:"claimedAt"`
	AuthorizesRelease bool      `json:"authorizesRelease"`
}
type ReviewedLifecycleInterruptionInspectionFailure struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	AttemptID         string    `json:"attemptId"`
	Code              string    `json:"code"`
	ReportedBy        string    `json:"reportedBy"`
	RecordedAt        time.Time `json:"recordedAt"`
	AuthorizesRelease bool      `json:"authorizesRelease"`
}
type reviewedLifecycleInterruptionInspectionFailureProof struct {
	Material  ReviewedLifecycleInterruptionInspectionFailure `json:"material"`
	Signature store.AcceptanceSignature                      `json:"signature"`
}
type ReviewedLifecycleInterruptionInspectionView struct {
	Request           ReviewedLifecycleInterruptionInspectionRequest  `json:"request"`
	Failure           *ReviewedLifecycleInterruptionInspectionFailure `json:"failure,omitempty"`
	Claim             *ReviewedLifecycleInterruptionInspectionClaim   `json:"claim,omitempty"`
	Status            string                                          `json:"status"`
	AuthorizesRelease bool                                            `json:"authorizesRelease"`
}
type reviewedLifecycleInterruptionInspectionRequestProof struct {
	Material  ReviewedLifecycleInterruptionInspectionRequest `json:"material"`
	Signature store.AcceptanceSignature                      `json:"signature"`
}
type reviewedLifecycleInterruptionInspectionClaimProof struct {
	Material  ReviewedLifecycleInterruptionInspectionClaim `json:"material"`
	Signature store.AcceptanceSignature                    `json:"signature"`
}

func (s *V3OperationStore) reviewedLifecycleInterruptionInspectionCurrentKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-interruption-inspection-current/" + id
}
func (s *V3OperationStore) reviewedLifecycleInterruptionInspectionRequestKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-interruption-inspection-requests/" + id + "/" + attempt
}
func (s *V3OperationStore) reviewedLifecycleInterruptionInspectionClaimKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-interruption-inspection-claims/" + id + "/" + attempt
}

func (s *V3OperationStore) reviewedLifecycleInterruptionInspectionFailureKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-interruption-inspection-failures/" + id + "/" + attempt
}
func validReviewedLifecycleInterruptionInspectionFailureCode(code string) bool {
	return code == "inspection_failed" || code == "publication_unconfirmed"
}
func (s *V3OperationStore) readReviewedLifecycleInterruptionInspectionFailure(ctx context.Context, id, attempt string) (ReviewedLifecycleInterruptionInspectionFailure, error) {
	var zero ReviewedLifecycleInterruptionInspectionFailure
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleInterruptionInspectionFailureKey(id, attempt))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var p reviewedLifecycleInterruptionInspectionFailureProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || p.Material.SchemaVersion != "norn.reviewed-lifecycle-interruption-inspection-failure/v1" || p.Material.OperationID != id || p.Material.AttemptID != attempt || !validReviewedLifecycleInterruptionInspectionFailureCode(p.Material.Code) || !validLifecycleDispatcher(p.Material.ReportedBy) || p.Material.RecordedAt.IsZero() || p.Material.AuthorizesRelease {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(p.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return p.Material, nil
}
func (s *V3OperationStore) readReviewedLifecycleInterruptionInspectionRequest(ctx context.Context, id, attempt string) (ReviewedLifecycleInterruptionInspectionRequest, error) {
	var zero ReviewedLifecycleInterruptionInspectionRequest
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleInterruptionInspectionRequestKey(id, attempt))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var p reviewedLifecycleInterruptionInspectionRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || p.Material.SchemaVersion != "norn.reviewed-lifecycle-interruption-inspection-request/v1" || p.Material.OperationID != id || p.Material.AttemptID != attempt || p.Material.TargetID == "" || p.Material.WriterGeneration < 1 || (p.Material.ReplacesAttemptID != "" && uuid.Validate(p.Material.ReplacesAttemptID) != nil) || p.Material.ReplacesAttemptID == attempt || !validLifecycleDispatcher(p.Material.RequestedBy) || p.Material.RequestedAt.IsZero() || p.Material.AuthorizesRelease {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(p.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return p.Material, nil
}
func (s *V3OperationStore) readReviewedLifecycleInterruptionInspectionClaim(ctx context.Context, id, attempt string) (ReviewedLifecycleInterruptionInspectionClaim, error) {
	var zero ReviewedLifecycleInterruptionInspectionClaim
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleInterruptionInspectionClaimKey(id, attempt))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var p reviewedLifecycleInterruptionInspectionClaimProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || p.Material.SchemaVersion != "norn.reviewed-lifecycle-interruption-inspection-claim/v1" || p.Material.OperationID != id || p.Material.AttemptID != attempt || !validLifecycleDispatcher(p.Material.ClaimedBy) || p.Material.ClaimedAt.IsZero() || p.Material.AuthorizesRelease {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(p.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return p.Material, nil
}
func (s *V3OperationStore) ReadReviewedLifecycleInterruptionInspection(ctx context.Context, id string) (ReviewedLifecycleInterruptionInspectionView, error) {
	var zero ReviewedLifecycleInterruptionInspectionView
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleInterruptionInspectionCurrentKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var p reviewedLifecycleInterruptionInspectionRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || uuid.Validate(p.Material.AttemptID) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	req, err := s.readReviewedLifecycleInterruptionInspectionRequest(ctx, id, p.Material.AttemptID)
	if err != nil {
		return zero, err
	}
	raw, err := json.Marshal(p.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	if req != p.Material {
		return zero, ErrLifecycleReservationConflict
	}
	view := ReviewedLifecycleInterruptionInspectionView{Request: req, Status: "queued"}
	claim, err := s.readReviewedLifecycleInterruptionInspectionClaim(ctx, id, req.AttemptID)
	if err == nil {
		if claim.ClaimedAt.Before(req.RequestedAt) {
			return zero, ErrLifecycleReservationConflict
		}
		view.Claim = &claim
		view.Status = "inspection_unconfirmed"
	} else if !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	failure, failureErr := s.readReviewedLifecycleInterruptionInspectionFailure(ctx, id, req.AttemptID)
	if failureErr == nil {
		if view.Claim == nil || failure.ReportedBy != view.Claim.ClaimedBy || failure.RecordedAt.Before(view.Claim.ClaimedAt) {
			return zero, ErrLifecycleReservationConflict
		}
		view.Failure = &failure
		view.Status = failure.Code
	} else if !errors.Is(failureErr, ErrNotFound) {
		return zero, failureErr
	}
	receipt, err := s.ReadReviewedLifecycleInterruptionObservationAttempt(ctx, id, req.AttemptID)
	if err == nil {
		if view.Claim == nil || view.Failure != nil || receipt.Evidence.WriterGeneration != req.WriterGeneration || receipt.Evidence.ObservedAt.Before(view.Claim.ClaimedAt) {
			return zero, ErrLifecycleReservationConflict
		}
		view.Status = "observed"
	} else if !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	return view, nil
}

// RequestReviewedLifecycleInterruptionInspection uses an operator-provided UUID as an
// idempotency key. A new UUID replaces the current request and fences any old
// unconfirmed claim; immutable request and receipt history remains available.
func (s *V3OperationStore) RequestReviewedLifecycleInterruptionInspection(ctx context.Context, id, attempt, replaces, actor string) (ReviewedLifecycleInterruptionInspectionView, bool, error) {
	var zero ReviewedLifecycleInterruptionInspectionView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || !validLifecycleDispatcher(actor) || (replaces != "" && uuid.Validate(replaces) != nil) || replaces == attempt {
		return zero, false, operator.ErrInvalid
	}
	prior, err := s.readReviewedLifecycleInterruptionInspectionRequest(ctx, id, attempt)
	if err == nil {
		if prior.RequestedBy != actor || prior.ReplacesAttemptID != replaces {
			return zero, false, ErrLifecycleReservationConflict
		}
		current, e := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
		if e != nil {
			return zero, false, e
		}
		if current.Request.AttemptID != attempt {
			return zero, false, ErrLifecycleReservationConflict
		}
		return current, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	current, currentErr := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
	if (replaces == "" && !errors.Is(currentErr, ErrNotFound)) || (replaces != "" && (currentErr != nil || current.Request.AttemptID != replaces)) {
		return zero, false, ErrLifecycleReservationConflict
	}
	backend, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil {
		return zero, false, err
	}
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if backend.OperationID != id || backend.TargetID != reservation.TargetID || backend.FenceGeneration != reservation.FenceGeneration || backend.AuthorityEpoch != reservation.AuthorityEpoch || backend.PlanDigest != reservation.PlanDigest || !backend.BackendFenceHeld || backend.AuthorizesApply {
		return zero, false, ErrLifecycleReservationConflict
	}
	keys := []string{s.lifecycleIntentKey(id), s.reviewedLifecycleReservationKey(id), s.reviewedLifecycleAdmissionKey(id), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID), s.reviewedLifecycleInterruptionInspectionCurrentKey(id)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(rows.Responses) != len(keys) {
		return zero, false, ErrLifecycleReservationConflict
	}
	for i, row := range rows.Responses {
		if i < 6 && len(row.GetResponseRange().Kvs) != 1 {
			return zero, false, ErrLifecycleReservationConflict
		}
	}
	currentAgain, currentAgainErr := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
	if (replaces == "" && !errors.Is(currentAgainErr, ErrNotFound)) || (replaces != "" && (currentAgainErr != nil || currentAgain.Request.AttemptID != replaces)) {
		return zero, false, ErrLifecycleReservationConflict
	}
	checked, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || checked != reservation {
		return zero, false, ErrLifecycleReservationConflict
	}
	checkedBackend, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil || checkedBackend != backend {
		return zero, false, ErrLifecycleReservationConflict
	}
	req := ReviewedLifecycleInterruptionInspectionRequest{SchemaVersion: "norn.reviewed-lifecycle-interruption-inspection-request/v1", OperationID: id, TargetID: reservation.TargetID, AttemptID: attempt, ReplacesAttemptID: replaces, WriterGeneration: backend.WriterGeneration, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if req.RequestedAt.Before(backend.RecordedAt) {
		return zero, false, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(reviewedLifecycleInterruptionInspectionRequestProof{Material: req, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		row := rows.Responses[i].GetResponseRange().Kvs
		if len(row) == 0 {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else if len(row) == 1 {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", row[0].ModRevision))
		} else {
			return zero, false, ErrLifecycleReservationConflict
		}
	}
	requestKey := s.reviewedLifecycleInterruptionInspectionRequestKey(id, attempt)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(requestKey), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(requestKey, string(proof)), clientv3.OpPut(s.reviewedLifecycleInterruptionInspectionCurrentKey(id), string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		current, e := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
		if e == nil && current.Request.AttemptID == attempt && current.Request.RequestedBy == actor {
			return current, true, nil
		}
		return zero, false, ErrLifecycleReservationConflict
	}
	return ReviewedLifecycleInterruptionInspectionView{Request: req, Status: "queued"}, false, nil
}
func (s *V3OperationStore) ClaimReviewedLifecycleInterruptionInspection(ctx context.Context, id, attempt, actor string) (ReviewedLifecycleInterruptionInspectionView, error) {
	var zero ReviewedLifecycleInterruptionInspectionView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || !validLifecycleDispatcher(actor) {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
	if err != nil {
		return zero, err
	}
	if view.Status != "queued" || view.Request.AttemptID != attempt {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	keys := []string{s.reviewedLifecycleInterruptionInspectionCurrentKey(id), s.reviewedLifecycleInterruptionInspectionRequestKey(id, attempt), s.reviewedLifecycleReservationKey(id), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey()}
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
	for _, row := range rows.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	checked, err := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
	if err != nil || checked.Status != "queued" || checked.Request != view.Request {
		return zero, ErrLifecycleReservationConflict
	}
	checkedReservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || checkedReservation != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	claim := ReviewedLifecycleInterruptionInspectionClaim{SchemaVersion: "norn.reviewed-lifecycle-interruption-inspection-claim/v1", OperationID: id, AttemptID: attempt, ClaimedBy: actor, ClaimedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if claim.ClaimedAt.Before(view.Request.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(claim)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(reviewedLifecycleInterruptionInspectionClaimProof{Material: claim, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	key := s.reviewedLifecycleInterruptionInspectionClaimKey(id, attempt)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	view.Claim = &claim
	view.Status = "inspection_unconfirmed"
	return view, nil
}
func (s *V3OperationStore) ListReviewedLifecycleInterruptionInspections(ctx context.Context, cursor string) ([]ReviewedLifecycleInterruptionInspectionView, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/reviewed-interruption-inspection-current/"
	start := prefix
	if cursor != "" {
		if uuid.Validate(cursor) != nil {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(128))
	if err != nil {
		return nil, "", err
	}
	result := make([]ReviewedLifecycleInterruptionInspectionView, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if uuid.Validate(id) != nil {
			return nil, "", ErrLifecycleReservationConflict
		}
		last = id
		view, e := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
		if e != nil {
			return nil, "", e
		}
		if view.Status == "queued" {
			result = append(result, view)
		}
	}
	if !rows.More {
		last = ""
	}
	return result, last, nil
}

// RecordReviewedLifecycleInterruptionInspectionFailure stores a bounded diagnostic only.
// It fences a delayed publication and cannot prove an external effect absent.
func (s *V3OperationStore) RecordReviewedLifecycleInterruptionInspectionFailure(ctx context.Context, id, attempt, actor, code string) (ReviewedLifecycleInterruptionInspectionView, error) {
	var zero ReviewedLifecycleInterruptionInspectionView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || !validLifecycleDispatcher(actor) || !validReviewedLifecycleInterruptionInspectionFailureCode(code) {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
	if err != nil {
		return zero, err
	}
	if view.Status != "inspection_unconfirmed" || view.Request.AttemptID != attempt || view.Claim == nil || view.Claim.ClaimedBy != actor {
		return zero, ErrLifecycleReservationConflict
	}
	keys := []string{s.reviewedLifecycleInterruptionInspectionCurrentKey(id), s.reviewedLifecycleInterruptionInspectionRequestKey(id, attempt), s.reviewedLifecycleInterruptionInspectionClaimKey(id, attempt)}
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
	for _, row := range rows.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	checked, err := s.ReadReviewedLifecycleInterruptionInspection(ctx, id)
	if err != nil || checked.Status != "inspection_unconfirmed" || checked.Request != view.Request || checked.Claim == nil || *checked.Claim != *view.Claim {
		return zero, ErrLifecycleReservationConflict
	}
	failure := ReviewedLifecycleInterruptionInspectionFailure{SchemaVersion: "norn.reviewed-lifecycle-interruption-inspection-failure/v1", OperationID: id, AttemptID: attempt, Code: code, ReportedBy: actor, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if failure.RecordedAt.Before(view.Claim.ClaimedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(failure)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(reviewedLifecycleInterruptionInspectionFailureProof{Material: failure, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	failureKey := s.reviewedLifecycleInterruptionInspectionFailureKey(id, attempt)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(failureKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleInterruptionObservationAttemptKey(id, attempt)), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(failureKey, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	view.Failure = &failure
	view.Status = code
	return view, nil
}
