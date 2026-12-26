package etcdstore

// Preflight observations are bounded, historical diagnostics. They neither
// authorize effects nor establish current conditions or permission to retry.
import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleExecutionPreflightObservation struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	TargetID        string    `json:"targetId"`
	ChallengeSHA256 string    `json:"challengeSha256"`
	ReviewRunID     uint64    `json:"reviewRunId"`
	Code            string    `json:"code"`
	ReportedBy      string    `json:"reportedBy"`
	RecordedAt      time.Time `json:"recordedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type lifecycleExecutionPreflightProof struct {
	Material  LifecycleExecutionPreflightObservation `json:"material"`
	Signature store.AcceptanceSignature              `json:"signature"`
}

func validLifecycleExecutionPreflightCode(code string) bool {
	switch code {
	case "review_unconfirmed", "broker_unavailable", "containment_unavailable", "containment_unconfirmed", "isolation_unconfirmed", "protected_scope_unconfirmed", "executor_unavailable", "executor_not_ready", "source_unconfirmed", "state_unconfirmed", "authority_changed", "load_balancer_vpc_unknown", "load_balancer_vpc_protected":
		return true
	default:
		return false
	}
}
func (s *V3OperationStore) lifecycleExecutionPreflightKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/execution-preflights/" + id
}
func (s *V3OperationStore) ReadLifecycleExecutionPreflight(ctx context.Context, id string) (LifecycleExecutionPreflightObservation, error) {
	var zero LifecycleExecutionPreflightObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleExecutionPreflightKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleExecutionPreflightProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.fleet-lifecycle-execution-preflight/v1" || v.OperationID != id || !lifecycleTargetID.MatchString(v.TargetID) || !lifecycleSHA.MatchString(v.ChallengeSHA256) || !validLifecycleReviewID(v.ReviewRunID) || !validLifecycleExecutionPreflightCode(v.Code) || !validLifecycleDispatcher(v.ReportedBy) || v.RecordedAt.IsZero() || v.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	request, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	if v.TargetID != request.Request.TargetID || v.ChallengeSHA256 != request.Request.ChallengeSHA256 || v.ReviewRunID != request.Request.ReviewRunID || v.RecordedAt.Before(request.Request.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}

func (s *V3OperationStore) RecordLifecycleExecutionPreflight(ctx context.Context, id, actor, code string) (LifecycleExecutionPreflightObservation, error) {
	var zero LifecycleExecutionPreflightObservation
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(actor) || !validLifecycleExecutionPreflightCode(code) {
		return zero, operator.ErrInvalid
	}
	detailCode := ""
	if base := lifecyclePreflightDetailBase(code); base != "" {
		detailCode = code
		code = base
	}
	requestKey, claimKey, selectionKey, observationKey := s.lifecycleExecutionRequestKey(id), s.lifecycleExecutionClaimKey(id), s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleExecutionPreflightKey(id)
	detailKey := s.lifecycleExecutionPreflightDetailKey(id)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(claimKey), clientv3.OpGet(selectionKey), clientv3.OpGet(observationKey), clientv3.OpGet(detailKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 5 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 0 || len(rows.Responses[2].GetResponseRange().Kvs) != 1 || len(rows.Responses[3].GetResponseRange().Kvs) > 1 || len(rows.Responses[4].GetResponseRange().Kvs) > 1 {
		return zero, ErrLifecycleIntentConflict
	}
	view, err := s.ReadLifecycleExecutionRequest(ctx, id)
	if err != nil || view.Status != "queued" || !view.ReviewCurrent || view.Claim != nil {
		return zero, ErrLifecycleIntentConflict
	}
	prior, err := s.ReadLifecycleExecutionPreflight(ctx, id)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	if err == nil && prior.Code == code && prior.ReportedBy == actor {
		detail, detailErr := s.ReadLifecycleExecutionPreflightDetail(ctx, id, prior)
		if detailErr != nil && !errors.Is(detailErr, ErrNotFound) {
			return zero, detailErr
		}
		if (detailCode == "" && errors.Is(detailErr, ErrNotFound)) || (detailErr == nil && detail.Code == detailCode) {
			return prior, nil
		}
	}
	material := LifecycleExecutionPreflightObservation{SchemaVersion: "norn.fleet-lifecycle-execution-preflight/v1", OperationID: id, TargetID: view.Request.TargetID, ChallengeSHA256: view.Request.ChallengeSHA256, ReviewRunID: view.Request.ReviewRunID, Code: code, ReportedBy: actor, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if material.RecordedAt.Before(view.Request.RequestedAt) {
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
	proof, err := json.Marshal(lifecycleExecutionPreflightProof{Material: material, Signature: sig})
	if err != nil {
		return zero, err
	}
	cmps := []clientv3.Cmp{clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(claimKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecycleExecutionWithdrawalKey(id)), "=", 0), clientv3.Compare(clientv3.ModRevision(selectionKey), "=", rows.Responses[2].GetResponseRange().Kvs[0].ModRevision)}
	obs := rows.Responses[3].GetResponseRange().Kvs
	if len(obs) == 0 {
		cmps = append(cmps, clientv3.Compare(clientv3.CreateRevision(observationKey), "=", 0))
	} else {
		cmps = append(cmps, clientv3.Compare(clientv3.ModRevision(observationKey), "=", obs[0].ModRevision))
	}
	detailRows := rows.Responses[4].GetResponseRange().Kvs
	if len(detailRows) == 0 {
		cmps = append(cmps, clientv3.Compare(clientv3.CreateRevision(detailKey), "=", 0))
	} else {
		cmps = append(cmps, clientv3.Compare(clientv3.ModRevision(detailKey), "=", detailRows[0].ModRevision))
	}
	mutations := []clientv3.Op{clientv3.OpPut(observationKey, string(proof))}
	if detailCode == "" {
		mutations = append(mutations, clientv3.OpDelete(detailKey))
	} else {
		observationSHA, e := lifecyclePreflightDigest(material)
		if e != nil {
			return zero, e
		}
		detail := LifecycleExecutionPreflightDetail{SchemaVersion: "norn.fleet-lifecycle-execution-preflight-detail/v1", OperationID: id, Code: detailCode, ObservationSHA256: observationSHA, ReportedBy: actor, RecordedAt: material.RecordedAt}
		detailRaw, e := json.Marshal(detail)
		if e != nil {
			return zero, e
		}
		detailSig, e := s.signer.Sign(ctx, detailRaw)
		if e != nil {
			return zero, e
		}
		detailProof, e := json.Marshal(lifecycleExecutionPreflightDetailProof{Material: detail, Signature: detailSig})
		if e != nil {
			return zero, e
		}
		mutations = append(mutations, clientv3.OpPut(detailKey, string(detailProof)))
	}
	tx, err := s.kv.Txn(ctx).If(cmps...).Then(mutations...).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return material, nil
}
