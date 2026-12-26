package etcdstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/store"
)

func containedObservationDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Legacy selections have no publication fields. For an automatically selected
// run the signed selection commits to the exact signed observation, including
// its collector receipt. Never expose an orphan as a pending manual review.
func (s *V3OperationStore) checkContainedPublication(ctx context.Context, item signedSelectionMaterial, rev int64) error {
	if item.ContainedRequestRunID == 0 && item.ContainedPublisher == "" && item.ContainedDecision == "" && item.ContainedObservationSHA256 == "" {
		return nil
	}
	if !validLifecycleReviewID(item.ContainedRequestRunID) || item.ContainedRequestRunID == item.ReviewRunID || item.ReplacesReviewRunID != 0 || !validLifecycleDispatcher(item.ContainedPublisher) || item.ContainedPublisher == item.RequestedBy || !lifecycleSHA.MatchString(item.ContainedObservationSHA256) {
		return ErrLifecycleIntentConflict
	}
	id := item.OperationID
	r, err := s.readContainedReviewRequest(ctx, id)
	if err != nil || r.TargetID != item.TargetID || r.ChallengeSHA256 != item.ChallengeSHA256 || r.RequestRunID != item.ContainedRequestRunID || r.RequestedBy != item.RequestedBy || !r.RequestedAt.Equal(item.RequestedAt) {
		return ErrLifecycleIntentConflict
	}
	key, opposite := s.lifecycleApprovalReviewObservationKey(id, item.ReviewRunID), s.lifecycleApprovalDenialKey(id)
	switch item.ContainedDecision {
	case "approve":
	case "deny":
		key, opposite = opposite, key
	default:
		return ErrLifecycleIntentConflict
	}
	snap, err := s.kv.Txn(ctx).Then(clientv3.OpGet(key), clientv3.OpGet(opposite)).Commit()
	if err != nil {
		return err
	}
	if len(snap.Responses) != 2 || len(snap.Responses[1].GetResponseRange().Kvs) != 0 {
		return ErrLifecycleIntentConflict
	}
	rows := snap.Responses[0].GetResponseRange().Kvs
	if len(rows) != 1 || rows[0].ModRevision != rev || containedObservationDigest(rows[0].Value) != item.ContainedObservationSHA256 {
		return ErrLifecycleIntentConflict
	}
	return nil
}

func (s *V3OperationStore) signContainedPublicationPart(ctx context.Context, item any) (string, error) {
	raw, err := json.Marshal(item)
	if err != nil {
		return "", err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return "", err
	}
	proof, err := json.Marshal(struct {
		Material  any                       `json:"material"`
		Signature store.AcceptanceSignature `json:"signature"`
	}{item, sig})
	return string(proof), err
}

// Called only with a separately authenticated publisher identity and collector
// receipt. No apply, reservation, retry or fence release is performed here.
func (s *V3OperationStore) PublishContainedDecision(ctx context.Context, id, publisher string, evidence any) (LifecycleApprovalReviewSelection, error) {
	var zero LifecycleApprovalReviewSelection
	if s == nil || !canonicalContainedID(id) || !validLifecycleDispatcher(publisher) {
		return zero, ErrLifecycleIntentConflict
	}
	initial, err := s.readContainedReviewRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	if initial.BotPin == s.containedReviewPin || initial.RequestedBy == publisher {
		return zero, ErrLifecycleIntentConflict
	}
	fence, err := s.firstContainedReviewFence(ctx, id, initial.TargetID, true)
	if err != nil {
		return zero, err
	}
	r, err := s.readContainedReviewRequest(ctx, id)
	if err != nil || r != initial {
		return zero, ErrLifecycleIntentConflict
	}
	c, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || c.BindingSHA256 != r.ChallengeSHA256 {
		return zero, ErrLifecycleIntentConflict
	}
	receipt, _ := ctx.Value(containedReceiptKey{}).(string)
	now := time.Now().UTC().Truncate(time.Microsecond)
	b, err := bindContainedDecision(s.containedReviewPin, receipt, c, r.RequestRunID, evidence, now)
	if err != nil || b.OperationID != id || b.TargetID != r.TargetID || now.Before(r.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	var observation any
	var key string
	switch e := evidence.(type) {
	case LifecycleApprovalReviewEvidence:
		e.ObservedAt = e.ObservedAt.UTC()
		if e.ObservedAt.Before(r.RequestedAt) {
			return zero, ErrLifecycleIntentConflict
		}
		key = s.lifecycleApprovalReviewObservationKey(id, b.ReviewRunID)
		observation = LifecycleApprovalReviewObservation{ContainedAttestation: receipt, SchemaVersion: "norn.fleet-lifecycle-approval-review-observation/v1", OperationID: id, TargetID: r.TargetID, Evidence: e, RecordedAt: now, RequiresFreshStateVerification: true}
	case LifecycleApprovalDenialEvidence:
		e.ObservedAt = e.ObservedAt.UTC()
		if e.ObservedAt.Before(r.RequestedAt) {
			return zero, ErrLifecycleIntentConflict
		}
		key = s.lifecycleApprovalDenialKey(id)
		observation = LifecycleApprovalDenialObservation{ContainedAttestation: receipt, SchemaVersion: "norn.fleet-lifecycle-approval-denial/v1", OperationID: id, TargetID: r.TargetID, Evidence: e, RecordedAt: now}
	default:
		return zero, ErrLifecycleIntentConflict
	}
	proof, err := s.signContainedPublicationPart(ctx, observation)
	if err != nil {
		return zero, err
	}
	item := signedSelectionMaterial{LifecycleApprovalReviewSelection: LifecycleApprovalReviewSelection{SchemaVersion: "norn.fleet-lifecycle-approval-review-selection/v1", OperationID: id, TargetID: r.TargetID, ChallengeSHA256: r.ChallengeSHA256, ReviewRunID: b.ReviewRunID, RequestedBy: r.RequestedBy, RequestedAt: r.RequestedAt}, ContainedRequestRunID: r.RequestRunID, ContainedPublisher: publisher, ContainedDecision: b.Decision, ContainedObservationSHA256: containedObservationDigest([]byte(proof))}
	selection, err := s.signContainedPublicationPart(ctx, item)
	if err != nil {
		return zero, err
	}
	result, commitErr := s.kv.Txn(ctx).If(fence...).Then(clientv3.OpPut(s.lifecycleApprovalReviewSelectionKey(id), selection), clientv3.OpPut(s.lifecycleApprovalReviewHistoryKey(id, b.ReviewRunID), selection), clientv3.OpPut(key, proof)).Commit()
	if commitErr != nil {
		// A lost write reply is only resolved by matching all three exact records
		// at one revision, followed by the same signed readers as a normal commit.
		snap, e := s.kv.Txn(ctx).Then(clientv3.OpGet(s.lifecycleApprovalReviewSelectionKey(id)), clientv3.OpGet(s.lifecycleApprovalReviewHistoryKey(id, b.ReviewRunID)), clientv3.OpGet(key)).Commit()
		if e != nil || len(snap.Responses) != 3 {
			return zero, &store.AcceptanceIndeterminateError{Err: commitErr}
		}
		var revision int64
		for i, want := range []string{selection, selection, proof} {
			rows := snap.Responses[i].GetResponseRange()
			if rows == nil || len(rows.Kvs) != 1 || string(rows.Kvs[0].Value) != want || (i > 0 && rows.Kvs[0].ModRevision != revision) {
				return zero, &store.AcceptanceIndeterminateError{Err: commitErr}
			}
			revision = rows.Kvs[0].ModRevision
		}
	} else if !result.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	got, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err == nil && got != item.LifecycleApprovalReviewSelection {
		err = ErrLifecycleIntentConflict
	}
	if err == nil {
		if b.Decision == "approve" {
			_, err = s.ReadLifecycleApprovalReviewRun(ctx, id, b.ReviewRunID)
		} else {
			_, err = s.ReadLifecycleApprovalDenial(ctx, id)
		}
	}
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	return got, nil
}
