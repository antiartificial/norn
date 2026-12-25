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

const draftFixture = `apiVersion: norn.dev/fleet/v1
kind: Cluster
cluster: {name: staging, provider: digitalocean, region: nyc3}
nodePools:
  app:
    size: s-2vcpu-4gb
    min: 2
    desired: 2
    max: 3
    labels: {workload: app}
    replacement: {strategy: rolling}
`

func TestLifecycleTopologyDraftIsSignedBoundAndIdempotent(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil || target.TargetID != stagingDraftTarget() {
		t.Fatalf("target: %v", err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "topology-draft", Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	source := []byte(draftFixture)
	desired := 3
	change := fleet.PoolProposal{Pool: "app", Desired: &desired}
	proposal, _ := fleet.ProposePoolEdit(source, fleet.Digest(source), change)
	draftID := uuid.NewString()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	replayed := make([]bool, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, replayed[i], errs[i] = h.s.RecordLifecycleTopologyDraft(context.Background(), op.ID, draftID, "draft-verifier", source, fleet.Digest(source), proposal.ResultDigest, change)
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || replayed[0] == replayed[1] {
		t.Fatalf("concurrent replay: %v %v", errs, replayed)
	}
	item, err := h.s.ReadLifecycleTopologyDraft(h.ctx(), op.ID, draftID)
	if err != nil || item.SourceCommit != op.SourceCommit || item.TargetID != target.TargetID || item.AuthorizesApply || item.AuthorizesPlan || item.ReleasesFence || !item.RequiresNewCommit || len(item.Changes) != 1 {
		t.Fatalf("draft read: %+v %v", item, err)
	}
	if _, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), op.ID, draftID, "other-verifier", source, fleet.Digest(source), proposal.ResultDigest, change); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("changed reporter: %v", err)
	}
	if _, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), op.ID, uuid.NewString(), "draft-verifier", source, "sha256:bad", proposal.ResultDigest, change); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("stale source: %v", err)
	}
	rows, err := h.s.kv.Get(h.ctx(), h.s.lifecycleTopologyDraftKey(op.ID, draftID))
	if err != nil {
		t.Fatal(err)
	}
	var proof lifecycleTopologyDraftProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.ReportedBy = "forged"
	bad, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleTopologyDraftKey(op.ID, draftID), string(bad)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleTopologyDraft(h.ctx(), op.ID, draftID); err == nil {
		t.Fatal("forged draft accepted")
	}
}

func TestLifecycleTopologyDraftRejectsOtherTargetsAndActions(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	foreign := h.RegisterTarget("foreign-draft")
	staging, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	source := []byte(draftFixture)
	desired := 3
	change := fleet.PoolProposal{Pool: "app", Desired: &desired}
	proposal, _ := fleet.ProposePoolEdit(source, fleet.Digest(source), change)
	for _, tc := range []struct {
		name, target string
		action       operator.Action
	}{{"foreign", foreign, operator.Change}, {"install", staging.TargetID, operator.Install}} {
		t.Run(tc.name, func(t *testing.T) {
			op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: tc.target, Actor: "operator", IdempotencyKey: "draft-" + tc.name, Action: tc.action, SourceCommit: strings.Repeat("a", 40)})
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), op.ID, uuid.NewString(), "draft-verifier", source, fleet.Digest(source), proposal.ResultDigest, change); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("unexpected result: %v", err)
			}
		})
	}
}
