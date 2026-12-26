package etcdstore

// An operator asks for a reviewed execution, not an apply grant. The one-shot
// claim remains ambiguous until separately signed admission/start evidence.
import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleExecutionRequest struct {
	SchemaVersion   string          `json:"schemaVersion"`
	OperationID     string          `json:"operationId"`
	TargetID        string          `json:"targetId"`
	Action          operator.Action `json:"action"`
	PlanDigest      string          `json:"planDigest"`
	ChallengeSHA256 string          `json:"challengeSha256"`
	ReviewRunID     uint64          `json:"reviewRunId"`
	RequestedBy     string          `json:"requestedBy"`
	RequestedAt     time.Time       `json:"requestedAt"`
	AuthorizesApply bool            `json:"authorizesApply"`
}
type LifecycleExecutionClaim struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	AttemptID       string    `json:"attemptId"`
	ClaimedBy       string    `json:"claimedBy"`
	ClaimedAt       time.Time `json:"claimedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type LifecycleExecutionWithdrawal struct {
	SchemaVersion      string    `json:"schemaVersion"`
	OperationID        string    `json:"operationId"`
	TargetID           string    `json:"targetId"`
	ChallengeSHA256    string    `json:"challengeSha256"`
	ReviewRunID        uint64    `json:"reviewRunId"`
	WithdrawnBy        string    `json:"withdrawnBy"`
	WithdrawnAt        time.Time `json:"withdrawnAt"`
	RetiredClaimSHA256 string    `json:"retiredClaimSha256,omitempty"`
	AuthorizesApply    bool      `json:"authorizesApply"`
}
type LifecycleExecutionRequestView struct {
	Request         LifecycleExecutionRequest     `json:"request"`
	Claim           *LifecycleExecutionClaim      `json:"claim,omitempty"`
	RetiredClaim    *LifecycleExecutionClaim      `json:"retiredClaim,omitempty"`
	Withdrawal      *LifecycleExecutionWithdrawal `json:"withdrawal,omitempty"`
	Status          string                        `json:"status"`
	ReviewCurrent   bool                          `json:"reviewCurrent"`
	AuthorizesApply bool                          `json:"authorizesApply"`
}
type lifecycleExecutionRequestProof struct {
	Material  LifecycleExecutionRequest `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}
type lifecycleExecutionClaimProof struct {
	Material  LifecycleExecutionClaim   `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}
type lifecycleExecutionWithdrawalProof struct {
	Material  LifecycleExecutionWithdrawal `json:"material"`
	Signature store.AcceptanceSignature    `json:"signature"`
}

func (s *V3OperationStore) lifecycleExecutionRequestKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/execution-requests/" + id
}
func (s *V3OperationStore) lifecycleExecutionClaimKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/execution-claims/" + id
}
func (s *V3OperationStore) lifecycleExecutionWithdrawalKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/execution-withdrawals/" + id
}
func (s *V3OperationStore) lifecycleRetiredExecutionClaimKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/execution-retired-claims/" + id
}

// ordinaryLifecycleExecutionTarget excludes provider-free qualification
// targets from the ordinary executor lane. Their inert contained binding is
// evidence only and must never become an ordinary execution request or claim.
func ordinaryLifecycleExecutionTarget(target lifecycle.TargetIdentity) bool {
	if strings.EqualFold(strings.TrimSpace(target.Provider), "none") {
		return false
	}
	backend, err := url.Parse(strings.TrimSpace(target.StateBackend))
	return err == nil && !strings.EqualFold(backend.Scheme, "contained")
}

func (s *V3OperationStore) ReadLifecycleExecutionRequest(ctx context.Context, id string) (LifecycleExecutionRequestView, error) {
	var zero LifecycleExecutionRequestView
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(s.lifecycleExecutionRequestKey(id)), clientv3.OpGet(s.lifecycleExecutionClaimKey(id)), clientv3.OpGet(s.lifecycleExecutionWithdrawalKey(id)), clientv3.OpGet(s.lifecycleRetiredExecutionClaimKey(id))).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 4 {
		return zero, ErrLifecycleIntentConflict
	}
	reqs, claims := rows.Responses[0].GetResponseRange().Kvs, rows.Responses[1].GetResponseRange().Kvs
	withdrawals := rows.Responses[2].GetResponseRange().Kvs
	retired := rows.Responses[3].GetResponseRange().Kvs
	if len(reqs) == 0 && len(claims) == 0 && len(withdrawals) == 0 && len(retired) == 0 {
		return zero, ErrNotFound
	}
	if len(reqs) != 1 || len(claims) > 1 || len(withdrawals) > 1 || len(retired) > 1 || (len(retired) == 1 && len(withdrawals) != 1) || (len(withdrawals) == 1 && (len(claims) != 1 || !bytes.Equal(claims[0].Value, withdrawals[0].Value))) {
		return zero, ErrLifecycleIntentConflict
	}
	var p lifecycleExecutionRequestProof
	if json.Unmarshal(reqs[0].Value, &p) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	req := p.Material
	if req.SchemaVersion != "norn.fleet-lifecycle-execution-request/v1" || req.OperationID != id || !lifecycleTargetID.MatchString(req.TargetID) || req.Action == operator.ReconcileExternal || !lifecycleSHA.MatchString(req.PlanDigest) || !lifecycleSHA.MatchString(req.ChallengeSHA256) || !validLifecycleReviewID(req.ReviewRunID) || !validLifecycleDispatcher(req.RequestedBy) || req.RequestedAt.IsZero() || req.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	if !ordinaryLifecycleExecutionTarget(challenge.Binding.Target) {
		return zero, ErrLifecycleIntentConflict
	}
	historical, err := s.ReadLifecycleApprovalReviewRun(ctx, id, req.ReviewRunID)
	if err != nil {
		return zero, err
	}
	if challenge.Binding.TargetID != req.TargetID || challenge.Binding.Action != req.Action || challenge.Binding.Plan.Digest != req.PlanDigest || challenge.BindingSHA256 != req.ChallengeSHA256 || historical.Evidence.ChallengeSHA256 != req.ChallengeSHA256 || historical.RecordedAt.After(req.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	current, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	view := LifecycleExecutionRequestView{Request: req, Status: "queued", ReviewCurrent: current.ReviewRunID == req.ReviewRunID && current.ChallengeSHA256 == req.ChallengeSHA256}
	if !view.ReviewCurrent {
		view.Status = "review_superseded"
	}
	if len(claims) == 1 && len(withdrawals) == 0 {
		var proof lifecycleExecutionClaimProof
		if json.Unmarshal(claims[0].Value, &proof) != nil {
			return zero, ErrLifecycleIntentConflict
		}
		claim := proof.Material
		if claim.SchemaVersion != "norn.fleet-lifecycle-execution-claim/v1" || claim.OperationID != id || uuid.Validate(claim.AttemptID) != nil || !validLifecycleDispatcher(claim.ClaimedBy) || claim.ClaimedAt.Before(req.RequestedAt) || claim.AuthorizesApply {
			return zero, ErrLifecycleIntentConflict
		}
		raw, err = json.Marshal(claim)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		view.Claim = &claim
		view.Status = "dispatch_unconfirmed"
	}
	if len(withdrawals) == 1 {
		var proof lifecycleExecutionWithdrawalProof
		if json.Unmarshal(withdrawals[0].Value, &proof) != nil {
			return zero, ErrLifecycleIntentConflict
		}
		v := proof.Material
		if v.SchemaVersion != "norn.fleet-lifecycle-execution-withdrawal/v1" || v.OperationID != id || v.TargetID != req.TargetID || v.ChallengeSHA256 != req.ChallengeSHA256 || v.ReviewRunID != req.ReviewRunID || !validLifecycleDispatcher(v.WithdrawnBy) || v.WithdrawnAt.Before(req.RequestedAt) || v.AuthorizesApply {
			return zero, ErrLifecycleIntentConflict
		}
		raw, err = json.Marshal(v)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		view.Withdrawal = &v
		view.Status = "withdrawn"
		if (v.RetiredClaimSHA256 == "" && len(retired) != 0) || (v.RetiredClaimSHA256 != "" && (!lifecycleSHA.MatchString(v.RetiredClaimSHA256) || len(retired) != 1)) {
			return zero, ErrLifecycleIntentConflict
		}
		if len(retired) == 1 {
			sum := sha256.Sum256(retired[0].Value)
			if hex.EncodeToString(sum[:]) != v.RetiredClaimSHA256 {
				return zero, ErrLifecycleIntentConflict
			}
			var archived lifecycleExecutionClaimProof
			if json.Unmarshal(retired[0].Value, &archived) != nil {
				return zero, ErrLifecycleIntentConflict
			}
			claim := archived.Material
			if claim.SchemaVersion != "norn.fleet-lifecycle-execution-claim/v1" || claim.OperationID != id || uuid.Validate(claim.AttemptID) != nil || !validLifecycleDispatcher(claim.ClaimedBy) || claim.ClaimedAt.Before(req.RequestedAt) || claim.ClaimedAt.After(v.WithdrawnAt) || claim.AuthorizesApply {
				return zero, ErrLifecycleIntentConflict
			}
			claimRaw, e := json.Marshal(claim)
			if e != nil {
				return zero, e
			}
			if e = s.signer.Verify(ctx, archived.Signature, claimRaw); e != nil {
				return zero, &store.AcceptanceSignatureError{Err: e}
			}
			view.RetiredClaim = &claim
		}
	}
	return view, nil
}

// WithdrawLifecycleExecution records an immutable withdrawal only before a
// claim. The transaction races the claimant on both keys; it cannot cancel an
// admitted or ambiguous effect, and replay only reopens the same receipt.
func (s *V3OperationStore) WithdrawLifecycleExecution(ctx context.Context, id, actor string) (LifecycleExecutionRequestView, bool, error) {
	var zero LifecycleExecutionRequestView
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	view, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if view.Status == "withdrawn" {
		return view, true, nil
	}
	if (view.Status != "queued" && view.Status != "review_superseded") || view.Claim != nil {
		return zero, false, ErrLifecycleIntentConflict
	}
	requestKey, claimKey, withdrawalKey := s.lifecycleExecutionRequestKey(id), s.lifecycleExecutionClaimKey(id), s.lifecycleExecutionWithdrawalKey(id)
	rows, err := s.kv.Get(ctx, requestKey)
	if err != nil {
		return zero, false, err
	}
	if len(rows.Kvs) != 1 {
		return zero, false, ErrLifecycleIntentConflict
	}
	checked, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil || checked.Request != view.Request || checked.Claim != nil || checked.Withdrawal != nil {
		return zero, false, ErrLifecycleIntentConflict
	}
	item := LifecycleExecutionWithdrawal{SchemaVersion: "norn.fleet-lifecycle-execution-withdrawal/v1", OperationID: id, TargetID: view.Request.TargetID, ChallengeSHA256: view.Request.ChallengeSHA256, ReviewRunID: view.Request.ReviewRunID, WithdrawnBy: actor, WithdrawnAt: time.Now().UTC().Truncate(time.Microsecond)}
	if item.WithdrawnAt.Before(view.Request.RequestedAt) {
		return zero, false, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(lifecycleExecutionWithdrawalProof{Material: item, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	txn, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Kvs[0].ModRevision),
		clientv3.Compare(clientv3.CreateRevision(claimKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(withdrawalKey), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleReservationKey(id)), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleAdmissionKey(id)), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleEffectStartKey(id)), "=", 0)).Then(clientv3.OpPut(withdrawalKey, string(proof)), clientv3.OpPut(claimKey, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		current, e := s.ReadLifecycleExecutionRequest(ctx, id)
		if e == nil && current.Status == "withdrawn" {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	view.Withdrawal = &item
	view.Status = "withdrawn"
	return view, false, nil
}

func (s *V3OperationStore) lifecycleExecutionReviewSnapshot(ctx context.Context, id string, review uint64, target string) ([]string, *clientv3.TxnResponse, error) {
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id), s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id), s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleApprovalReviewHistoryKey(id, review), s.lifecycleApprovalReviewObservationKey(id, review), s.fleetTargetKey(target), s.reviewedLifecycleReservationKey(id), s.reviewedLifecycleAdmissionKey(id), s.reviewedLifecycleEffectStartKey(id)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return nil, nil, err
	}
	if len(rows.Responses) != len(keys) {
		return nil, nil, ErrLifecycleIntentConflict
	}
	for i, row := range rows.Responses {
		count := len(row.GetResponseRange().Kvs)
		if (i < len(keys)-3 && count != 1) || (i >= len(keys)-3 && count != 0) {
			return nil, nil, ErrLifecycleIntentConflict
		}
	}
	return keys, rows, nil
}

func (s *V3OperationStore) RequestLifecycleExecution(ctx context.Context, id, actor string) (LifecycleExecutionRequestView, bool, error) {
	var zero LifecycleExecutionRequestView
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	current, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err == nil {
		return current, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if !ordinaryLifecycleExecutionTarget(challenge.Binding.Target) {
		return zero, false, ErrLifecycleIntentConflict
	}
	selection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, false, err
	}
	observed, err := s.ReadLifecycleApprovalReview(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if !lifecycleSHA.MatchString(challenge.Binding.Plan.SourceManifestSHA256) || challenge.Binding.Plan.TeardownOverlaySHA256 != "" {
		return zero, false, ErrLifecycleIntentConflict
	}
	keys, rows, err := s.lifecycleExecutionReviewSnapshot(ctx, id, selection.ReviewRunID, challenge.Binding.TargetID)
	if err != nil {
		return zero, false, err
	}
	checked, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || checked != challenge {
		return zero, false, ErrLifecycleIntentConflict
	}
	selected, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil || selected != selection {
		return zero, false, ErrLifecycleIntentConflict
	}
	review, err := s.ReadLifecycleApprovalReview(ctx, id)
	if err != nil || review != observed || review.Evidence.ReviewRunID != selection.ReviewRunID || review.Evidence.ChallengeSHA256 != challenge.BindingSHA256 {
		return zero, false, ErrLifecycleIntentConflict
	}
	item := LifecycleExecutionRequest{SchemaVersion: "norn.fleet-lifecycle-execution-request/v1", OperationID: id, TargetID: challenge.Binding.TargetID, Action: challenge.Binding.Action, PlanDigest: challenge.Binding.Plan.Digest, ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: selection.ReviewRunID, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if item.RequestedAt.Before(observed.RecordedAt) {
		return zero, false, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(lifecycleExecutionRequestProof{Material: item, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		values := rows.Responses[i].GetResponseRange().Kvs
		if len(values) == 0 {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", values[0].ModRevision))
		}
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.lifecycleExecutionRequestKey(id)), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecycleExecutionClaimKey(id)), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecycleExecutionWithdrawalKey(id)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.lifecycleExecutionRequestKey(id), string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		current, e := s.ReadLifecycleExecutionRequest(ctx, id)
		if e == nil {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return LifecycleExecutionRequestView{Request: item, Status: "queued", ReviewCurrent: true}, false, nil
}

func (s *V3OperationStore) ClaimLifecycleExecution(ctx context.Context, id, actor string) (LifecycleExecutionRequestView, error) {
	var zero LifecycleExecutionRequestView
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	if view.Status != "queued" || !view.ReviewCurrent || view.Claim != nil {
		return zero, ErrLifecycleIntentConflict
	}
	keys, rows, err := s.lifecycleExecutionReviewSnapshot(ctx, id, view.Request.ReviewRunID, view.Request.TargetID)
	if err != nil {
		return zero, err
	}
	requestRows, err := s.kv.Get(ctx, s.lifecycleExecutionRequestKey(id))
	if err != nil {
		return zero, err
	}
	if len(requestRows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	checked, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil || checked.Status != "queued" || checked.Request != view.Request || !checked.ReviewCurrent {
		return zero, ErrLifecycleIntentConflict
	}
	item := LifecycleExecutionClaim{SchemaVersion: "norn.fleet-lifecycle-execution-claim/v1", OperationID: id, AttemptID: uuid.NewString(), ClaimedBy: actor, ClaimedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if item.ClaimedAt.Before(view.Request.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleExecutionClaimProof{Material: item, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		values := rows.Responses[i].GetResponseRange().Kvs
		if len(values) == 0 {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", values[0].ModRevision))
		}
	}
	compares = append(compares, clientv3.Compare(clientv3.ModRevision(s.lifecycleExecutionRequestKey(id)), "=", requestRows.Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(s.lifecycleExecutionClaimKey(id)), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecycleExecutionWithdrawalKey(id)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.lifecycleExecutionClaimKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	view.Claim = &item
	view.Status = "dispatch_unconfirmed"
	return view, nil
}

func (s *V3OperationStore) ListLifecycleExecutionRequests(ctx context.Context, cursor string) ([]LifecycleExecutionRequestView, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/execution-requests/"
	start := prefix
	if cursor != "" {
		if uuid.Validate(cursor) != nil {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(128))
	if err != nil {
		return nil, "", err
	}
	items := make([]LifecycleExecutionRequestView, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if uuid.Validate(id) != nil {
			return nil, "", ErrLifecycleIntentConflict
		}
		last = id
		view, e := s.ReadLifecycleExecutionRequest(ctx, id)
		if e != nil {
			return nil, "", e
		}
		if view.Status == "queued" {
			items = append(items, view)
		}
	}
	if !rows.More {
		last = ""
	}
	return items, last, nil
}
