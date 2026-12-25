package etcdstore

// The independent verifier records a short-lived approval observation before
// the start marker. It is not an apply grant; the separate backend journal and
// protected executor retain their own admission checks.
import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalApprovalEvidence struct {
	Plan                  operator.Plan `json:"plan"`
	BindingSHA256         string        `json:"bindingSha256"`
	ApprovalBindingSHA256 string        `json:"approvalBindingSha256"`
	OwnerApprovalSHA256   string        `json:"ownerApprovalSha256"`
	GitHubReviewSHA256    string        `json:"githubReviewSha256"`
	GitHubRunID           int64         `json:"githubRunId"`
	PreflightSHA256       string        `json:"preflightSha256"`
	ExpiresAt             time.Time     `json:"expiresAt"`
}
type ExternalRemovalApprovalObservation struct {
	SchemaVersion   string                          `json:"schemaVersion"`
	OperationID     string                          `json:"operationId"`
	TargetID        string                          `json:"targetId"`
	FenceGeneration int64                           `json:"fenceGeneration"`
	AuthorityEpoch  int64                           `json:"authorityEpoch"`
	Evidence        ExternalRemovalApprovalEvidence `json:"evidence"`
	RecordedAt      time.Time                       `json:"recordedAt"`
	AuthorizesApply bool                            `json:"authorizesApply"`
}
type externalRemovalApprovalProof struct {
	Material  ExternalRemovalApprovalObservation `json:"material"`
	Signature store.AcceptanceSignature          `json:"signature"`
}

func (s *V3OperationStore) externalRemovalApprovalKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-approval/" + id
}

func (s *V3OperationStore) RecordExternalRemovalApproval(ctx context.Context, id string, e ExternalRemovalApprovalEvidence) (ExternalRemovalApprovalObservation, error) {
	var zero ExternalRemovalApprovalObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || !lifecycleSHA.MatchString(e.BindingSHA256) ||
		!lifecycleSHA.MatchString(e.ApprovalBindingSHA256) || !lifecycleSHA.MatchString(e.OwnerApprovalSHA256) ||
		!lifecycleSHA.MatchString(e.GitHubReviewSHA256) || !lifecycleSHA.MatchString(e.PreflightSHA256) ||
		e.GitHubRunID < 1 || e.GitHubRunID > 9007199254740991 || !e.ExpiresAt.After(now) || e.ExpiresAt.After(now.Add(time.Minute)) {
		return zero, operator.ErrInvalid
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id), s.externalRemovalApprovalRequestKey(id), s.externalRemovalAdmissionKey(id)}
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
	operation, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if operation.Action != operator.ReconcileExternal || operation.Phase != operator.Planned || operation.Plan == nil || *operation.Plan != e.Plan {
		return zero, ErrLifecycleReservationConflict
	}
	if _, err = s.ReadFleetLifecyclePlanReview(ctx, id); err != nil {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	request, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil || !lifecycleSHA.MatchString(request.Binding.SourceManifestSHA256) || request.ApprovalBindingSHA256 != e.ApprovalBindingSHA256 ||
		request.Binding.TargetFenceGeneration != reservation.FenceGeneration || request.Binding.AuthorityEpoch != reservation.AuthorityEpoch {
		return zero, ErrLifecycleReservationConflict
	}
	fullBindingSHA, err := request.Binding.canonicalDigest(e.OwnerApprovalSHA256)
	if err != nil || fullBindingSHA != e.BindingSHA256 {
		return zero, ErrLifecycleReservationConflict
	}
	admission, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil || admission.TargetID != reservation.TargetID || admission.FenceGeneration != reservation.FenceGeneration ||
		admission.AuthorityEpoch != reservation.AuthorityEpoch || admission.Evidence.BindingSHA256 != e.BindingSHA256 ||
		admission.Evidence.OwnerApprovalSHA256 != e.OwnerApprovalSHA256 || !admission.Evidence.BackendFenceHeld ||
		e.ExpiresAt.After(admission.Evidence.JournalExpiresAt) || admission.AuthorizesApply || admission.ReleasesFence {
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
	e.ExpiresAt = e.ExpiresAt.UTC()
	observation := ExternalRemovalApprovalObservation{SchemaVersion: "norn.external-removal-approval-observation/v1", OperationID: id,
		TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch,
		Evidence: e, RecordedAt: now, AuthorizesApply: false}
	raw, err := json.Marshal(observation)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	signed, err := json.Marshal(externalRemovalApprovalProof{Material: observation, Signature: signature})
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
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalApprovalKey(id)), "=", 0))
	if !time.Now().UTC().Before(e.ExpiresAt) {
		return zero, ErrLifecycleReservationConflict
	}
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalApprovalKey(id), string(signed))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return observation, nil
}
func (s *V3OperationStore) ReadExternalRemovalApproval(ctx context.Context, id string) (ExternalRemovalApprovalObservation, error) {
	var zero ExternalRemovalApprovalObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalApprovalKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof externalRemovalApprovalProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-approval-observation/v1" ||
		proof.Material.OperationID != id || proof.Material.RecordedAt.IsZero() || proof.Material.AuthorizesApply {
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
