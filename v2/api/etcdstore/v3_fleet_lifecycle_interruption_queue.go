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
type ExternalRemovalInterruptionInspectionRequest struct {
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
type ExternalRemovalInterruptionInspectionClaim struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	AttemptID         string    `json:"attemptId"`
	ClaimedBy         string    `json:"claimedBy"`
	ClaimedAt         time.Time `json:"claimedAt"`
	AuthorizesRelease bool      `json:"authorizesRelease"`
}
type ExternalRemovalInterruptionInspectionFailure struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	AttemptID         string    `json:"attemptId"`
	Code              string    `json:"code"`
	ReportedBy        string    `json:"reportedBy"`
	RecordedAt        time.Time `json:"recordedAt"`
	AuthorizesRelease bool      `json:"authorizesRelease"`
}
type interruptionInspectionFailureProof struct {
	Material  ExternalRemovalInterruptionInspectionFailure `json:"material"`
	Signature store.AcceptanceSignature                    `json:"signature"`
}
type ExternalRemovalInterruptionInspectionView struct {
	Request           ExternalRemovalInterruptionInspectionRequest  `json:"request"`
	Failure           *ExternalRemovalInterruptionInspectionFailure `json:"failure,omitempty"`
	Claim             *ExternalRemovalInterruptionInspectionClaim   `json:"claim,omitempty"`
	Status            string                                        `json:"status"`
	AuthorizesRelease bool                                          `json:"authorizesRelease"`
}
type interruptionInspectionRequestProof struct {
	Material  ExternalRemovalInterruptionInspectionRequest `json:"material"`
	Signature store.AcceptanceSignature                    `json:"signature"`
}
type interruptionInspectionClaimProof struct {
	Material  ExternalRemovalInterruptionInspectionClaim `json:"material"`
	Signature store.AcceptanceSignature                  `json:"signature"`
}

func (s *V3OperationStore) interruptionInspectionCurrentKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/interruption-inspection-current/" + id
}
func (s *V3OperationStore) interruptionInspectionRequestKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/interruption-inspection-requests/" + id + "/" + attempt
}
func (s *V3OperationStore) interruptionInspectionClaimKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/interruption-inspection-claims/" + id + "/" + attempt
}

func (s *V3OperationStore) interruptionInspectionFailureKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/interruption-inspection-failures/" + id + "/" + attempt
}
func validInterruptionInspectionFailureCode(code string) bool {
	return code == "inspection_failed" || code == "publication_unconfirmed"
}
func (s *V3OperationStore) readInterruptionInspectionFailure(ctx context.Context, id, attempt string) (ExternalRemovalInterruptionInspectionFailure, error) {
	var zero ExternalRemovalInterruptionInspectionFailure
	rows, err := s.kv.Get(ctx, s.interruptionInspectionFailureKey(id, attempt))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var p interruptionInspectionFailureProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || p.Material.SchemaVersion != "norn.external-removal-interruption-inspection-failure/v1" || p.Material.OperationID != id || p.Material.AttemptID != attempt || !validInterruptionInspectionFailureCode(p.Material.Code) || !validLifecycleDispatcher(p.Material.ReportedBy) || p.Material.RecordedAt.IsZero() || p.Material.AuthorizesRelease {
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
func (s *V3OperationStore) readInterruptionInspectionRequest(ctx context.Context, id, attempt string) (ExternalRemovalInterruptionInspectionRequest, error) {
	var zero ExternalRemovalInterruptionInspectionRequest
	rows, err := s.kv.Get(ctx, s.interruptionInspectionRequestKey(id, attempt))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var p interruptionInspectionRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || p.Material.SchemaVersion != "norn.external-removal-interruption-inspection-request/v1" || p.Material.OperationID != id || p.Material.AttemptID != attempt || p.Material.TargetID == "" || p.Material.WriterGeneration < 1 || (p.Material.ReplacesAttemptID != "" && uuid.Validate(p.Material.ReplacesAttemptID) != nil) || p.Material.ReplacesAttemptID == attempt || !validLifecycleDispatcher(p.Material.RequestedBy) || p.Material.RequestedAt.IsZero() || p.Material.AuthorizesRelease {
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
func (s *V3OperationStore) readInterruptionInspectionClaim(ctx context.Context, id, attempt string) (ExternalRemovalInterruptionInspectionClaim, error) {
	var zero ExternalRemovalInterruptionInspectionClaim
	rows, err := s.kv.Get(ctx, s.interruptionInspectionClaimKey(id, attempt))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var p interruptionInspectionClaimProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || p.Material.SchemaVersion != "norn.external-removal-interruption-inspection-claim/v1" || p.Material.OperationID != id || p.Material.AttemptID != attempt || !validLifecycleDispatcher(p.Material.ClaimedBy) || p.Material.ClaimedAt.IsZero() || p.Material.AuthorizesRelease {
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
func (s *V3OperationStore) ReadExternalRemovalInterruptionInspection(ctx context.Context, id string) (ExternalRemovalInterruptionInspectionView, error) {
	var zero ExternalRemovalInterruptionInspectionView
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.interruptionInspectionCurrentKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var p interruptionInspectionRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil || uuid.Validate(p.Material.AttemptID) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	req, err := s.readInterruptionInspectionRequest(ctx, id, p.Material.AttemptID)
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
	view := ExternalRemovalInterruptionInspectionView{Request: req, Status: "queued"}
	claim, err := s.readInterruptionInspectionClaim(ctx, id, req.AttemptID)
	if err == nil {
		if claim.ClaimedAt.Before(req.RequestedAt) {
			return zero, ErrLifecycleReservationConflict
		}
		view.Claim = &claim
		view.Status = "inspection_unconfirmed"
	} else if !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	failure, failureErr := s.readInterruptionInspectionFailure(ctx, id, req.AttemptID)
	if failureErr == nil {
		if view.Claim == nil || failure.ReportedBy != view.Claim.ClaimedBy || failure.RecordedAt.Before(view.Claim.ClaimedAt) {
			return zero, ErrLifecycleReservationConflict
		}
		view.Failure = &failure
		view.Status = failure.Code
	} else if !errors.Is(failureErr, ErrNotFound) {
		return zero, failureErr
	}
	receipt, err := s.ReadExternalRemovalInterruptionObservationAttempt(ctx, id, req.AttemptID)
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

// RequestExternalRemovalInterruptionInspection uses an operator-provided UUID as an
// idempotency key. A new UUID replaces the current request and fences any old
// unconfirmed claim; immutable request and receipt history remains available.
func (s *V3OperationStore) RequestExternalRemovalInterruptionInspection(ctx context.Context, id, attempt, replaces, actor string) (ExternalRemovalInterruptionInspectionView, bool, error) {
	var zero ExternalRemovalInterruptionInspectionView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || !validLifecycleDispatcher(actor) || (replaces != "" && uuid.Validate(replaces) != nil) || replaces == attempt {
		return zero, false, operator.ErrInvalid
	}
	prior, err := s.readInterruptionInspectionRequest(ctx, id, attempt)
	if err == nil {
		if prior.RequestedBy != actor || prior.ReplacesAttemptID != replaces {
			return zero, false, ErrLifecycleReservationConflict
		}
		current, e := s.ReadExternalRemovalInterruptionInspection(ctx, id)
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
	current, currentErr := s.ReadExternalRemovalInterruptionInspection(ctx, id)
	if (replaces == "" && !errors.Is(currentErr, ErrNotFound)) || (replaces != "" && (currentErr != nil || current.Request.AttemptID != replaces)) {
		return zero, false, ErrLifecycleReservationConflict
	}
	backend, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil {
		return zero, false, err
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if backend.OperationID != id || backend.TargetID != reservation.TargetID || backend.FenceGeneration != reservation.FenceGeneration || backend.AuthorityEpoch != reservation.AuthorityEpoch || backend.PlanDigest != reservation.PlanDigest || !backend.Evidence.BackendFenceHeld || backend.ReleasesFence || backend.AuthorizesApply {
		return zero, false, ErrLifecycleReservationConflict
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecycleReservationKey(id), s.externalRemovalAdmissionKey(id), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID), s.interruptionInspectionCurrentKey(id)}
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
	currentAgain, currentAgainErr := s.ReadExternalRemovalInterruptionInspection(ctx, id)
	if (replaces == "" && !errors.Is(currentAgainErr, ErrNotFound)) || (replaces != "" && (currentAgainErr != nil || currentAgain.Request.AttemptID != replaces)) {
		return zero, false, ErrLifecycleReservationConflict
	}
	checked, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checked != reservation {
		return zero, false, ErrLifecycleReservationConflict
	}
	checkedBackend, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil || checkedBackend != backend {
		return zero, false, ErrLifecycleReservationConflict
	}
	req := ExternalRemovalInterruptionInspectionRequest{SchemaVersion: "norn.external-removal-interruption-inspection-request/v1", OperationID: id, TargetID: reservation.TargetID, AttemptID: attempt, ReplacesAttemptID: replaces, WriterGeneration: backend.Evidence.WriterGeneration, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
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
	proof, err := json.Marshal(interruptionInspectionRequestProof{Material: req, Signature: sig})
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
	requestKey := s.interruptionInspectionRequestKey(id, attempt)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(requestKey), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(requestKey, string(proof)), clientv3.OpPut(s.interruptionInspectionCurrentKey(id), string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		current, e := s.ReadExternalRemovalInterruptionInspection(ctx, id)
		if e == nil && current.Request.AttemptID == attempt && current.Request.RequestedBy == actor {
			return current, true, nil
		}
		return zero, false, ErrLifecycleReservationConflict
	}
	return ExternalRemovalInterruptionInspectionView{Request: req, Status: "queued"}, false, nil
}
func (s *V3OperationStore) ClaimExternalRemovalInterruptionInspection(ctx context.Context, id, attempt, actor string) (ExternalRemovalInterruptionInspectionView, error) {
	var zero ExternalRemovalInterruptionInspectionView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || !validLifecycleDispatcher(actor) {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadExternalRemovalInterruptionInspection(ctx, id)
	if err != nil {
		return zero, err
	}
	if view.Status != "queued" || view.Request.AttemptID != attempt {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	keys := []string{s.interruptionInspectionCurrentKey(id), s.interruptionInspectionRequestKey(id, attempt), s.lifecycleReservationKey(id), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey()}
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
	checked, err := s.ReadExternalRemovalInterruptionInspection(ctx, id)
	if err != nil || checked.Status != "queued" || checked.Request != view.Request {
		return zero, ErrLifecycleReservationConflict
	}
	checkedReservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checkedReservation != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	claim := ExternalRemovalInterruptionInspectionClaim{SchemaVersion: "norn.external-removal-interruption-inspection-claim/v1", OperationID: id, AttemptID: attempt, ClaimedBy: actor, ClaimedAt: time.Now().UTC().Truncate(time.Microsecond)}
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
	proof, err := json.Marshal(interruptionInspectionClaimProof{Material: claim, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	key := s.interruptionInspectionClaimKey(id, attempt)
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
func (s *V3OperationStore) ListExternalRemovalInterruptionInspections(ctx context.Context, cursor string) ([]ExternalRemovalInterruptionInspectionView, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/interruption-inspection-current/"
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
	result := make([]ExternalRemovalInterruptionInspectionView, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if uuid.Validate(id) != nil {
			return nil, "", ErrLifecycleReservationConflict
		}
		last = id
		view, e := s.ReadExternalRemovalInterruptionInspection(ctx, id)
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

// RecordExternalRemovalInterruptionInspectionFailure stores a bounded diagnostic only.
// It fences a delayed publication and cannot prove an external effect absent.
func (s *V3OperationStore) RecordExternalRemovalInterruptionInspectionFailure(ctx context.Context, id, attempt, actor, code string) (ExternalRemovalInterruptionInspectionView, error) {
	var zero ExternalRemovalInterruptionInspectionView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || !validLifecycleDispatcher(actor) || !validInterruptionInspectionFailureCode(code) {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadExternalRemovalInterruptionInspection(ctx, id)
	if err != nil {
		return zero, err
	}
	if view.Status != "inspection_unconfirmed" || view.Request.AttemptID != attempt || view.Claim == nil || view.Claim.ClaimedBy != actor {
		return zero, ErrLifecycleReservationConflict
	}
	keys := []string{s.interruptionInspectionCurrentKey(id), s.interruptionInspectionRequestKey(id, attempt), s.interruptionInspectionClaimKey(id, attempt)}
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
	checked, err := s.ReadExternalRemovalInterruptionInspection(ctx, id)
	if err != nil || checked.Status != "inspection_unconfirmed" || checked.Request != view.Request || checked.Claim == nil || *checked.Claim != *view.Claim {
		return zero, ErrLifecycleReservationConflict
	}
	failure := ExternalRemovalInterruptionInspectionFailure{SchemaVersion: "norn.external-removal-interruption-inspection-failure/v1", OperationID: id, AttemptID: attempt, Code: code, ReportedBy: actor, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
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
	proof, err := json.Marshal(interruptionInspectionFailureProof{Material: failure, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	failureKey := s.interruptionInspectionFailureKey(id, attempt)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(failureKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.externalRemovalInterruptionObservationAttemptKey(id, attempt)), "=", 0))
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
