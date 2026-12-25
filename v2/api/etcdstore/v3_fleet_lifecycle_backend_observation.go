package etcdstore

// A backend observation is historical verifier evidence, never a grant to
// apply or release. It reports the independently read completion row while
// the PostgreSQL writer fence was still held.
import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalBackendEvidence struct {
	BindingSHA256          string    `json:"bindingSha256"`
	TerminalEvidenceSHA256 string    `json:"terminalEvidenceSha256"`
	WriterGeneration       int64     `json:"writerGeneration"`
	WriterHolder           string    `json:"writerHolder"`
	JournalCompletedAt     time.Time `json:"journalCompletedAt"`
	BackendFenceHeld       bool      `json:"backendFenceHeld"`
}
type ExternalRemovalBackendObservation struct {
	SchemaVersion   string                         `json:"schemaVersion"`
	OperationID     string                         `json:"operationId"`
	TargetID        string                         `json:"targetId"`
	FenceGeneration int64                          `json:"fenceGeneration"`
	AuthorityEpoch  int64                          `json:"authorityEpoch"`
	PlanDigest      string                         `json:"planDigest"`
	Evidence        ExternalRemovalBackendEvidence `json:"evidence"`
	RecordedAt      time.Time                      `json:"recordedAt"`
	ReleasesFence   bool                           `json:"releasesFence"`
	AuthorizesApply bool                           `json:"authorizesApply"`
}
type externalRemovalBackendProof struct {
	Material  ExternalRemovalBackendObservation `json:"material"`
	Signature store.AcceptanceSignature         `json:"signature"`
}

func (s *V3OperationStore) externalRemovalBackendKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-backend/" + id
}

func (s *V3OperationStore) RecordExternalRemovalBackend(ctx context.Context, id string, e ExternalRemovalBackendEvidence) (ExternalRemovalBackendObservation, error) {
	var zero ExternalRemovalBackendObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(e.WriterHolder) != nil || e.WriterGeneration < 1 ||
		!lifecycleSHA.MatchString(e.BindingSHA256) || !lifecycleSHA.MatchString(e.TerminalEvidenceSHA256) ||
		e.JournalCompletedAt.IsZero() || e.JournalCompletedAt.After(now.Add(5*time.Minute)) || !e.BackendFenceHeld {
		return zero, operator.ErrInvalid
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id),
		s.lifecycleEffectStartKey(id), s.externalRemovalTerminalKey(id), s.externalRemovalAdmissionKey(id)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	first, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(first.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for _, row := range first.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	terminal, err := s.ReadExternalRemovalTerminal(ctx, id)
	if err != nil {
		return zero, err
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	admission, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil {
		return zero, err
	}
	if terminal.OperationID != id || terminal.TargetID != reservation.TargetID || terminal.PlanDigest != reservation.PlanDigest ||
		terminal.FenceGeneration != reservation.FenceGeneration || terminal.AuthorityEpoch != reservation.AuthorityEpoch ||
		terminal.Evidence.BindingSHA256 != e.BindingSHA256 || terminal.Evidence.TerminalEvidenceSHA256 != e.TerminalEvidenceSHA256 ||
		admission.OperationID != id || admission.TargetID != reservation.TargetID || admission.PlanDigest != reservation.PlanDigest ||
		admission.FenceGeneration != reservation.FenceGeneration || admission.AuthorityEpoch != reservation.AuthorityEpoch ||
		admission.Evidence.BindingSHA256 != e.BindingSHA256 || admission.Evidence.WriterGeneration != e.WriterGeneration ||
		admission.Evidence.WriterHolder != e.WriterHolder || e.JournalCompletedAt.Before(admission.Evidence.JournalAdmittedAt) ||
		admission.AuthorizesApply || admission.ReleasesFence ||
		now.Before(terminal.RecordedAt) || terminal.ProtectedDestroyPerformed {
		return zero, ErrLifecycleReservationConflict
	}
	extra := []string{s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID)}
	ops = ops[:0]
	for _, key := range extra {
		ops = append(ops, clientv3.OpGet(key))
	}
	second, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(second.Responses) != len(extra) {
		return zero, ErrLifecycleReservationConflict
	}
	for _, row := range second.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	checked, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checked != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	observation := ExternalRemovalBackendObservation{SchemaVersion: "norn.external-removal-backend-observation/v1",
		OperationID: id, TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch,
		PlanDigest: reservation.PlanDigest, Evidence: e, RecordedAt: now, ReleasesFence: false, AuthorizesApply: false}
	raw, err := json.Marshal(observation)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalBackendProof{Material: observation, Signature: signature})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+len(extra)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", first.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	for i, key := range extra {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", second.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalBackendKey(id)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalBackendKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return observation, nil
}

// ReadExternalRemovalBackend verifies historical evidence; its fence status
// is the verifier's observation at that time and is not a live status.
func (s *V3OperationStore) ReadExternalRemovalBackend(ctx context.Context, id string) (ExternalRemovalBackendObservation, error) {
	var zero ExternalRemovalBackendObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalBackendKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof externalRemovalBackendProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-backend-observation/v1" ||
		proof.Material.OperationID != id || proof.Material.RecordedAt.IsZero() || proof.Material.ReleasesFence || proof.Material.AuthorizesApply {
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
