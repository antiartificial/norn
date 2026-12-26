package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func TestLifecycleTopologyRequestIsDurableBoundAndNonAuthorizing(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "topology-request", Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	desired := 3
	change := fleet.PoolProposal{Pool: "app", Desired: &desired}
	id := uuid.NewString()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	replay := make([]bool, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, replay[i], errs[i] = h.s.RequestLifecycleTopologyDraft(context.Background(), op.ID, id, "operator", change)
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || replay[0] == replay[1] {
		t.Fatalf("concurrent: %v %v", errs, replay)
	}
	req, err := h.s.ReadLifecycleTopologyDraftRequest(h.ctx(), op.ID, id)
	if err != nil || req.AuthorizesApply || req.AuthorizesPlan || req.ReleasesFence || req.SourceCommit != op.SourceCommit || *req.Change.Desired != 3 {
		t.Fatalf("request: %+v %v", req, err)
	}
	queued, next, err := h.s.ListLifecycleTopologyDraftRequests(h.ctx(), "")
	if err != nil || len(queued) != 1 || queued[0].DraftID != id || next != "" {
		t.Fatalf("queue: %+v %q %v", queued, next, err)
	}
	if _, _, err = h.s.ListLifecycleTopologyDraftRequests(h.ctx(), "not-a-cursor"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("bad cursor: %v", err)
	}
	if _, _, err = h.s.RequestLifecycleTopologyDraft(h.ctx(), op.ID, id, "other", change); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("different actor: %v", err)
	}
	other := 2
	different := fleet.PoolProposal{Pool: "app", Desired: &other}
	if _, _, err = h.s.RequestLifecycleTopologyDraft(h.ctx(), op.ID, id, "operator", different); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("different request: %v", err)
	}
	source := []byte(draftFixture)
	proposal, err := fleet.ProposePoolEdit(source, fleet.Digest(source), change)
	if err != nil {
		t.Fatal(err)
	}
	size := "s-4vcpu-8gb"
	wrong := fleet.PoolProposal{Pool: "app", Size: &size}
	wrongProposal, err := fleet.ProposePoolEdit(source, fleet.Digest(source), wrong)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), op.ID, id, "verifier", source, fleet.Digest(source), wrongProposal.ResultDigest, wrong); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("mismatched report: %v", err)
	}
	if _, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), op.ID, id, "verifier", source, fleet.Digest(source), proposal.ResultDigest, change); err != nil {
		t.Fatal(err)
	}
	queued, _, err = h.s.ListLifecycleTopologyDraftRequests(h.ctx(), "")
	if err != nil || len(queued) != 0 {
		t.Fatalf("completed report still queued: %+v %v", queued, err)
	}
	pendingID := uuid.NewString()
	if _, _, err = h.s.RequestLifecycleTopologyDraft(h.ctx(), op.ID, pendingID, "operator", change); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 42, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), op.ID, pendingID, "verifier", source, fleet.Digest(source), proposal.ResultDigest, change); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("report after selection: %v", err)
	}
	if _, _, err = h.s.RequestLifecycleTopologyDraft(h.ctx(), op.ID, uuid.NewString(), "operator", change); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("request after plan selection: %v", err)
	}
	rows, err := h.s.kv.Get(h.ctx(), h.s.lifecycleTopologyRequestKey(op.ID, id))
	if err != nil {
		t.Fatal(err)
	}
	var proof lifecycleTopologyDraftRequestProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.RequestedBy = "forged"
	raw, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleTopologyRequestKey(op.ID, id), string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleTopologyDraftRequest(h.ctx(), op.ID, id); err == nil {
		t.Fatal("tampered request accepted")
	}
}

func TestLifecycleTopologyRequestQueuePaginatesWithoutLosingItems(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "topology-pages", Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	desired := 3
	change := fleet.PoolProposal{Pool: "app", Desired: &desired}
	for i := 0; i < 130; i++ {
		if _, _, err = h.s.RequestLifecycleTopologyDraft(h.ctx(), op.ID, uuid.NewString(), "operator", change); err != nil {
			t.Fatal(err)
		}
	}
	first, cursor, err := h.s.ListLifecycleTopologyDraftRequests(h.ctx(), "")
	if err != nil || len(first) != 128 || cursor == "" {
		t.Fatalf("first page %d %q %v", len(first), cursor, err)
	}
	second, next, err := h.s.ListLifecycleTopologyDraftRequests(h.ctx(), cursor)
	if err != nil || len(second) != 2 || next != "" {
		t.Fatalf("second page %d %q %v", len(second), next, err)
	}
	seen := map[string]bool{}
	for _, item := range append(first, second...) {
		if seen[item.DraftID] {
			t.Fatal("duplicate queue item")
		}
		seen[item.DraftID] = true
	}
	if len(seen) != 130 {
		t.Fatalf("queue count %d", len(seen))
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 42, "operator"); err != nil {
		t.Fatal(err)
	}
	page, _, err := h.s.ListLifecycleTopologyDraftRequests(h.ctx(), "")
	if err != nil || len(page) != 0 {
		t.Fatalf("selected plan queued: %d %v", len(page), err)
	}
}
