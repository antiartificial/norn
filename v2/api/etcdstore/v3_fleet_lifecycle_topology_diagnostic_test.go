package etcdstore

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func TestLifecycleTopologyDiagnosticBoundSignedAndNonAuthorizing(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "draft-diagnostic", Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	desired := 3
	change := fleet.PoolProposal{Pool: "app", Desired: &desired}
	id := uuid.NewString()
	if _, _, err = h.s.RequestLifecycleTopologyDraft(h.ctx(), op.ID, id, "operator", change); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordLifecycleTopologyDraftDiagnostic(h.ctx(), op.ID, id, "verifier", "ready"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("unbounded code: %v", err)
	}
	first, err := h.s.RecordLifecycleTopologyDraftDiagnostic(h.ctx(), op.ID, id, "verifier", "publication_unconfirmed")
	if err != nil || first.AuthorizesApply || first.AuthorizesPlan || first.ReleasesFence {
		t.Fatalf("record: %+v %v", first, err)
	}
	again, err := h.s.RecordLifecycleTopologyDraftDiagnostic(h.ctx(), op.ID, id, "verifier", "publication_unconfirmed")
	if err != nil || again != first {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	read, err := h.s.ReadLifecycleTopologyDraftDiagnostic(h.ctx(), op.ID, id)
	if err != nil || read != first {
		t.Fatalf("read: %+v %v", read, err)
	}
	source := []byte(draftFixture)
	proposal, err := fleet.ProposePoolEdit(source, fleet.Digest(source), change)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RecordLifecycleTopologyDraft(h.ctx(), op.ID, id, "verifier", source, fleet.Digest(source), proposal.ResultDigest, change); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordLifecycleTopologyDraftDiagnostic(h.ctx(), op.ID, id, "verifier", "draft_unconfirmed"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("diagnostic after report: %v", err)
	}
	rows, err := h.s.kv.Get(h.ctx(), h.s.lifecycleTopologyDiagnosticKey(op.ID, id))
	if err != nil {
		t.Fatal(err)
	}
	var proof lifecycleTopologyDiagnosticProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.Code = "draft_unconfirmed"
	raw, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleTopologyDiagnosticKey(op.ID, id), string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleTopologyDraftDiagnostic(h.ctx(), op.ID, id); err == nil {
		t.Fatal("tampering accepted")
	}
}
