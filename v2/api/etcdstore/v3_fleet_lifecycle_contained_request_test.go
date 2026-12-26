package etcdstore

import (
	"context"
	"errors"
	clientv3 "go.etcd.io/etcd/client/v3"
	"testing"
)

func TestContainedReviewRequest(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleChallengeFixture(t, h, "request", containedReviewScopeIdentity(), true)
	id, d := f.operation.ID, f.challenge.BindingSHA256
	ctx := h.ctx()
	record := func(ctx context.Context, digest string, run uint64) (containedReviewRequest, error) {
		return h.s.recordContainedReviewRequest(ctx, id, digest, run, "operator")
	}
	if _, err := record(ctx, d, 0); err == nil {
		t.Fatal("accepted zero run")
	}
	if _, err := record(ctx, f.operation.SourceCommit, 455); err == nil {
		t.Fatal("accepted wrong challenge")
	}
	r, err := record(ctx, d, 455)
	if err != nil || r.RequestRunID != 455 || r.RequestedBy != "operator" || r.ChallengeSHA256 != d {
		t.Fatalf("request: %+v %v", r, err)
	}
	if _, err = record(ctx, d, 457); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("replacement: %v", err)
	}
	if _, _, err = h.s.SelectLifecycleApprovalReview(ctx, id, 456, 0, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("manual selection: %v", err)
	}
	if _, err = h.s.ReadLifecycleApprovalReviewSelection(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("request selected review: %v", err)
	}
	fence, err := h.s.firstContainedReviewFence(ctx, id, r.TargetID, true)
	if err != nil {
		t.Fatal(err)
	}
	key := h.s.containedReviewRequestKey(id)
	if _, err = h.s.kv.Put(ctx, key, "{}"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.readContainedReviewRequest(ctx, id); err == nil {
		t.Fatal("accepted unsigned request")
	}
	txn, err := h.s.kv.Txn(ctx).If(fence...).Then(clientv3.OpGet(key)).Commit()
	if err != nil || txn.Succeeded {
		t.Fatalf("stale publication fence: %v", err)
	}
}

func TestContainedReviewRequestAfterSelection(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleQueueFixture(t, h, "request-manual", containedReviewScopeIdentity(), true)
	if _, err := h.s.recordContainedReviewRequest(h.ctx(), f.operation.ID, f.challenge.BindingSHA256, 455, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("request after selection: %v", err)
	}
}

func TestContainedReviewRequestRacesManualSelection(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleChallengeFixture(t, h, "manual-race", containedReviewScopeIdentity(), true)
	id := f.operation.ID
	start := make(chan struct{})
	ctx := h.ctx()
	manual, automatic := make(chan error, 1), make(chan error, 1)
	go func() {
		<-start
		_, _, err := h.s.SelectLifecycleApprovalReview(ctx, id, 456, 0, "operator")
		manual <- err
	}()
	go func() {
		<-start
		_, err := h.s.recordContainedReviewRequest(ctx, id, f.challenge.BindingSHA256, 455, "operator")
		automatic <- err
	}()
	close(start)
	m, a := <-manual, <-automatic
	if (m == nil) == (a == nil) {
		t.Fatalf("expected one winner, manual=%v automatic=%v", m, a)
	}
	_, sr := h.s.ReadLifecycleApprovalReviewSelection(ctx, id)
	_, rr := h.s.readContainedReviewRequest(ctx, id)
	if m == nil && (sr != nil || !errors.Is(rr, ErrNotFound)) || a == nil && (rr != nil || !errors.Is(sr, ErrNotFound)) {
		t.Fatalf("inconsistent winner, selection=%v request=%v", sr, rr)
	}
}
