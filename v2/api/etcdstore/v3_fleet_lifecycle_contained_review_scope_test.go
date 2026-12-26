package etcdstore

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"norn/v2/api/fleet/lifecycle"
)

func containedReviewScopeIdentity() lifecycle.TargetIdentity {
	return lifecycle.TargetIdentity{
		Provider:        containedLifecycleProvider,
		ProviderAccount: containedLifecycleAccount,
		StateBackend:    "contained://qualification/" + uuid.NewString(),
	}
}

func containedReviewScopeEvidence(f lifecycleQueueFixture) LifecycleApprovalReviewEvidence {
	return LifecycleApprovalReviewEvidence{
		ChallengeSHA256:  f.challenge.BindingSHA256,
		ReviewRunID:      456,
		RepositoryID:     containedLifecycleRepositoryID,
		EnvironmentID:    containedLifecycleEnvironmentID,
		ReviewerID:       containedLifecycleReviewerID,
		WorkflowSHA256:   lifecycleApprovalReviewWorkflowSHA256,
		TranscriptSHA256: strings.Repeat("d", 64),
		SourceCommit:     f.challenge.Binding.SourceCommit,
		ObservedAt:       time.Now().UTC().Truncate(time.Microsecond),
	}
}

func TestContainedReviewScopeAcceptsPendingFirstReviewWithoutEffects(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleQueueFixture(t, h, "contained-scope", containedReviewScopeIdentity(), true)

	if err := h.s.CheckContainedReviewScope(h.ctx(), f.operation.ID); err != nil {
		t.Fatal(err)
	}
	items, next, err := h.s.ListContainedReviewSelections(h.ctx(), "")
	if err != nil || next != "" || len(items) != 1 || items[0].OperationID != f.operation.ID {
		t.Fatalf("contained queue: items=%v next=%q err=%v", lifecycleQueueIDs(items), next, err)
	}
	if _, err = h.s.ReadReviewedLifecycleReservation(h.ctx(), f.operation.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("scope check created reservation: %v", err)
	}
	for _, schema := range []string{containedAdmissionSchema, containedStartSchema, containedObservedSchema} {
		if _, err = h.s.readContainedPhase(h.ctx(), f.operation.ID, schema); !errors.Is(err, ErrNotFound) {
			t.Fatalf("scope check created %s phase: %v", schema, err)
		}
	}
}

func TestContainedReviewScopeRejectsNonExactContainedTargets(t *testing.T) {
	tests := []struct {
		name     string
		identity lifecycle.TargetIdentity
	}{
		{
			name: "provider",
			identity: lifecycle.TargetIdentity{
				Provider:        "aws",
				ProviderAccount: containedLifecycleAccount,
				StateBackend:    "contained://qualification/" + uuid.NewString(),
			},
		},
		{
			name: "account",
			identity: lifecycle.TargetIdentity{
				Provider:        containedLifecycleProvider,
				ProviderAccount: "other-loopback",
				StateBackend:    "contained://qualification/" + uuid.NewString(),
			},
		},
		{
			name: "uri",
			identity: lifecycle.TargetIdentity{
				Provider:        containedLifecycleProvider,
				ProviderAccount: containedLifecycleAccount,
				StateBackend:    "contained://qualification/not-a-uuid",
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			h := newEtcdExecutorHarness(t)
			f := newLifecycleQueueFixture(t, h, "contained-scope-"+test.name, test.identity, true)
			if err := h.s.CheckContainedReviewScope(h.ctx(), f.operation.ID); err == nil {
				t.Fatal("non-exact contained target accepted")
			}
			items, _, err := h.s.ListContainedReviewSelections(h.ctx(), "")
			if err != nil || len(items) != 0 {
				t.Fatalf("non-exact target reached contained queue: items=%v err=%v", lifecycleQueueIDs(items), err)
			}
		})
	}
}

func TestContainedReviewScopeRejectsReplacementReview(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleQueueFixture(t, h, "contained-replacement", containedReviewScopeIdentity(), true)
	if _, _, err := h.s.SelectLifecycleApprovalReview(h.ctx(), f.operation.ID, 457, 456, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := h.s.CheckContainedReviewScope(h.ctx(), f.operation.ID); err == nil {
		t.Fatal("replacement review accepted")
	}
	items, _, err := h.s.ListContainedReviewSelections(h.ctx(), "")
	if err != nil || len(items) != 0 {
		t.Fatalf("replacement reached contained queue: items=%v err=%v", lifecycleQueueIDs(items), err)
	}
}

func TestContainedReviewScopeAllowsHistoricalReadAfterReviewOrDenial(t *testing.T) {
	t.Run("reviewed and reserved", func(t *testing.T) {
		h := newEtcdExecutorHarness(t)
		f := newLifecycleQueueFixture(t, h, "contained-reviewed", containedReviewScopeIdentity(), true)
		evidence := containedReviewScopeEvidence(f)
		if _, err := h.s.RecordLifecycleApprovalReview(signedFixtureReview(t, h.ctx(), h.s, f.operation.ID, evidence), f.operation.ID, evidence); err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.reserveContainedFence(h.ctx(), f.operation.ID); err != nil {
			t.Fatal(err)
		}
		if err := h.s.CheckContainedReviewScope(h.ctx(), f.operation.ID); err != nil {
			t.Fatalf("historical reviewed scope rejected: %v", err)
		}
	})

	t.Run("denied", func(t *testing.T) {
		h := newEtcdExecutorHarness(t)
		f := newLifecycleQueueFixture(t, h, "contained-denied", containedReviewScopeIdentity(), true)
		evidence := LifecycleApprovalDenialEvidence{
			Decision:         "deny",
			ChallengeSHA256:  f.challenge.BindingSHA256,
			ReviewRunID:      456,
			RequestRunID:     455,
			RepositoryID:     lifecycleApprovalDenialRepositoryID,
			EnvironmentID:    lifecycleApprovalDenialEnvironmentID,
			ReviewerID:       lifecycleApprovalDenialReviewerID,
			WorkflowSHA256:   lifecycleApprovalReviewWorkflowSHA256,
			TranscriptSHA256: strings.Repeat("e", 64),
			SourceCommit:     f.challenge.Binding.SourceCommit,
			ObservedAt:       time.Now().UTC().Truncate(time.Microsecond),
		}
		if _, err := h.s.RecordLifecycleApprovalDenial(signedFixtureReview(t, h.ctx(), h.s, f.operation.ID, evidence), f.operation.ID, evidence); err != nil {
			t.Fatal(err)
		}
		if err := h.s.CheckContainedReviewScope(h.ctx(), f.operation.ID); err != nil {
			t.Fatalf("historical denied scope rejected: %v", err)
		}
	})
}

func TestContainedReviewScopeBeforeSelection(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleChallengeFixture(t, h, "preselect", containedReviewScopeIdentity(), true)
	id := f.operation.ID
	ctx := h.ctx()
	if err := h.s.checkContainedReviewScope(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if err := h.s.CheckContainedReviewScope(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("public scope without selection: %v", err)
	}
	if _, _, err := h.s.SelectLifecycleApprovalReview(ctx, id, 456, 0, "operator"); err != nil {
		t.Fatal(err)
	}
	if err := h.s.checkContainedReviewScope(ctx, id, false); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("existing selection: %v", err)
	}
	if _, err := h.s.kv.Delete(ctx, h.s.lifecycleApprovalReviewSelectionKey(id)); err != nil {
		t.Fatal(err)
	}
	if err := h.s.checkContainedReviewScope(ctx, id, false); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("orphan history: %v", err)
	}
}
