package etcdstore

// The authority start and backend journal are independent one-shot commits.
// Neither readback is an execution grant. No HTTP start route is mounted.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ReviewedLifecycleExecutionBinding struct {
	SchemaVersion   string                `json:"schemaVersion"`
	OperationID     string                `json:"operationId"`
	TargetID        string                `json:"targetId"`
	Account         string                `json:"account"`
	Backend         string                `json:"backend"`
	Action          operator.Action       `json:"action"`
	SourceCommit    string                `json:"sourceCommit"`
	PlanDigest      string                `json:"planDigest"`
	ChallengeSHA256 string                `json:"challengeSha256"`
	ReviewRunID     uint64                `json:"reviewRunId"`
	FenceGeneration int64                 `json:"fenceGeneration"`
	AuthorityEpoch  int64                 `json:"authorityEpoch"`
	HostID          string                `json:"hostId"`
	InvocationID    string                `json:"invocationId"`
	WriterKeySHA256 string                `json:"writerKeySha256"`
	State           operator.StateVersion `json:"state"`
}

func (b ReviewedLifecycleExecutionBinding) Digest() (string, error) {
	// Sorted-key ASCII JSON matches the backend verifier's canonical digest.
	// Reject characters for which Go and Python use different escaping.
	for _, value := range []string{b.SchemaVersion, b.OperationID, b.TargetID, b.Account, b.Backend, string(b.Action), b.SourceCommit, b.PlanDigest, b.ChallengeSHA256, b.HostID, b.InvocationID, b.WriterKeySHA256, b.State.Lineage, b.State.BackendVersion, b.State.SnapshotSHA256} {
		for _, r := range value {
			if r < 0x20 || r > 0x7e || strings.ContainsRune(`<> &\"`, r) {
				return "", operator.ErrInvalid
			}
		}
	}
	if b.ReviewRunID > (1<<53)-1 {
		return "", operator.ErrInvalid
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var canonical any
	if err = decoder.Decode(&canonical); err != nil {
		return "", err
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return "", operator.ErrInvalid
	}
	raw, err = json.Marshal(canonical)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

type ReviewedLifecycleEffectStart struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	TargetID        string    `json:"targetId"`
	FenceGeneration int64     `json:"fenceGeneration"`
	AuthorityEpoch  int64     `json:"authorityEpoch"`
	PlanDigest      string    `json:"planDigest"`
	BindingSHA256   string    `json:"bindingSha256"`
	PreflightSHA256 string    `json:"preflightSha256"`
	RecordedAt      time.Time `json:"recordedAt"`
	ExpiresAt       time.Time `json:"expiresAt"`
}
type reviewedLifecycleEffectStartProof struct {
	Material  ReviewedLifecycleEffectStart `json:"material"`
	Signature store.AcceptanceSignature    `json:"signature"`
}

func (s *V3OperationStore) reviewedLifecycleEffectStartKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-effect-starts/" + id
}

func reviewedLifecycleBindingMatches(binding ReviewedLifecycleExecutionBinding, reservation ReviewedLifecycleReservation, challenge LifecycleApprovalChallenge) bool {
	b := challenge.Binding
	return binding.SchemaVersion == "norn.lifecycle-admission/v1" && binding.OperationID == reservation.OperationID &&
		binding.TargetID == reservation.TargetID && binding.PlanDigest == reservation.PlanDigest && binding.ChallengeSHA256 == reservation.ChallengeSHA256 &&
		binding.ReviewRunID == reservation.ReviewRunID && binding.FenceGeneration == reservation.FenceGeneration && binding.AuthorityEpoch == reservation.AuthorityEpoch &&
		binding.Account == b.Target.ProviderAccount && "s3://"+binding.Backend == b.Target.StateBackend && binding.Action == b.Action &&
		binding.SourceCommit == b.SourceCommit && binding.State == b.Plan.State && lifecycleSHA.MatchString(binding.WriterKeySHA256) &&
		lifecycleSHA.MatchString(b.Plan.SourceManifestSHA256) && b.Plan.TeardownOverlaySHA256 == "" &&
		len(binding.HostID) > 0 && len(binding.HostID) <= 256 && len(binding.InvocationID) > 0 && len(binding.InvocationID) <= 256
}

// RecordReviewedLifecycleEffectStart is for an independently authenticated
// verifier after it has checked the protected review, current state, saved
// plan, backend journal preflight and executor identity. This method itself
// performs no backend or provider read and must not be called by an operator.
func (s *V3OperationStore) RecordReviewedLifecycleEffectStart(ctx context.Context, id string, binding ReviewedLifecycleExecutionBinding, preflightSHA string, expires time.Time) (ReviewedLifecycleEffectStart, error) {
	var zero ReviewedLifecycleEffectStart
	now := time.Now().UTC().Truncate(time.Microsecond)
	digest, err := binding.Digest()
	if s == nil || uuid.Validate(id) != nil || err != nil || binding.SchemaVersion != "norn.lifecycle-admission/v1" || binding.OperationID != id ||
		!lifecycleSHA.MatchString(preflightSHA) || !lifecycleSHA.MatchString(binding.WriterKeySHA256) ||
		len(binding.HostID) < 1 || len(binding.HostID) > 256 || len(binding.InvocationID) < 1 || len(binding.InvocationID) > 256 ||
		!expires.After(now) || expires.After(now.Add(time.Minute)) {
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
	if !reviewedLifecycleBindingMatches(binding, reservation, challenge) {
		return zero, ErrLifecycleReservationConflict
	}
	admission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil || admission.BindingSHA256 != digest || admission.TargetID != reservation.TargetID || admission.FenceGeneration != reservation.FenceGeneration ||
		admission.AuthorityEpoch != reservation.AuthorityEpoch || admission.PlanDigest != reservation.PlanDigest || !admission.BackendFenceHeld ||
		!admission.JournalExpiresAt.After(now) || expires.After(admission.JournalExpiresAt) {
		return zero, ErrLifecycleReservationConflict
	}
	keys := []string{s.reviewedLifecycleReservationKey(id), s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id),
		s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id),
		s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleApprovalReviewHistoryKey(id, reservation.ReviewRunID),
		s.lifecycleApprovalReviewObservationKey(id, reservation.ReviewRunID), s.fleetTargetKey(reservation.TargetID),
		s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.reviewedLifecycleAdmissionKey(id)}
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
	checkedChallenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || checkedChallenge != challenge {
		return zero, ErrLifecycleReservationConflict
	}
	checkedAdmission, err := s.ReadReviewedLifecycleAdmission(ctx, id)
	if err != nil || checkedAdmission != admission {
		return zero, ErrLifecycleReservationConflict
	}
	item := ReviewedLifecycleEffectStart{SchemaVersion: "norn.reviewed-lifecycle-effect-start/v1", OperationID: id, TargetID: reservation.TargetID,
		FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch, PlanDigest: reservation.PlanDigest,
		BindingSHA256: digest, PreflightSHA256: preflightSHA, RecordedAt: now, ExpiresAt: expires.UTC()}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(reviewedLifecycleEffectStartProof{Material: item, Signature: signature})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleEffectStartKey(id)), "=", 0))
	if !time.Now().UTC().Before(expires) {
		return zero, ErrLifecycleReservationConflict
	}
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.reviewedLifecycleEffectStartKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return item, nil
}

// ReadReviewedLifecycleEffectStart is historical evidence, even after fence or
// epoch changes. It never grants permission to start or replay an effect.
func (s *V3OperationStore) ReadReviewedLifecycleEffectStart(ctx context.Context, id string) (ReviewedLifecycleEffectStart, error) {
	var zero ReviewedLifecycleEffectStart
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleEffectStartKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof reviewedLifecycleEffectStartProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	m := proof.Material
	if m.SchemaVersion != "norn.reviewed-lifecycle-effect-start/v1" || m.OperationID != id || !lifecycleTargetID.MatchString(m.TargetID) ||
		m.FenceGeneration <= 0 || m.AuthorityEpoch <= 0 || !lifecycleSHA.MatchString(m.PlanDigest) || !lifecycleSHA.MatchString(m.BindingSHA256) ||
		!lifecycleSHA.MatchString(m.PreflightSHA256) || m.RecordedAt.IsZero() || !m.ExpiresAt.After(m.RecordedAt) || m.ExpiresAt.After(m.RecordedAt.Add(time.Minute)) {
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
