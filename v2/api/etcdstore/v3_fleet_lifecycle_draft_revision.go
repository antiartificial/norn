package etcdstore

// Draft revision reports are historical claims by a dedicated verifier. The
// authority binds their identities and digest, but cannot verify GitHub itself.
import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleDraftRevision struct {
	SchemaVersion   string    `json:"schemaVersion"`
	PredecessorID   string    `json:"predecessorId"`
	DraftID         string    `json:"draftId"`
	SuccessorID     string    `json:"successorId"`
	TargetID        string    `json:"targetId"`
	SourceCommit    string    `json:"sourceCommit"`
	SourcePath      string    `json:"sourcePath"`
	DocumentDigest  string    `json:"documentDigest"`
	ReportedBy      string    `json:"reportedBy"`
	RecordedAt      time.Time `json:"recordedAt"`
	AuthorizesPlan  bool      `json:"authorizesPlan"`
	AuthorizesApply bool      `json:"authorizesApply"`
	ReleasesFence   bool      `json:"releasesFence"`
}

type lifecycleDraftRevisionProof struct {
	Material  LifecycleDraftRevision    `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

type LifecycleDraftRevisionInput struct {
	DocumentDigest string `json:"documentDigest"`
}

func (v *LifecycleDraftRevisionInput) UnmarshalJSON(raw []byte) error {
	if !exactDisclosureObject(raw, "documentDigest") {
		return operator.ErrInvalid
	}
	type plain LifecycleDraftRevisionInput
	var decoded plain
	if json.Unmarshal(raw, &decoded) != nil || !regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(decoded.DocumentDigest) {
		return operator.ErrInvalid
	}
	*v = LifecycleDraftRevisionInput(decoded)
	return nil
}

func (s *V3OperationStore) lifecycleDraftRevisionKey(predecessor, draft, successor string) string {
	return s.prefix + "/v3/fleet-lifecycle/draft-revisions/" + predecessor + "/" + draft + "/" + successor
}

func validDraftRevisionIDs(predecessor, draft, successor string) bool {
	return canonicalDraftID(predecessor) && canonicalDraftID(draft) && canonicalDraftID(successor) && predecessor != successor
}

func (s *V3OperationStore) ReadLifecycleDraftRevision(ctx context.Context, predecessor, draft, successor string) (LifecycleDraftRevision, error) {
	var zero LifecycleDraftRevision
	if s == nil || !validDraftRevisionIDs(predecessor, draft, successor) {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleDraftRevisionKey(predecessor, draft, successor))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleDraftRevisionProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.fleet-lifecycle-draft-revision/v1" || v.PredecessorID != predecessor || v.DraftID != draft || v.SuccessorID != successor || v.TargetID != stagingDraftTarget() || v.SourcePath != stagingDraftPath || !validLifecycleDispatcher(v.ReportedBy) || v.RecordedAt.IsZero() || v.AuthorizesPlan || v.AuthorizesApply || v.ReleasesFence {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	report, err := s.ReadLifecycleTopologyDraft(ctx, predecessor, draft)
	if err != nil {
		return zero, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, successor)
	if err != nil {
		return zero, err
	}
	request, err := s.ReadLifecycleDraftRevisionRequest(ctx, predecessor, draft, successor)
	if err != nil {
		return zero, err
	}
	if op.TargetID != v.TargetID || op.Action != operator.Change || op.SourceCommit != v.SourceCommit || op.SourceCommit == report.SourceCommit || report.ResultDigest != v.DocumentDigest || request.DocumentDigest != v.DocumentDigest || request.SourceCommit != v.SourceCommit || v.RecordedAt.Before(request.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	return v, nil
}

func (s *V3OperationStore) RecordLifecycleDraftRevision(ctx context.Context, predecessor, draft, successor, reporter, digest string) (LifecycleDraftRevision, bool, error) {
	var zero LifecycleDraftRevision
	if s == nil || !validDraftRevisionIDs(predecessor, draft, successor) || !validLifecycleDispatcher(reporter) {
		return zero, false, operator.ErrInvalid
	}
	existing, err := s.ReadLifecycleDraftRevision(ctx, predecessor, draft, successor)
	if err == nil {
		if existing.ReportedBy == reporter && existing.DocumentDigest == digest {
			return existing, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	keys := []string{s.lifecycleIntentKey(predecessor), s.lifecycleTopologyDraftKey(predecessor, draft), s.lifecycleIntentKey(successor), s.lifecycleDraftRevisionRequestKey(predecessor, draft, successor)}
	txn := s.kv.Txn(ctx)
	gets := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		gets = append(gets, clientv3.OpGet(key))
	}
	snapshot, err := txn.Then(gets...).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, false, ErrLifecycleIntentConflict
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		rows := snapshot.Responses[i].GetResponseRange()
		if rows == nil || len(rows.Kvs) != 1 {
			return zero, false, ErrLifecycleIntentConflict
		}
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Kvs[0].ModRevision))
	}
	report, err := s.ReadLifecycleTopologyDraft(ctx, predecessor, draft)
	if err != nil {
		return zero, false, err
	}
	request, err := s.ReadLifecycleDraftRevisionRequest(ctx, predecessor, draft, successor)
	if err != nil {
		return zero, false, err
	}
	op, err := s.GetFleetLifecycleIntent(ctx, successor)
	if err != nil {
		return zero, false, err
	}
	if op.TargetID != stagingDraftTarget() || op.Action != operator.Change || op.Phase != operator.Requested || op.Revision != 1 || op.Plan != nil || op.SourceCommit == report.SourceCommit || digest != report.ResultDigest || request.DocumentDigest != digest || request.SourceCommit != op.SourceCommit {
		return zero, false, ErrLifecycleIntentConflict
	}
	item := LifecycleDraftRevision{SchemaVersion: "norn.fleet-lifecycle-draft-revision/v1", PredecessorID: predecessor, DraftID: draft, SuccessorID: successor, TargetID: op.TargetID, SourceCommit: op.SourceCommit, SourcePath: stagingDraftPath, DocumentDigest: digest, ReportedBy: reporter, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(lifecycleDraftRevisionProof{Material: item, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	key := s.lifecycleDraftRevisionKey(predecessor, draft, successor)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.lifecyclePlanSelectionKey(successor)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		existing, readErr := s.ReadLifecycleDraftRevision(ctx, predecessor, draft, successor)
		if readErr == nil && existing.ReportedBy == reporter && existing.DocumentDigest == digest {
			return existing, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return item, false, nil
}
