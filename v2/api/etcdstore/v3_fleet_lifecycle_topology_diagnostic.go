package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

// The latest verifier diagnostic is a historical, bounded claim. It is not a
// completion receipt, a permission to retry, or an execution grant.
type LifecycleTopologyDraftDiagnostic struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	DraftID         string    `json:"draftId"`
	TargetID        string    `json:"targetId"`
	Code            string    `json:"code"`
	ReportedBy      string    `json:"reportedBy"`
	RecordedAt      time.Time `json:"recordedAt"`
	AuthorizesPlan  bool      `json:"authorizesPlan"`
	AuthorizesApply bool      `json:"authorizesApply"`
	ReleasesFence   bool      `json:"releasesFence"`
}
type lifecycleTopologyDiagnosticProof struct {
	Material  LifecycleTopologyDraftDiagnostic `json:"material"`
	Signature store.AcceptanceSignature        `json:"signature"`
}

func validTopologyDiagnosticCode(code string) bool {
	return code == "draft_unconfirmed" || code == "publication_unconfirmed"
}
func (s *V3OperationStore) lifecycleTopologyDiagnosticKey(operationID, draftID string) string {
	return s.prefix + "/v3/fleet-lifecycle/topology-draft-diagnostics/" + operationID + "/" + draftID
}
func (s *V3OperationStore) ReadLifecycleTopologyDraftDiagnostic(ctx context.Context, operationID, draftID string) (LifecycleTopologyDraftDiagnostic, error) {
	var zero LifecycleTopologyDraftDiagnostic
	if s == nil || !canonicalDraftID(operationID) || !canonicalDraftID(draftID) {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleTopologyDiagnosticKey(operationID, draftID))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleTopologyDiagnosticProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.fleet-lifecycle-topology-draft-diagnostic/v1" || v.OperationID != operationID || v.DraftID != draftID || v.TargetID != stagingDraftTarget() || !validTopologyDiagnosticCode(v.Code) || !validLifecycleDispatcher(v.ReportedBy) || v.RecordedAt.IsZero() || v.AuthorizesPlan || v.AuthorizesApply || v.ReleasesFence {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	req, err := s.ReadLifecycleTopologyDraftRequest(ctx, operationID, draftID)
	if err != nil {
		return zero, err
	}
	if req.TargetID != v.TargetID || v.RecordedAt.Before(req.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}
func (s *V3OperationStore) RecordLifecycleTopologyDraftDiagnostic(ctx context.Context, operationID, draftID, actor, code string) (LifecycleTopologyDraftDiagnostic, error) {
	var zero LifecycleTopologyDraftDiagnostic
	if s == nil || !canonicalDraftID(operationID) || !canonicalDraftID(draftID) || !validLifecycleDispatcher(actor) || !validTopologyDiagnosticCode(code) {
		return zero, operator.ErrInvalid
	}
	requestKey, reportKey, diagnosticKey := s.lifecycleTopologyRequestKey(operationID, draftID), s.lifecycleTopologyDraftKey(operationID, draftID), s.lifecycleTopologyDiagnosticKey(operationID, draftID)
	result, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(reportKey), clientv3.OpGet(diagnosticKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(result.Responses) != 3 || len(result.Responses[0].GetResponseRange().Kvs) != 1 || len(result.Responses[1].GetResponseRange().Kvs) != 0 || len(result.Responses[2].GetResponseRange().Kvs) > 1 {
		return zero, ErrLifecycleIntentConflict
	}
	req, err := s.ReadLifecycleTopologyDraftRequest(ctx, operationID, draftID)
	if err != nil {
		return zero, err
	}
	prior, err := s.ReadLifecycleTopologyDraftDiagnostic(ctx, operationID, draftID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	if err == nil && prior.Code == code && prior.ReportedBy == actor {
		return prior, nil
	}
	value := LifecycleTopologyDraftDiagnostic{SchemaVersion: "norn.fleet-lifecycle-topology-draft-diagnostic/v1", OperationID: operationID, DraftID: draftID, TargetID: req.TargetID, Code: code, ReportedBy: actor, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if value.RecordedAt.Before(req.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	encoded, err := json.Marshal(lifecycleTopologyDiagnosticProof{Material: value, Signature: sig})
	if err != nil {
		return zero, err
	}
	diagnosticRows := result.Responses[2].GetResponseRange().Kvs
	compare := clientv3.Compare(clientv3.CreateRevision(diagnosticKey), "=", 0)
	if len(diagnosticRows) == 1 {
		compare = clientv3.Compare(clientv3.ModRevision(diagnosticKey), "=", diagnosticRows[0].ModRevision)
	}
	tx, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(requestKey), "=", result.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(reportKey), "=", 0), compare).Then(clientv3.OpPut(diagnosticKey, string(encoded))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return value, nil
}
