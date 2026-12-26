package etcdstore

// This file defines an inert binding for the separate contained lifecycle
// qualification. It records no authority, changes no production admission
// rule, and performs no store, provider, or service operation.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/google/uuid"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

const (
	containedLifecycleProvider        = "none"
	containedLifecycleAccount         = "isolated-loopback"
	containedLifecycleSourceCommit    = "9b10f7a9eeee9c404ee3855b8937912045431194"
	containedLifecycleRepositoryID    = uint64(1344250967)
	containedLifecycleEnvironmentID   = uint64(24542354162)
	containedLifecycleReviewerID      = uint64(3674118)
	containedLifecycleMaxExactInteger = uint64(1<<53 - 1)
)

// ContainedLifecycleBinding is the version-independent digest material for a
// provider-free contained qualification. A schema version belongs to the
// outer envelope and must not be added to these ten fields.
type ContainedLifecycleBinding struct {
	OperationID     string `json:"operationId"`
	TargetID        string `json:"targetId"`
	Backend         string `json:"backend"`
	StateBackend    string `json:"stateBackend"`
	SourceCommit    string `json:"sourceCommit"`
	PlanDigest      string `json:"planDigest"`
	ChallengeSHA256 string `json:"challengeSha256"`
	ReviewRunID     uint64 `json:"reviewRunId"`
	FenceGeneration int64  `json:"fenceGeneration"`
	AuthorityEpoch  int64  `json:"authorityEpoch"`
}

// containedLifecycleQualification contains facts already obtained through
// verified store readers. The pure constructor checks consistency only.
type containedLifecycleQualification struct {
	Operation   operator.Operation
	Target      lifecycle.TargetIdentity
	Challenge   LifecycleApprovalChallenge
	Selection   LifecycleApprovalReviewSelection
	Reservation ReviewedLifecycleReservation
	Review      LifecycleApprovalReviewObservation
}

// Digest hashes compact, sorted-key ASCII JSON, matching Python's
// json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True)
// in the contained_gateway scope.
func (b ContainedLifecycleBinding) Digest() (string, error) {
	if !validContainedLifecycleBinding(b) {
		return "", operator.ErrInvalid
	}
	return digestContainedMaterial(b.material())
}

func (b ContainedLifecycleBinding) material() map[string]any {
	return map[string]any{
		"authorityEpoch":  b.AuthorityEpoch,
		"backend":         b.Backend,
		"challengeSha256": b.ChallengeSHA256,
		"fenceGeneration": b.FenceGeneration,
		"operationId":     b.OperationID,
		"planDigest":      b.PlanDigest,
		"reviewRunId":     b.ReviewRunID,
		"sourceCommit":    b.SourceCommit,
		"stateBackend":    b.StateBackend,
		"targetId":        b.TargetID,
	}
}

func digestContainedMaterial(value map[string]any) (string, error) {
	canonical, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func newContainedLifecycleBinding(q containedLifecycleQualification) (ContainedLifecycleBinding, error) {
	var zero ContainedLifecycleBinding
	op := q.Operation
	if op.Validate() != nil || op.Phase != operator.Planned || op.Action != operator.Install || op.Plan == nil ||
		op.SourceCommit != containedLifecycleSourceCommit || op.Plan.SourceCommit != containedLifecycleSourceCommit ||
		op.Plan.Account != containedLifecycleAccount || !op.Plan.State.Absent ||
		!lifecycleSHA.MatchString(op.Plan.SourceManifestSHA256) || op.Plan.TeardownOverlaySHA256 != "" {
		return zero, operator.ErrInvalid
	}

	operationID, err := uuid.Parse(op.ID)
	if err != nil || operationID.String() != op.ID {
		return zero, operator.ErrInvalid
	}
	stateBackend := q.Target.StateBackend
	if !validContainedBackend(stateBackend) || stateBackend == "contained://qualification/"+operationID.String() {
		return zero, operator.ErrInvalid
	}
	wantTarget := lifecycle.TargetIdentity{Provider: containedLifecycleProvider, ProviderAccount: containedLifecycleAccount, StateBackend: stateBackend}
	canonicalTarget, targetID, err := lifecycle.CanonicalTarget(wantTarget)
	if err != nil || canonicalTarget != wantTarget || q.Target != wantTarget || op.TargetID != targetID {
		return zero, operator.ErrInvalid
	}

	challenge := q.Challenge
	bindingJSON, err := json.Marshal(challenge.Binding)
	if err != nil {
		return zero, err
	}
	challengeDigest, err := lifecycleApprovalBindingDigest(challenge.Binding)
	if err != nil {
		return zero, err
	}
	if challenge.SchemaVersion != "norn.fleet-lifecycle-approval-challenge/v1" ||
		challenge.Binding.SchemaVersion != "norn.fleet-lifecycle-approval-binding/v1" ||
		challenge.Binding.OperationID != op.ID || challenge.Binding.TargetID != targetID ||
		challenge.Binding.Target != wantTarget || challenge.Binding.Action != operator.Install ||
		challenge.Binding.SourceCommit != containedLifecycleSourceCommit || challenge.Binding.Plan != *op.Plan ||
		challenge.BindingJSON != string(bindingJSON) || challenge.BindingSHA256 != challengeDigest ||
		!validLifecycleDispatcher(challenge.RequestedBy) || challenge.RequestedAt.IsZero() ||
		!challenge.RequiresFreshStateVerification || challenge.Approved || challenge.AuthorizesApply {
		return zero, operator.ErrInvalid
	}

	selection := q.Selection
	reservation := q.Reservation
	review := q.Review
	evidence := review.Evidence
	if selection.SchemaVersion != "norn.fleet-lifecycle-approval-review-selection/v1" ||
		selection.OperationID != op.ID || selection.TargetID != targetID || selection.ChallengeSHA256 != challengeDigest ||
		!validLifecycleReviewID(selection.ReviewRunID) || (selection.ReplacesReviewRunID != 0 && !validLifecycleReviewID(selection.ReplacesReviewRunID)) ||
		selection.ReplacesReviewRunID == selection.ReviewRunID || !validLifecycleDispatcher(selection.RequestedBy) ||
		selection.AuthorizesApply || selection.RequestedAt.Before(challenge.RequestedAt) ||
		reservation.SchemaVersion != "norn.reviewed-lifecycle-reservation/v1" || reservation.OperationID != op.ID ||
		reservation.TargetID != targetID || reservation.PlanDigest != op.Plan.Digest || reservation.ChallengeSHA256 != challengeDigest ||
		reservation.ReviewRunID != selection.ReviewRunID || !lifecycleSHA.MatchString(reservation.NonceSHA256) ||
		reservation.FenceGeneration < 1 || uint64(reservation.FenceGeneration) > containedLifecycleMaxExactInteger ||
		reservation.AuthorityEpoch < 1 || uint64(reservation.AuthorityEpoch) > containedLifecycleMaxExactInteger ||
		reservation.ReservedAt.IsZero() || reservation.AuthorizesApply ||
		review.SchemaVersion != "norn.fleet-lifecycle-approval-review-observation/v1" || review.OperationID != op.ID ||
		review.TargetID != targetID || review.RecordedAt.IsZero() || !review.RequiresFreshStateVerification || review.AuthorizesApply ||
		evidence.ChallengeSHA256 != challengeDigest || evidence.ReviewRunID != selection.ReviewRunID ||
		evidence.RepositoryID != containedLifecycleRepositoryID || evidence.EnvironmentID != containedLifecycleEnvironmentID ||
		evidence.ReviewerID != containedLifecycleReviewerID || evidence.WorkflowSHA256 != lifecycleApprovalReviewWorkflowSHA256 ||
		!lifecycleSHA.MatchString(evidence.TranscriptSHA256) || evidence.SourceCommit != containedLifecycleSourceCommit ||
		evidence.ObservedAt.IsZero() || evidence.ObservedAt.Before(selection.RequestedAt) || review.RecordedAt.Before(selection.RequestedAt) ||
		reservation.ReservedAt.Before(review.RecordedAt) {
		return zero, operator.ErrInvalid
	}

	result := ContainedLifecycleBinding{
		OperationID: op.ID, TargetID: targetID, Backend: "contained://" + targetID, StateBackend: stateBackend,
		SourceCommit: containedLifecycleSourceCommit, PlanDigest: op.Plan.Digest, ChallengeSHA256: challengeDigest,
		ReviewRunID: selection.ReviewRunID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch,
	}
	if !validContainedLifecycleBinding(result) {
		return zero, operator.ErrInvalid
	}
	return result, nil
}

func validContainedLifecycleBinding(b ContainedLifecycleBinding) bool {
	operationID, err := uuid.Parse(b.OperationID)
	if err != nil || operationID.String() != b.OperationID || b.SourceCommit != containedLifecycleSourceCommit ||
		!lifecycleSHA.MatchString(b.PlanDigest) || !lifecycleSHA.MatchString(b.ChallengeSHA256) ||
		b.ReviewRunID == 0 || b.ReviewRunID > containedLifecycleMaxExactInteger ||
		b.FenceGeneration < 1 || uint64(b.FenceGeneration) > containedLifecycleMaxExactInteger ||
		b.AuthorityEpoch < 1 || uint64(b.AuthorityEpoch) > containedLifecycleMaxExactInteger {
		return false
	}
	stateBackend := b.StateBackend
	if !validContainedBackend(stateBackend) || stateBackend == "contained://qualification/"+operationID.String() {
		return false
	}
	target := lifecycle.TargetIdentity{Provider: containedLifecycleProvider, ProviderAccount: containedLifecycleAccount, StateBackend: stateBackend}
	canonical, targetID, err := lifecycle.CanonicalTarget(target)
	if err != nil || canonical != target || b.TargetID != targetID || b.StateBackend != stateBackend || b.Backend != "contained://"+targetID {
		return false
	}
	for _, value := range []string{b.OperationID, b.TargetID, b.Backend, b.StateBackend, b.SourceCommit, b.PlanDigest, b.ChallengeSHA256} {
		for _, r := range value {
			if r < 0x21 || r > 0x7e || strings.ContainsRune(`<> &\"`, r) {
				return false
			}
		}
	}
	return true
}

func validContainedBackend(uri string) bool {
	const prefix = "contained://qualification/"
	id, err := uuid.Parse(strings.TrimPrefix(uri, prefix))
	return err == nil && id.Version() == 4 && id.Variant() == uuid.RFC4122 && uri == prefix+id.String()
}
