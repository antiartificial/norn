package etcdstore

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

// LifecyclePlanSelection is a signed request to review one protected plan run.
// It is not a dispatch, approval, or authorization for a provider effect.
type LifecyclePlanSelection struct {
	SchemaVersion   string          `json:"schemaVersion"`
	OperationID     string          `json:"operationId"`
	TargetID        string          `json:"targetId"`
	Action          operator.Action `json:"action"`
	SourceCommit    string          `json:"sourceCommit"`
	PlanRunID       uint64          `json:"planRunId"`
	RequestedBy     string          `json:"requestedBy"`
	RequestedAt     time.Time       `json:"requestedAt"`
	AuthorizesApply bool            `json:"authorizesApply"`
}
type lifecyclePlanSelectionProof struct {
	Material  LifecyclePlanSelection    `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

const maxLifecyclePlanRunID uint64 = 1<<53 - 1

func (s *V3OperationStore) lifecyclePlanSelectionKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/plan-selections/" + id
}

func (s *V3OperationStore) readLifecyclePlanSelectionProof(ctx context.Context, id string) (LifecyclePlanSelection, error) {
	var zero LifecyclePlanSelection
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecyclePlanSelectionKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecyclePlanSelectionProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	item := proof.Material
	if item.SchemaVersion != "norn.fleet-lifecycle-plan-selection/v1" || item.OperationID != id || item.TargetID == "" || item.SourceCommit == "" || item.PlanRunID == 0 || item.PlanRunID > maxLifecyclePlanRunID || item.RequestedBy == "" || strings.TrimSpace(item.RequestedBy) != item.RequestedBy || len(item.RequestedBy) > 256 || item.RequestedAt.IsZero() || item.AuthorizesApply || item.Action == operator.ReconcileExternal {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return item, nil
}

func (s *V3OperationStore) ReadLifecyclePlanSelection(ctx context.Context, id string) (LifecyclePlanSelection, error) {
	var zero LifecyclePlanSelection
	item, err := s.readLifecyclePlanSelectionProof(ctx, id)
	if err != nil {
		return zero, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if op.TargetID != item.TargetID || op.SourceCommit != item.SourceCommit || op.Action != item.Action {
		return zero, ErrLifecycleIntentConflict
	}
	return item, nil
}

func (s *V3OperationStore) SelectLifecyclePlanRun(ctx context.Context, id string, runID uint64, actor string) (LifecyclePlanSelection, bool, error) {
	var zero LifecyclePlanSelection
	if s == nil || uuid.Validate(id) != nil || runID == 0 || runID > maxLifecyclePlanRunID || actor == "" || strings.TrimSpace(actor) != actor || len(actor) > 256 {
		return zero, false, operator.ErrInvalid
	}
	current, err := s.ReadLifecyclePlanSelection(ctx, id)
	if err == nil {
		if current.PlanRunID != runID {
			return zero, false, ErrLifecycleIntentConflict
		}
		return current, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	key := s.lifecycleIntentKey(id)
	rows, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, false, err
	}
	if len(rows.Kvs) != 1 {
		return zero, false, ErrNotFound
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if op.Action == operator.ReconcileExternal || op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil {
		return zero, false, ErrLifecycleIntentConflict
	}
	item := LifecyclePlanSelection{SchemaVersion: "norn.fleet-lifecycle-plan-selection/v1", OperationID: id, TargetID: op.TargetID, Action: op.Action, SourceCommit: op.SourceCommit, PlanRunID: runID, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(lifecyclePlanSelectionProof{Material: item, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	selectionKey := s.lifecyclePlanSelectionKey(id)
	result, err := s.kv.Txn(ctx).If(planningConditions(ctx, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(selectionKey), "=", 0))...).Then(clientv3.OpPut(selectionKey, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		current, readErr := s.ReadLifecyclePlanSelection(ctx, id)
		if readErr == nil && current.PlanRunID == runID {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return item, false, nil
}
