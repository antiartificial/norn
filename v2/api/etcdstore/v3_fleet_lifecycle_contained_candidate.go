package etcdstore

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// containedDecisionBinding is the immutable decision material to archive
// alongside the signed selection. It is never populated from a caller's JSON.
type containedDecisionBinding struct {
	OperationID     string `json:"operationId"`
	TargetID        string `json:"targetId"`
	ChallengeSHA256 string `json:"challengeSha256"`
	RequestRunID    uint64 `json:"requestRunId"`
	ReviewRunID     uint64 `json:"reviewRunId"`
	Decision        string `json:"decision"`
	EvidenceSHA256  string `json:"evidenceSha256"`
	Attestation     string `json:"attestation"`
}

// bindContainedDecision requires the independent request identity even for
// v1 approvals whose evidence omits it. Verification includes the request ID
// in the signed message. The expected ID comes from the operator's request.
func bindContainedDecision(pin, proof string, challenge LifecycleApprovalChallenge, expectedRequest uint64, evidence any, now time.Time) (containedDecisionBinding, error) {
	var zero containedDecisionBinding
	b := challenge.Binding
	if !canonicalContainedID(b.OperationID) || b.TargetID == "" || b.SourceCommit != containedLifecycleSourceCommit ||
		b.Target.Provider != containedLifecycleProvider || b.Target.ProviderAccount != containedLifecycleAccount ||
		!validContainedBackend(b.Target.StateBackend) || challenge.Approved || challenge.AuthorizesApply ||
		!challenge.RequiresFreshStateVerification || challenge.RequestedAt.IsZero() || challenge.RequestedAt.After(now) ||
		!validLifecycleReviewID(expectedRequest) || !strings.HasPrefix(proof, "v2."+strconv.FormatUint(expectedRequest, 10)+".") {
		return zero, ErrLifecycleIntentConflict
	}
	digest, err := lifecycleApprovalBindingDigest(b)
	if err != nil || digest != challenge.BindingSHA256 {
		return zero, ErrLifecycleIntentConflict
	}
	var run uint64
	var decision string
	var observed time.Time
	switch e := evidence.(type) {
	case LifecycleApprovalReviewEvidence:
		if e.ChallengeSHA256 != digest || e.SourceCommit != b.SourceCommit || e.RepositoryID != containedLifecycleRepositoryID ||
			e.EnvironmentID != containedLifecycleEnvironmentID || e.ReviewerID != containedLifecycleReviewerID ||
			e.WorkflowSHA256 != lifecycleApprovalReviewWorkflowSHA256 || !lifecycleSHA.MatchString(e.TranscriptSHA256) {
			return zero, ErrLifecycleIntentConflict
		}
		e.ObservedAt = e.ObservedAt.UTC()
		run, decision, observed, evidence = e.ReviewRunID, "approve", e.ObservedAt, e
	case LifecycleApprovalDenialEvidence:
		if !validLifecycleApprovalDenialEvidence(e) || e.RequestRunID != expectedRequest || e.ChallengeSHA256 != digest || e.SourceCommit != b.SourceCommit {
			return zero, ErrLifecycleIntentConflict
		}
		e.ObservedAt = e.ObservedAt.UTC()
		run, decision, observed, evidence = e.ReviewRunID, "deny", e.ObservedAt, e
	default:
		return zero, ErrLifecycleIntentConflict
	}
	if !validLifecycleReviewID(run) || run == expectedRequest || observed.Before(challenge.RequestedAt) || observed.Before(now.Add(-2*time.Minute)) || observed.After(now.Add(30*time.Second)) ||
		!verifyScopedReview(pin, proof, b.OperationID, b.TargetID, evidence) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return zero, err
	}
	sum := sha256.Sum256(raw)
	return containedDecisionBinding{OperationID: b.OperationID, TargetID: b.TargetID, ChallengeSHA256: digest, RequestRunID: expectedRequest, ReviewRunID: run, Decision: decision, EvidenceSHA256: hex.EncodeToString(sum[:]), Attestation: proof}, nil
}
