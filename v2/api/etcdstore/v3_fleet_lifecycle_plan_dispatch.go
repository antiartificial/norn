package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecyclePlanVerificationRequest struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	TargetID        string    `json:"targetId"`
	PlanRunID       uint64    `json:"planRunId"`
	RequestedBy     string    `json:"requestedBy"`
	RequestedAt     time.Time `json:"requestedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type LifecyclePlanVerificationClaim struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	PlanRunID       uint64    `json:"planRunId"`
	AttemptID       string    `json:"attemptId"`
	Generation      uint64    `json:"generation"`
	ClaimedBy       string    `json:"claimedBy"`
	ClaimedAt       time.Time `json:"claimedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type LifecyclePlanVerificationRetry struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	PlanRunID         uint64    `json:"planRunId"`
	Generation        uint64    `json:"generation"`
	PreviousAttemptID string    `json:"previousAttemptId"`
	RequestedBy       string    `json:"requestedBy"`
	RequestedAt       time.Time `json:"requestedAt"`
	AuthorizesApply   bool      `json:"authorizesApply"`
}
type LifecyclePlanVerificationDiagnostic struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	PlanRunID       uint64    `json:"planRunId"`
	AttemptID       string    `json:"attemptId"`
	Generation      uint64    `json:"generation"`
	Code            string    `json:"code"`
	ReportedBy      string    `json:"reportedBy"`
	RecordedAt      time.Time `json:"recordedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type lifecyclePlanVerificationDiagnosticProof struct {
	Material  LifecyclePlanVerificationDiagnostic `json:"material"`
	Signature store.AcceptanceSignature           `json:"signature"`
}
type LifecyclePlanVerificationView struct {
	Request         LifecyclePlanVerificationRequest     `json:"request"`
	Claim           *LifecyclePlanVerificationClaim      `json:"claim,omitempty"`
	Retry           *LifecyclePlanVerificationRetry      `json:"retry,omitempty"`
	ClaimedRetry    *LifecyclePlanVerificationRetry      `json:"claimedRetry,omitempty"`
	Diagnostic      *LifecyclePlanVerificationDiagnostic `json:"diagnostic,omitempty"`
	Status          string                               `json:"status"`
	AuthorizesApply bool                                 `json:"authorizesApply"`
}
type lifecyclePlanVerificationRequestProof struct {
	Material  LifecyclePlanVerificationRequest `json:"material"`
	Signature store.AcceptanceSignature        `json:"signature"`
}
type lifecyclePlanVerificationClaimProof struct {
	Material  LifecyclePlanVerificationClaim `json:"material"`
	Signature store.AcceptanceSignature      `json:"signature"`
}
type lifecyclePlanVerificationRetryProof struct {
	Material  LifecyclePlanVerificationRetry `json:"material"`
	Signature store.AcceptanceSignature      `json:"signature"`
}

func (s *V3OperationStore) lifecyclePlanVerificationKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/plan-verifications/" + id
}
func (s *V3OperationStore) lifecyclePlanVerificationClaimKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/plan-verification-claims/" + id
}
func (s *V3OperationStore) lifecyclePlanVerificationClaimHistoryKey(id string, generation uint64) string {
	return fmt.Sprintf("%s/v3/fleet-lifecycle/plan-verification-claim-history/%s/%020d", s.prefix, id, generation)
}
func (s *V3OperationStore) lifecyclePlanVerificationRetryKey(id string, generation uint64) string {
	return fmt.Sprintf("%s/v3/fleet-lifecycle/plan-verification-retries/%s/%020d", s.prefix, id, generation)
}
func (s *V3OperationStore) lifecyclePlanVerificationDiagnosticKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/plan-verification-diagnostics/" + id + "/" + attempt
}

func validLifecycleDispatcher(id string) bool {
	return id != "" && len(id) <= 256 && strings.TrimSpace(id) == id
}

func (s *V3OperationStore) readLifecyclePlanVerificationRetry(ctx context.Context, id string, generation uint64) (LifecyclePlanVerificationRetry, error) {
	var zero LifecyclePlanVerificationRetry
	rows, err := s.kv.Get(ctx, s.lifecyclePlanVerificationRetryKey(id, generation))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecyclePlanVerificationRetryProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	r := proof.Material
	if r.SchemaVersion != "norn.fleet-lifecycle-plan-verification-retry/v1" || r.OperationID != id || r.PlanRunID == 0 || r.Generation != generation || generation < 2 || uuid.Validate(r.PreviousAttemptID) != nil || !validLifecycleDispatcher(r.RequestedBy) || r.RequestedAt.IsZero() || r.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return r, nil
}

func (s *V3OperationStore) ReadLifecyclePlanVerification(ctx context.Context, id string) (LifecyclePlanVerificationView, error) {
	var zero LifecyclePlanVerificationView
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecyclePlanVerificationKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecyclePlanVerificationRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	req := proof.Material
	selection, err := s.ReadLifecyclePlanSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	if req.SchemaVersion != "norn.fleet-lifecycle-plan-verification-request/v1" || req.OperationID != id || req.TargetID != selection.TargetID || req.PlanRunID != selection.PlanRunID || !validLifecycleDispatcher(req.RequestedBy) || req.RequestedAt.IsZero() || req.RequestedAt.Before(selection.RequestedAt) || req.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	view := LifecyclePlanVerificationView{Request: req, Status: "queued"}
	claims, err := s.kv.Get(ctx, s.lifecyclePlanVerificationClaimKey(id))
	if err != nil {
		return zero, err
	}
	if len(claims.Kvs) > 1 {
		return zero, ErrLifecycleIntentConflict
	}
	if len(claims.Kvs) == 1 {
		var p lifecyclePlanVerificationClaimProof
		if json.Unmarshal(claims.Kvs[0].Value, &p) != nil {
			return zero, ErrLifecycleIntentConflict
		}
		claim := p.Material
		if claim.SchemaVersion != "norn.fleet-lifecycle-plan-verification-claim/v1" || claim.OperationID != id || claim.PlanRunID != req.PlanRunID || uuid.Validate(claim.AttemptID) != nil || claim.Generation == 0 || claim.Generation > 1000000 || !validLifecycleDispatcher(claim.ClaimedBy) || claim.ClaimedAt.Before(req.RequestedAt) || claim.AuthorizesApply {
			return zero, ErrLifecycleIntentConflict
		}
		raw, err = json.Marshal(claim)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		history, err := s.kv.Get(ctx, s.lifecyclePlanVerificationClaimHistoryKey(id, claim.Generation))
		if err != nil {
			return zero, err
		}
		if len(history.Kvs) != 1 || string(history.Kvs[0].Value) != string(claims.Kvs[0].Value) {
			return zero, ErrLifecycleIntentConflict
		}
		if claim.Generation > 1 {
			retry, e := s.readLifecyclePlanVerificationRetry(ctx, id, claim.Generation)
			if e != nil || retry.PlanRunID != claim.PlanRunID || claim.ClaimedAt.Before(retry.RequestedAt) {
				return zero, ErrLifecycleIntentConflict
			}
			previous, e := s.kv.Get(ctx, s.lifecyclePlanVerificationClaimHistoryKey(id, claim.Generation-1))
			if e != nil || len(previous.Kvs) != 1 {
				return zero, ErrLifecycleIntentConflict
			}
			var previousProof lifecyclePlanVerificationClaimProof
			if json.Unmarshal(previous.Kvs[0].Value, &previousProof) != nil || previousProof.Material.AttemptID != retry.PreviousAttemptID || previousProof.Material.OperationID != id || previousProof.Material.PlanRunID != claim.PlanRunID || previousProof.Material.Generation != claim.Generation-1 {
				return zero, ErrLifecycleIntentConflict
			}
			previousRaw, e := json.Marshal(previousProof.Material)
			if e != nil {
				return zero, e
			}
			if e = s.signer.Verify(ctx, previousProof.Signature, previousRaw); e != nil {
				return zero, &store.AcceptanceSignatureError{Err: e}
			}
			view.ClaimedRetry = &retry
		}
		view.Claim = &claim
		view.Status = "dispatch_unconfirmed"
		diagnostics, e := s.kv.Get(ctx, s.lifecyclePlanVerificationDiagnosticKey(id, claim.AttemptID))
		if e != nil {
			return zero, e
		}
		if len(diagnostics.Kvs) > 1 {
			return zero, ErrLifecycleIntentConflict
		}
		if len(diagnostics.Kvs) == 1 {
			var diagnostic lifecyclePlanVerificationDiagnosticProof
			if json.Unmarshal(diagnostics.Kvs[0].Value, &diagnostic) != nil || diagnostic.Material.SchemaVersion != "norn.fleet-lifecycle-plan-verification-diagnostic/v1" ||
				diagnostic.Material.OperationID != id || diagnostic.Material.PlanRunID != claim.PlanRunID || diagnostic.Material.AttemptID != claim.AttemptID ||
				diagnostic.Material.Generation != claim.Generation || !validLifecyclePlanDiagnostic(diagnostic.Material.Code) || diagnostic.Material.ReportedBy != claim.ClaimedBy ||
				diagnostic.Material.RecordedAt.Before(claim.ClaimedAt) || diagnostic.Material.AuthorizesApply {
				return zero, ErrLifecycleIntentConflict
			}
			diagnosticRaw, e := json.Marshal(diagnostic.Material)
			if e != nil {
				return zero, e
			}
			if e = s.signer.Verify(ctx, diagnostic.Signature, diagnosticRaw); e != nil {
				return zero, &store.AcceptanceSignatureError{Err: e}
			}
			view.Diagnostic = &diagnostic.Material
		}
		retry, e := s.readLifecyclePlanVerificationRetry(ctx, id, claim.Generation+1)
		if e == nil {
			if retry.PlanRunID != claim.PlanRunID || retry.PreviousAttemptID != claim.AttemptID || retry.RequestedAt.Before(claim.ClaimedAt) {
				return zero, ErrLifecycleIntentConflict
			}
			view.Retry = &retry
			view.Status = "retry_queued"
		} else if !errors.Is(e, ErrNotFound) {
			return zero, e
		}
	}
	review, err := s.ReadLifecyclePlanReview(ctx, id)
	if err == nil {
		if view.Claim == nil || view.Retry != nil || view.Diagnostic != nil || review.PlanRunID != req.PlanRunID || review.VerificationAttemptID != view.Claim.AttemptID {
			return zero, ErrLifecycleIntentConflict
		}
		view.Status = "review_recorded"
	} else if !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	return view, nil
}

func validLifecyclePlanDiagnostic(code string) bool {
	return code == "plan_checks_unqualified" || code == "plan_state_review_required" || code == "plan_inputs_changed"
}

// RecordLifecyclePlanVerificationDiagnostic preserves one bounded, non-authorizing
// report for the current verification attempt. Retry fences late publication.
func (s *V3OperationStore) RecordLifecyclePlanVerificationDiagnostic(ctx context.Context, id, attempt, verifier, code string) (LifecyclePlanVerificationView, error) {
	var zero LifecyclePlanVerificationView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || !validLifecycleDispatcher(verifier) || !validLifecyclePlanDiagnostic(code) {
		return zero, operator.ErrInvalid
	}
	requestKey, claimKey := s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id)
	diagnosticKey, proofKey := s.lifecyclePlanVerificationDiagnosticKey(id, attempt), s.lifecyclePlanProofKey(id)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(claimKey), clientv3.OpGet(diagnosticKey), clientv3.OpGet(proofKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 4 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 1 || len(rows.Responses[2].GetResponseRange().Kvs) > 1 || len(rows.Responses[3].GetResponseRange().Kvs) != 0 {
		return zero, ErrLifecycleIntentConflict
	}
	view, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil || view.Claim == nil || view.Claim.AttemptID != attempt || view.Claim.ClaimedBy != verifier || view.Retry != nil || view.Status != "dispatch_unconfirmed" {
		return zero, ErrLifecycleIntentConflict
	}
	if view.Diagnostic != nil {
		if view.Diagnostic.Code != code {
			return zero, ErrLifecycleIntentConflict
		}
		return view, nil
	}
	material := LifecyclePlanVerificationDiagnostic{SchemaVersion: "norn.fleet-lifecycle-plan-verification-diagnostic/v1", OperationID: id, PlanRunID: view.Request.PlanRunID, AttemptID: attempt, Generation: view.Claim.Generation, Code: code, ReportedBy: verifier, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if material.RecordedAt.Before(view.Claim.ClaimedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(material)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	encoded, err := json.Marshal(lifecyclePlanVerificationDiagnosticProof{Material: material, Signature: sig})
	if err != nil {
		return zero, err
	}
	txn, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision),
		clientv3.Compare(clientv3.ModRevision(claimKey), "=", rows.Responses[1].GetResponseRange().Kvs[0].ModRevision),
		clientv3.Compare(clientv3.CreateRevision(diagnosticKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(proofKey), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(s.lifecyclePlanVerificationRetryKey(id, view.Claim.Generation+1)), "=", 0)).Then(clientv3.OpPut(diagnosticKey, string(encoded))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	view.Diagnostic = &material
	return view, nil
}

func (s *V3OperationStore) RequestLifecyclePlanVerification(ctx context.Context, id, actor string) (LifecyclePlanVerificationView, bool, error) {
	var zero LifecyclePlanVerificationView
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	current, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err == nil {
		return current, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	opKey, selectionKey := s.lifecycleIntentKey(id), s.lifecyclePlanSelectionKey(id)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(opKey), clientv3.OpGet(selectionKey)).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(rows.Responses) != 2 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 1 {
		return zero, false, ErrLifecycleIntentConflict
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, false, err
	}
	selection, err := s.ReadLifecyclePlanSelection(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil {
		return zero, false, ErrLifecycleIntentConflict
	}
	req := LifecyclePlanVerificationRequest{SchemaVersion: "norn.fleet-lifecycle-plan-verification-request/v1", OperationID: id, TargetID: op.TargetID, PlanRunID: selection.PlanRunID, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if req.RequestedAt.Before(selection.RequestedAt) {
		return zero, false, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	encoded, err := json.Marshal(lifecyclePlanVerificationRequestProof{Material: req, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	key := s.lifecyclePlanVerificationKey(id)
	result, err := s.kv.Txn(ctx).If(planningConditions(ctx, clientv3.Compare(clientv3.ModRevision(opKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(selectionKey), "=", rows.Responses[1].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(key), "=", 0))...).Then(clientv3.OpPut(key, string(encoded))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		current, e := s.ReadLifecyclePlanVerification(ctx, id)
		if e == nil {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return LifecyclePlanVerificationView{Request: req, Status: "queued"}, false, nil
}

func (s *V3OperationStore) ClaimLifecyclePlanVerification(ctx context.Context, id, verifier string) (LifecyclePlanVerificationView, error) {
	var zero LifecyclePlanVerificationView
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(verifier) {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil {
		return zero, err
	}
	if (view.Status != "queued" || view.Claim != nil) && (view.Status != "retry_queued" || view.Claim == nil || view.Retry == nil) {
		return zero, ErrLifecycleIntentConflict
	}
	requestKey, selectionKey, opKey, claimKey := s.lifecyclePlanVerificationKey(id), s.lifecyclePlanSelectionKey(id), s.lifecycleIntentKey(id), s.lifecyclePlanVerificationClaimKey(id)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(selectionKey), clientv3.OpGet(opKey), clientv3.OpGet(claimKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 4 {
		return zero, ErrLifecycleIntentConflict
	}
	for _, r := range rows.Responses[:3] {
		if len(r.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleIntentConflict
		}
	}
	checked, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil || checked.Status != view.Status || checked.Request != view.Request || (view.Claim != nil && (checked.Claim == nil || *checked.Claim != *view.Claim)) || (view.Retry != nil && (checked.Retry == nil || *checked.Retry != *view.Retry)) {
		return zero, ErrLifecycleIntentConflict
	}
	generation := uint64(1)
	if view.Retry != nil {
		generation = view.Retry.Generation
	}
	claim := LifecyclePlanVerificationClaim{SchemaVersion: "norn.fleet-lifecycle-plan-verification-claim/v1", OperationID: id, PlanRunID: view.Request.PlanRunID, AttemptID: uuid.NewString(), Generation: generation, ClaimedBy: verifier, ClaimedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if claim.ClaimedAt.Before(view.Request.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	if view.Retry != nil && claim.ClaimedAt.Before(view.Retry.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(claim)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	encoded, err := json.Marshal(lifecyclePlanVerificationClaimProof{Material: claim, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := []clientv3.Cmp{clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(selectionKey), "=", rows.Responses[1].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(opKey), "=", rows.Responses[2].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(s.lifecyclePlanVerificationClaimHistoryKey(id, generation)), "=", 0)}
	claimRows := rows.Responses[3].GetResponseRange().Kvs
	if generation == 1 {
		if len(claimRows) != 0 {
			return zero, ErrLifecycleIntentConflict
		}
		compares = append(compares, clientv3.Compare(clientv3.CreateRevision(claimKey), "=", 0))
	} else {
		if len(claimRows) != 1 {
			return zero, ErrLifecycleIntentConflict
		}
		retryKey := s.lifecyclePlanVerificationRetryKey(id, generation)
		retryRows, e := s.kv.Get(ctx, retryKey)
		if e != nil {
			return zero, e
		}
		if len(retryRows.Kvs) != 1 {
			return zero, ErrLifecycleIntentConflict
		}
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(claimKey), "=", claimRows[0].ModRevision), clientv3.Compare(clientv3.ModRevision(retryKey), "=", retryRows.Kvs[0].ModRevision))
	}
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(claimKey, string(encoded)), clientv3.OpPut(s.lifecyclePlanVerificationClaimHistoryKey(id, generation), string(encoded))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	view.Claim = &claim
	view.ClaimedRetry = view.Retry
	view.Retry = nil
	view.Diagnostic = nil
	view.Status = "dispatch_unconfirmed"
	return view, nil
}

func (s *V3OperationStore) ListLifecyclePlanVerifications(ctx context.Context, cursor string) ([]LifecyclePlanVerificationView, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/plan-verifications/"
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
	result := make([]LifecyclePlanVerificationView, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if uuid.Validate(id) != nil {
			return nil, "", ErrLifecycleIntentConflict
		}
		last = id
		view, e := s.ReadLifecyclePlanVerification(ctx, id)
		if e != nil {
			return nil, "", e
		}
		if view.Status == "queued" || view.Status == "retry_queued" {
			result = append(result, view)
		}
	}
	if !rows.More {
		last = ""
	}
	return result, last, nil
}

// RetryLifecyclePlanVerification requests another read-only verification
// attempt and immediately fences publication by the previous attempt. It does
// not assert whether the old dispatch was sent and never authorizes apply.
func (s *V3OperationStore) RetryLifecyclePlanVerification(ctx context.Context, id, expectedAttemptID, actor string) (LifecyclePlanVerificationView, bool, error) {
	var zero LifecyclePlanVerificationView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(expectedAttemptID) != nil || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	view, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if view.Status == "retry_queued" && view.Retry != nil && view.Retry.PreviousAttemptID == expectedAttemptID {
		return view, true, nil
	}
	if view.Status != "dispatch_unconfirmed" || view.Claim == nil || view.Claim.AttemptID != expectedAttemptID || view.Claim.Generation >= 1000000 {
		return zero, false, ErrLifecycleIntentConflict
	}
	requestKey, selectionKey, opKey, claimKey := s.lifecyclePlanVerificationKey(id), s.lifecyclePlanSelectionKey(id), s.lifecycleIntentKey(id), s.lifecyclePlanVerificationClaimKey(id)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(selectionKey), clientv3.OpGet(opKey), clientv3.OpGet(claimKey)).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(rows.Responses) != 4 {
		return zero, false, ErrLifecycleIntentConflict
	}
	for _, r := range rows.Responses {
		if len(r.GetResponseRange().Kvs) != 1 {
			return zero, false, ErrLifecycleIntentConflict
		}
	}
	checked, err := s.ReadLifecyclePlanVerification(ctx, id)
	if err != nil || checked.Status != "dispatch_unconfirmed" || checked.Claim == nil || *checked.Claim != *view.Claim {
		return zero, false, ErrLifecycleIntentConflict
	}
	retry := LifecyclePlanVerificationRetry{SchemaVersion: "norn.fleet-lifecycle-plan-verification-retry/v1", OperationID: id, PlanRunID: view.Request.PlanRunID, Generation: view.Claim.Generation + 1, PreviousAttemptID: view.Claim.AttemptID, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if retry.RequestedAt.Before(view.Claim.ClaimedAt) {
		return zero, false, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(retry)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	encoded, err := json.Marshal(lifecyclePlanVerificationRetryProof{Material: retry, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	retryKey := s.lifecyclePlanVerificationRetryKey(id, retry.Generation)
	result, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(selectionKey), "=", rows.Responses[1].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(opKey), "=", rows.Responses[2].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(claimKey), "=", rows.Responses[3].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(retryKey), "=", 0)).Then(clientv3.OpPut(retryKey, string(encoded))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		current, e := s.ReadLifecyclePlanVerification(ctx, id)
		if e == nil && current.Status == "retry_queued" && current.Retry != nil && current.Retry.Generation == retry.Generation && current.Retry.PreviousAttemptID == expectedAttemptID {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	view.Retry = &retry
	view.Status = "retry_queued"
	return view, false, nil
}
