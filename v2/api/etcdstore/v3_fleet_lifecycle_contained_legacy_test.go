package etcdstore

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func rewriteContainedLegacyReview(t *testing.T, h *etcdExecutorHarness, id string, mutate func(*LifecycleApprovalReviewObservation)) {
	t.Helper()
	key := h.s.lifecycleApprovalReviewObservationKey(id, 456)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil || len(rows.Kvs) != 1 {
		t.Fatalf("read review proof: rows=%d err=%v", len(rows.Kvs), err)
	}
	var proof lifecycleApprovalReviewObservationProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	mutate(&proof.Material)
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		t.Fatal(err)
	}
	proof.Signature, err = h.s.signer.Sign(h.ctx(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.s.signer.Verify(h.ctx(), proof.Signature, raw); err != nil {
		t.Fatalf("synthetic store signature is not valid: %v", err)
	}
	encoded, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Put(h.ctx(), key, string(encoded)); err != nil {
		t.Fatal(err)
	}
}

func rewriteContainedLegacyDenial(t *testing.T, h *etcdExecutorHarness, id string, mutate func(*LifecycleApprovalDenialObservation)) {
	t.Helper()
	key := h.s.lifecycleApprovalDenialKey(id)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil || len(rows.Kvs) != 1 {
		t.Fatalf("read denial proof: rows=%d err=%v", len(rows.Kvs), err)
	}
	var proof lifecycleApprovalDenialObservationProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	mutate(&proof.Material)
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		t.Fatal(err)
	}
	proof.Signature, err = h.s.signer.Sign(h.ctx(), raw)
	if err != nil {
		t.Fatal(err)
	}
	if err = h.s.signer.Verify(h.ctx(), proof.Signature, raw); err != nil {
		t.Fatalf("synthetic store signature is not valid: %v", err)
	}
	encoded, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Put(h.ctx(), key, string(encoded)); err != nil {
		t.Fatal(err)
	}
}

func requireNoContainedLegacyReservation(t *testing.T, h *etcdExecutorHarness, id string) {
	t.Helper()
	if _, err := h.s.ReadReviewedLifecycleReservation(h.ctx(), id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid contained approval created a reservation: %v", err)
	}
}

func TestContainedLegacyApprovalWithoutCollectorAttestationFailsClosed(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleQueueFixture(t, h, "legacy-approval", containedReviewScopeIdentity(), true)
	evidence := containedReviewScopeEvidence(f)
	if _, err := h.s.RecordLifecycleApprovalReview(signedFixtureReview(t, h.ctx(), h.s, f.operation.ID, evidence), f.operation.ID, evidence); err != nil {
		t.Fatal(err)
	}
	rewriteContainedLegacyReview(t, h, f.operation.ID, func(item *LifecycleApprovalReviewObservation) {
		item.ContainedAttestation = ""
	})

	if _, err := h.s.ReadLifecycleApprovalReview(h.ctx(), f.operation.ID); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("Norn-only signed approval accepted: %v", err)
	}
	if _, err := h.s.ReserveReviewedLifecycleFence(h.ctx(), f.operation.ID); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("invalid approval reserved the lifecycle fence: %v", err)
	}
	requireNoContainedLegacyReservation(t, h, f.operation.ID)
}

func TestContainedLegacyDenialWithoutCollectorAttestationFailsClosed(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleQueueFixture(t, h, "legacy-denial", containedReviewScopeIdentity(), true)
	evidence := LifecycleApprovalDenialEvidence{
		Decision:         "deny",
		ChallengeSHA256:  f.challenge.BindingSHA256,
		ReviewRunID:      456,
		RequestRunID:     455,
		RepositoryID:     containedLifecycleRepositoryID,
		EnvironmentID:    containedLifecycleEnvironmentID,
		ReviewerID:       containedLifecycleReviewerID,
		WorkflowSHA256:   lifecycleApprovalReviewWorkflowSHA256,
		TranscriptSHA256: strings.Repeat("e", 64),
		SourceCommit:     f.challenge.Binding.SourceCommit,
		ObservedAt:       time.Now().UTC().Truncate(time.Microsecond),
	}
	if _, err := h.s.RecordLifecycleApprovalDenial(signedFixtureReview(t, h.ctx(), h.s, f.operation.ID, evidence), f.operation.ID, evidence); err != nil {
		t.Fatal(err)
	}
	rewriteContainedLegacyDenial(t, h, f.operation.ID, func(item *LifecycleApprovalDenialObservation) {
		item.ContainedAttestation = ""
	})

	if _, err := h.s.ReadLifecycleApprovalDenial(h.ctx(), f.operation.ID); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("Norn-only signed denial accepted: %v", err)
	}
	requireNoContainedLegacyReservation(t, h, f.operation.ID)
}

func TestContainedLegacyAlteredTranscriptFailsClosedWithValidStoreSignature(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleQueueFixture(t, h, "legacy-altered-transcript", containedReviewScopeIdentity(), true)
	evidence := containedReviewScopeEvidence(f)
	if _, err := h.s.RecordLifecycleApprovalReview(signedFixtureReview(t, h.ctx(), h.s, f.operation.ID, evidence), f.operation.ID, evidence); err != nil {
		t.Fatal(err)
	}
	rewriteContainedLegacyReview(t, h, f.operation.ID, func(item *LifecycleApprovalReviewObservation) {
		item.Evidence.TranscriptSHA256 = strings.Repeat("f", 64)
	})

	if _, err := h.s.ReadLifecycleApprovalReview(h.ctx(), f.operation.ID); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("externally altered transcript accepted: %v", err)
	}
	if _, err := h.s.ReserveReviewedLifecycleFence(h.ctx(), f.operation.ID); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("altered transcript reserved the lifecycle fence: %v", err)
	}
	requireNoContainedLegacyReservation(t, h, f.operation.ID)
}
