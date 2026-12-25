package etcdstore

// Release preflight receipts are historical, non-authorizing observations.
// They cannot release either fence and are not proof of current isolation.
import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalReleasePreflightEvidence struct {
	AttemptID               string    `json:"attemptId"`
	BindingSHA256           string    `json:"bindingSha256"`
	TerminalEvidenceSHA256  string    `json:"terminalEvidenceSha256"`
	PreflightSHA256         string    `json:"preflightSha256"`
	WriterKeySHA256         string    `json:"writerKeySha256"`
	WriterGeneration        int64     `json:"writerGeneration"`
	WriterHolder            string    `json:"writerHolder"`
	VisibleWritableKeyCount *int      `json:"visibleWritableKeyCount,omitempty"`
	WriterCensusSHA256      string    `json:"writerCensusSha256,omitempty"`
	ObservedAt              time.Time `json:"observedAt"`
	ExecutorIsolated        bool      `json:"executorIsolated"`
	WriterKeyAbsent         bool      `json:"writerKeyAbsent"`
	NativeLockAbsent        bool      `json:"nativeLockAbsent"`
	BackendFenceHeld        bool      `json:"backendFenceHeld"`
	TargetFenceHeld         bool      `json:"targetFenceHeld"`
}
type ExternalRemovalReleasePreflight struct {
	SchemaVersion      string                                  `json:"schemaVersion"`
	OperationID        string                                  `json:"operationId"`
	TargetID           string                                  `json:"targetId"`
	FenceGeneration    int64                                   `json:"fenceGeneration"`
	AuthorityEpoch     int64                                   `json:"authorityEpoch"`
	PlanDigest         string                                  `json:"planDigest"`
	Evidence           ExternalRemovalReleasePreflightEvidence `json:"evidence"`
	RecordedAt         time.Time                               `json:"recordedAt"`
	AuthorizesRelease  bool                                    `json:"authorizesRelease"`
	AuthorizesApply    bool                                    `json:"authorizesApply"`
	CredentialsRevoked bool                                    `json:"credentialsRevoked"`
}
type externalRemovalReleasePreflightProof struct {
	Material  ExternalRemovalReleasePreflight `json:"material"`
	Signature store.AcceptanceSignature       `json:"signature"`
}

func (s *V3OperationStore) externalRemovalReleasePreflightKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-release-preflight/" + id
}
func (s *V3OperationStore) externalRemovalReleasePreflightAttemptKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-release-preflight-attempts/" + id + "/" + attempt
}

// RecordExternalRemovalReleasePreflight binds the independent inspector's
// observation to the signed backend, admission and live target reservation.
// Immutable attempt history and the latest receipt are updated in one CAS.
func (s *V3OperationStore) RecordExternalRemovalReleasePreflight(ctx context.Context, id, inspector string, e ExternalRemovalReleasePreflightEvidence) (ExternalRemovalReleasePreflight, error) {
	var zero ExternalRemovalReleasePreflight
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || !validLifecycleDispatcher(inspector) || uuid.Validate(id) != nil || uuid.Validate(e.AttemptID) != nil || uuid.Validate(e.WriterHolder) != nil || e.WriterGeneration < 1 ||
		!lifecycleSHA.MatchString(e.BindingSHA256) || !lifecycleSHA.MatchString(e.TerminalEvidenceSHA256) || !lifecycleSHA.MatchString(e.PreflightSHA256) || !lifecycleSHA.MatchString(e.WriterKeySHA256) ||
		e.ObservedAt.IsZero() || e.ObservedAt.Before(now.Add(-2*time.Minute)) || e.ObservedAt.After(now.Add(30*time.Second)) ||
		!e.ExecutorIsolated || !e.WriterKeyAbsent || !e.NativeLockAbsent || !e.BackendFenceHeld || !e.TargetFenceHeld ||
		(e.VisibleWritableKeyCount == nil && e.WriterCensusSHA256 != "") || (e.VisibleWritableKeyCount != nil && (*e.VisibleWritableKeyCount < 0 || *e.VisibleWritableKeyCount > 20000 || !lifecycleSHA.MatchString(e.WriterCensusSHA256))) {
		return zero, operator.ErrInvalid
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id), s.lifecycleEffectStartKey(id),
		s.externalRemovalTerminalKey(id), s.externalRemovalAdmissionKey(id), s.externalRemovalBackendKey(id), s.externalRemovalApprovalRequestKey(id),
		s.inspectionCurrentKey(id), s.inspectionRequestKey(id, e.AttemptID), s.inspectionClaimKey(id, e.AttemptID)}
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
	inspection, err := s.ReadExternalRemovalInspection(ctx, id)
	if err != nil {
		return zero, err
	}
	if inspection.Status != "inspection_unconfirmed" || inspection.Request.AttemptID != e.AttemptID || inspection.Request.WriterGeneration != e.WriterGeneration || inspection.Claim == nil || inspection.Claim.ClaimedBy != inspector || e.ObservedAt.Before(inspection.Claim.ClaimedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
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
	admission, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil {
		return zero, err
	}
	request, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	if backend.OperationID != id || backend.TargetID != reservation.TargetID || backend.PlanDigest != reservation.PlanDigest ||
		backend.FenceGeneration != reservation.FenceGeneration || backend.AuthorityEpoch != reservation.AuthorityEpoch || backend.Evidence.BindingSHA256 != e.BindingSHA256 ||
		backend.Evidence.TerminalEvidenceSHA256 != e.TerminalEvidenceSHA256 || backend.Evidence.WriterGeneration != e.WriterGeneration || backend.Evidence.WriterHolder != e.WriterHolder ||
		!backend.Evidence.BackendFenceHeld || backend.ReleasesFence || backend.AuthorizesApply || e.ObservedAt.Before(backend.RecordedAt) ||
		terminal.Evidence.BindingSHA256 != e.BindingSHA256 || terminal.Evidence.TerminalEvidenceSHA256 != e.TerminalEvidenceSHA256 ||
		admission.Evidence.BindingSHA256 != e.BindingSHA256 || admission.Evidence.WriterGeneration != e.WriterGeneration || admission.Evidence.WriterHolder != e.WriterHolder ||
		request.Binding.SpacesWriterKeySHA256 != e.WriterKeySHA256 {
		return zero, ErrLifecycleReservationConflict
	}
	extra := []string{s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID), s.externalRemovalReleasePreflightKey(id)}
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
	for i, row := range second.Responses {
		if i < 3 && len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	checked, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checked != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	if prior, readErr := s.ReadExternalRemovalReleasePreflight(ctx, id); readErr == nil {
		if !e.ObservedAt.After(prior.Evidence.ObservedAt) {
			return zero, ErrLifecycleReservationConflict
		}
	} else if readErr != ErrNotFound {
		return zero, readErr
	}
	receipt := ExternalRemovalReleasePreflight{SchemaVersion: "norn.external-removal-release-preflight-observation/v1", OperationID: id,
		TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch, PlanDigest: reservation.PlanDigest,
		Evidence: e, RecordedAt: now}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalReleasePreflightProof{Material: receipt, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+len(extra)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", first.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	for i, key := range extra {
		rows := second.Responses[i].GetResponseRange().Kvs
		if len(rows) == 0 {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else if len(rows) == 1 {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows[0].ModRevision))
		} else {
			return zero, ErrLifecycleReservationConflict
		}
	}
	attemptKey := s.externalRemovalReleasePreflightAttemptKey(id, e.AttemptID)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(attemptKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.inspectionFailureKey(id, e.AttemptID)), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(attemptKey, string(proof)), clientv3.OpPut(s.externalRemovalReleasePreflightKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return receipt, nil
}

// ReadExternalRemovalReleasePreflight verifies the latest historical receipt.
func (s *V3OperationStore) ReadExternalRemovalReleasePreflight(ctx context.Context, id string) (ExternalRemovalReleasePreflight, error) {
	var zero ExternalRemovalReleasePreflight
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	return s.readExternalRemovalReleasePreflightKey(ctx, id, s.externalRemovalReleasePreflightKey(id), "")
}

// ReadExternalRemovalReleasePreflightAttempt resolves an ambiguous publication
// against the immutable attempt, even after a newer observation is recorded.
func (s *V3OperationStore) ReadExternalRemovalReleasePreflightAttempt(ctx context.Context, id, attempt string) (ExternalRemovalReleasePreflight, error) {
	var zero ExternalRemovalReleasePreflight
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil {
		return zero, operator.ErrInvalid
	}
	return s.readExternalRemovalReleasePreflightKey(ctx, id, s.externalRemovalReleasePreflightAttemptKey(id, attempt), attempt)
}
func (s *V3OperationStore) readExternalRemovalReleasePreflightKey(ctx context.Context, id, key, attempt string) (ExternalRemovalReleasePreflight, error) {
	var zero ExternalRemovalReleasePreflight
	rows, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof externalRemovalReleasePreflightProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-release-preflight-observation/v1" ||
		proof.Material.OperationID != id || (attempt != "" && proof.Material.Evidence.AttemptID != attempt) || proof.Material.RecordedAt.IsZero() || proof.Material.AuthorizesRelease || proof.Material.AuthorizesApply || proof.Material.CredentialsRevoked {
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
