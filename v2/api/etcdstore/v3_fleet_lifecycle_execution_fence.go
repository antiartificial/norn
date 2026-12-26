package etcdstore

// A reviewed lifecycle reservation shares the existing Fleet target fence.
// It is not an execution grant and is deliberately not exposed by a route
// until admission and dedicated fence recovery are implemented.
import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

const reviewedLifecycleFenceKind = "reviewed-lifecycle-v1"

type ReviewedLifecycleReservation struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	TargetID        string    `json:"targetId"`
	PlanDigest      string    `json:"planDigest"`
	ChallengeSHA256 string    `json:"challengeSha256"`
	ReviewRunID     uint64    `json:"reviewRunId"`
	NonceSHA256     string    `json:"nonceSha256"`
	FenceGeneration int64     `json:"fenceGeneration"`
	AuthorityEpoch  int64     `json:"authorityEpoch"`
	ReservedAt      time.Time `json:"reservedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type reviewedLifecycleReservationProof struct {
	Material  ReviewedLifecycleReservation `json:"material"`
	Signature store.AcceptanceSignature    `json:"signature"`
}

func (s *V3OperationStore) reviewedLifecycleReservationKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/reviewed-reservations/" + id
}

// ReserveReviewedLifecycleFence is a one-shot compare-and-swap. A current
// independently verified review, operation, target, authority epoch and fence
// are pinned in the same transaction. A lost response must be resolved by
// ReadReviewedLifecycleReservation, never by assuming the fence is free.
func (s *V3OperationStore) ReserveReviewedLifecycleFence(ctx context.Context, id string) (ReviewedLifecycleReservation, error) {
	return s.reserveReviewedFence(ctx, id, false)
}

// This private path is never mounted on a generic verifier endpoint.
func (s *V3OperationStore) reserveContainedFence(ctx context.Context, id string) (ReviewedLifecycleReservation, error) {
	return s.reserveReviewedFence(ctx, id, true)
}

func (s *V3OperationStore) reserveReviewedFence(ctx context.Context, id string, contained bool) (ReviewedLifecycleReservation, error) {
	var zero ReviewedLifecycleReservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	selection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	observed, err := s.ReadLifecycleApprovalReview(ctx, id)
	if err != nil {
		return zero, err
	}
	if ordinaryLifecycleExecutionTarget(challenge.Binding.Target) == contained || challenge.Binding.Plan.TeardownOverlaySHA256 != "" {
		return zero, ErrLifecycleReservationConflict
	}
	targetID := challenge.Binding.TargetID
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id),
		s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id),
		s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleApprovalReviewHistoryKey(id, selection.ReviewRunID),
		s.lifecycleApprovalReviewObservationKey(id, selection.ReviewRunID), s.fleetTargetKey(targetID),
		s.lifecycleExecutionRequestKey(id), s.lifecycleExecutionClaimKey(id),
		s.fleetTargetFenceKey(targetID), s.fleetAuthorityEpochKey()}
	reads := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		reads = append(reads, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(reads...).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for i, row := range snapshot.Responses {
		count := len(row.GetResponseRange().Kvs)
		// An uninitialized fence has no key; all other inputs must exist.
		if (i != len(keys)-4 && i != len(keys)-3 && i != len(keys)-2 && count != 1) || count > 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	c, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || c != challenge {
		return zero, ErrLifecycleReservationConflict
	}
	selected, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil || selected != selection {
		return zero, ErrLifecycleReservationConflict
	}
	if contained && s.CheckContainedReviewScope(ctx, id) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	current, err := s.ReadLifecycleApprovalReview(ctx, id)
	if err != nil || current != observed || current.Evidence.ReviewRunID != selection.ReviewRunID || current.Evidence.ChallengeSHA256 != challenge.BindingSHA256 {
		return zero, ErrLifecycleReservationConflict
	}
	requestRows := snapshot.Responses[len(keys)-4].GetResponseRange().Kvs
	claimRows := snapshot.Responses[len(keys)-3].GetResponseRange().Kvs
	if len(requestRows) == 0 && len(claimRows) != 0 {
		return zero, ErrLifecycleReservationConflict
	}
	if len(requestRows) == 1 {
		request, e := s.ReadLifecycleExecutionRequest(ctx, id)
		if e != nil || request.Claim == nil || !request.ReviewCurrent || request.Request.TargetID != targetID || request.Request.PlanDigest != challenge.Binding.Plan.Digest || request.Request.ChallengeSHA256 != challenge.BindingSHA256 || request.Request.ReviewRunID != selection.ReviewRunID || len(claimRows) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	fence, fenceRev, err := s.GetFleetTargetFence(ctx, targetID)
	if err != nil {
		return zero, err
	}
	epoch, epochRev, err := s.fleetAuthorityEpochWithRevision(ctx)
	if err != nil {
		return zero, err
	}
	if op.Phase != operator.Planned || op.Action == operator.ReconcileExternal || op.Plan == nil ||
		fence.Held || fence.HolderKind != "" || fence.HolderPlanID != "" || fence.HolderNonceSHA256 != "" ||
		fence.Generation < 0 || fence.Generation == math.MaxInt64 || fence.Revision < 0 || fence.Revision == math.MaxInt64 || epoch <= 0 {
		return zero, ErrLifecycleReservationConflict
	}
	// The separately read fence and epoch must be the versions in the snapshot.
	fenceRows := snapshot.Responses[len(keys)-2].GetResponseRange().Kvs
	var snapshotFenceRev int64
	if len(fenceRows) == 1 {
		snapshotFenceRev = fenceRows[0].ModRevision
	}
	if fenceRev != snapshotFenceRev || epochRev != snapshot.Responses[len(keys)-1].GetResponseRange().Kvs[0].ModRevision {
		return zero, ErrLifecycleReservationConflict
	}
	nonce := make([]byte, 32)
	if _, err = rand.Read(nonce); err != nil {
		return zero, err
	}
	sum := sha256.Sum256(nonce)
	now := time.Now().UTC().Truncate(time.Microsecond)
	item := ReviewedLifecycleReservation{SchemaVersion: "norn.reviewed-lifecycle-reservation/v1", OperationID: id, TargetID: targetID,
		PlanDigest: op.Plan.Digest, ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: selection.ReviewRunID,
		NonceSHA256: hex.EncodeToString(sum[:]), FenceGeneration: fence.Generation + 1, AuthorityEpoch: epoch, ReservedAt: now}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(reviewedLifecycleReservationProof{Material: item, Signature: signature})
	if err != nil {
		return zero, err
	}
	fence, err = lifecycle.DecideAcquire(fence, id, item.NonceSHA256, op.CreatedAt, epoch)
	if err != nil {
		return zero, err
	}
	fence.HolderKind = reviewedLifecycleFenceKind
	fenceRaw, err := json.Marshal(fleetTargetFenceRecord(fence))
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		rows := snapshot.Responses[i].GetResponseRange().Kvs
		if len(rows) == 0 {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows[0].ModRevision))
		}
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleReservationKey(id)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.fleetTargetFenceKey(targetID), string(fenceRaw)), clientv3.OpPut(s.reviewedLifecycleReservationKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return item, nil
}

// ReadReviewedLifecycleReservation verifies both the immutable receipt and its
// still-current fence. This read alone does not prevent a later change.
func (s *V3OperationStore) ReadReviewedLifecycleReservation(ctx context.Context, id string) (ReviewedLifecycleReservation, error) {
	var zero ReviewedLifecycleReservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.reviewedLifecycleReservationKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof reviewedLifecycleReservationProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	m := proof.Material
	if m.SchemaVersion != "norn.reviewed-lifecycle-reservation/v1" || m.OperationID != id || m.AuthorizesApply || m.ReservedAt.IsZero() || !lifecycleSHA.MatchString(m.NonceSHA256) || !lifecycleSHA.MatchString(m.PlanDigest) || !lifecycleSHA.MatchString(m.ChallengeSHA256) || !validLifecycleReviewID(m.ReviewRunID) || m.FenceGeneration <= 0 || m.AuthorityEpoch <= 0 {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	review, err := s.ReadLifecycleApprovalReview(ctx, id)
	if err != nil {
		return zero, err
	}
	fence, _, err := s.GetFleetTargetFence(ctx, m.TargetID)
	if err != nil {
		return zero, err
	}
	epoch, err := s.FleetAuthorityEpoch(ctx)
	if err != nil {
		return zero, err
	}
	if challenge.Binding.TargetID != m.TargetID || challenge.Binding.Plan.Digest != m.PlanDigest || challenge.BindingSHA256 != m.ChallengeSHA256 ||
		review.Evidence.ReviewRunID != m.ReviewRunID || review.Evidence.ChallengeSHA256 != m.ChallengeSHA256 || !fence.Held ||
		fence.HolderKind != reviewedLifecycleFenceKind || fence.HolderPlanID != id || fence.HolderNonceSHA256 != m.NonceSHA256 ||
		fence.Generation != m.FenceGeneration || fence.AuthorityEpoch != m.AuthorityEpoch || epoch != m.AuthorityEpoch {
		return zero, ErrLifecycleReservationConflict
	}
	return m, nil
}
