package etcdstore

// Review selections and observations are historical evidence. Neither grants
// approval, an effect, current containment, or permission to release a fence.
import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

const markerApprovalWorkflowSHA256 = "8aa9139dca1be24cf1b4993478675594b10d015cf2977fbb450f285b63600978"

type ExternalRemovalMarkerReviewSelection struct {
	SchemaVersion       string    `json:"schemaVersion"`
	OperationID         string    `json:"operationId"`
	CandidateID         string    `json:"candidateId"`
	TargetID            string    `json:"targetId"`
	ChallengeSHA256     string    `json:"challengeSha256"`
	ReviewRunID         uint64    `json:"reviewRunId"`
	ReplacesReviewRunID uint64    `json:"replacesReviewRunId"`
	RequestedBy         string    `json:"requestedBy"`
	RequestedAt         time.Time `json:"requestedAt"`
	AuthorizesApply     bool      `json:"authorizesApply"`
	ReleasesFence       bool      `json:"releasesFence"`
}

type ExternalRemovalMarkerApprovalEvidence struct {
	ChallengeSHA256  string    `json:"challengeSha256"`
	ReviewRunID      uint64    `json:"reviewRunId"`
	RepositoryID     uint64    `json:"repositoryId"`
	EnvironmentID    uint64    `json:"environmentId"`
	ReviewerID       uint64    `json:"reviewerId"`
	WorkflowSHA256   string    `json:"workflowSha256"`
	WorkflowCommit   string    `json:"workflowCommit"`
	TranscriptSHA256 string    `json:"transcriptSha256"`
	SourceCommit     string    `json:"sourceCommit"`
	ObservedAt       time.Time `json:"observedAt"`
}

type ExternalRemovalMarkerApprovalObservation struct {
	SchemaVersion                        string                                `json:"schemaVersion"`
	OperationID                          string                                `json:"operationId"`
	CandidateID                          string                                `json:"candidateId"`
	TargetID                             string                                `json:"targetId"`
	Evidence                             ExternalRemovalMarkerApprovalEvidence `json:"evidence"`
	RecordedAt                           time.Time                             `json:"recordedAt"`
	RequiresFreshStateVerification       bool                                  `json:"requiresFreshStateVerification"`
	RequiresFreshContainmentVerification bool                                  `json:"requiresFreshContainmentVerification"`
	AuthorizesApply                      bool                                  `json:"authorizesApply"`
	ReleasesFence                        bool                                  `json:"releasesFence"`
}

type externalRemovalMarkerSelectionProof struct {
	Material  ExternalRemovalMarkerReviewSelection `json:"material"`
	Signature store.AcceptanceSignature            `json:"signature"`
}
type externalRemovalMarkerObservationProof struct {
	Material  ExternalRemovalMarkerApprovalObservation `json:"material"`
	Signature store.AcceptanceSignature                `json:"signature"`
}

func (s *V3OperationStore) markerReviewSelectionKey(candidate string) string {
	return s.prefix + "/v3/fleet-lifecycle/marker-review-selections/" + candidate
}
func (s *V3OperationStore) markerReviewHistoryKey(candidate string, run uint64) string {
	return fmt.Sprintf("%s/v3/fleet-lifecycle/marker-review-history/%s/%020d", s.prefix, candidate, run)
}
func (s *V3OperationStore) markerReviewHistoryPrefix(candidate string) string {
	return s.prefix + "/v3/fleet-lifecycle/marker-review-history/" + candidate + "/"
}
func (s *V3OperationStore) markerReviewObservationKey(candidate string, run uint64) string {
	return fmt.Sprintf("%s/v3/fleet-lifecycle/marker-review-observations/%s/%020d", s.prefix, candidate, run)
}

// Any future marker executor must atomically create this key before an effect;
// the selection transaction compares its absence to fence replacement.
func (s *V3OperationStore) markerEffectStartKey(candidate string) string {
	return s.prefix + "/v3/fleet-lifecycle/marker-effect-starts/" + candidate
}

func (s *V3OperationStore) readMarkerSelectionKey(ctx context.Context, operation, candidate, key string, run uint64) (ExternalRemovalMarkerReviewSelection, error) {
	var zero ExternalRemovalMarkerReviewSelection
	rows, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof externalRemovalMarkerSelectionProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	item := proof.Material
	if item.SchemaVersion != "norn.external-removal-marker-review-selection/v1" || item.OperationID != operation || item.CandidateID != candidate ||
		!lifecycleTargetID.MatchString(item.TargetID) || !lifecycleSHA.MatchString(item.ChallengeSHA256) || !validLifecycleReviewID(item.ReviewRunID) ||
		(run != 0 && item.ReviewRunID != run) || (item.ReplacesReviewRunID != 0 && !validLifecycleReviewID(item.ReplacesReviewRunID)) || item.ReviewRunID == item.ReplacesReviewRunID ||
		!validLifecycleDispatcher(item.RequestedBy) || item.RequestedAt.IsZero() || item.AuthorizesApply || item.ReleasesFence {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	challenge, err := s.ReadExternalRemovalMarkerChallenge(ctx, operation, candidate)
	if err != nil {
		return zero, err
	}
	if item.TargetID != challenge.Binding.Review.TargetID || item.ChallengeSHA256 != challenge.BindingSHA256 || item.RequestedAt.Before(challenge.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	return item, nil
}

func (s *V3OperationStore) ReadExternalRemovalMarkerSelection(ctx context.Context, operation, candidate string) (ExternalRemovalMarkerReviewSelection, error) {
	var zero ExternalRemovalMarkerReviewSelection
	if s == nil || !canonicalMarkerID(operation) || !canonicalMarkerID(candidate) || operation == candidate {
		return zero, operator.ErrInvalid
	}
	key := s.markerReviewSelectionKey(candidate)
	before, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(before.Kvs) == 0 {
		history, historyErr := s.kv.Get(ctx, s.markerReviewHistoryPrefix(candidate), clientv3.WithPrefix(), clientv3.WithLimit(1))
		if historyErr != nil {
			return zero, historyErr
		}
		if len(history.Kvs) != 0 {
			return zero, ErrLifecycleReservationConflict
		}
		return zero, ErrNotFound
	}
	if len(before.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	item, err := s.readMarkerSelectionKey(ctx, operation, candidate, key, 0)
	if err == ErrNotFound {
		return zero, ErrLifecycleReservationConflict
	}
	if err != nil {
		return zero, err
	}
	history, err := s.readMarkerSelectionKey(ctx, operation, candidate, s.markerReviewHistoryKey(candidate, item.ReviewRunID), item.ReviewRunID)
	if err == ErrNotFound {
		return zero, ErrLifecycleReservationConflict
	}
	if err != nil {
		return zero, err
	}
	after, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if history != item || len(after.Kvs) != 1 || after.Kvs[0].ModRevision != before.Kvs[0].ModRevision {
		return zero, ErrLifecycleReservationConflict
	}
	return item, nil
}

func (s *V3OperationStore) SelectExternalRemovalMarkerReview(ctx context.Context, operation, candidate string, run, replaces uint64, actor string) (ExternalRemovalMarkerReviewSelection, bool, error) {
	var zero ExternalRemovalMarkerReviewSelection
	if s == nil || !canonicalMarkerID(operation) || !canonicalMarkerID(candidate) || operation == candidate || !validLifecycleReviewID(run) ||
		(replaces != 0 && !validLifecycleReviewID(replaces)) || run == replaces || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	prior, err := s.ReadExternalRemovalMarkerSelection(ctx, operation, candidate)
	if err == nil && prior.ReviewRunID == run && prior.ReplacesReviewRunID == replaces {
		if prior.RequestedBy != actor {
			return zero, false, ErrLifecycleReservationConflict
		}
		return prior, true, nil
	}
	if (replaces == 0 && err != ErrNotFound) || (replaces != 0 && (err != nil || prior.ReviewRunID != replaces)) {
		return zero, false, ErrLifecycleReservationConflict
	}
	challenge, err := s.ReadExternalRemovalMarkerChallenge(ctx, operation, candidate)
	if err != nil {
		return zero, false, err
	}
	reservation, err := s.ReadLifecycleReservation(ctx, operation)
	if err != nil {
		return zero, false, err
	}
	keys := []string{s.externalRemovalMarkerChallengeKey(candidate), s.externalRemovalMarkerReviewKey(candidate), s.lifecycleReservationKey(operation),
		s.lifecycleIntentKey(operation), s.lifecyclePlanProofKey(operation), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID), s.markerReviewSelectionKey(candidate)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, false, ErrLifecycleReservationConflict
	}
	for i, row := range snapshot.Responses {
		if i < len(keys)-1 && len(row.GetResponseRange().Kvs) != 1 {
			return zero, false, ErrLifecycleReservationConflict
		}
	}
	checked, checkErr := s.ReadExternalRemovalMarkerSelection(ctx, operation, candidate)
	if (replaces == 0 && checkErr != ErrNotFound) || (replaces != 0 && (checkErr != nil || checked != prior)) {
		return zero, false, ErrLifecycleReservationConflict
	}
	checkedChallenge, err := s.ReadExternalRemovalMarkerChallenge(ctx, operation, candidate)
	if err != nil || !reflect.DeepEqual(checkedChallenge, challenge) {
		return zero, false, ErrLifecycleReservationConflict
	}
	checkedReservation, err := s.ReadLifecycleReservation(ctx, operation)
	if err != nil || checkedReservation != reservation {
		return zero, false, ErrLifecycleReservationConflict
	}
	if challenge.Binding.Review.TargetID != reservation.TargetID || challenge.Binding.Review.FenceGeneration != reservation.FenceGeneration || challenge.Binding.Review.AuthorityEpoch != reservation.AuthorityEpoch {
		return zero, false, ErrLifecycleReservationConflict
	}
	item := ExternalRemovalMarkerReviewSelection{SchemaVersion: "norn.external-removal-marker-review-selection/v1", OperationID: operation, CandidateID: candidate, TargetID: reservation.TargetID,
		ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: run, ReplacesReviewRunID: replaces, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if item.RequestedAt.Before(challenge.RequestedAt) {
		return zero, false, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(externalRemovalMarkerSelectionProof{Material: item, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		rows := snapshot.Responses[i].GetResponseRange().Kvs
		if len(rows) == 0 {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else if len(rows) == 1 {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows[0].ModRevision))
		} else {
			return zero, false, ErrLifecycleReservationConflict
		}
	}
	historyKey := s.markerReviewHistoryKey(candidate, run)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(historyKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.markerEffectStartKey(candidate)), "=", 0))
	if replaces == 0 {
		compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.markerReviewHistoryPrefix(candidate)).WithPrefix(), "=", 0))
	}
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.markerReviewSelectionKey(candidate), string(proof)), clientv3.OpPut(historyKey, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		if existing, e := s.ReadExternalRemovalMarkerSelection(ctx, operation, candidate); e == nil && existing.ReviewRunID == run && existing.ReplacesReviewRunID == replaces && existing.RequestedBy == actor {
			return existing, true, nil
		}
		return zero, false, ErrLifecycleReservationConflict
	}
	return item, false, nil
}

func validMarkerApprovalEvidence(e ExternalRemovalMarkerApprovalEvidence) bool {
	return lifecycleSHA.MatchString(e.ChallengeSHA256) && validLifecycleReviewID(e.ReviewRunID) && validLifecycleReviewID(e.RepositoryID) &&
		validLifecycleReviewID(e.EnvironmentID) && validLifecycleReviewID(e.ReviewerID) && e.WorkflowSHA256 == markerApprovalWorkflowSHA256 &&
		markerSourceCommit.MatchString(e.WorkflowCommit) && lifecycleSHA.MatchString(e.TranscriptSHA256) && markerSourceCommit.MatchString(e.SourceCommit) && !e.ObservedAt.IsZero()
}

func (s *V3OperationStore) ReadExternalRemovalMarkerApprovalRun(ctx context.Context, operation, candidate string, run uint64) (ExternalRemovalMarkerApprovalObservation, error) {
	var zero ExternalRemovalMarkerApprovalObservation
	if s == nil || !canonicalMarkerID(operation) || !canonicalMarkerID(candidate) || operation == candidate || !validLifecycleReviewID(run) {
		return zero, operator.ErrInvalid
	}
	selection, err := s.readMarkerSelectionKey(ctx, operation, candidate, s.markerReviewHistoryKey(candidate, run), run)
	if err != nil {
		return zero, err
	}
	rows, err := s.kv.Get(ctx, s.markerReviewObservationKey(candidate, run))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof externalRemovalMarkerObservationProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	item := proof.Material
	e := item.Evidence
	if item.SchemaVersion != "norn.external-removal-marker-approval-observation/v1" || item.OperationID != operation || item.CandidateID != candidate || item.TargetID != selection.TargetID ||
		item.RecordedAt.IsZero() || !item.RequiresFreshStateVerification || !item.RequiresFreshContainmentVerification || item.AuthorizesApply || item.ReleasesFence ||
		!validMarkerApprovalEvidence(e) || e.ReviewRunID != run || e.ChallengeSHA256 != selection.ChallengeSHA256 || e.ObservedAt.Before(selection.RequestedAt) || item.RecordedAt.Before(selection.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	challenge, err := s.ReadExternalRemovalMarkerChallenge(ctx, operation, candidate)
	if err != nil {
		return zero, err
	}
	if e.SourceCommit != challenge.Binding.Review.SourceCommit {
		return zero, ErrLifecycleReservationConflict
	}
	return item, nil
}

func (s *V3OperationStore) ReadExternalRemovalMarkerApproval(ctx context.Context, operation, candidate string) (ExternalRemovalMarkerApprovalObservation, error) {
	var zero ExternalRemovalMarkerApprovalObservation
	selection, err := s.ReadExternalRemovalMarkerSelection(ctx, operation, candidate)
	if err != nil {
		return zero, err
	}
	item, err := s.ReadExternalRemovalMarkerApprovalRun(ctx, operation, candidate, selection.ReviewRunID)
	if err != nil {
		return zero, err
	}
	current, err := s.ReadExternalRemovalMarkerSelection(ctx, operation, candidate)
	if err != nil {
		return zero, err
	}
	if current != selection {
		return zero, ErrLifecycleReservationConflict
	}
	return item, nil
}

func (s *V3OperationStore) RecordExternalRemovalMarkerApproval(ctx context.Context, operation, candidate string, e ExternalRemovalMarkerApprovalEvidence) (ExternalRemovalMarkerApprovalObservation, error) {
	var zero ExternalRemovalMarkerApprovalObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || !canonicalMarkerID(operation) || !canonicalMarkerID(candidate) || operation == candidate || !validMarkerApprovalEvidence(e) || e.ObservedAt.Before(now.Add(-2*time.Minute)) || e.ObservedAt.After(now.Add(30*time.Second)) {
		return zero, operator.ErrInvalid
	}
	initial, err := s.ReadExternalRemovalMarkerSelection(ctx, operation, candidate)
	if err != nil {
		return zero, err
	}
	challenge, err := s.ReadExternalRemovalMarkerChallenge(ctx, operation, candidate)
	if err != nil {
		return zero, err
	}
	keys := []string{s.markerReviewSelectionKey(candidate), s.markerReviewHistoryKey(candidate, initial.ReviewRunID), s.externalRemovalMarkerChallengeKey(candidate), s.externalRemovalMarkerReviewKey(candidate)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for _, row := range snapshot.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	selection, err := s.ReadExternalRemovalMarkerSelection(ctx, operation, candidate)
	if err != nil || selection != initial {
		return zero, ErrLifecycleReservationConflict
	}
	currentChallenge, err := s.ReadExternalRemovalMarkerChallenge(ctx, operation, candidate)
	if err != nil || !reflect.DeepEqual(currentChallenge, challenge) {
		return zero, ErrLifecycleReservationConflict
	}
	if e.ReviewRunID != selection.ReviewRunID || e.ChallengeSHA256 != selection.ChallengeSHA256 || e.SourceCommit != challenge.Binding.Review.SourceCommit || e.ObservedAt.Before(selection.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	item := ExternalRemovalMarkerApprovalObservation{SchemaVersion: "norn.external-removal-marker-approval-observation/v1", OperationID: operation, CandidateID: candidate, TargetID: selection.TargetID, Evidence: e, RecordedAt: now, RequiresFreshStateVerification: true, RequiresFreshContainmentVerification: true}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalMarkerObservationProof{Material: item, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	key := s.markerReviewObservationKey(candidate, e.ReviewRunID)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return item, nil
}

// ListExternalRemovalMarkerReviewSelections lists selected runs without a
// matching observation. The cursor advances over scanned keys, including
// already-observed runs, so one page cannot starve later selections.
func (s *V3OperationStore) ListExternalRemovalMarkerReviewSelections(ctx context.Context, cursor string) ([]ExternalRemovalMarkerReviewSelection, string, error) {
	if s == nil || (cursor != "" && !canonicalMarkerID(cursor)) {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/marker-review-selections/"
	start := prefix
	if cursor != "" {
		start += cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(128))
	if err != nil {
		return nil, "", err
	}
	result := make([]ExternalRemovalMarkerReviewSelection, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		candidate := strings.TrimPrefix(string(row.Key), prefix)
		if !canonicalMarkerID(candidate) || len(row.Value) == 0 || len(row.Value) > 65_536 {
			return nil, "", ErrLifecycleReservationConflict
		}
		last = candidate
		var proof externalRemovalMarkerSelectionProof
		if json.Unmarshal(row.Value, &proof) != nil || !canonicalMarkerID(proof.Material.OperationID) || proof.Material.CandidateID != candidate {
			return nil, "", ErrLifecycleReservationConflict
		}
		selection, err := s.ReadExternalRemovalMarkerSelection(ctx, proof.Material.OperationID, candidate)
		if err != nil {
			return nil, "", err
		}
		observed, err := s.ReadExternalRemovalMarkerApproval(ctx, selection.OperationID, candidate)
		if errors.Is(err, ErrNotFound) {
			current, readErr := s.ReadExternalRemovalMarkerSelection(ctx, selection.OperationID, candidate)
			if readErr != nil || current != selection {
				return nil, "", ErrLifecycleReservationConflict
			}
			result = append(result, selection)
		} else if err != nil {
			return nil, "", err
		} else if observed.Evidence.ReviewRunID != selection.ReviewRunID || observed.Evidence.ChallengeSHA256 != selection.ChallengeSHA256 {
			return nil, "", ErrLifecycleReservationConflict
		}
	}
	if !rows.More {
		last = ""
	}
	return result, last, nil
}
