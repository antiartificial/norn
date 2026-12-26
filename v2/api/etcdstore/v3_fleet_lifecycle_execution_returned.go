package etcdstore

// A controller-reported return is historical, non-terminal evidence.
import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleExecutionReturned struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	TargetID          string    `json:"targetId"`
	AttemptID         string    `json:"attemptId"`
	PlanDigest        string    `json:"planDigest"`
	BindingSHA256     string    `json:"bindingSha256"`
	WriterGeneration  int64     `json:"writerGeneration"`
	ReportedBy        string    `json:"reportedBy"`
	RecordedAt        time.Time `json:"recordedAt"`
	ScopeVerified     bool      `json:"scopeVerified"`
	WorkloadReadiness string    `json:"workloadReadiness"`
	ReleasesFence     bool      `json:"releasesFence"`
	AuthorizesApply   bool      `json:"authorizesApply"`
}
type lifecycleExecutionReturnedProof struct {
	Material  LifecycleExecutionReturned `json:"material"`
	Signature store.AcceptanceSignature  `json:"signature"`
}

func (s *V3OperationStore) lifecycleExecutionReturnedKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/execution-returned/" + id
}
func (s *V3OperationStore) ReadLifecycleExecutionReturned(ctx context.Context, id string) (LifecycleExecutionReturned, error) {
	var zero LifecycleExecutionReturned
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleExecutionReturnedKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleExecutionReturnedProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.fleet-lifecycle-execution-returned/v1" || v.OperationID != id || !lifecycleTargetID.MatchString(v.TargetID) || uuid.Validate(v.AttemptID) != nil || !lifecycleSHA.MatchString(v.PlanDigest) || !lifecycleSHA.MatchString(v.BindingSHA256) || v.WriterGeneration < 1 || !validLifecycleDispatcher(v.ReportedBy) || v.RecordedAt.IsZero() || v.ScopeVerified || v.WorkloadReadiness != "not_checked" || v.ReleasesFence || v.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	dispatch, err := s.ReadLifecycleExecutionDispatch(ctx, id)
	if err != nil {
		return zero, err
	}
	start, err := s.ReadReviewedLifecycleEffectStart(ctx, id)
	if err != nil {
		return zero, err
	}
	if v.TargetID != dispatch.TargetID || v.AttemptID != dispatch.AttemptID || v.PlanDigest != dispatch.PlanDigest || v.BindingSHA256 != dispatch.BindingSHA256 || v.WriterGeneration != dispatch.WriterGeneration || v.ReportedBy != dispatch.RecordedBy || v.RecordedAt.Before(dispatch.RecordedAt) || start.TargetID != v.TargetID || start.PlanDigest != v.PlanDigest || start.BindingSHA256 != v.BindingSHA256 || v.RecordedAt.Before(start.RecordedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}
func (s *V3OperationStore) RecordLifecycleExecutionReturned(ctx context.Context, id, actor string) (LifecycleExecutionReturned, error) {
	var zero LifecycleExecutionReturned
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, operator.ErrInvalid
	}
	dispatch, err := s.ReadLifecycleExecutionDispatch(ctx, id)
	if err != nil {
		return zero, err
	}
	start, err := s.ReadReviewedLifecycleEffectStart(ctx, id)
	if err != nil {
		return zero, err
	}
	if dispatch.RecordedBy != actor || start.TargetID != dispatch.TargetID || start.PlanDigest != dispatch.PlanDigest || start.BindingSHA256 != dispatch.BindingSHA256 {
		return zero, ErrLifecycleIntentConflict
	}
	keys := []string{s.lifecycleExecutionDispatchKey(id), s.reviewedLifecycleEffectStartKey(id), s.lifecycleExecutionReturnedKey(id)}
	snap, err := s.kv.Txn(ctx).Then(clientv3.OpGet(keys[0]), clientv3.OpGet(keys[1]), clientv3.OpGet(keys[2])).Commit()
	if err != nil {
		return zero, err
	}
	if len(snap.Responses) != 3 || len(snap.Responses[0].GetResponseRange().Kvs) != 1 || len(snap.Responses[1].GetResponseRange().Kvs) != 1 || len(snap.Responses[2].GetResponseRange().Kvs) != 0 {
		return zero, ErrLifecycleIntentConflict
	}
	d, err := s.ReadLifecycleExecutionDispatch(ctx, id)
	if err != nil || d != dispatch {
		return zero, ErrLifecycleIntentConflict
	}
	st, err := s.ReadReviewedLifecycleEffectStart(ctx, id)
	if err != nil || st != start {
		return zero, ErrLifecycleIntentConflict
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if now.Before(dispatch.RecordedAt) || now.Before(start.RecordedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	v := LifecycleExecutionReturned{SchemaVersion: "norn.fleet-lifecycle-execution-returned/v1", OperationID: id, TargetID: dispatch.TargetID, AttemptID: dispatch.AttemptID, PlanDigest: dispatch.PlanDigest, BindingSHA256: dispatch.BindingSHA256, WriterGeneration: dispatch.WriterGeneration, ReportedBy: actor, RecordedAt: now, WorkloadReadiness: "not_checked"}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleExecutionReturnedProof{Material: v, Signature: sig})
	if err != nil {
		return zero, err
	}
	tx, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(keys[0]), "=", snap.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(keys[1]), "=", snap.Responses[1].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(keys[2]), "=", 0)).Then(clientv3.OpPut(keys[2], string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}
