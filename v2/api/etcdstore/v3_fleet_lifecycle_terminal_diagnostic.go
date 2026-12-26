package etcdstore

// Historical bounded diagnostics never establish a terminal result or release a fence.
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

type LifecycleTerminalDiagnostic struct {
	SchemaVersion    string    `json:"schemaVersion"`
	OperationID      string    `json:"operationId"`
	TargetID         string    `json:"targetId"`
	AttemptID        string    `json:"attemptId"`
	BindingSHA256    string    `json:"bindingSha256"`
	WriterGeneration int64     `json:"writerGeneration"`
	Code             string    `json:"code"`
	ReportedBy       string    `json:"reportedBy"`
	RecordedAt       time.Time `json:"recordedAt"`
	ReleasesFence    bool      `json:"releasesFence"`
	AuthorizesApply  bool      `json:"authorizesApply"`
}
type lifecycleTerminalDiagnosticProof struct {
	Material  LifecycleTerminalDiagnostic `json:"material"`
	Signature store.AcceptanceSignature   `json:"signature"`
}

func (s *V3OperationStore) lifecycleTerminalDiagnosticKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/terminal-diagnostics/" + id
}
func (s *V3OperationStore) ReadLifecycleTerminalDiagnostic(ctx context.Context, id string) (LifecycleTerminalDiagnostic, error) {
	var zero LifecycleTerminalDiagnostic
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleTerminalDiagnosticKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleTerminalDiagnosticProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.fleet-lifecycle-terminal-diagnostic/v1" || v.OperationID != id || !lifecycleTargetID.MatchString(v.TargetID) || uuid.Validate(v.AttemptID) != nil || !lifecycleSHA.MatchString(v.BindingSHA256) || v.WriterGeneration < 1 || v.Code != "verification_unconfirmed" || !validLifecycleDispatcher(v.ReportedBy) || v.RecordedAt.IsZero() || v.ReleasesFence || v.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	report, err := s.ReadLifecycleExecutionReturned(ctx, id)
	if err != nil {
		return zero, err
	}
	if v.TargetID != report.TargetID || v.AttemptID != report.AttemptID || v.BindingSHA256 != report.BindingSHA256 || v.WriterGeneration != report.WriterGeneration || v.RecordedAt.Before(report.RecordedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}
func (s *V3OperationStore) RecordLifecycleTerminalDiagnostic(ctx context.Context, id, actor string) (LifecycleTerminalDiagnostic, error) {
	var zero LifecycleTerminalDiagnostic
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, operator.ErrInvalid
	}
	report, err := s.ReadLifecycleExecutionReturned(ctx, id)
	if err != nil {
		return zero, err
	}
	keys := []string{s.lifecycleExecutionReturnedKey(id), s.reviewedLifecycleTerminalKey(id), s.lifecycleTerminalDiagnosticKey(id)}
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(keys[0]), clientv3.OpGet(keys[1]), clientv3.OpGet(keys[2])).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 3 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 0 || len(rows.Responses[2].GetResponseRange().Kvs) > 1 {
		return zero, ErrLifecycleIntentConflict
	}
	checked, err := s.ReadLifecycleExecutionReturned(ctx, id)
	if err != nil || checked != report {
		return zero, ErrLifecycleIntentConflict
	}
	prior, err := s.ReadLifecycleTerminalDiagnostic(ctx, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err == nil && prior.ReportedBy == actor && now.Sub(prior.RecordedAt) < time.Minute {
		return prior, nil
	}
	if now.Before(report.RecordedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	v := LifecycleTerminalDiagnostic{SchemaVersion: "norn.fleet-lifecycle-terminal-diagnostic/v1", OperationID: id, TargetID: report.TargetID, AttemptID: report.AttemptID, BindingSHA256: report.BindingSHA256, WriterGeneration: report.WriterGeneration, Code: "verification_unconfirmed", ReportedBy: actor, RecordedAt: now}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleTerminalDiagnosticProof{Material: v, Signature: sig})
	if err != nil {
		return zero, err
	}
	cmps := []clientv3.Cmp{clientv3.Compare(clientv3.ModRevision(keys[0]), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(keys[1]), "=", 0)}
	old := rows.Responses[2].GetResponseRange().Kvs
	if len(old) == 0 {
		cmps = append(cmps, clientv3.Compare(clientv3.CreateRevision(keys[2]), "=", 0))
	} else {
		cmps = append(cmps, clientv3.Compare(clientv3.ModRevision(keys[2]), "=", old[0].ModRevision))
	}
	tx, err := s.kv.Txn(ctx).If(cmps...).Then(clientv3.OpPut(keys[2], string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}
