package etcdstore

// These records capture intent and a possible handoff, not permission to apply
// or proof that an executor received the handoff.
import (
	"bytes"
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

type ExternalRemovalExecutionRequest struct {
	SchemaVersion    string    `json:"schemaVersion"`
	OperationID      string    `json:"operationId"`
	TargetID         string    `json:"targetId"`
	PlanDigest       string    `json:"planDigest"`
	BindingSHA256    string    `json:"bindingSha256"`
	WriterGeneration int64     `json:"writerGeneration"`
	WriterHolder     string    `json:"writerHolder"`
	RequestedBy      string    `json:"requestedBy"`
	RequestedAt      time.Time `json:"requestedAt"`
	AuthorizesApply  bool      `json:"authorizesApply"`
}

type ExternalRemovalExecutionDispatch struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	TargetID          string    `json:"targetId"`
	PlanDigest        string    `json:"planDigest"`
	BindingSHA256     string    `json:"bindingSha256"`
	WriterGeneration  int64     `json:"writerGeneration"`
	WriterHolder      string    `json:"writerHolder"`
	DispatchID        string    `json:"dispatchId"`
	RecordedBy        string    `json:"recordedBy"`
	RecordedAt        time.Time `json:"recordedAt"`
	DeliveryConfirmed bool      `json:"deliveryConfirmed"`
	AuthorizesApply   bool      `json:"authorizesApply"`
}
type ExternalRemovalExecutionWithdrawal struct {
	SchemaVersion    string    `json:"schemaVersion"`
	OperationID      string    `json:"operationId"`
	TargetID         string    `json:"targetId"`
	PlanDigest       string    `json:"planDigest"`
	BindingSHA256    string    `json:"bindingSha256"`
	WriterGeneration int64     `json:"writerGeneration"`
	WriterHolder     string    `json:"writerHolder"`
	WithdrawnBy      string    `json:"withdrawnBy"`
	WithdrawnAt      time.Time `json:"withdrawnAt"`
	AuthorizesApply  bool      `json:"authorizesApply"`
	ReleasesFence    bool      `json:"releasesFence"`
}

type externalRemovalExecutionRequestProof struct {
	Material  ExternalRemovalExecutionRequest `json:"material"`
	Signature store.AcceptanceSignature       `json:"signature"`
}
type externalRemovalExecutionDispatchProof struct {
	Material  ExternalRemovalExecutionDispatch `json:"material"`
	Signature store.AcceptanceSignature        `json:"signature"`
}
type externalRemovalExecutionWithdrawalProof struct {
	Material  ExternalRemovalExecutionWithdrawal `json:"material"`
	Signature store.AcceptanceSignature          `json:"signature"`
}

func (s *V3OperationStore) externalRemovalExecutionRequestKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-execution-requests/" + id
}
func (s *V3OperationStore) externalRemovalExecutionDispatchKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-execution-dispatches/" + id
}
func (s *V3OperationStore) externalRemovalExecutionWithdrawalKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-execution-withdrawals/" + id
}

func (s *V3OperationStore) ReadExternalRemovalExecutionWithdrawal(ctx context.Context, id string) (ExternalRemovalExecutionWithdrawal, error) {
	var zero ExternalRemovalExecutionWithdrawal
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(s.externalRemovalExecutionWithdrawalKey(id)), clientv3.OpGet(s.lifecycleEffectStartKey(id))).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 2 {
		return zero, ErrLifecycleReservationConflict
	}
	withdrawals, starts := rows.Responses[0].GetResponseRange().Kvs, rows.Responses[1].GetResponseRange().Kvs
	if len(withdrawals) == 0 {
		return zero, ErrNotFound
	}
	if len(withdrawals) != 1 || len(starts) != 1 || !bytes.Equal(withdrawals[0].Value, starts[0].Value) {
		return zero, ErrLifecycleReservationConflict
	}
	var proof externalRemovalExecutionWithdrawalProof
	if json.Unmarshal(withdrawals[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.external-removal-execution-withdrawal/v1" || v.OperationID != id || !validLifecycleDispatcher(v.WithdrawnBy) || v.WithdrawnAt.IsZero() || v.AuthorizesApply || v.ReleasesFence {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	request, err := s.ReadExternalRemovalExecutionRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	if v.TargetID != request.TargetID || v.PlanDigest != request.PlanDigest || v.BindingSHA256 != request.BindingSHA256 || v.WriterGeneration != request.WriterGeneration || v.WriterHolder != request.WriterHolder || v.WithdrawnAt.Before(request.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	return v, nil
}

// Withdraw only an undispatched, unstarted request. It leaves both fences and
// the backend admission unchanged. Unknown outcomes require readback.
func (s *V3OperationStore) WithdrawExternalRemovalExecution(ctx context.Context, id, actor string) (ExternalRemovalExecutionWithdrawal, bool, error) {
	var zero ExternalRemovalExecutionWithdrawal
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	if prior, err := s.ReadExternalRemovalExecutionWithdrawal(ctx, id); err == nil {
		return prior, true, nil
	} else if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	request, err := s.ReadExternalRemovalExecutionRequest(ctx, id)
	if err != nil {
		return zero, false, err
	}
	requestKey := s.externalRemovalExecutionRequestKey(id)
	rows, err := s.kv.Get(ctx, requestKey)
	if err != nil {
		return zero, false, err
	}
	if len(rows.Kvs) != 1 {
		return zero, false, ErrLifecycleReservationConflict
	}
	checked, err := s.ReadExternalRemovalExecutionRequest(ctx, id)
	if err != nil || checked != request {
		return zero, false, ErrLifecycleReservationConflict
	}
	v := ExternalRemovalExecutionWithdrawal{SchemaVersion: "norn.external-removal-execution-withdrawal/v1", OperationID: id, TargetID: request.TargetID, PlanDigest: request.PlanDigest, BindingSHA256: request.BindingSHA256, WriterGeneration: request.WriterGeneration, WriterHolder: request.WriterHolder, WithdrawnBy: actor, WithdrawnAt: time.Now().UTC().Truncate(time.Microsecond)}
	if v.WithdrawnAt.Before(request.RequestedAt) {
		return zero, false, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(externalRemovalExecutionWithdrawalProof{Material: v, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	txn, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Kvs[0].ModRevision),
		clientv3.Compare(clientv3.CreateRevision(s.externalRemovalExecutionWithdrawalKey(id)), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(s.externalRemovalExecutionDispatchKey(id)), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(s.lifecycleEffectStartKey(id)), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(s.externalRemovalTerminalKey(id)), "=", 0)).Then(clientv3.OpPut(s.externalRemovalExecutionWithdrawalKey(id), string(proof)), clientv3.OpPut(s.lifecycleEffectStartKey(id), string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		if prior, e := s.ReadExternalRemovalExecutionWithdrawal(ctx, id); e == nil {
			return prior, true, nil
		}
		return zero, false, ErrLifecycleReservationConflict
	}
	return v, false, nil
}

func (s *V3OperationStore) ReadExternalRemovalExecutionRequest(ctx context.Context, id string) (ExternalRemovalExecutionRequest, error) {
	var zero ExternalRemovalExecutionRequest
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalExecutionRequestKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var p externalRemovalExecutionRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	v := p.Material
	if v.SchemaVersion != "norn.external-removal-execution-request/v1" || v.OperationID != id || !lifecycleTargetID.MatchString(v.TargetID) || !lifecycleSHA.MatchString(v.PlanDigest) || !lifecycleSHA.MatchString(v.BindingSHA256) || v.WriterGeneration < 1 || uuid.Validate(v.WriterHolder) != nil || !validLifecycleDispatcher(v.RequestedBy) || v.RequestedAt.IsZero() || v.AuthorizesApply {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	a, err := s.ReadExternalRemovalAdmission(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return zero, ErrLifecycleReservationConflict
	}
	if err != nil {
		return zero, err
	}
	if v.TargetID != a.TargetID || v.PlanDigest != a.PlanDigest || v.BindingSHA256 != a.Evidence.BindingSHA256 || v.WriterGeneration != a.Evidence.WriterGeneration || v.WriterHolder != a.Evidence.WriterHolder || v.RequestedAt.Before(a.RecordedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	return v, nil
}

func (s *V3OperationStore) ReadExternalRemovalExecutionDispatch(ctx context.Context, id string) (ExternalRemovalExecutionDispatch, error) {
	var zero ExternalRemovalExecutionDispatch
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalExecutionDispatchKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var p externalRemovalExecutionDispatchProof
	if json.Unmarshal(rows.Kvs[0].Value, &p) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	v := p.Material
	dispatchID, err := uuid.Parse(v.DispatchID)
	if err != nil || dispatchID.String() != v.DispatchID || v.SchemaVersion != "norn.external-removal-execution-dispatch/v1" || v.OperationID != id || !validLifecycleDispatcher(v.RecordedBy) || v.RecordedAt.IsZero() || v.DeliveryConfirmed || v.AuthorizesApply {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	r, err := s.ReadExternalRemovalExecutionRequest(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return zero, ErrLifecycleReservationConflict
	}
	if err != nil {
		return zero, err
	}
	if v.TargetID != r.TargetID || v.PlanDigest != r.PlanDigest || v.BindingSHA256 != r.BindingSHA256 || v.WriterGeneration != r.WriterGeneration || v.WriterHolder != r.WriterHolder || v.RecordedAt.Before(r.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	return v, nil
}

// recordExternalRemovalExecution takes a revision snapshot, rechecks all signed
// inputs and the live fence, and writes only if the snapshot still holds.
func (s *V3OperationStore) recordExternalRemovalExecution(ctx context.Context, id, actor string, dispatch bool) (ExternalRemovalExecutionRequest, ExternalRemovalExecutionDispatch, error) {
	var zr ExternalRemovalExecutionRequest
	var zd ExternalRemovalExecutionDispatch
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zr, zd, operator.ErrInvalid
	}
	a, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil {
		return zr, zd, err
	}
	review, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil || !lifecycleSHA.MatchString(review.Binding.SourceManifestSHA256) {
		return zr, zd, ErrLifecycleReservationConflict
	}
	r, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zr, zd, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if !a.Evidence.BackendFenceHeld || a.AuthorizesApply || a.ReleasesFence || !a.Evidence.JournalExpiresAt.After(now) || a.TargetID != r.TargetID || a.PlanDigest != r.PlanDigest || a.FenceGeneration != r.FenceGeneration || a.AuthorityEpoch != r.AuthorityEpoch {
		return zr, zd, ErrLifecycleReservationConflict
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id), s.externalRemovalApprovalRequestKey(id), s.externalRemovalAdmissionKey(id), s.fleetTargetFenceKey(r.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(r.TargetID), s.lifecycleEffectStartKey(id), s.externalRemovalTerminalKey(id), s.externalRemovalExecutionRequestKey(id), s.externalRemovalExecutionDispatchKey(id), s.externalRemovalExecutionWithdrawalKey(id)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	snap, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zr, zd, err
	}
	if len(snap.Responses) != len(keys) {
		return zr, zd, ErrLifecycleReservationConflict
	}
	for i, row := range snap.Responses {
		n := len(row.GetResponseRange().Kvs)
		present := i < 8 || (dispatch && i == 10)
		if (present && n != 1) || (!present && n != 0) {
			return zr, zd, ErrLifecycleReservationConflict
		}
	}
	checkedA, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil || checkedA != a {
		return zr, zd, ErrLifecycleReservationConflict
	}
	checkedReview, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil || checkedReview != review {
		return zr, zd, ErrLifecycleReservationConflict
	}
	checkedR, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checkedR != r {
		return zr, zd, ErrLifecycleReservationConflict
	}
	request := ExternalRemovalExecutionRequest{SchemaVersion: "norn.external-removal-execution-request/v1", OperationID: id, TargetID: a.TargetID, PlanDigest: a.PlanDigest, BindingSHA256: a.Evidence.BindingSHA256, WriterGeneration: a.Evidence.WriterGeneration, WriterHolder: a.Evidence.WriterHolder, RequestedBy: actor, RequestedAt: now}
	var value any = request
	key := keys[10]
	var result ExternalRemovalExecutionDispatch
	if dispatch {
		request, err = s.ReadExternalRemovalExecutionRequest(ctx, id)
		if err != nil {
			return zr, zd, err
		}
		if now.Before(request.RequestedAt) {
			return zr, zd, ErrLifecycleReservationConflict
		}
		result = ExternalRemovalExecutionDispatch{SchemaVersion: "norn.external-removal-execution-dispatch/v1", OperationID: id, TargetID: request.TargetID, PlanDigest: request.PlanDigest, BindingSHA256: request.BindingSHA256, WriterGeneration: request.WriterGeneration, WriterHolder: request.WriterHolder, DispatchID: uuid.NewString(), RecordedBy: actor, RecordedAt: now}
		value, key = result, keys[11]
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return zr, zd, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zr, zd, err
	}
	var proof []byte
	if dispatch {
		proof, err = json.Marshal(externalRemovalExecutionDispatchProof{Material: result, Signature: sig})
	} else {
		proof, err = json.Marshal(externalRemovalExecutionRequestProof{Material: request, Signature: sig})
	}
	if err != nil {
		return zr, zd, err
	}
	if !a.Evidence.JournalExpiresAt.After(time.Now().UTC()) {
		return zr, zd, ErrLifecycleReservationConflict
	}
	compares := make([]clientv3.Cmp, 0, len(keys))
	for i, k := range keys {
		rows := snap.Responses[i].GetResponseRange().Kvs
		if len(rows) == 1 {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(k), "=", rows[0].ModRevision))
		} else {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(k), "=", 0))
		}
	}
	tx, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zr, zd, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zr, zd, ErrLifecycleReservationConflict
	}
	return request, result, nil
}

func (s *V3OperationStore) RequestExternalRemovalExecution(ctx context.Context, id, actor string) (ExternalRemovalExecutionRequest, error) {
	r, _, err := s.recordExternalRemovalExecution(ctx, id, actor, false)
	return r, err
}
func (s *V3OperationStore) RecordExternalRemovalExecutionDispatch(ctx context.Context, id, actor string) (ExternalRemovalExecutionDispatch, error) {
	_, d, err := s.recordExternalRemovalExecution(ctx, id, actor, true)
	return d, err
}

// ListExternalRemovalExecutionRequests is an advisory queue. The dispatch
// transaction independently rechecks the fence, expiry and absent start.
func (s *V3OperationStore) ListExternalRemovalExecutionRequests(ctx context.Context, cursor string) ([]ExternalRemovalExecutionRequest, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/external-removal-execution-requests/"
	start := prefix
	if cursor != "" {
		parsed, err := uuid.Parse(cursor)
		if err != nil || parsed.String() != cursor {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(128))
	if err != nil {
		return nil, "", err
	}
	items := make([]ExternalRemovalExecutionRequest, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id {
			return nil, "", ErrLifecycleReservationConflict
		}
		last = id
		request, err := s.ReadExternalRemovalExecutionRequest(ctx, id)
		if err != nil {
			return nil, "", err
		}
		_, err = s.ReadExternalRemovalExecutionDispatch(ctx, id)
		if err == nil {
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, "", err
		}
		_, err = s.ReadExternalRemovalExecutionWithdrawal(ctx, id)
		if err == nil {
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, "", err
		}
		state, err := s.kv.Txn(ctx).Then(clientv3.OpGet(s.lifecycleEffectStartKey(id)), clientv3.OpGet(s.externalRemovalTerminalKey(id))).Commit()
		if err != nil {
			return nil, "", err
		}
		if len(state.Responses) != 2 {
			return nil, "", ErrLifecycleReservationConflict
		}
		if len(state.Responses[0].GetResponseRange().Kvs) == 0 && len(state.Responses[1].GetResponseRange().Kvs) == 0 {
			items = append(items, request)
		}
	}
	if !rows.More {
		last = ""
	}
	return items, last, nil
}
