package etcdstore

// Preflight is historical diagnostic evidence, never an execution grant.
import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalExecutionPreflight struct {
	SchemaVersion    string    `json:"schemaVersion"`
	OperationID      string    `json:"operationId"`
	TargetID         string    `json:"targetId"`
	BindingSHA256    string    `json:"bindingSha256"`
	WriterGeneration int64     `json:"writerGeneration"`
	Code             string    `json:"code"`
	ReportedBy       string    `json:"reportedBy"`
	RecordedAt       time.Time `json:"recordedAt"`
	AuthorizesApply  bool      `json:"authorizesApply"`
}
type externalRemovalExecutionPreflightProof struct {
	Material  ExternalRemovalExecutionPreflight `json:"material"`
	Signature store.AcceptanceSignature         `json:"signature"`
}

func validExternalRemovalExecutionPreflightCode(code string) bool {
	switch code {
	case "authority_unconfirmed", "admission_expired", "containment_unavailable", "containment_unconfirmed", "executor_unavailable", "executor_not_ready":
		return true
	default:
		return false
	}
}
func (s *V3OperationStore) externalRemovalExecutionPreflightKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-execution-preflights/" + id
}
func (s *V3OperationStore) ReadExternalRemovalExecutionPreflight(ctx context.Context, id string) (ExternalRemovalExecutionPreflight, error) {
	var zero ExternalRemovalExecutionPreflight
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalExecutionPreflightKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var proof externalRemovalExecutionPreflightProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.external-removal-execution-preflight/v1" || v.OperationID != id || !lifecycleTargetID.MatchString(v.TargetID) || !lifecycleSHA.MatchString(v.BindingSHA256) || v.WriterGeneration < 1 || !validExternalRemovalExecutionPreflightCode(v.Code) || !validLifecycleDispatcher(v.ReportedBy) || v.RecordedAt.IsZero() || v.AuthorizesApply {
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
	if errors.Is(err, ErrNotFound) {
		return zero, ErrLifecycleReservationConflict
	}
	if err != nil {
		return zero, err
	}
	if v.TargetID != request.TargetID || v.BindingSHA256 != request.BindingSHA256 || v.WriterGeneration != request.WriterGeneration || v.RecordedAt.Before(request.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	return v, nil
}
func (s *V3OperationStore) RecordExternalRemovalExecutionPreflight(ctx context.Context, id, actor, code string) (ExternalRemovalExecutionPreflight, error) {
	var zero ExternalRemovalExecutionPreflight
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) || !validExternalRemovalExecutionPreflightCode(code) {
		return zero, operator.ErrInvalid
	}
	keys := []string{s.externalRemovalExecutionRequestKey(id), s.externalRemovalAdmissionKey(id), s.externalRemovalExecutionDispatchKey(id), s.lifecycleEffectStartKey(id), s.externalRemovalTerminalKey(id), s.externalRemovalExecutionPreflightKey(id), s.externalRemovalExecutionWithdrawalKey(id)}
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
		if (i < 2 && n != 1) || (i >= 2 && i < 5 && n != 0) || (i == 5 && n > 1) || (i == 6 && n != 0) {
			return zero, ErrLifecycleReservationConflict
		}
	}
	request, err := s.ReadExternalRemovalExecutionRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	prior, err := s.ReadExternalRemovalExecutionPreflight(ctx, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	if err == nil && prior.Code == code && prior.ReportedBy == actor {
		return prior, nil
	}
	v := ExternalRemovalExecutionPreflight{SchemaVersion: "norn.external-removal-execution-preflight/v1", OperationID: id, TargetID: request.TargetID, BindingSHA256: request.BindingSHA256, WriterGeneration: request.WriterGeneration, Code: code, ReportedBy: actor, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if v.RecordedAt.Before(request.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalExecutionPreflightProof{Material: v, Signature: sig})
	if err != nil {
		return zero, err
	}
	cmps := make([]clientv3.Cmp, 0, len(keys))
	for i, key := range keys {
		values := rows.Responses[i].GetResponseRange().Kvs
		if len(values) == 0 {
			cmps = append(cmps, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else {
			cmps = append(cmps, clientv3.Compare(clientv3.ModRevision(key), "=", values[0].ModRevision))
		}
	}
	tx, err := s.kv.Txn(ctx).If(cmps...).Then(clientv3.OpPut(s.externalRemovalExecutionPreflightKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return v, nil
}
