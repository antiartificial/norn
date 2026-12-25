package etcdstore

import (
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

func TestDraftRevisionSignedBindingAndConcurrentReplay(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	old, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "old-draft", Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	next, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "new-draft", Action: operator.Change, SourceCommit: strings.Repeat("b", 40)})
	if err != nil {
		t.Fatal(err)
	}
	desired := 3
	change := fleet.PoolProposal{Pool: "app", Desired: &desired}
	source := []byte(draftFixture)
	proposal, err := fleet.ProposePoolEdit(source, fleet.Digest(source), change)
	if err != nil {
		t.Fatal(err)
	}
	draft := uuid.NewString()
	_, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), old.ID, draft, "draft-verifier", source, fleet.Digest(source), proposal.ResultDigest, change)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RecordLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID, "revision-verifier", proposal.ResultDigest); err == nil {
		t.Fatal("report without request accepted")
	}
	request, replayed, err := h.s.RequestLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID, "operator")
	if err != nil || replayed || request.DocumentDigest != proposal.ResultDigest {
		t.Fatalf("request: %+v %v", request, err)
	}
	if _, replayed, err = h.s.RequestLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID, "operator"); err != nil || !replayed {
		t.Fatalf("request replay: %v", err)
	}
	if _, _, err = h.s.RequestLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID, "other"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("different actor: %v", err)
	}
	items, cursor, err := h.s.ListLifecycleDraftRevisionRequests(h.ctx(), "")
	if err != nil || cursor != "" || len(items) != 1 || items[0].SuccessorID != next.ID {
		t.Fatalf("queue: %+v %q %v", items, cursor, err)
	}
	if _, _, err = h.s.RecordLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID, "revision-verifier", "sha256:"+strings.Repeat("0", 64)); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("wrong digest: %v", err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 2)
	replay := make([]bool, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, replay[i], errs[i] = h.s.RecordLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID, "revision-verifier", proposal.ResultDigest)
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || replay[0] == replay[1] {
		t.Fatalf("replay: %v %v", errs, replay)
	}
	observed, err := h.s.ReadLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID)
	if err != nil || observed.DocumentDigest != proposal.ResultDigest || observed.SourceCommit != next.SourceCommit || observed.AuthorizesPlan || observed.AuthorizesApply || observed.ReleasesFence {
		t.Fatalf("read: %+v %v", observed, err)
	}
	items, _, err = h.s.ListLifecycleDraftRevisionRequests(h.ctx(), "")
	if err != nil || len(items) != 0 {
		t.Fatalf("reported request still queued: %+v %v", items, err)
	}
	if _, _, err = h.s.RecordLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID, "different", proposal.ResultDigest); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("different reporter: %v", err)
	}
	key := h.s.lifecycleDraftRevisionKey(old.ID, draft, next.ID)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil {
		t.Fatal(err)
	}
	var proof lifecycleDraftRevisionProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.ReportedBy = "forged"
	bad, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), key, string(bad)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleDraftRevision(h.ctx(), old.ID, draft, next.ID); err == nil {
		t.Fatal("forged report accepted")
	}
}
