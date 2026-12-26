package etcdstore

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"testing"
	"time"
)

func testBotReceipt(c LifecycleApprovalChallenge, run uint64) (ContainedBotReceipt, string, error) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return ContainedBotReceipt{}, "", err
	}
	r := ContainedBotReceipt{OperationID: c.Binding.OperationID, TargetID: c.Binding.TargetID, ChallengeSHA256: c.BindingSHA256, RequestRunID: run, ObservedUnixMicros: time.Now().UnixMicro()}
	r.Signature = hex.EncodeToString(ed25519.Sign(key, r.message()))
	return r, hex.EncodeToString(pub), nil
}

// Store fixtures use synthetic keys. No production code can enroll a raw ID.
func (s *V3OperationStore) recordContainedReviewRequest(ctx context.Context, id, digest string, run uint64, actor string) (containedReviewRequest, error) {
	c, err := s.ReadLifecycleApprovalChallenge(ctx, id)
	if err != nil {
		return containedReviewRequest{}, err
	}
	receipt, pin, err := testBotReceipt(c, run)
	if err != nil {
		return containedReviewRequest{}, err
	}
	return s.saveContainedReviewRequest(ctx, id, digest, run, actor, pin, receipt)
}
func TestContainedBotReceipt(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	f := newLifecycleChallengeFixture(t, h, "bot-source", containedReviewScopeIdentity(), true)
	r, pin, err := testBotReceipt(f.challenge, 455)
	if err != nil {
		t.Fatal(err)
	}
	_, collector, err := testBotReceipt(f.challenge, 455)
	if err != nil {
		t.Fatal(err)
	}
	if h.s.ContainedRequestAuthority(pin) != nil {
		t.Fatal("missing collector pin")
	}
	scoped := h.s.WithContainedReviewPin(collector)
	if scoped.ContainedRequestAuthority(collector) != nil || scoped.ContainedRequestAuthority("") != nil {
		t.Fatal("non-independent pin")
	}
	a := scoped.ContainedRequestAuthority(pin)
	ctx := h.ctx()
	if r.valid(pin, f.challenge, time.Now().Add(3*time.Minute)) || r.valid(collector, f.challenge, time.Now()) {
		t.Fatal("stale or wrong-key proof")
	}
	for _, mutate := range []func(*ContainedBotReceipt){
		func(v *ContainedBotReceipt) { v.OperationID = "" }, func(v *ContainedBotReceipt) { v.TargetID += "x" }, func(v *ContainedBotReceipt) { v.RequestRunID++ }, func(v *ContainedBotReceipt) { v.Signature = "" }, func(v *ContainedBotReceipt) { v.ChallengeSHA256 = "" }, func(v *ContainedBotReceipt) { v.ObservedUnixMicros-- }} {
		bad := r
		mutate(&bad)
		if a.RecordBotRequest(ctx, f.operation.ID, "operator", bad) == nil {
			t.Fatal("altered receipt accepted")
		}
	}
	if err = a.RecordBotRequest(ctx, f.operation.ID, "operator", r); err != nil {
		t.Fatal(err)
	}
	if a.RecordBotRequest(ctx, f.operation.ID, "operator", r) == nil {
		t.Fatal("replayed receipt accepted")
	}
	saved, err := scoped.readContainedReviewRequest(ctx, f.operation.ID)
	if err != nil || saved.BotReceipt != r || saved.BotPin != pin {
		t.Fatalf("readback: %v", err)
	}
}
