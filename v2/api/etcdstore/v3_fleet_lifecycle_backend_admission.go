package etcdstore

// Historical backend admission evidence does not authorize execution or prove
// current fence ownership. The execution verifier owns the independent read.
import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ReviewedLifecycleAdmissionEvidence struct {
	Binding           ReviewedLifecycleExecutionBinding `json:"binding"`
	WriterGeneration  int64                             `json:"writerGeneration"`
	WriterHolder      string                            `json:"writerHolder"`
	JournalAdmittedAt time.Time                         `json:"journalAdmittedAt"`
	JournalExpiresAt  time.Time                         `json:"journalExpiresAt"`
	ObservedAt        time.Time                         `json:"observedAt"`
	BackendFenceHeld  bool                              `json:"backendFenceHeld"`
}
type ReviewedLifecycleAdmissionObservation struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	TargetID          string    `json:"targetId"`
	FenceGeneration   int64     `json:"fenceGeneration"`
	AuthorityEpoch    int64     `json:"authorityEpoch"`
	PlanDigest        string    `json:"planDigest"`
	BindingSHA256     string    `json:"bindingSha256"`
	WriterGeneration  int64     `json:"writerGeneration"`
	WriterHolder      string    `json:"writerHolder"`
	JournalAdmittedAt time.Time `json:"journalAdmittedAt"`
	JournalExpiresAt  time.Time `json:"journalExpiresAt"`
	ObservedAt        time.Time `json:"observedAt"`
	RecordedAt        time.Time `json:"recordedAt"`
	BackendFenceHeld  bool      `json:"backendFenceHeld"`
	AuthorizesApply   bool      `json:"authorizesApply"`
}
type reviewedLifecycleAdmissionProof struct {
	Material  ReviewedLifecycleAdmissionObservation `json:"material"`
	Signature store.AcceptanceSignature             `json:"signature"`
}

func (s *V3OperationStore) reviewedLifecycleAdmissionKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-admissions/" + id
}

func (s *V3OperationStore) RecordReviewedLifecycleAdmission(ctx context.Context, id string, e ReviewedLifecycleAdmissionEvidence) (ReviewedLifecycleAdmissionObservation, error) {
	var zero ReviewedLifecycleAdmissionObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	sha, err := e.Binding.Digest()
	if s == nil || uuid.Validate(id) != nil || err != nil || e.Binding.OperationID != id || uuid.Validate(e.WriterHolder) != nil ||
		e.WriterGeneration < 1 || e.WriterGeneration > 9007199254740991 || !e.BackendFenceHeld || e.JournalAdmittedAt.IsZero() ||
		e.JournalExpiresAt.IsZero() || e.ObservedAt.IsZero() || e.ObservedAt.Before(now.Add(-2*time.Minute)) ||
		e.ObservedAt.After(now.Add(30*time.Second)) || e.JournalAdmittedAt.After(e.ObservedAt.Add(5*time.Second)) ||
		!e.JournalExpiresAt.After(e.ObservedAt) || !e.JournalExpiresAt.After(e.JournalAdmittedAt) ||
		e.JournalExpiresAt.After(e.JournalAdmittedAt.Add(15*time.Minute)) {
		return zero, operator.ErrInvalid
	}
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	if !reviewedLifecycleBindingMatches(e.Binding, reservation, challenge) {
		return zero, ErrLifecycleReservationConflict
	}
	keys := []string{s.reviewedLifecycleReservationKey(id), s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id),
		s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id),
		s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleApprovalReviewHistoryKey(id, reservation.ReviewRunID),
		s.lifecycleApprovalReviewObservationKey(id, reservation.ReviewRunID), s.fleetTargetKey(reservation.TargetID),
		s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey()}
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
	check, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || check != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	current, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || current != challenge {
		return zero, ErrLifecycleReservationConflict
	}
	result := ReviewedLifecycleAdmissionObservation{SchemaVersion: "norn.reviewed-lifecycle-admission-observation/v1", OperationID: id,
		TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch,
		PlanDigest: reservation.PlanDigest, BindingSHA256: sha, WriterGeneration: e.WriterGeneration, WriterHolder: e.WriterHolder,
		JournalAdmittedAt: e.JournalAdmittedAt.UTC(), JournalExpiresAt: e.JournalExpiresAt.UTC(), ObservedAt: e.ObservedAt.UTC(),
		RecordedAt: now, BackendFenceHeld: true}
	raw, err := json.Marshal(result)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(reviewedLifecycleAdmissionProof{Material: result, Signature: signature})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleAdmissionKey(id)), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.reviewedLifecycleAdmissionKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return result, nil
}

func (s *V3OperationStore) ReadReviewedLifecycleAdmission(ctx context.Context, id string) (ReviewedLifecycleAdmissionObservation, error) {
	var zero ReviewedLifecycleAdmissionObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleAdmissionKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof reviewedLifecycleAdmissionProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	m := proof.Material
	if m.SchemaVersion != "norn.reviewed-lifecycle-admission-observation/v1" || m.OperationID != id || !lifecycleTargetID.MatchString(m.TargetID) ||
		m.FenceGeneration < 1 || m.AuthorityEpoch < 1 || !lifecycleSHA.MatchString(m.PlanDigest) || !lifecycleSHA.MatchString(m.BindingSHA256) ||
		m.WriterGeneration < 1 || uuid.Validate(m.WriterHolder) != nil || m.JournalAdmittedAt.IsZero() || !m.JournalExpiresAt.After(m.JournalAdmittedAt) ||
		m.ObservedAt.IsZero() || m.RecordedAt.IsZero() || !m.BackendFenceHeld || m.AuthorizesApply {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return m, nil
}
