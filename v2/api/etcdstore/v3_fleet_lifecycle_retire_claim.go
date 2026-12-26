package etcdstore

// Retire a claimed execution request only while the authority can atomically
// exclude reservation, admission, dispatch and start. This cancels no effect
// and releases no fence. The old signed claim is retained for inspection.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

func (s *V3OperationStore) RetireLifecycleExecutionClaim(ctx context.Context, id, attempt, actor string) (LifecycleExecutionRequestView, bool, error) {
	var zero LifecycleExecutionRequestView
	parsed, err := uuid.Parse(attempt)
	if s == nil || uuid.Validate(id) != nil || err != nil || parsed.String() != attempt || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	view, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if view.Status == "withdrawn" && view.RetiredClaim != nil && view.RetiredClaim.AttemptID == attempt {
		return view, true, nil
	}
	if view.Status != "dispatch_unconfirmed" || view.Claim == nil || view.Claim.AttemptID != attempt || view.Withdrawal != nil {
		return zero, false, ErrLifecycleIntentConflict
	}
	requestKey, claimKey, withdrawalKey, archiveKey := s.lifecycleExecutionRequestKey(id), s.lifecycleExecutionClaimKey(id), s.lifecycleExecutionWithdrawalKey(id), s.lifecycleRetiredExecutionClaimKey(id)
	fenceKey := s.fleetTargetFenceKey(view.Request.TargetID)
	keys := []string{requestKey, claimKey, withdrawalKey, archiveKey, s.reviewedLifecycleReservationKey(id), s.reviewedLifecycleAdmissionKey(id), s.lifecycleExecutionDispatchKey(id), s.reviewedLifecycleEffectStartKey(id), fenceKey}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, false, ErrLifecycleIntentConflict
	}
	for i, row := range snapshot.Responses {
		n := len(row.GetResponseRange().Kvs)
		if (i < 2 && n != 1) || (i >= 2 && i < 8 && n != 0) || (i == 8 && n > 1) {
			return zero, false, ErrLifecycleIntentConflict
		}
	}
	// A held target is never declared safe based only on a missing reservation.
	fence, revision, err := s.GetFleetTargetFence(ctx, view.Request.TargetID)
	if err != nil || fence.Held || fence.HolderKind != "" || fence.HolderPlanID != "" || fence.HolderNonceSHA256 != "" {
		return zero, false, ErrLifecycleReservationConflict
	}
	fenceRows := snapshot.Responses[8].GetResponseRange().Kvs
	var snapshotRevision int64
	if len(fenceRows) == 1 {
		snapshotRevision = fenceRows[0].ModRevision
	}
	if revision != snapshotRevision {
		return zero, false, ErrLifecycleReservationConflict
	}
	checked, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil || checked.Status != "dispatch_unconfirmed" || checked.Request != view.Request || checked.Claim == nil || *checked.Claim != *view.Claim {
		return zero, false, ErrLifecycleIntentConflict
	}
	claimProof := snapshot.Responses[1].GetResponseRange().Kvs[0].Value
	claimDigest := sha256.Sum256(claimProof)
	item := LifecycleExecutionWithdrawal{SchemaVersion: "norn.fleet-lifecycle-execution-withdrawal/v1", OperationID: id, TargetID: view.Request.TargetID, ChallengeSHA256: view.Request.ChallengeSHA256, ReviewRunID: view.Request.ReviewRunID, WithdrawnBy: actor, WithdrawnAt: time.Now().UTC().Truncate(time.Microsecond), RetiredClaimSHA256: hex.EncodeToString(claimDigest[:])}
	if item.WithdrawnAt.Before(view.Claim.ClaimedAt) {
		return zero, false, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(lifecycleExecutionWithdrawalProof{Material: item, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	comparisons := make([]clientv3.Cmp, 0, len(keys))
	for i, key := range keys {
		rows := snapshot.Responses[i].GetResponseRange().Kvs
		if len(rows) == 0 {
			comparisons = append(comparisons, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else {
			comparisons = append(comparisons, clientv3.Compare(clientv3.ModRevision(key), "=", rows[0].ModRevision))
		}
	}
	txn, err := s.kv.Txn(ctx).If(comparisons...).Then(clientv3.OpPut(archiveKey, string(claimProof)), clientv3.OpPut(withdrawalKey, string(proof)), clientv3.OpPut(claimKey, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		current, e := s.ReadLifecycleExecutionRequest(ctx, id)
		if e == nil && current.Status == "withdrawn" && current.RetiredClaim != nil && current.RetiredClaim.AttemptID == attempt {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	view.RetiredClaim = view.Claim
	view.Claim = nil
	view.Withdrawal = &item
	view.Status = "withdrawn"
	return view, false, nil
}
