package etcdstore

// A denial is terminal evidence for the selected lifecycle review. It is
// deliberately separate from approval evidence and never grants an effect.
import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

const (
	lifecycleApprovalDenialRepositoryID  uint64 = 1344250967
	lifecycleApprovalDenialEnvironmentID uint64 = 24542354162
	lifecycleApprovalDenialReviewerID    uint64 = 3674118
)

type LifecycleApprovalDenialEvidence struct {
	Decision         string    `json:"decision"`
	ChallengeSHA256  string    `json:"challengeSha256"`
	ReviewRunID      uint64    `json:"reviewRunId"`
	RequestRunID     uint64    `json:"requestRunId"`
	RepositoryID     uint64    `json:"repositoryId"`
	EnvironmentID    uint64    `json:"environmentId"`
	ReviewerID       uint64    `json:"reviewerId"`
	WorkflowSHA256   string    `json:"workflowSha256"`
	TranscriptSHA256 string    `json:"transcriptSha256"`
	SourceCommit     string    `json:"sourceCommit"`
	ObservedAt       time.Time `json:"observedAt"`
}

type LifecycleApprovalDenialObservation struct {
	ContainedAttestation string                          `json:"containedAttestation,omitempty"`
	SchemaVersion        string                          `json:"schemaVersion"`
	OperationID          string                          `json:"operationId"`
	TargetID             string                          `json:"targetId"`
	Evidence             LifecycleApprovalDenialEvidence `json:"evidence"`
	RecordedAt           time.Time                       `json:"recordedAt"`
	AuthorizesApply      bool                            `json:"authorizesApply"`
	ReleasesFence        bool                            `json:"releasesFence"`
}

type lifecycleApprovalDenialObservationProof struct {
	Material  LifecycleApprovalDenialObservation `json:"material"`
	Signature store.AcceptanceSignature          `json:"signature"`
}

func (s *V3OperationStore) lifecycleApprovalDenialKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/approval-denials/" + id
}

func validLifecycleApprovalDenialEvidence(e LifecycleApprovalDenialEvidence) bool {
	return e.Decision == "deny" && lifecycleSHA.MatchString(e.ChallengeSHA256) &&
		validLifecycleReviewID(e.ReviewRunID) && validLifecycleReviewID(e.RequestRunID) && e.RequestRunID != e.ReviewRunID &&
		e.RepositoryID == lifecycleApprovalDenialRepositoryID && e.EnvironmentID == lifecycleApprovalDenialEnvironmentID &&
		e.ReviewerID == lifecycleApprovalDenialReviewerID && e.WorkflowSHA256 == lifecycleApprovalReviewWorkflowSHA256 &&
		lifecycleSHA.MatchString(e.TranscriptSHA256) && e.SourceCommit != "" && !e.ObservedAt.IsZero()
}

func (s *V3OperationStore) ReadLifecycleApprovalDenial(ctx context.Context, id string) (LifecycleApprovalDenialObservation, error) {
	var zero LifecycleApprovalDenialObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleApprovalDenialKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleApprovalDenialObservationProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	item := proof.Material
	if item.SchemaVersion != "norn.fleet-lifecycle-approval-denial/v1" || item.OperationID != id ||
		item.TargetID == "" || !validLifecycleApprovalDenialEvidence(item.Evidence) || item.RecordedAt.IsZero() ||
		item.AuthorizesApply || item.ReleasesFence {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	selection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	e := item.Evidence
	if item.TargetID != selection.TargetID || e.ReviewRunID != selection.ReviewRunID ||
		e.ChallengeSHA256 != selection.ChallengeSHA256 || e.SourceCommit != challenge.Binding.SourceCommit ||
		e.ObservedAt.Before(selection.RequestedAt) || item.RecordedAt.Before(selection.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}
	if !validArchivedAttestation(challenge, item.ContainedAttestation, id, e) {
		return zero, ErrLifecycleIntentConflict
	}
	return item, nil
}

func (s *V3OperationStore) RecordLifecycleApprovalDenial(ctx context.Context, id string, e LifecycleApprovalDenialEvidence) (LifecycleApprovalDenialObservation, error) {
	var zero LifecycleApprovalDenialObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || !validLifecycleApprovalDenialEvidence(e) ||
		e.ObservedAt.Before(now.Add(-2*time.Minute)) || e.ObservedAt.After(now.Add(30*time.Second)) {
		return zero, operator.ErrInvalid
	}
	selection, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil {
		return zero, err
	}
	challenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return zero, err
	}
	if selection.ChallengeSHA256 != e.ChallengeSHA256 || selection.ReviewRunID != e.ReviewRunID ||
		e.SourceCommit != challenge.Binding.SourceCommit || e.ObservedAt.Before(selection.RequestedAt) {
		return zero, ErrLifecycleIntentConflict
	}

	presentKeys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id),
		s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id),
		s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleApprovalReviewHistoryKey(id, selection.ReviewRunID),
		s.fleetTargetKey(selection.TargetID)}
	absentKeys := []string{s.lifecycleApprovalReviewObservationKey(id, selection.ReviewRunID), s.lifecycleApprovalDenialKey(id),
		s.reviewedLifecycleReservationKey(id), s.reviewedLifecycleAdmissionKey(id), s.reviewedLifecycleEffectStartKey(id)}
	ops := make([]clientv3.Op, 0, len(presentKeys)+len(absentKeys))
	for _, key := range append(append([]string{}, presentKeys...), absentKeys...) {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != len(presentKeys)+len(absentKeys) {
		return zero, ErrLifecycleIntentConflict
	}
	for i, row := range snapshot.Responses {
		count := len(row.GetResponseRange().Kvs)
		if (i < len(presentKeys) && count != 1) || (i >= len(presentKeys) && count != 0) {
			return zero, ErrLifecycleIntentConflict
		}
	}
	checked, err := s.ReadLifecycleApprovalReviewSelection(ctx, id)
	if err != nil || checked != selection {
		return zero, ErrLifecycleIntentConflict
	}
	checkedChallenge, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil || checkedChallenge != challenge {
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

	e.ObservedAt = e.ObservedAt.UTC()
	item := LifecycleApprovalDenialObservation{ContainedAttestation: attestation, SchemaVersion: "norn.fleet-lifecycle-approval-denial/v1", OperationID: id,
		TargetID: selection.TargetID, Evidence: e, RecordedAt: now, AuthorizesApply: false, ReleasesFence: false}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleApprovalDenialObservationProof{Material: item, Signature: signature})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(presentKeys)+len(absentKeys))
	for i, key := range presentKeys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	for _, key := range absentKeys {
		compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
	}
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.lifecycleApprovalDenialKey(id), string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return item, nil
}
