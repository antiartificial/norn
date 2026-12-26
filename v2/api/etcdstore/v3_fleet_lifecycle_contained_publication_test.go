package etcdstore

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestContainedPublication(t *testing.T) {
	for _, decision := range []string{"approve", "deny"} {
		t.Run(decision, func(t *testing.T) {
			h := newEtcdExecutorHarness(t)
			f := newLifecycleChallengeFixture(t, h, "publish-"+decision, containedReviewScopeIdentity(), true)
			id := f.operation.ID
			r, err := h.s.recordContainedReviewRequest(h.ctx(), id, f.challenge.BindingSHA256, 455, "operator")
			if err != nil {
				t.Fatal(err)
			}
			e := containedReviewScopeEvidence(f)
			var evidence any = e
			key := h.s.lifecycleApprovalReviewObservationKey(id, 456)
			if decision == "deny" {
				evidence = LifecycleApprovalDenialEvidence{Decision: "deny", RequestRunID: 455, ReviewRunID: 456, ChallengeSHA256: e.ChallengeSHA256, RepositoryID: e.RepositoryID, EnvironmentID: e.EnvironmentID, ReviewerID: e.ReviewerID, WorkflowSHA256: e.WorkflowSHA256, TranscriptSHA256: e.TranscriptSHA256, SourceCommit: e.SourceCommit, ObservedAt: e.ObservedAt}
				key = h.s.lifecycleApprovalDenialKey(id)
			}
			early := e
			early.ObservedAt = r.RequestedAt.Add(-time.Microsecond)
			earlyCtx := signedCandidateReview(t, h.ctx(), h.s, id, early)
			if _, err = h.s.PublishContainedDecision(earlyCtx, id, "publisher", early); err == nil {
				t.Fatal("accepted evidence before operator request")
			}
			ctx := signedCandidateReview(t, h.ctx(), h.s, id, evidence)
			if _, err = h.s.PublishContainedDecision(ctx, id, "operator", evidence); err == nil {
				t.Fatal("same actor published")
			}
			if _, err = h.s.PublishContainedDecision(h.ctx(), id, "publisher", evidence); err == nil {
				t.Fatal("missing collector signature accepted")
			}
			if _, err = h.s.ReadLifecycleApprovalReviewSelection(ctx, id); !errors.Is(err, ErrNotFound) {
				t.Fatalf("failed request leaked selection: %v", err)
			}
			got, err := h.s.PublishContainedDecision(ctx, id, "publisher", evidence)
			if err != nil {
				t.Fatal(err)
			}
			wire, err := json.Marshal(got)
			if err != nil || bytes.Contains(wire, []byte("containedPublisher")) {
				t.Fatal("private receipt leaked")
			}
			row, err := h.s.kv.Get(ctx, h.s.lifecycleApprovalReviewSelectionKey(id))
			var signed lifecycleApprovalReviewSelectionProof
			if err != nil || len(row.Kvs) != 1 || json.Unmarshal(row.Kvs[0].Value, &signed) != nil {
				t.Fatal("missing selection proof")
			}
			if signed.Material.ContainedDecision != decision || signed.Material.ContainedPublisher != "publisher" || signed.Material.ContainedRequestRunID != 455 || got.RequestedBy != r.RequestedBy || got.RequestedAt != r.RequestedAt || got.AuthorizesApply {
				t.Fatalf("wrong publication: %+v", got)
			}
			var revision int64
			for _, k := range []string{key, h.s.lifecycleApprovalReviewSelectionKey(id), h.s.lifecycleApprovalReviewHistoryKey(id, 456)} {
				rows, err := h.s.kv.Get(ctx, k)
				if err != nil || len(rows.Kvs) != 1 {
					t.Fatalf("missing publication part: %v", err)
				}
				if revision != 0 && revision != rows.Kvs[0].ModRevision {
					t.Fatal("publication split across transactions")
				}
				revision = rows.Kvs[0].ModRevision
			}
			if _, err = h.s.PublishContainedDecision(ctx, id, "publisher", evidence); err == nil {
				t.Fatal("replayed decision")
			}
			if _, err = h.s.ReadReviewedLifecycleReservation(ctx, id); !errors.Is(err, ErrNotFound) {
				t.Fatalf("publication reserved target: %v", err)
			}
			if _, err = h.s.kv.Delete(ctx, key); err != nil {
				t.Fatal(err)
			}
			if _, err = h.s.ReadLifecycleApprovalReviewSelection(ctx, id); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("orphan selection accepted: %v", err)
			}
		})
	}
}

func TestContainedPublicationLostReplies(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleChallengeFixture(t, h, "lost-publication", containedReviewScopeIdentity(), true)
	id := f.operation.ID
	drop := true
	h.s.kv = fleetCreateAmbiguousKV{KV: h.s.kv, failWrite: &drop}
	r, err := h.s.recordContainedReviewRequest(h.ctx(), id, f.challenge.BindingSHA256, 455, "operator")
	if err != nil || drop || r.RequestRunID != 455 {
		t.Fatalf("lost request reply: %v", err)
	}
	e := containedReviewScopeEvidence(f)
	ctx := signedCandidateReview(t, h.ctx(), h.s, id, e)
	drop = true
	got, err := h.s.PublishContainedDecision(ctx, id, "publisher", e)
	if err != nil || drop || got.ReviewRunID != 456 {
		t.Fatalf("lost decision reply: %v", err)
	}
	if _, err = h.s.PublishContainedDecision(ctx, id, "publisher", e); err == nil {
		t.Fatal("replayed publication")
	}
}
