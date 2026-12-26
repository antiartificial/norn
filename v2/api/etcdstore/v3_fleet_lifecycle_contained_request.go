package etcdstore

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

const containedRequestSchema = "norn.contained-review-request/v1"

type containedReviewRequest struct {
	BotPin          string              `json:"botPin"`
	BotReceipt      ContainedBotReceipt `json:"botReceipt"`
	Schema          string              `json:"schema"`
	OperationID     string              `json:"operationId"`
	TargetID        string              `json:"targetId"`
	ChallengeSHA256 string              `json:"challengeSha256"`
	RequestRunID    uint64              `json:"requestRunId"`
	RequestedBy     string              `json:"requestedBy"`
	RequestedAt     time.Time           `json:"requestedAt"`
}
type containedRequestProof struct {
	Material  containedReviewRequest    `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) containedReviewRequestKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/contained-review-requests/" + id
}

func (s *V3OperationStore) readContainedReviewRequest(ctx context.Context, id string) (containedReviewRequest, error) {
	var zero containedReviewRequest
	if s == nil || !canonicalContainedID(id) {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.containedReviewRequestKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var p containedRequestProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &p) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	canonical, err := json.Marshal(p)
	if err != nil || !bytes.Equal(canonical, rows.Kvs[0].Value) {
		return zero, ErrLifecycleIntentConflict
	}
	r := p.Material
	if r.Schema != containedRequestSchema || r.OperationID != id || !validLifecycleReviewID(r.RequestRunID) || !validLifecycleDispatcher(r.RequestedBy) || r.RequestedAt.IsZero() || r.RequestedAt.After(time.Now().UTC().Add(30*time.Second)) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	c, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || r.BotReceipt.RequestRunID != r.RequestRunID || !r.BotReceipt.valid(r.BotPin, c, r.RequestedAt) || c.Binding.TargetID != r.TargetID || c.BindingSHA256 != r.ChallengeSHA256 || r.RequestedAt.Before(c.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	return r, nil
}

// Capture revisions before validating the signed scope. The caller must use
// every comparison in the same transaction that writes the new record.
func (s *V3OperationStore) firstContainedReviewFence(ctx context.Context, id, target string, publishing bool) ([]clientv3.Cmp, error) {
	present := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id), s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecyclePlanVerificationClaimHistoryKey(id, 1), s.lifecycleApprovalChallengeKey(id), s.fleetTargetKey(target)}
	absent := []string{s.lifecyclePlanVerificationRetryKey(id, 2), s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleApprovalDenialKey(id), s.reviewedLifecycleReservationKey(id), s.reviewedLifecycleAdmissionKey(id), s.reviewedLifecycleEffectStartKey(id)}
	if publishing {
		present = append(present, s.containedReviewRequestKey(id))
	} else {
		absent = append(absent, s.containedReviewRequestKey(id))
	}
	for _, schema := range []string{containedAdmissionSchema, containedStartSchema, containedObservedSchema} {
		absent = append(absent, s.containedPhaseKey(id, schema))
	}
	var ops []clientv3.Op
	for _, key := range present {
		ops = append(ops, clientv3.OpGet(key))
	}
	snap, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return nil, err
	}
	if len(snap.Responses) != len(present) {
		return nil, ErrLifecycleIntentConflict
	}
	var fence []clientv3.Cmp
	for i, key := range present {
		row := snap.Responses[i].GetResponseRange()
		if row == nil || len(row.Kvs) != 1 {
			return nil, ErrLifecycleIntentConflict
		}
		fence = append(fence, clientv3.Compare(clientv3.ModRevision(key), "=", row.Kvs[0].ModRevision))
	}
	for _, key := range absent {
		fence = append(fence, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
	}
	for _, prefix := range []string{s.lifecyclePlanVerificationDiagnosticKey(id, ""), s.lifecycleApprovalReviewHistoryPrefix(id), s.prefix + "/v3/fleet-lifecycle/approval-review-observations/" + id + "/"} {
		fence = append(fence, clientv3.Compare(clientv3.CreateRevision(prefix).WithPrefix(), "=", 0))
	}
	if err = s.checkContainedReviewScope(ctx, id, false); err != nil {
		return nil, err
	}
	return fence, nil
}

// The operator supplies intent, never a decision. Request identity must be
// obtained independently of the collector. Ambiguous writes require readback.
func (s *V3OperationStore) saveContainedReviewRequest(ctx context.Context, id, digest string, run uint64, actor, pin string, receipt ContainedBotReceipt) (containedReviewRequest, error) {
	var zero containedReviewRequest
	if s == nil || !canonicalContainedID(id) || !validLifecycleReviewID(run) || !validLifecycleDispatcher(actor) || !lifecycleSHA.MatchString(digest) {
		return zero, operator.ErrInvalid
	}
	c, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	if c.BindingSHA256 != digest {
		return zero, ErrLifecycleIntentConflict
	}
	fence, err := s.firstContainedReviewFence(ctx, id, c.Binding.TargetID, false)
	if err != nil {
		return zero, err
	}
	checked, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || checked != c {
		return zero, ErrLifecycleIntentConflict
	}
	r := containedReviewRequest{BotPin: pin, BotReceipt: receipt, Schema: containedRequestSchema, OperationID: id, TargetID: c.Binding.TargetID, ChallengeSHA256: digest, RequestRunID: run, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if receipt.RequestRunID != run || !receipt.valid(pin, c, r.RequestedAt) || r.RequestedAt.Before(c.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(containedRequestProof{Material: r, Signature: sig})
	if err != nil {
		return zero, err
	}
	txn, commitErr := s.kv.Txn(ctx).If(fence...).Then(clientv3.OpPut(s.containedReviewRequestKey(id), string(proof))).Commit()
	if commitErr != nil {
		// Resolve a lost reply by reading the exact signed bytes. Never retry.
		rows, e := s.kv.Get(ctx, s.containedReviewRequestKey(id))
		if e != nil || len(rows.Kvs) != 1 || !bytes.Equal(rows.Kvs[0].Value, proof) {
			return zero, &store.AcceptanceIndeterminateError{Err: commitErr}
		}
	} else if !txn.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	got, err := s.readContainedReviewRequest(ctx, id)
	if err == nil && got != r {
		err = ErrLifecycleIntentConflict
	}
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	return got, nil
}
