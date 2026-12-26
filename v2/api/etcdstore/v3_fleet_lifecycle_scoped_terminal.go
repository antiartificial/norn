package etcdstore

// A scoped terminal record says only that the independently reviewed state
// and provider identities were observed. It never claims workload readiness,
// authorizes another effect, or releases either writer fence.
import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ReviewedLifecycleTerminalEvidence struct {
	BindingSHA256          string    `json:"bindingSha256"`
	WriterGeneration       int64     `json:"writerGeneration"`
	WriterHolder           string    `json:"writerHolder"`
	PostLineage            string    `json:"postLineage"`
	PostSerial             uint64    `json:"postSerial"`
	PostBackendVersionID   string    `json:"postBackendVersionId"`
	PostStateSHA256        string    `json:"postStateSha256"`
	ProviderScopeSHA256    string    `json:"providerScopeSha256"`
	FirstProviderSHA256    string    `json:"firstProviderSha256"`
	SecondProviderSHA256   string    `json:"secondProviderSha256"`
	TerminalEvidenceSHA256 string    `json:"terminalEvidenceSha256"`
	JournalCompletedAt     time.Time `json:"journalCompletedAt"`
	ObservedAt             time.Time `json:"observedAt"`
}
type ReviewedLifecycleTerminalReceipt struct {
	SchemaVersion     string                            `json:"schemaVersion"`
	OperationID       string                            `json:"operationId"`
	TargetID          string                            `json:"targetId"`
	PlanDigest        string                            `json:"planDigest"`
	FenceGeneration   int64                             `json:"fenceGeneration"`
	AuthorityEpoch    int64                             `json:"authorityEpoch"`
	Evidence          ReviewedLifecycleTerminalEvidence `json:"evidence"`
	RecordedAt        time.Time                         `json:"recordedAt"`
	WorkloadReadiness string                            `json:"workloadReadiness"`
	AuthorizesApply   bool                              `json:"authorizesApply"`
	ReleasesFence     bool                              `json:"releasesFence"`
}
type reviewedLifecycleTerminalProof struct {
	Material  ReviewedLifecycleTerminalReceipt `json:"material"`
	Signature store.AcceptanceSignature        `json:"signature"`
}

func (s *V3OperationStore) reviewedLifecycleTerminalKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-terminal/" + id
}

// Only a separately authenticated terminal verifier may call this after it
// reopens the exact journal completion and independently validates provider
// and state observations. Current fence, admission and start are atomically
// pinned; a lost response is resolved by readback only.
func (s *V3OperationStore) RecordReviewedLifecycleTerminal(ctx context.Context, id string, e ReviewedLifecycleTerminalEvidence) (ReviewedLifecycleTerminalReceipt, error) {
	var zero ReviewedLifecycleTerminalReceipt
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(e.WriterHolder) != nil || e.WriterGeneration < 1 || e.WriterGeneration > 9007199254740991 ||
		uuid.Validate(e.PostLineage) != nil || e.PostSerial > 9007199254740991 || e.PostBackendVersionID == "" || len(e.PostBackendVersionID) > 1024 ||
		!lifecycleSHA.MatchString(e.BindingSHA256) || !lifecycleSHA.MatchString(e.PostStateSHA256) || !lifecycleSHA.MatchString(e.ProviderScopeSHA256) ||
		!lifecycleSHA.MatchString(e.FirstProviderSHA256) || !lifecycleSHA.MatchString(e.SecondProviderSHA256) || !lifecycleSHA.MatchString(e.TerminalEvidenceSHA256) ||
		e.FirstProviderSHA256 == e.SecondProviderSHA256 || e.JournalCompletedAt.IsZero() || e.ObservedAt.IsZero() ||
		e.ObservedAt.Before(now.Add(-2*time.Minute)) || e.ObservedAt.After(now.Add(30*time.Second)) || e.JournalCompletedAt.After(e.ObservedAt.Add(5*time.Second)) {
		return zero, operator.ErrInvalid
	}
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	operation, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	start, err := s.ReadReviewedLifecycleEffectStart(ctx, id)
	if err != nil {
		return zero, err
	}
	admission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil {
		return zero, err
	}
	if operation.Action == operator.ReconcileExternal || operation.Phase != operator.Planned || operation.Plan == nil ||
		reservation.TargetID != operation.TargetID || start.BindingSHA256 != e.BindingSHA256 || admission.BindingSHA256 != e.BindingSHA256 ||
		start.FenceGeneration != reservation.FenceGeneration || start.AuthorityEpoch != reservation.AuthorityEpoch || start.PlanDigest != reservation.PlanDigest ||
		admission.WriterGeneration != e.WriterGeneration || admission.WriterHolder != e.WriterHolder || e.JournalCompletedAt.Before(start.RecordedAt.Add(-5*time.Second)) {
		return zero, ErrLifecycleReservationConflict
	}
	prior := operation.Plan.State
	if prior.Absent {
		if operation.Action != operator.Install {
			return zero, ErrLifecycleReservationConflict
		}
	} else if e.PostLineage != prior.Lineage || e.PostSerial < prior.Serial ||
		(e.PostSerial == prior.Serial && (e.PostBackendVersionID != prior.BackendVersion || e.PostStateSHA256 != prior.SnapshotSHA256)) ||
		(e.PostSerial > prior.Serial && (e.PostBackendVersionID == prior.BackendVersion || e.PostStateSHA256 == prior.SnapshotSHA256)) {
		return zero, ErrLifecycleReservationConflict
	}
	keys := s.reviewedLifecycleTerminalKeys(id, reservation)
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
	for _, row := range snapshot.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	checked, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || checked != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	currentStart, err := s.ReadReviewedLifecycleEffectStart(ctx, id)
	if err != nil || currentStart != start {
		return zero, ErrLifecycleReservationConflict
	}
	currentAdmission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil || currentAdmission != admission {
		return zero, ErrLifecycleReservationConflict
	}
	e.JournalCompletedAt = e.JournalCompletedAt.UTC()
	e.ObservedAt = e.ObservedAt.UTC()
	receipt := ReviewedLifecycleTerminalReceipt{SchemaVersion: "norn.reviewed-lifecycle-terminal-receipt/v1", OperationID: id, TargetID: reservation.TargetID,
		PlanDigest: reservation.PlanDigest, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch,
		Evidence: e, RecordedAt: now, WorkloadReadiness: "not_checked"}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(reviewedLifecycleTerminalProof{Material: receipt, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleTerminalKey(id)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.reviewedLifecycleTerminalKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return receipt, nil
}

func (s *V3OperationStore) ReadReviewedLifecycleTerminal(ctx context.Context, id string) (ReviewedLifecycleTerminalReceipt, error) {
	var zero ReviewedLifecycleTerminalReceipt
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleTerminalKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var p reviewedLifecycleTerminalProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &p) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	m := p.Material
	if m.SchemaVersion != "norn.reviewed-lifecycle-terminal-receipt/v1" || m.OperationID != id || !lifecycleTargetID.MatchString(m.TargetID) ||
		!lifecycleSHA.MatchString(m.PlanDigest) || m.FenceGeneration < 1 || m.AuthorityEpoch < 1 || m.RecordedAt.IsZero() ||
		m.WorkloadReadiness != "not_checked" || m.AuthorizesApply || m.ReleasesFence {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return m, nil
}

func (s *V3OperationStore) reviewedLifecycleTerminalKeys(id string, reservation ReviewedLifecycleReservation) []string {
	return []string{s.reviewedLifecycleReservationKey(id), s.reviewedLifecycleAdmissionKey(id), s.reviewedLifecycleEffectStartKey(id),
		s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id), s.lifecyclePlanVerificationKey(id),
		s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id), s.lifecycleApprovalReviewSelectionKey(id),
		s.lifecycleApprovalReviewHistoryKey(id, reservation.ReviewRunID), s.lifecycleApprovalReviewObservationKey(id, reservation.ReviewRunID),
		s.fleetTargetKey(reservation.TargetID), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey()}
}
