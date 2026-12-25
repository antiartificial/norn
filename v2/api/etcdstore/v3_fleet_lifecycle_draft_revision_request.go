package etcdstore

// A revision request is durable, non-authorizing operator intent. It does not
// establish that a verifier ran or that the successor commit contains a draft.
import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleDraftRevisionRequest struct {
	SchemaVersion   string    `json:"schemaVersion"`
	PredecessorID   string    `json:"predecessorId"`
	DraftID         string    `json:"draftId"`
	SuccessorID     string    `json:"successorId"`
	TargetID        string    `json:"targetId"`
	SourceCommit    string    `json:"sourceCommit"`
	DocumentDigest  string    `json:"documentDigest"`
	RequestedBy     string    `json:"requestedBy"`
	RequestedAt     time.Time `json:"requestedAt"`
	AuthorizesPlan  bool      `json:"authorizesPlan"`
	AuthorizesApply bool      `json:"authorizesApply"`
	ReleasesFence   bool      `json:"releasesFence"`
}
type lifecycleDraftRevisionRequestProof struct {
	Material  LifecycleDraftRevisionRequest `json:"material"`
	Signature store.AcceptanceSignature     `json:"signature"`
}

func (s *V3OperationStore) lifecycleDraftRevisionRequestKey(old, draft, next string) string {
	return s.prefix + "/v3/fleet-lifecycle/draft-revision-requests/" + old + "/" + draft + "/" + next
}
func (s *V3OperationStore) ReadLifecycleDraftRevisionRequest(ctx context.Context, old, draft, next string) (LifecycleDraftRevisionRequest, error) {
	var zero LifecycleDraftRevisionRequest
	if s == nil || !validDraftRevisionIDs(old, draft, next) {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleDraftRevisionRequestKey(old, draft, next))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleDraftRevisionRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	item := proof.Material
	if item.SchemaVersion != "norn.fleet-lifecycle-draft-revision-request/v1" || item.PredecessorID != old || item.DraftID != draft || item.SuccessorID != next || item.TargetID != stagingDraftTarget() || !validLifecycleDispatcher(item.RequestedBy) || item.RequestedAt.IsZero() || item.AuthorizesPlan || item.AuthorizesApply || item.ReleasesFence {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	report, err := s.ReadLifecycleTopologyDraft(ctx, old, draft)
	if err != nil {
		return zero, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, next)
	if err != nil {
		return zero, err
	}
	if op.TargetID != item.TargetID || op.Action != operator.Change || op.SourceCommit != item.SourceCommit || item.SourceCommit == report.SourceCommit || report.ResultDigest != item.DocumentDigest || item.RequestedAt.Before(report.RecordedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	return item, nil
}
func (s *V3OperationStore) RequestLifecycleDraftRevision(ctx context.Context, old, draft, next, actor string) (LifecycleDraftRevisionRequest, bool, error) {
	var zero LifecycleDraftRevisionRequest
	if s == nil || !validDraftRevisionIDs(old, draft, next) || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	prior, err := s.ReadLifecycleDraftRevisionRequest(ctx, old, draft, next)
	if err == nil {
		if prior.RequestedBy == actor {
			return prior, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	keys := []string{s.lifecycleIntentKey(old), s.lifecycleTopologyDraftKey(old, draft), s.lifecycleIntentKey(next)}
	gets := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		gets = append(gets, clientv3.OpGet(key))
	}
	snap, err := s.kv.Txn(ctx).Then(gets...).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(snap.Responses) != len(keys) {
		return zero, false, ErrLifecycleIntentConflict
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+3)
	for i, key := range keys {
		row := snap.Responses[i].GetResponseRange()
		if row == nil || len(row.Kvs) != 1 {
			return zero, false, ErrLifecycleIntentConflict
		}
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", row.Kvs[0].ModRevision))
	}
	report, err := s.ReadLifecycleTopologyDraft(ctx, old, draft)
	if err != nil {
		return zero, false, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, next)
	if err != nil {
		return zero, false, err
	}
	if op.TargetID != stagingDraftTarget() || op.Action != operator.Change || op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil || op.SourceCommit == report.SourceCommit {
		return zero, false, ErrLifecycleIntentConflict
	}
	item := LifecycleDraftRevisionRequest{SchemaVersion: "norn.fleet-lifecycle-draft-revision-request/v1", PredecessorID: old, DraftID: draft, SuccessorID: next, TargetID: op.TargetID, SourceCommit: op.SourceCommit, DocumentDigest: report.ResultDigest, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(lifecycleDraftRevisionRequestProof{Material: item, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	key := s.lifecycleDraftRevisionRequestKey(old, draft, next)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecycleDraftRevisionKey(old, draft, next)), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecyclePlanSelectionKey(next)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		prior, e := s.ReadLifecycleDraftRevisionRequest(ctx, old, draft, next)
		if e == nil && prior.RequestedBy == actor {
			return prior, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return item, false, nil
}
func (s *V3OperationStore) ListLifecycleDraftRevisionRequests(ctx context.Context, cursor string) ([]LifecycleDraftRevisionRequest, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/draft-revision-requests/"
	start := prefix
	if cursor != "" {
		parts := strings.Split(cursor, "/")
		if len(parts) != 3 || !validDraftRevisionIDs(parts[0], parts[1], parts[2]) {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(128))
	if err != nil {
		return nil, "", err
	}
	items := make([]LifecycleDraftRevisionRequest, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		last = strings.TrimPrefix(string(row.Key), prefix)
		parts := strings.Split(last, "/")
		if len(parts) != 3 || !validDraftRevisionIDs(parts[0], parts[1], parts[2]) {
			return nil, "", ErrLifecycleIntentConflict
		}
		request, e := s.ReadLifecycleDraftRevisionRequest(ctx, parts[0], parts[1], parts[2])
		if e != nil {
			return nil, "", e
		}
		report, e := s.ReadLifecycleDraftRevision(ctx, parts[0], parts[1], parts[2])
		if e == nil {
			if report.DocumentDigest != request.DocumentDigest || report.SourceCommit != request.SourceCommit {
				return nil, "", ErrLifecycleIntentConflict
			}
			continue
		}
		if !errors.Is(e, ErrNotFound) {
			return nil, "", e
		}
		op, e := s.GetFleetLifecycleIntent(ctx, parts[2])
		if e != nil {
			return nil, "", e
		}
		if op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil {
			continue
		}
		_, e = s.ReadLifecyclePlanSelection(ctx, parts[2])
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
