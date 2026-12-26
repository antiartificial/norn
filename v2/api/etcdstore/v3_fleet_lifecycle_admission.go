package etcdstore

// Admission observations are signed historical evidence. They do not assert
// current PostgreSQL fence ownership or authorize any effect.
import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalAdmissionEvidence struct {
	BindingSHA256              string    `json:"bindingSha256"`
	OwnerApprovalSHA256        string    `json:"ownerApprovalSha256"`
	PreAdmissionEvidenceSHA256 string    `json:"preAdmissionEvidenceSha256"`
	WriterGeneration           int64     `json:"writerGeneration"`
	WriterHolder               string    `json:"writerHolder"`
	JournalAdmittedAt          time.Time `json:"journalAdmittedAt"`
	JournalExpiresAt           time.Time `json:"journalExpiresAt"`
	ObservedAt                 time.Time `json:"observedAt"`
	BackendFenceHeld           bool      `json:"backendFenceHeld"`
}
type ExternalRemovalAdmissionObservation struct {
	SchemaVersion   string                           `json:"schemaVersion"`
	OperationID     string                           `json:"operationId"`
	TargetID        string                           `json:"targetId"`
	FenceGeneration int64                            `json:"fenceGeneration"`
	AuthorityEpoch  int64                            `json:"authorityEpoch"`
	PlanDigest      string                           `json:"planDigest"`
	Evidence        ExternalRemovalAdmissionEvidence `json:"evidence"`
	RecordedAt      time.Time                        `json:"recordedAt"`
	AuthorizesApply bool                             `json:"authorizesApply"`
	ReleasesFence   bool                             `json:"releasesFence"`
}
type externalRemovalAdmissionProof struct {
	Material  ExternalRemovalAdmissionObservation `json:"material"`
	Signature store.AcceptanceSignature           `json:"signature"`
}

func (s *V3OperationStore) externalRemovalAdmissionKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-admission/" + id
}

func (s *V3OperationStore) RecordExternalRemovalAdmission(ctx context.Context, id string, e ExternalRemovalAdmissionEvidence) (ExternalRemovalAdmissionObservation, error) {
	var zero ExternalRemovalAdmissionObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(e.WriterHolder) != nil || e.WriterGeneration < 1 || e.WriterGeneration > 9007199254740991 ||
		!lifecycleSHA.MatchString(e.BindingSHA256) || !lifecycleSHA.MatchString(e.OwnerApprovalSHA256) || !lifecycleSHA.MatchString(e.PreAdmissionEvidenceSHA256) ||
		e.JournalAdmittedAt.IsZero() || e.JournalExpiresAt.IsZero() || e.ObservedAt.IsZero() ||
		e.JournalAdmittedAt.After(e.ObservedAt.Add(5*time.Second)) || e.ObservedAt.After(now.Add(5*time.Minute)) ||
		!e.JournalExpiresAt.After(e.JournalAdmittedAt) || e.JournalExpiresAt.After(e.JournalAdmittedAt.Add(15*time.Minute)) {
		return zero, operator.ErrInvalid
	}
	request, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil || !lifecycleSHA.MatchString(request.Binding.SpacesWriterKeySHA256) || !lifecycleSHA.MatchString(request.Binding.SourceManifestSHA256) {
		return zero, ErrLifecycleReservationConflict
	}
	bindingSHA, err := request.Binding.canonicalDigest(e.OwnerApprovalSHA256)
	if err != nil || bindingSHA != e.BindingSHA256 {
		return zero, ErrLifecycleReservationConflict
	}
	r, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	if r.TargetID != request.Binding.TargetID || r.FenceGeneration != request.Binding.TargetFenceGeneration || r.AuthorityEpoch != request.Binding.AuthorityEpoch {
		return zero, ErrLifecycleReservationConflict
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id), s.externalRemovalApprovalRequestKey(id),
		s.fleetTargetFenceKey(r.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(r.TargetID)}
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
	// Re-read after the revision snapshot; transaction comparisons make any
	// concurrent change after this check fail the write.
	checked, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checked != r {
		return zero, ErrLifecycleReservationConflict
	}
	current, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil || current != request {
		return zero, ErrLifecycleReservationConflict
	}
	e.JournalAdmittedAt = e.JournalAdmittedAt.UTC()
	e.JournalExpiresAt = e.JournalExpiresAt.UTC()
	e.ObservedAt = e.ObservedAt.UTC()
	result := ExternalRemovalAdmissionObservation{SchemaVersion: "norn.external-removal-admission-observation/v1", OperationID: id, TargetID: r.TargetID,
		FenceGeneration: r.FenceGeneration, AuthorityEpoch: r.AuthorityEpoch, PlanDigest: r.PlanDigest, Evidence: e, RecordedAt: now}
	raw, err := json.Marshal(result)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalAdmissionProof{Material: result, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalAdmissionKey(id)), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalAdmissionKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return result, nil
}

func (s *V3OperationStore) ReadExternalRemovalAdmission(ctx context.Context, id string) (ExternalRemovalAdmissionObservation, error) {
	var zero ExternalRemovalAdmissionObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalAdmissionKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof externalRemovalAdmissionProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-admission-observation/v1" ||
		proof.Material.OperationID != id || proof.Material.RecordedAt.IsZero() || proof.Material.AuthorizesApply || proof.Material.ReleasesFence {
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
