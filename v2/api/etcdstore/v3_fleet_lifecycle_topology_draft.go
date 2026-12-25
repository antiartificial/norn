package etcdstore

// A topology draft is a reporter's historical, non-authorizing observation.
// It is not a verified protected-main attestation, a commit, a plan or approval.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

const stagingDraftRepository = "antiartificial/norn-fleet"
const stagingDraftPath = "environments/staging/nyc3/cluster.yaml"
const maxDraftSource = 128 * 1024

type LifecycleTopologyDraft struct {
	SchemaVersion     string                  `json:"schemaVersion"`
	OperationID       string                  `json:"operationId"`
	DraftID           string                  `json:"draftId"`
	TargetID          string                  `json:"targetId"`
	SourceCommit      string                  `json:"sourceCommit"`
	Repository        string                  `json:"repository"`
	SourcePath        string                  `json:"sourcePath"`
	SourceDigest      string                  `json:"sourceDigest"`
	ResultDigest      string                  `json:"resultDigest"`
	Source            []byte                  `json:"source"`
	Document          []byte                  `json:"document"`
	Change            fleet.PoolProposal      `json:"change"`
	Changes           []fleet.PoolFieldChange `json:"changes"`
	ReportedBy        string                  `json:"reportedBy"`
	RecordedAt        time.Time               `json:"recordedAt"`
	RequiresNewCommit bool                    `json:"requiresNewCommit"`
	AuthorizesPlan    bool                    `json:"authorizesPlan"`
	AuthorizesApply   bool                    `json:"authorizesApply"`
	ReleasesFence     bool                    `json:"releasesFence"`
}
type lifecycleTopologyDraftProof struct {
	Material  LifecycleTopologyDraft    `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) lifecycleTopologyDraftKey(operationID, draftID string) string {
	return s.prefix + "/v3/fleet-lifecycle/topology-drafts/" + operationID + "/" + draftID
}
func canonicalDraftID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}
func stagingDraftTarget() string {
	_, id, err := lifecycle.CanonicalTarget(lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"})
	if err != nil {
		panic(err)
	}
	return id
}
func validateTopologyDraft(item LifecycleTopologyDraft) bool {
	if item.SchemaVersion != "norn.fleet-lifecycle-topology-draft/v1" || !canonicalDraftID(item.OperationID) || !canonicalDraftID(item.DraftID) || item.TargetID != stagingDraftTarget() || item.Repository != stagingDraftRepository || item.SourcePath != stagingDraftPath || !validLifecycleDispatcher(item.ReportedBy) || item.RecordedAt.IsZero() || !item.RequiresNewCommit || item.AuthorizesPlan || item.AuthorizesApply || item.ReleasesFence || len(item.Source) == 0 || len(item.Source) > maxDraftSource || len(item.Document) > maxDraftSource {
		return false
	}
	result, err := fleet.ProposePoolEdit(item.Source, item.SourceDigest, item.Change)
	if err != nil || result.ResultDigest != item.ResultDigest || !bytes.Equal(result.Document, item.Document) {
		return false
	}
	want, err1 := json.Marshal(result.Changes)
	got, err2 := json.Marshal(item.Changes)
	return err1 == nil && err2 == nil && bytes.Equal(want, got)
}
func (s *V3OperationStore) ReadLifecycleTopologyDraft(ctx context.Context, operationID, draftID string) (LifecycleTopologyDraft, error) {
	var zero LifecycleTopologyDraft
	if s == nil || !canonicalDraftID(operationID) || !canonicalDraftID(draftID) {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleTopologyDraftKey(operationID, draftID))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleTopologyDraftProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.OperationID != operationID || proof.Material.DraftID != draftID || !validateTopologyDraft(proof.Material) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(proof.Material)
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
	if op.TargetID != proof.Material.TargetID || op.Action != operator.Change || op.SourceCommit != proof.Material.SourceCommit {
		return zero, ErrLifecycleIntentConflict
	}
	return proof.Material, nil
}
func (s *V3OperationStore) RecordLifecycleTopologyDraft(ctx context.Context, operationID, draftID, reporter string, source []byte, digest, expectedResultDigest string, change fleet.PoolProposal) (LifecycleTopologyDraft, bool, error) {
	var zero LifecycleTopologyDraft
	if s == nil || !canonicalDraftID(operationID) || !canonicalDraftID(draftID) || !validLifecycleDispatcher(reporter) || len(source) == 0 || len(source) > maxDraftSource {
		return zero, false, operator.ErrInvalid
	}
	source = bytes.Clone(source)
	if change.Size != nil {
		v := *change.Size
		change.Size = &v
	}
	if change.Min != nil {
		v := *change.Min
		change.Min = &v
	}
	if change.Desired != nil {
		v := *change.Desired
		change.Desired = &v
	}
	if change.Max != nil {
		v := *change.Max
		change.Max = &v
	}
	result, err := fleet.ProposePoolEdit(source, digest, change)
	if err != nil || len(result.Document) > maxDraftSource || result.ResultDigest != expectedResultDigest {
		return zero, false, operator.ErrInvalid
	}
	existing, err := s.ReadLifecycleTopologyDraft(ctx, operationID, draftID)
	if err == nil {
		if existing.ReportedBy == reporter && existing.SourceDigest == digest && reflect.DeepEqual(existing.Source, source) && reflect.DeepEqual(existing.Change, change) {
			return existing, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	key := s.lifecycleIntentKey(operationID)
	rows, err := s.kv.Get(ctx, key)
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
	if op.TargetID != stagingDraftTarget() || op.Action != operator.Change || op.Phase != operator.Requested || op.Revision != 1 {
		return zero, false, ErrLifecycleIntentConflict
	}
	targetRows, err := s.kv.Get(ctx, s.fleetTargetKey(op.TargetID))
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
	requestKey := s.lifecycleTopologyRequestKey(operationID, draftID)
	requestRows, err := s.kv.Get(ctx, requestKey)
	if err != nil {
		return zero, false, err
	}
	if len(requestRows.Kvs) > 1 {
		return zero, false, ErrLifecycleIntentConflict
	}
	requestCompare := clientv3.Compare(clientv3.CreateRevision(requestKey), "=", 0)
	compares := []clientv3.Cmp{clientv3.Compare(clientv3.ModRevision(key), "=", rows.Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(s.fleetTargetKey(op.TargetID)), "=", targetRows.Kvs[0].ModRevision)}
	if len(requestRows.Kvs) == 1 {
		request, readErr := s.ReadLifecycleTopologyDraftRequest(ctx, operationID, draftID)
		if readErr != nil || !reflect.DeepEqual(request.Change, change) {
			return zero, false, ErrLifecycleIntentConflict
		}
		requestCompare = clientv3.Compare(clientv3.ModRevision(requestKey), "=", requestRows.Kvs[0].ModRevision)
		compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.lifecyclePlanSelectionKey(operationID)), "=", 0))
	}
	item := LifecycleTopologyDraft{SchemaVersion: "norn.fleet-lifecycle-topology-draft/v1", OperationID: operationID, DraftID: draftID, TargetID: op.TargetID, SourceCommit: op.SourceCommit, Repository: stagingDraftRepository, SourcePath: stagingDraftPath, SourceDigest: digest, ResultDigest: result.ResultDigest, Source: append([]byte(nil), source...), Document: result.Document, Change: change, Changes: result.Changes, ReportedBy: reporter, RecordedAt: time.Now().UTC().Truncate(time.Microsecond), RequiresNewCommit: true}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(lifecycleTopologyDraftProof{Material: item, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	draftKey := s.lifecycleTopologyDraftKey(operationID, draftID)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(draftKey), "=", 0), requestCompare)
	committed, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(draftKey, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !committed.Succeeded {
		existing, readErr := s.ReadLifecycleTopologyDraft(ctx, operationID, draftID)
		if readErr == nil && existing.ReportedBy == reporter && existing.SourceDigest == digest && reflect.DeepEqual(existing.Source, source) && reflect.DeepEqual(existing.Change, change) {
			return existing, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return item, false, nil
}

// LifecycleTopologyDraftInput rejects duplicate, unknown and null fields.
type LifecycleTopologyDraftInput struct {
	Source       []byte             `json:"source"`
	SourceDigest string             `json:"sourceDigest"`
	ResultDigest string             `json:"resultDigest"`
	Change       fleet.PoolProposal `json:"change"`
}

func (v *LifecycleTopologyDraftInput) UnmarshalJSON(raw []byte) error {
	if !exactDisclosureObjectLimit(raw, 256*1024, "source", "sourceDigest", "resultDigest", "change") {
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
	type plain LifecycleTopologyDraftInput
	var decoded plain
	if json.Unmarshal(raw, &decoded) != nil {
		return operator.ErrInvalid
	}
	*v = LifecycleTopologyDraftInput(decoded)
	return nil
}
