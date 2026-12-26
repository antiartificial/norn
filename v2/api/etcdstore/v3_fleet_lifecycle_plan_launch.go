package etcdstore

// A plan launch is non-authorizing, but a lost dispatch reply is still
// ambiguous. The authority records a single claim and never leases it for
// automatic replay by a replacement controller.
import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecyclePlanLaunchRequest struct {
	SchemaVersion   string          `json:"schemaVersion"`
	OperationID     string          `json:"operationId"`
	TargetID        string          `json:"targetId"`
	Action          operator.Action `json:"action"`
	SourceCommit    string          `json:"sourceCommit"`
	RequestedBy     string          `json:"requestedBy"`
	RequestedAt     time.Time       `json:"requestedAt"`
	AuthorizesApply bool            `json:"authorizesApply"`
}
type LifecyclePlanLaunchClaim struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	AttemptID       string    `json:"attemptId"`
	ClaimedBy       string    `json:"claimedBy"`
	ClaimedAt       time.Time `json:"claimedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type LifecyclePlanLaunchView struct {
	Request         LifecyclePlanLaunchRequest `json:"request"`
	Claim           *LifecyclePlanLaunchClaim  `json:"claim,omitempty"`
	Report          *LifecyclePlanLaunchReport `json:"report,omitempty"`
	Status          string                     `json:"status"`
	AuthorizesApply bool                       `json:"authorizesApply"`
}
type LifecyclePlanLaunchReport struct {
	SchemaVersion         string    `json:"schemaVersion"`
	OperationID           string    `json:"operationId"`
	AttemptID             string    `json:"attemptId"`
	RunID                 uint64    `json:"runId"`
	ReportedBy            string    `json:"reportedBy"`
	ReportedAt            time.Time `json:"reportedAt"`
	IndependentlyVerified bool      `json:"independentlyVerified"`
	AuthorizesApply       bool      `json:"authorizesApply"`
}
type lifecyclePlanLaunchRequestProof struct {
	Material  LifecyclePlanLaunchRequest `json:"material"`
	Signature store.AcceptanceSignature  `json:"signature"`
}
type lifecyclePlanLaunchClaimProof struct {
	Material  LifecyclePlanLaunchClaim  `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}
type lifecyclePlanLaunchReportProof struct {
	Material  LifecyclePlanLaunchReport `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) lifecyclePlanLaunchKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/plan-launches/" + id
}
func (s *V3OperationStore) lifecyclePlanLaunchClaimKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/plan-launch-claims/" + id
}
func (s *V3OperationStore) lifecyclePlanLaunchReportKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/plan-launch-reports/" + id
}

func (s *V3OperationStore) ReadLifecyclePlanLaunch(ctx context.Context, id string) (LifecyclePlanLaunchView, error) {
	var zero LifecyclePlanLaunchView
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(s.lifecyclePlanLaunchKey(id)), clientv3.OpGet(s.lifecyclePlanLaunchClaimKey(id)), clientv3.OpGet(s.lifecyclePlanLaunchReportKey(id))).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 3 {
		return zero, ErrLifecycleIntentConflict
	}
	reqs, claims := rows.Responses[0].GetResponseRange().Kvs, rows.Responses[1].GetResponseRange().Kvs
	reports := rows.Responses[2].GetResponseRange().Kvs
	if len(reqs) == 0 && len(claims) == 0 && len(reports) == 0 {
		return zero, ErrNotFound
	}
	if len(reqs) != 1 || len(claims) > 1 || len(reports) > 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecyclePlanLaunchRequestProof
	if json.Unmarshal(reqs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	req := proof.Material
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if req.SchemaVersion != "norn.fleet-lifecycle-plan-launch-request/v1" || req.OperationID != id || req.TargetID != op.TargetID || req.Action != op.Action || req.Action == operator.ReconcileExternal || req.SourceCommit != op.SourceCommit || !validLifecycleDispatcher(req.RequestedBy) || req.RequestedAt.IsZero() || req.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	view := LifecyclePlanLaunchView{Request: req, Status: "queued"}
	if len(claims) == 1 {
		var p lifecyclePlanLaunchClaimProof
		if json.Unmarshal(claims[0].Value, &p) != nil {
			return zero, ErrLifecycleIntentConflict
		}
		claim := p.Material
		if claim.SchemaVersion != "norn.fleet-lifecycle-plan-launch-claim/v1" || claim.OperationID != id || uuid.Validate(claim.AttemptID) != nil || !validLifecycleDispatcher(claim.ClaimedBy) || claim.ClaimedAt.Before(req.RequestedAt) || claim.AuthorizesApply {
			return zero, ErrLifecycleIntentConflict
		}
		raw, err = json.Marshal(claim)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		view.Claim = &claim
		view.Status = "dispatch_unconfirmed"
	}
	if len(reports) == 1 {
		var p lifecyclePlanLaunchReportProof
		if json.Unmarshal(reports[0].Value, &p) != nil || view.Claim == nil {
			return zero, ErrLifecycleIntentConflict
		}
		report := p.Material
		if report.SchemaVersion != "norn.fleet-lifecycle-plan-launch-report/v1" || report.OperationID != id || report.AttemptID != view.Claim.AttemptID || report.ReportedBy != view.Claim.ClaimedBy || report.RunID == 0 || report.RunID > maxLifecyclePlanRunID || report.ReportedAt.Before(view.Claim.ClaimedAt) || report.IndependentlyVerified || report.AuthorizesApply {
			return zero, ErrLifecycleIntentConflict
		}
		raw, err = json.Marshal(report)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		view.Report = &report
		view.Status = "dispatch_reported"
	}
	selection, err := s.ReadLifecyclePlanSelection(ctx, id)
	if err == nil {
		if selection.RequestedAt.Before(req.RequestedAt) {
			return zero, ErrLifecycleIntentConflict
		}
		view.Status = "run_selected"
	} else if !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	return view, nil
}

// RecordLifecyclePlanLaunchReport retains a launcher assertion, not an
// independently verified GitHub run, selection, approval, or apply grant.
func (s *V3OperationStore) RecordLifecyclePlanLaunchReport(ctx context.Context, id, attempt string, runID uint64, actor string) (LifecyclePlanLaunchView, bool, error) {
	var zero LifecyclePlanLaunchView
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || runID == 0 || runID > maxLifecyclePlanRunID || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	view, err := s.ReadLifecyclePlanLaunch(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if view.Claim == nil || view.Claim.AttemptID != attempt || view.Claim.ClaimedBy != actor {
		return zero, false, ErrLifecycleIntentConflict
	}
	if view.Report != nil {
		if view.Report.RunID == runID {
			return view, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	reqKey, claimKey, reportKey := s.lifecyclePlanLaunchKey(id), s.lifecyclePlanLaunchClaimKey(id), s.lifecyclePlanLaunchReportKey(id)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(reqKey), clientv3.OpGet(claimKey)).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(rows.Responses) != 2 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 1 {
		return zero, false, ErrLifecycleIntentConflict
	}
	checked, err := s.ReadLifecyclePlanLaunch(ctx, id)
	if err != nil || checked.Claim == nil || *checked.Claim != *view.Claim || checked.Report != nil {
		return zero, false, ErrLifecycleIntentConflict
	}
	report := LifecyclePlanLaunchReport{SchemaVersion: "norn.fleet-lifecycle-plan-launch-report/v1", OperationID: id, AttemptID: attempt, RunID: runID, ReportedBy: actor, ReportedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if report.ReportedAt.Before(view.Claim.ClaimedAt) {
		return zero, false, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	encoded, err := json.Marshal(lifecyclePlanLaunchReportProof{Material: report, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	result, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(reqKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(claimKey), "=", rows.Responses[1].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(reportKey), "=", 0)).Then(clientv3.OpPut(reportKey, string(encoded))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		current, e := s.ReadLifecyclePlanLaunch(ctx, id)
		if e == nil && current.Report != nil && current.Report.AttemptID == attempt && current.Report.RunID == runID && current.Report.ReportedBy == actor {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	view.Report = &report
	if view.Status != "run_selected" {
		view.Status = "dispatch_reported"
	}
	return view, false, nil
}

func (s *V3OperationStore) RequestLifecyclePlanLaunch(ctx context.Context, id, actor string) (LifecyclePlanLaunchView, bool, error) {
	var zero LifecyclePlanLaunchView
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	current, err := s.ReadLifecyclePlanLaunch(ctx, id)
	if err == nil {
		return current, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	opKey, selectionKey, requestKey := s.lifecycleIntentKey(id), s.lifecyclePlanSelectionKey(id), s.lifecyclePlanLaunchKey(id)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(opKey), clientv3.OpGet(selectionKey)).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(rows.Responses) != 2 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 0 {
		return zero, false, ErrLifecycleIntentConflict
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if op.Action == operator.ReconcileExternal || op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil {
		return zero, false, ErrLifecycleIntentConflict
	}
	req := LifecyclePlanLaunchRequest{SchemaVersion: "norn.fleet-lifecycle-plan-launch-request/v1", OperationID: id, TargetID: op.TargetID, Action: op.Action, SourceCommit: op.SourceCommit, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(req)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	encoded, err := json.Marshal(lifecyclePlanLaunchRequestProof{Material: req, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	result, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(opKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(selectionKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(requestKey), "=", 0)).Then(clientv3.OpPut(requestKey, string(encoded))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		current, e := s.ReadLifecyclePlanLaunch(ctx, id)
		if e == nil {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return LifecyclePlanLaunchView{Request: req, Status: "queued"}, false, nil
}

func (s *V3OperationStore) ClaimLifecyclePlanLaunch(ctx context.Context, id, actor string) (LifecyclePlanLaunchView, error) {
	var zero LifecyclePlanLaunchView
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadLifecyclePlanLaunch(ctx, id)
	if err != nil {
		return zero, err
	}
	if view.Status != "queued" || view.Claim != nil {
		return zero, ErrLifecycleIntentConflict
	}
	reqKey, claimKey, opKey, selectionKey := s.lifecyclePlanLaunchKey(id), s.lifecyclePlanLaunchClaimKey(id), s.lifecycleIntentKey(id), s.lifecyclePlanSelectionKey(id)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(reqKey), clientv3.OpGet(opKey), clientv3.OpGet(selectionKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 3 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 1 || len(rows.Responses[2].GetResponseRange().Kvs) != 0 {
		return zero, ErrLifecycleIntentConflict
	}
	checked, err := s.ReadLifecyclePlanLaunch(ctx, id)
	if err != nil || checked.Status != "queued" || checked.Request != view.Request {
		return zero, ErrLifecycleIntentConflict
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil {
		return zero, ErrLifecycleIntentConflict
	}
	claim := LifecyclePlanLaunchClaim{SchemaVersion: "norn.fleet-lifecycle-plan-launch-claim/v1", OperationID: id, AttemptID: uuid.NewString(), ClaimedBy: actor, ClaimedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if claim.ClaimedAt.Before(view.Request.RequestedAt) {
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
	encoded, err := json.Marshal(lifecyclePlanLaunchClaimProof{Material: claim, Signature: sig})
	if err != nil {
		return zero, err
	}
	result, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(reqKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(opKey), "=", rows.Responses[1].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(selectionKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(claimKey), "=", 0)).Then(clientv3.OpPut(claimKey, string(encoded))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	view.Claim = &claim
	view.Status = "dispatch_unconfirmed"
	return view, nil
}

func (s *V3OperationStore) ListLifecyclePlanLaunches(ctx context.Context, cursor string) ([]LifecyclePlanLaunchView, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/plan-launches/"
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
	items := make([]LifecyclePlanLaunchView, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if uuid.Validate(id) != nil {
			return nil, "", ErrLifecycleIntentConflict
		}
		last = id
		view, e := s.ReadLifecyclePlanLaunch(ctx, id)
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

// ListLifecycleReportedPlanLaunches returns reports awaiting non-authorizing
// selection and verification. A selected matching run remains visible until
// the verification request is durable, so an interrupted handoff can resume.
func (s *V3OperationStore) ListLifecycleReportedPlanLaunches(ctx context.Context, cursor string) ([]LifecyclePlanLaunchView, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/plan-launches/"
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
	items := make([]LifecyclePlanLaunchView, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if uuid.Validate(id) != nil {
			return nil, "", ErrLifecycleIntentConflict
		}
		last = id
		view, e := s.ReadLifecyclePlanLaunch(ctx, id)
		if e != nil {
			return nil, "", e
		}
		if view.Report == nil {
			continue
		}
		if view.Status == "dispatch_reported" {
			items = append(items, view)
			continue
		}
		if view.Status != "run_selected" {
			return nil, "", ErrLifecycleIntentConflict
		}
		selection, e := s.ReadLifecyclePlanSelection(ctx, id)
		if e != nil {
			return nil, "", e
		}
		if selection.PlanRunID != view.Report.RunID {
			continue
		}
		_, e = s.ReadLifecyclePlanVerification(ctx, id)
		if errors.Is(e, ErrNotFound) {
			items = append(items, view)
		} else if e != nil {
			return nil, "", e
		}
	}
	if !rows.More {
		last = ""
	}
	return items, last, nil
}
