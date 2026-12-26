package etcdstore

// A topology request is durable operator intent. It neither creates a draft nor
// establishes that protected main, a plan, or provider state has been checked.
import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleTopologyDraftRequest struct {
	SchemaVersion   string             `json:"schemaVersion"`
	OperationID     string             `json:"operationId"`
	DraftID         string             `json:"draftId"`
	TargetID        string             `json:"targetId"`
	SourceCommit    string             `json:"sourceCommit"`
	Change          fleet.PoolProposal `json:"change"`
	RequestedBy     string             `json:"requestedBy"`
	RequestedAt     time.Time          `json:"requestedAt"`
	AuthorizesPlan  bool               `json:"authorizesPlan"`
	AuthorizesApply bool               `json:"authorizesApply"`
	ReleasesFence   bool               `json:"releasesFence"`
}

// ListLifecycleTopologyDraftRequests returns a bounded page of signed requests
// without a report. It does not claim work or establish verifier readiness.
func (s *V3OperationStore) ListLifecycleTopologyDraftRequests(ctx context.Context, cursor string) ([]LifecycleTopologyDraftRequest, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/topology-draft-requests/"
	start := prefix
	if cursor != "" {
		parts := strings.Split(cursor, "/")
		if len(parts) != 2 || !canonicalDraftID(parts[0]) || !canonicalDraftID(parts[1]) {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(128))
	if err != nil {
		return nil, "", err
	}
	items := make([]LifecycleTopologyDraftRequest, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		last = strings.TrimPrefix(string(row.Key), prefix)
		parts := strings.Split(last, "/")
		if len(parts) != 2 || !canonicalDraftID(parts[0]) || !canonicalDraftID(parts[1]) {
			return nil, "", ErrLifecycleIntentConflict
		}
		request, e := s.ReadLifecycleTopologyDraftRequest(ctx, parts[0], parts[1])
		if e != nil {
			return nil, "", e
		}
		report, e := s.ReadLifecycleTopologyDraft(ctx, parts[0], parts[1])
		if e == nil {
			if !reflect.DeepEqual(report.Change, request.Change) {
				return nil, "", ErrLifecycleIntentConflict
			}
			continue
		}
		if !errors.Is(e, ErrNotFound) {
			return nil, "", e
		}
		op, e := s.GetFleetLifecycleIntent(ctx, parts[0])
		if e != nil {
			return nil, "", e
		}
		if op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil {
			continue
		}
		_, e = s.ReadLifecyclePlanSelection(ctx, parts[0])
		if e == nil {
			continue
		}
		if !errors.Is(e, ErrNotFound) {
			return nil, "", e
		}
		items = append(items, request)
	}
	if !rows.More {
		last = ""
	}
	return items, last, nil
}

type lifecycleTopologyDraftRequestProof struct {
	Material  LifecycleTopologyDraftRequest `json:"material"`
	Signature store.AcceptanceSignature     `json:"signature"`
}
type LifecycleTopologyDraftRequestInput struct {
	Change fleet.PoolProposal `json:"change"`
}

func (v *LifecycleTopologyDraftRequestInput) UnmarshalJSON(raw []byte) error {
	if !exactDisclosureObject(raw, "change") {
		return operator.ErrInvalid
	}
	var outer map[string]json.RawMessage
	if json.Unmarshal(raw, &outer) != nil {
		return operator.ErrInvalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(outer["change"], &fields) != nil || len(fields) < 2 || len(fields) > 5 {
		return operator.ErrInvalid
	}
	if _, ok := fields["pool"]; !ok {
		return operator.ErrInvalid
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		switch key {
		case "pool", "size", "min", "desired", "max":
			keys = append(keys, key)
		default:
			return operator.ErrInvalid
		}
	}
	if !exactDisclosureObject(outer["change"], keys...) {
		return operator.ErrInvalid
	}
	type plain LifecycleTopologyDraftRequestInput
	var decoded plain
	if json.Unmarshal(raw, &decoded) != nil || !validTopologyRequestedChange(decoded.Change) {
		return operator.ErrInvalid
	}
	*v = LifecycleTopologyDraftRequestInput(decoded)
	return nil
}

var topologyRequestedPool = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,127}$`)

func validTopologyRequestedChange(c fleet.PoolProposal) bool {
	if !topologyRequestedPool.MatchString(c.Pool) || (c.Size == nil && c.Min == nil && c.Desired == nil && c.Max == nil) {
		return false
	}
	if c.Size != nil && (len(*c.Size) < 1 || len(*c.Size) > 128) {
		return false
	}
	for _, v := range []*int{c.Min, c.Desired, c.Max} {
		if v != nil && *v < 0 {
			return false
		}
	}
	return true
}
func cloneTopologyRequestedChange(c fleet.PoolProposal) fleet.PoolProposal {
	if c.Size != nil {
		v := *c.Size
		c.Size = &v
	}
	if c.Min != nil {
		v := *c.Min
		c.Min = &v
	}
	if c.Desired != nil {
		v := *c.Desired
		c.Desired = &v
	}
	if c.Max != nil {
		v := *c.Max
		c.Max = &v
	}
	return c
}
func (s *V3OperationStore) lifecycleTopologyRequestKey(operationID, draftID string) string {
	return s.prefix + "/v3/fleet-lifecycle/topology-draft-requests/" + operationID + "/" + draftID
}
func (s *V3OperationStore) ReadLifecycleTopologyDraftRequest(ctx context.Context, operationID, draftID string) (LifecycleTopologyDraftRequest, error) {
	var zero LifecycleTopologyDraftRequest
	if s == nil || !canonicalDraftID(operationID) || !canonicalDraftID(draftID) {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleTopologyRequestKey(operationID, draftID))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleTopologyDraftRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	item := proof.Material
	if item.SchemaVersion != "norn.fleet-lifecycle-topology-draft-request/v1" || item.OperationID != operationID || item.DraftID != draftID || item.TargetID != stagingDraftTarget() || !validTopologyRequestedChange(item.Change) || !validLifecycleDispatcher(item.RequestedBy) || item.RequestedAt.IsZero() || item.AuthorizesPlan || item.AuthorizesApply || item.ReleasesFence {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	op, err := s.GetFleetLifecycleIntent(ctx, operationID)
	if err != nil {
		return zero, err
	}
	if op.TargetID != item.TargetID || op.Action != operator.Change || op.SourceCommit != item.SourceCommit {
		return zero, ErrLifecycleIntentConflict
	}
	return item, nil
}
func (s *V3OperationStore) RequestLifecycleTopologyDraft(ctx context.Context, operationID, draftID, actor string, change fleet.PoolProposal) (LifecycleTopologyDraftRequest, bool, error) {
	var zero LifecycleTopologyDraftRequest
	if s == nil || !canonicalDraftID(operationID) || !canonicalDraftID(draftID) || !validLifecycleDispatcher(actor) || !validTopologyRequestedChange(change) {
		return zero, false, operator.ErrInvalid
	}
	change = cloneTopologyRequestedChange(change)
	prior, err := s.ReadLifecycleTopologyDraftRequest(ctx, operationID, draftID)
	if err == nil {
		if prior.RequestedBy == actor && reflect.DeepEqual(prior.Change, change) {
			return prior, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	opKey := s.lifecycleIntentKey(operationID)
	requestKey := s.lifecycleTopologyRequestKey(operationID, draftID)
	reportKey := s.lifecycleTopologyDraftKey(operationID, draftID)
	rows, err := s.kv.Get(ctx, opKey)
	if err != nil {
		return zero, false, err
	}
	if len(rows.Kvs) != 1 {
		return zero, false, ErrNotFound
	}
	op, err := s.GetFleetLifecycleIntent(ctx, operationID)
	if err != nil {
		return zero, false, err
	}
	if op.TargetID != stagingDraftTarget() || op.Action != operator.Change || op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil {
		return zero, false, ErrLifecycleIntentConflict
	}
	targetKey := s.fleetTargetKey(op.TargetID)
	targetRows, err := s.kv.Get(ctx, targetKey)
	if err != nil {
		return zero, false, err
	}
	if len(targetRows.Kvs) != 1 {
		return zero, false, ErrLifecycleIntentConflict
	}
	target, err := s.GetFleetTarget(ctx, op.TargetID)
	if err != nil || target == nil || target.TargetID != op.TargetID {
		return zero, false, ErrLifecycleIntentConflict
	}
	item := LifecycleTopologyDraftRequest{SchemaVersion: "norn.fleet-lifecycle-topology-draft-request/v1", OperationID: operationID, DraftID: draftID, TargetID: op.TargetID, SourceCommit: op.SourceCommit, Change: change, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	encoded, err := json.Marshal(lifecycleTopologyDraftRequestProof{Material: item, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	result, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(opKey), "=", rows.Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(targetKey), "=", targetRows.Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(requestKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(reportKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecyclePlanSelectionKey(operationID)), "=", 0)).Then(clientv3.OpPut(requestKey, string(encoded))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		current, e := s.ReadLifecycleTopologyDraftRequest(ctx, operationID, draftID)
		if e == nil && current.RequestedBy == actor && reflect.DeepEqual(current.Change, change) {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return item, false, nil
}

// ListLifecycleTopologyRequestsForOperation returns historical signed requests,
// including completed and superseded requests. It does not indicate progress.
// UUID ordering is not a snapshot: concurrent inserts before a cursor require
// a new scan from the beginning.
func (s *V3OperationStore) ListLifecycleTopologyRequestsForOperation(ctx context.Context, operationID, cursor string) ([]LifecycleTopologyDraftRequest, string, error) {
	const limit = 50
	if s == nil || !canonicalDraftID(operationID) || (cursor != "" && !canonicalDraftID(cursor)) {
		return nil, "", operator.ErrInvalid
	}
	op, err := s.GetFleetLifecycleIntent(ctx, operationID)
	if err != nil {
		return nil, "", err
	}
	if op.Action != operator.Change || op.TargetID != stagingDraftTarget() {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/topology-draft-requests/" + operationID + "/"
	start := prefix
	if cursor != "" {
		if _, err := s.ReadLifecycleTopologyDraftRequest(ctx, operationID, cursor); err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil, "", operator.ErrInvalid
			}
			return nil, "", err
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(limit+1), clientv3.WithSort(clientv3.SortByKey, clientv3.SortAscend))
	if err != nil {
		return nil, "", err
	}
	more := len(rows.Kvs) > limit
	if more {
		rows.Kvs = rows.Kvs[:limit]
	}
	items := make([]LifecycleTopologyDraftRequest, 0, len(rows.Kvs))
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if !canonicalDraftID(id) || string(row.Key) != prefix+id {
			return nil, "", ErrLifecycleIntentConflict
		}
		item, err := s.ReadLifecycleTopologyDraftRequest(ctx, operationID, id)
		if err != nil {
			return nil, "", err
		}
		items = append(items, item)
	}
	next := ""
	if more {
		next = items[len(items)-1].DraftID
	}
	return items, next, nil
}
