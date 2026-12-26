package etcdstore

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"time"

	"norn/v2/api/internal/containedreview"
)

// ContainedBotReceipt describes an independently observed completed bot run.
// Its signature is not interchangeable with a human decision attestation.
type ContainedBotReceipt struct {
	OperationID        string `json:"operationId"`
	TargetID           string `json:"targetId"`
	ChallengeSHA256    string `json:"challengeSha256"`
	RequestRunID       uint64 `json:"requestRunId"`
	ObservedUnixMicros int64  `json:"observedUnixMicros"`
	Signature          string `json:"signature"`
}

func (r ContainedBotReceipt) message() []byte {
	// Ordered JSON array of typed, canonical ASCII values. All immutable workflow
	// and identity pins are supplied by the authority, never by the caller.
	b, _ := json.Marshal([]any{"norn.contained-bot-request/v1", r.OperationID, r.TargetID, r.ChallengeSHA256,
		"antiartificial/norn-fleet", containedLifecycleRepositoryID, "main", containedLifecycleSourceCommit,
		".github/workflows/work-staging-lifecycle-review.yml", lifecycleApprovalReviewWorkflowSHA256,
		"binding_sha256", "request", 343804920, containedLifecycleReviewerID, r.RequestRunID, 1, "success", r.ObservedUnixMicros, false})
	return b
}
func (r ContainedBotReceipt) valid(pin string, c LifecycleApprovalChallenge, at time.Time) bool {
	observed := time.UnixMicro(r.ObservedUnixMicros)
	if !containedreview.ValidPin(pin) || !canonicalContainedID(r.OperationID) || r.OperationID != c.Binding.OperationID || r.TargetID != c.Binding.TargetID ||
		r.ChallengeSHA256 != c.BindingSHA256 || c.Binding.SourceCommit != containedLifecycleSourceCommit || !validLifecycleReviewID(r.RequestRunID) ||
		observed.Before(c.RequestedAt) || observed.Before(at.Add(-2*time.Minute)) || observed.After(at) || len(r.Signature) != 128 {
		return false
	}
	pub, _ := hex.DecodeString(pin)
	sig, err := hex.DecodeString(r.Signature)
	return err == nil && hex.EncodeToString(sig) == r.Signature && ed25519.Verify(pub, r.message(), sig)
}

// ContainedRequestAuthority is created with installation pins, never request
// headers. The collector and bot observer must use different keys.
type ContainedRequestAuthority struct {
	s   *V3OperationStore
	pin string
}

func (s *V3OperationStore) ContainedRequestAuthority(pin string) *ContainedRequestAuthority {
	if s == nil || !containedreview.ValidPin(pin) || !containedreview.ValidPin(s.containedReviewPin) || pin == s.containedReviewPin {
		return nil
	}
	return &ContainedRequestAuthority{s: s, pin: pin}
}
func (a *ContainedRequestAuthority) RecordBotRequest(ctx context.Context, id, actor string, r ContainedBotReceipt) error {
	if a == nil || a.s == nil || id != r.OperationID || a.pin == a.s.containedReviewPin {
		return ErrLifecycleIntentConflict
	}
	_, err := a.s.saveContainedReviewRequest(ctx, id, r.ChallengeSHA256, r.RequestRunID, actor, a.pin, r)
	return err
}

// ReadBotRequest returns the exact independently signed receipt to the
// original requester. This is evidence of a request only, never a decision.
func (a *ContainedRequestAuthority) ReadBotRequest(ctx context.Context, id, actor string) (ContainedBotReceipt, error) {
	var zero ContainedBotReceipt
	if a == nil || a.s == nil || !validLifecycleDispatcher(actor) || a.pin == a.s.containedReviewPin {
		return zero, ErrLifecycleIntentConflict
	}
	r, err := a.s.readContainedReviewRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	if r.RequestedBy != actor || r.BotPin != a.pin {
		return zero, ErrLifecycleIntentConflict
	}
	return r.BotReceipt, nil
}
