package etcdstore

// A handoff observation records an inspector's historical read of a durable
// backend intent. It cannot release a fence, establish current containment,
// or authorize an effect. The inspector must independently read the journal.

import (
	"context"
	"encoding/json"
	"reflect"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalHandoffEvidence struct {
	InspectionAttemptID    string    `json:"inspectionAttemptId"`
	HandoffAttemptID       string    `json:"handoffAttemptId"`
	HandoffIntentSHA256    string    `json:"handoffIntentSha256"`
	BindingSHA256          string    `json:"bindingSha256"`
	TerminalEvidenceSHA256 string    `json:"terminalEvidenceSha256"`
	PostStateSHA256        string    `json:"postStateSha256"`
	PostBackendVersionID   string    `json:"postBackendVersionId"`
	WriterGeneration       int64     `json:"writerGeneration"`
	WriterHolder           string    `json:"writerHolder"`
	ObservedAt             time.Time `json:"observedAt"`
	BackendFenceHeld       bool      `json:"backendFenceHeld"`
}

type ExternalRemovalHandoffObservation struct {
	SchemaVersion     string                         `json:"schemaVersion"`
	OperationID       string                         `json:"operationId"`
	TargetID          string                         `json:"targetId"`
	FenceGeneration   int64                          `json:"fenceGeneration"`
	AuthorityEpoch    int64                          `json:"authorityEpoch"`
	PlanDigest        string                         `json:"planDigest"`
	Evidence          ExternalRemovalHandoffEvidence `json:"evidence"`
	ReportedBy        string                         `json:"reportedBy"`
	RecordedAt        time.Time                      `json:"recordedAt"`
	AuthorizesRelease bool                           `json:"authorizesRelease"`
	AuthorizesApply   bool                           `json:"authorizesApply"`
}

type externalRemovalHandoffObservationProof struct {
	Material  ExternalRemovalHandoffObservation `json:"material"`
	Signature store.AcceptanceSignature         `json:"signature"`
}

func (s *V3OperationStore) externalRemovalHandoffObservationKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-handoff-observation/" + id
}

// RecordExternalRemovalHandoffObservation is an immutable, signed historical
// record. Only a separately authenticated inspector should call it after
// independently reopening the exact backend intent and held journal.
func (s *V3OperationStore) RecordExternalRemovalHandoffObservation(ctx context.Context, id, inspector string, e ExternalRemovalHandoffEvidence) (ExternalRemovalHandoffObservation, error) {
	var zero ExternalRemovalHandoffObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(e.InspectionAttemptID) != nil ||
		uuid.Validate(e.HandoffAttemptID) != nil || uuid.Validate(e.WriterHolder) != nil || !validLifecycleDispatcher(inspector) ||
		e.WriterGeneration < 1 || !lifecycleSHA.MatchString(e.HandoffIntentSHA256) || !lifecycleSHA.MatchString(e.BindingSHA256) ||
		!lifecycleSHA.MatchString(e.TerminalEvidenceSHA256) || !lifecycleSHA.MatchString(e.PostStateSHA256) ||
		e.PostBackendVersionID == "" || len(e.PostBackendVersionID) > 1024 || !e.BackendFenceHeld || e.ObservedAt.IsZero() ||
		e.ObservedAt.Before(now.Add(-2*time.Minute)) || e.ObservedAt.After(now.Add(30*time.Second)) {
		return zero, operator.ErrInvalid
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id), s.lifecycleEffectStartKey(id),
		s.externalRemovalTerminalKey(id), s.externalRemovalAdmissionKey(id), s.externalRemovalBackendKey(id),
		s.externalRemovalReleasePreflightKey(id), s.externalRemovalReleasePreflightAttemptKey(id, e.InspectionAttemptID),
		s.inspectionCurrentKey(id), s.inspectionRequestKey(id, e.InspectionAttemptID), s.inspectionClaimKey(id, e.InspectionAttemptID),
		s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for _, response := range snapshot.Responses {
		if len(response.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	inspection, err := s.ReadExternalRemovalInspection(ctx, id)
	if err != nil {
		return zero, err
	}
	preflight, err := s.ReadExternalRemovalReleasePreflight(ctx, id)
	if err != nil {
		return zero, err
	}
	attemptPreflight, err := s.ReadExternalRemovalReleasePreflightAttempt(ctx, id, e.InspectionAttemptID)
	if err != nil {
		return zero, err
	}
	backend, err := s.ReadExternalRemovalBackend(ctx, id)
	if err != nil {
		return zero, err
	}
	terminal, err := s.ReadExternalRemovalTerminal(ctx, id)
	if err != nil {
		return zero, err
	}
	checked, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checked != reservation || inspection.Status != "observed" || inspection.Claim == nil ||
		inspection.Request.AttemptID != e.InspectionAttemptID || inspection.Claim.ClaimedBy != inspector ||
		preflight.Evidence.AttemptID != e.InspectionAttemptID || !reflect.DeepEqual(preflight, attemptPreflight) || preflight.AuthorizesRelease || preflight.AuthorizesApply ||
		preflight.Evidence.BindingSHA256 != e.BindingSHA256 || preflight.Evidence.TerminalEvidenceSHA256 != e.TerminalEvidenceSHA256 ||
		preflight.Evidence.WriterGeneration != e.WriterGeneration || preflight.Evidence.WriterHolder != e.WriterHolder ||
		backend.Evidence.BindingSHA256 != e.BindingSHA256 || backend.Evidence.TerminalEvidenceSHA256 != e.TerminalEvidenceSHA256 ||
		backend.Evidence.WriterGeneration != e.WriterGeneration || backend.Evidence.WriterHolder != e.WriterHolder ||
		!backend.Evidence.BackendFenceHeld || backend.ReleasesFence || backend.AuthorizesApply ||
		terminal.Evidence.BindingSHA256 != e.BindingSHA256 || terminal.Evidence.TerminalEvidenceSHA256 != e.TerminalEvidenceSHA256 ||
		terminal.Evidence.PostStateSHA256 != e.PostStateSHA256 || terminal.Evidence.PostBackendVersionID != e.PostBackendVersionID ||
		e.ObservedAt.Before(preflight.RecordedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	observation := ExternalRemovalHandoffObservation{SchemaVersion: "norn.external-removal-handoff-observation/v1", OperationID: id,
		TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch,
		PlanDigest: reservation.PlanDigest, Evidence: e, ReportedBy: inspector, RecordedAt: now}
	raw, err := json.Marshal(observation)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalHandoffObservationProof{Material: observation, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalHandoffObservationKey(id)), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(s.inspectionFailureKey(id, e.InspectionAttemptID)), "=", 0))
	committed, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalHandoffObservationKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !committed.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return observation, nil
}

// ReadExternalRemovalHandoffObservation resolves a lost response by reading
// the signed historical record; it does not establish either current fence.
func (s *V3OperationStore) ReadExternalRemovalHandoffObservation(ctx context.Context, id string) (ExternalRemovalHandoffObservation, error) {
	var zero ExternalRemovalHandoffObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalHandoffObservationKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var proof externalRemovalHandoffObservationProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-handoff-observation/v1" ||
		proof.Material.OperationID != id || proof.Material.RecordedAt.IsZero() || proof.Material.AuthorizesRelease || proof.Material.AuthorizesApply {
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
