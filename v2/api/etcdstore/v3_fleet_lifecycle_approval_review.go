package etcdstore

// A verified GitHub review is historical evidence about a specific challenge.
// It does not approve the operation, verify current state, or grant an effect.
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

const lifecycleApprovalReviewWorkflowSHA256 = "95971883e5e1904ae6ed00077b279d4e8c08a881a0fbfb785f9242fe45748ad7"

type LifecycleApprovalReviewSelection struct {
	SchemaVersion       string    `json:"schemaVersion"`
	OperationID         string    `json:"operationId"`
	TargetID            string    `json:"targetId"`
	ChallengeSHA256     string    `json:"challengeSha256"`
	ReviewRunID         uint64    `json:"reviewRunId"`
	ReplacesReviewRunID uint64    `json:"replacesReviewRunId"`
	RequestedBy         string    `json:"requestedBy"`
	RequestedAt         time.Time `json:"requestedAt"`
	AuthorizesApply     bool      `json:"authorizesApply"`
}

// Only the store proof carries publisher identity. The public v1 selection
// and legacy signature bytes stay unchanged.
type signedSelectionMaterial struct {
	LifecycleApprovalReviewSelection
	ContainedRequestRunID      uint64 `json:"containedRequestRunId,omitempty"`
	ContainedPublisher         string `json:"containedPublisher,omitempty"`
	ContainedDecision          string `json:"containedDecision,omitempty"`
	ContainedObservationSHA256 string `json:"containedObservationSha256,omitempty"`
}
type LifecycleApprovalReviewEvidence struct {
	ChallengeSHA256  string    `json:"challengeSha256"`
	ReviewRunID      uint64    `json:"reviewRunId"`
	RepositoryID     uint64    `json:"repositoryId"`
	EnvironmentID    uint64    `json:"environmentId"`
	ReviewerID       uint64    `json:"reviewerId"`
	WorkflowSHA256   string    `json:"workflowSha256"`
	TranscriptSHA256 string    `json:"transcriptSha256"`
	SourceCommit     string    `json:"sourceCommit"`
	ObservedAt       time.Time `json:"observedAt"`
}
type LifecycleApprovalReviewObservation struct {
	ContainedAttestation           string                          `json:"containedAttestation,omitempty"`
	SchemaVersion                  string                          `json:"schemaVersion"`
	OperationID                    string                          `json:"operationId"`
	TargetID                       string                          `json:"targetId"`
	Evidence                       LifecycleApprovalReviewEvidence `json:"evidence"`
	RecordedAt                     time.Time                       `json:"recordedAt"`
	RequiresFreshStateVerification bool                            `json:"requiresFreshStateVerification"`
	AuthorizesApply                bool                            `json:"authorizesApply"`
}
type lifecycleApprovalReviewSelectionProof struct {
	Material  signedSelectionMaterial   `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}
type lifecycleApprovalReviewObservationProof struct {
	Material  LifecycleApprovalReviewObservation `json:"material"`
	Signature store.AcceptanceSignature          `json:"signature"`
}

func (s *V3OperationStore) lifecycleApprovalReviewSelectionKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/approval-review-selections/" + id
}
func (s *V3OperationStore) lifecycleApprovalReviewHistoryKey(id string, run uint64) string {
	return fmt.Sprintf("%s/v3/fleet-lifecycle/approval-review-selection-history/%s/%020d", s.prefix, id, run)
}
func (s *V3OperationStore) lifecycleApprovalReviewHistoryPrefix(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/approval-review-selection-history/" + id + "/"
}
func (s *V3OperationStore) lifecycleApprovalReviewObservationKey(id string, run uint64) string {
	return fmt.Sprintf("%s/v3/fleet-lifecycle/approval-review-observations/%s/%020d", s.prefix, id, run)
}
func validLifecycleReviewID(id uint64) bool { return id > 0 && id <= maxLifecyclePlanRunID }

func (s *V3OperationStore) readLifecycleApprovalReviewSelectionKey(ctx context.Context, id, key string, expectedRun uint64) (LifecycleApprovalReviewSelection, error) {
	var zero LifecycleApprovalReviewSelection
	rows, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleApprovalReviewSelectionProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	item := proof.Material.LifecycleApprovalReviewSelection
	if item.SchemaVersion != "norn.fleet-lifecycle-approval-review-selection/v1" || item.OperationID != id || item.TargetID == "" || !lifecycleSHA.MatchString(item.ChallengeSHA256) || !validLifecycleReviewID(item.ReviewRunID) || (expectedRun != 0 && item.ReviewRunID != expectedRun) || (item.ReplacesReviewRunID != 0 && !validLifecycleReviewID(item.ReplacesReviewRunID)) || item.ReplacesReviewRunID == item.ReviewRunID || !validLifecycleDispatcher(item.RequestedBy) || item.RequestedAt.IsZero() || item.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	if item.TargetID != challenge.Binding.TargetID || item.ChallengeSHA256 != challenge.BindingSHA256 || item.RequestedAt.Before(challenge.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	if err = s.checkContainedPublication(ctx, proof.Material, rows.Kvs[0].ModRevision); err != nil {
		return zero, err
	}
	return item, nil
}
func (s *V3OperationStore) ReadLifecycleApprovalReviewSelection(ctx context.Context, id string) (LifecycleApprovalReviewSelection, error) {
	var zero LifecycleApprovalReviewSelection
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	before, err := s.kv.Get(ctx, s.lifecycleApprovalReviewSelectionKey(id))
	if err != nil {
		return zero, err
	}
	if len(before.Kvs) == 0 {
		history, historyErr := s.kv.Get(ctx, s.lifecycleApprovalReviewHistoryPrefix(id), clientv3.WithPrefix(), clientv3.WithLimit(1))
		if historyErr != nil {
			return zero, historyErr
		}
		if len(history.Kvs) != 0 {
			return zero, ErrLifecycleIntentConflict
		}
		return zero, ErrNotFound
	}
	if len(before.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	item, err := s.readLifecycleApprovalReviewSelectionKey(ctx, id, s.lifecycleApprovalReviewSelectionKey(id), 0)
	if errors.Is(err, ErrNotFound) {
		return zero, ErrLifecycleIntentConflict
	}
	if err != nil {
		return zero, err
	}
	history, err := s.readLifecycleApprovalReviewSelectionKey(ctx, id, s.lifecycleApprovalReviewHistoryKey(id, item.ReviewRunID), item.ReviewRunID)
	if errors.Is(err, ErrNotFound) {
		return zero, ErrLifecycleIntentConflict
	}
	if err != nil {
		return zero, err
	}
	if history != item {
		return zero, ErrLifecycleIntentConflict
	}
	after, err := s.kv.Get(ctx, s.lifecycleApprovalReviewSelectionKey(id))
	if err != nil {
		return zero, err
	}
	if len(after.Kvs) != 1 || after.Kvs[0].ModRevision != before.Kvs[0].ModRevision {
		return zero, ErrLifecycleIntentConflict
	}
	return item, nil
}
func (s *V3OperationStore) SelectLifecycleApprovalReview(ctx context.Context, id string, run, replaces uint64, actor string) (LifecycleApprovalReviewSelection, bool, error) {
	var zero LifecycleApprovalReviewSelection
	if s == nil || uuid.Validate(id) != nil || !validLifecycleReviewID(run) || (replaces != 0 && !validLifecycleReviewID(replaces)) || run == replaces || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	if _, err := s.ReadLifecycleApprovalDenial(ctx, id); err == nil || !errors.Is(err, ErrNotFound) {
		return zero, false, ErrLifecycleIntentConflict
	}
	existing, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err == nil && existing.ReviewRunID == run && existing.ReplacesReviewRunID == replaces {
		if existing.RequestedBy != actor {
			return zero, false, ErrLifecycleIntentConflict
		}
		return existing, true, nil
	}
	if (replaces == 0 && !errors.Is(err, ErrNotFound)) || (replaces != 0 && (err != nil || existing.ReviewRunID != replaces)) {
		return zero, false, ErrLifecycleIntentConflict
	}

	initialChallenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, false, err
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id), s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id), s.fleetTargetKey(initialChallenge.Binding.TargetID), s.lifecycleApprovalReviewSelectionKey(id)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(rows.Responses) != len(keys) {
		return zero, false, ErrLifecycleIntentConflict
	}
	for i, row := range rows.Responses {
		if i < len(keys)-1 && len(row.GetResponseRange().Kvs) != 1 {
			return zero, false, ErrLifecycleIntentConflict
		}
	}
	checked, checkErr := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if (replaces == 0 && !errors.Is(checkErr, ErrNotFound)) || (replaces != 0 && (checkErr != nil || checked.ReviewRunID != replaces)) {
		return zero, false, ErrLifecycleIntentConflict
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, false, err
	}
	if challenge != initialChallenge {
		return zero, false, ErrLifecycleIntentConflict
	}
	item := LifecycleApprovalReviewSelection{SchemaVersion: "norn.fleet-lifecycle-approval-review-selection/v1", OperationID: id, TargetID: challenge.Binding.TargetID, ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: run, ReplacesReviewRunID: replaces, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if item.RequestedAt.Before(challenge.RequestedAt) {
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
	proof, err := json.Marshal(lifecycleApprovalReviewSelectionProof{Material: signedSelectionMaterial{LifecycleApprovalReviewSelection: item}, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		row := rows.Responses[i].GetResponseRange().Kvs
		if len(row) == 0 {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else if len(row) == 1 {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", row[0].ModRevision))
		} else {
			return zero, false, ErrLifecycleIntentConflict
		}
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.containedReviewRequestKey(id)), "=", 0))
	historyKey := s.lifecycleApprovalReviewHistoryKey(id, run)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(historyKey), "=", 0))
	if replaces == 0 {
		compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.lifecycleApprovalReviewHistoryPrefix(id)).WithPrefix(), "=", 0))
	}
	// The reviewed operation may already hold the target fence. Freeze the
	// selected review atomically with reservation acquisition; otherwise a
	// replacement could invalidate an in-flight admission after it starts.
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.reviewedLifecycleReservationKey(id)), "=", 0))
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.lifecycleApprovalDenialKey(id)), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.lifecycleApprovalReviewSelectionKey(id), string(proof)), clientv3.OpPut(historyKey, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		current, e := s.ReadLifecycleApprovalReviewSelection(ctx, id)
		if e == nil && current.ReviewRunID == run && current.ReplacesReviewRunID == replaces && current.RequestedBy == actor {
			return current, true, nil
		}
		return zero, false, ErrLifecycleIntentConflict
	}
	return item, false, nil
}
func (s *V3OperationStore) ReadLifecycleApprovalReview(ctx context.Context, id string) (LifecycleApprovalReviewObservation, error) {
	var zero LifecycleApprovalReviewObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	selection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	result, err := s.ReadLifecycleApprovalReviewRun(ctx, id, selection.ReviewRunID)
	if err != nil {
		return zero, err
	}
	current, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	if current != selection {
		return zero, ErrLifecycleIntentConflict
	}
	return result, nil
}

// ReadLifecycleApprovalReviewRun resolves an ambiguous publication even if a
// newer run was selected. The result is historical and non-authorizing.
func (s *V3OperationStore) ReadLifecycleApprovalReviewRun(ctx context.Context, id string, run uint64) (LifecycleApprovalReviewObservation, error) {
	var zero LifecycleApprovalReviewObservation
	if s == nil || uuid.Validate(id) != nil || !validLifecycleReviewID(run) {
		return zero, operator.ErrInvalid
	}
	selection, err := s.readLifecycleApprovalReviewSelectionKey(ctx, id, s.lifecycleApprovalReviewHistoryKey(id, run), run)
	if err != nil {
		return zero, err
	}
	rows, err := s.kv.Get(ctx, s.lifecycleApprovalReviewObservationKey(id, selection.ReviewRunID))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleApprovalReviewObservationProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	item := proof.Material
	e := item.Evidence
	if item.SchemaVersion != "norn.fleet-lifecycle-approval-review-observation/v1" || item.OperationID != id || item.TargetID == "" || item.RecordedAt.IsZero() || item.AuthorizesApply || !item.RequiresFreshStateVerification || !lifecycleSHA.MatchString(e.ChallengeSHA256) || !lifecycleSHA.MatchString(e.TranscriptSHA256) || e.WorkflowSHA256 != lifecycleApprovalReviewWorkflowSHA256 || !validLifecycleReviewID(e.ReviewRunID) || !validLifecycleReviewID(e.RepositoryID) || !validLifecycleReviewID(e.EnvironmentID) || !validLifecycleReviewID(e.ReviewerID) || e.ObservedAt.IsZero() {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	if item.TargetID != selection.TargetID || e.ChallengeSHA256 != selection.ChallengeSHA256 || e.ReviewRunID != selection.ReviewRunID || e.SourceCommit != challenge.Binding.SourceCommit || e.ObservedAt.Before(selection.RequestedAt) || item.RecordedAt.Before(selection.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	if !validArchivedAttestation(challenge, item.ContainedAttestation, id, e) {
		return zero, ErrLifecycleIntentConflict
	}
	return item, nil
}
func (s *V3OperationStore) RecordLifecycleApprovalReview(ctx context.Context, id string, e LifecycleApprovalReviewEvidence) (LifecycleApprovalReviewObservation, error) {
	var zero LifecycleApprovalReviewObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || !lifecycleSHA.MatchString(e.ChallengeSHA256) || !lifecycleSHA.MatchString(e.TranscriptSHA256) || e.WorkflowSHA256 != lifecycleApprovalReviewWorkflowSHA256 || !validLifecycleReviewID(e.ReviewRunID) || !validLifecycleReviewID(e.RepositoryID) || !validLifecycleReviewID(e.EnvironmentID) || !validLifecycleReviewID(e.ReviewerID) || e.ObservedAt.IsZero() || e.ObservedAt.Before(now.Add(-2*time.Minute)) || e.ObservedAt.After(now.Add(30*time.Second)) {
		return zero, operator.ErrInvalid
	}
	initialSelection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	initialChallenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id), s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id), s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleApprovalReviewHistoryKey(id, initialSelection.ReviewRunID), s.fleetTargetKey(initialChallenge.Binding.TargetID)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != len(keys) {
		return zero, ErrLifecycleIntentConflict
	}
	for _, row := range rows.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleIntentConflict
		}
	}
	selection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	if selection != initialSelection || challenge != initialChallenge {
		return zero, ErrLifecycleIntentConflict
	}
	// Scope is checked again inside the revision window used by this CAS.
	var attestation string
	target := challenge.Binding.Target
	if target.Provider == containedLifecycleProvider || strings.HasPrefix(target.StateBackend, "contained:") {
		attestation, _ = ctx.Value(containedReceiptKey{}).(string)
		if !verifyReviewAttestation(s.containedReviewPin, attestation, id, e) {
			return zero, ErrLifecycleIntentConflict
		}
		if e.RepositoryID != containedLifecycleRepositoryID || e.EnvironmentID != containedLifecycleEnvironmentID ||
			e.ReviewerID != containedLifecycleReviewerID || s.CheckContainedReviewScope(ctx, id) != nil {
			return zero, ErrLifecycleIntentConflict
		}
	}
	if selection.ChallengeSHA256 != e.ChallengeSHA256 || selection.ReviewRunID != e.ReviewRunID || e.SourceCommit != challenge.Binding.SourceCommit || e.ObservedAt.Before(selection.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	item := LifecycleApprovalReviewObservation{ContainedAttestation: attestation, SchemaVersion: "norn.fleet-lifecycle-approval-review-observation/v1", OperationID: id, TargetID: selection.TargetID, Evidence: e, RecordedAt: now, RequiresFreshStateVerification: true}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleApprovalReviewObservationProof{Material: item, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	key := s.lifecycleApprovalReviewObservationKey(id, e.ReviewRunID)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.lifecycleApprovalDenialKey(id)), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return item, nil
}

// ListLifecycleApprovalReviewSelections returns only current selections that
// lack a signed observation. Verification is read-only; competing publishers
// are serialized by the selection CAS and one observation per run.
func (s *V3OperationStore) ListLifecycleApprovalReviewSelections(ctx context.Context, cursor string) ([]LifecycleApprovalReviewSelection, string, error) {
	return s.listLifecycleApprovalSelections(ctx, cursor, false)
}

// Qualification selections are never routed to a provider verifier.
func (s *V3OperationStore) listLifecycleApprovalSelections(ctx context.Context, cursor string, contained bool) ([]LifecycleApprovalReviewSelection, string, error) {
	return s.lifecycleReviewSelectionPage(ctx, cursor, contained, 128)
}

// The limit applies to raw selections. An empty filtered page may still
// have a continuation cursor for a later selection in this lane.
func (s *V3OperationStore) lifecycleReviewSelectionPage(ctx context.Context, cursor string, contained bool, limit int64) ([]LifecycleApprovalReviewSelection, string, error) {
	if s == nil || limit < 1 || limit > 128 {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/approval-review-selections/"
	start := prefix
	if cursor != "" {
		if uuid.Validate(cursor) != nil {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(limit))
	if err != nil {
		return nil, "", err
	}
	result := make([]LifecycleApprovalReviewSelection, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if uuid.Validate(id) != nil {
			return nil, "", ErrLifecycleIntentConflict
		}
		last = id
		selection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
		if err != nil {
			return nil, "", err
		}
		if _, denialErr := s.ReadLifecycleApprovalDenial(ctx, id); denialErr == nil {
			continue
		} else if !errors.Is(denialErr, ErrNotFound) {
			return nil, "", denialErr
		}
		observed, err := s.ReadLifecycleApprovalReview(ctx, id)
		if errors.Is(err, ErrNotFound) {
			if _, denialErr := s.ReadLifecycleApprovalDenial(ctx, id); denialErr == nil {
				continue
			} else if !errors.Is(denialErr, ErrNotFound) {
				return nil, "", denialErr
			}
			challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
			if err != nil {
				return nil, "", err
			}
			target := challenge.Binding.Target
			isolated := target.Provider == containedLifecycleProvider || strings.HasPrefix(target.StateBackend, "contained:")
			if isolated != contained {
				continue
			}
			if contained && (target.Provider != containedLifecycleProvider || target.ProviderAccount != containedLifecycleAccount ||
				!validContainedBackend(target.StateBackend) || challenge.Binding.SourceCommit != containedLifecycleSourceCommit ||
				challenge.Binding.Action != "install" || selection.ReplacesReviewRunID != 0) {
				continue
			}
			result = append(result, selection)
		} else if err != nil {
			return nil, "", err
		} else if observed.Evidence.ReviewRunID != selection.ReviewRunID {
			return nil, "", ErrLifecycleIntentConflict
		}
	}
	if !rows.More {
		last = ""
	}
	return result, last, nil
}

// SelectContainedReview lets the operator select a first decision without
// enabling the normal provider review endpoints on a qualification install.
func (s *V3OperationStore) SelectContainedReview(ctx context.Context, id string, run, replaces uint64, actor string) (LifecycleApprovalReviewSelection, bool, error) {
	var zero LifecycleApprovalReviewSelection
	if s == nil || replaces != 0 || !canonicalContainedID(id) {
		return zero, false, operator.ErrInvalid
	}
	ch, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, false, err
	}
	b := ch.Binding
	if b.Target.Provider != containedLifecycleProvider || b.Target.ProviderAccount != containedLifecycleAccount || !validContainedBackend(b.Target.StateBackend) ||
		b.SourceCommit != containedLifecycleSourceCommit || b.Action != "install" || !b.Plan.State.Absent || b.Plan.SourceManifestSHA256 != containedSourceManifest ||
		b.Plan.DatabaseScopeSHA256 != containedEmptyDatabaseScope || b.Plan.ResourceReviewSHA256 != containedReviewHash(b.PlanRunID, b.VerificationAttemptID) {
		return zero, false, ErrLifecycleIntentConflict
	}
	return s.SelectLifecycleApprovalReview(ctx, id, run, replaces, actor)
}
