package etcdstore

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func TestLifecycleTopologyDirectoryPaginatesAndVerifiesSignedRequests(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "topology-directory", Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	n := 3
	change := fleet.PoolProposal{Pool: "app", Desired: &n}
	ids := make([]string, 0, 52)
	for i := 0; i < 52; i++ {
		id := uuid.NewString()
		if _, _, err = h.s.RequestLifecycleTopologyDraft(h.ctx(), op.ID, id, "operator", change); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	source := []byte(draftFixture)
	proposal, err := fleet.ProposePoolEdit(source, fleet.Digest(source), change)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), op.ID, ids[0], "verifier", source, fleet.Digest(source), proposal.ResultDigest, change); err != nil {
		t.Fatal(err)
	}
	first, next, err := h.s.ListLifecycleTopologyRequestsForOperation(h.ctx(), op.ID, "")
	if err != nil || len(first) != 50 || next != ids[49] || first[0].DraftID != ids[0] {
		t.Fatalf("first page: %d %s %v", len(first), next, err)
	}
	second, next, err := h.s.ListLifecycleTopologyRequestsForOperation(h.ctx(), op.ID, next)
	if err != nil || len(second) != 2 || next != "" || second[1].DraftID != ids[51] {
		t.Fatalf("second page: %+v %s %v", second, next, err)
	}
	if _, _, err = h.s.ListLifecycleTopologyRequestsForOperation(h.ctx(), op.ID, uuid.NewString()); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("foreign cursor: %v", err)
	}
	key := h.s.lifecycleTopologyRequestKey(op.ID, ids[0])
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil {
		t.Fatal(err)
	}
	var proof lifecycleTopologyDraftRequestProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.RequestedBy = "tampered"
	raw, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), key, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.ListLifecycleTopologyRequestsForOperation(h.ctx(), op.ID, ""); err == nil {
		t.Fatal("tampered directory item accepted")
	}
}
