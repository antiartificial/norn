package etcdstore

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestFleetTargetDirectoryUsesStableSnapshotAndChecksIdentity(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	ids := map[string]bool{}
	for i := 0; i < 52; i++ {
		ids[h.RegisterTarget(fmt.Sprintf("target-directory-%02d", i))] = true
	}
	first, cursor, err := h.s.ListFleetTargets(h.ctx(), "")
	if err != nil || len(first) != 50 || cursor == "" {
		t.Fatalf("first page: %d %q %v", len(first), cursor, err)
	}
	h.RegisterTarget("target-directory-concurrent")
	second, next, err := h.s.ListFleetTargets(h.ctx(), cursor)
	if err != nil || len(second) != 2 || next != "" {
		t.Fatalf("second page: %d %q %v", len(second), next, err)
	}
	for _, item := range append(first, second...) {
		if !ids[item.TargetID] || len(item.Aliases) != 1 {
			t.Fatalf("unexpected or duplicate target: %+v", item)
		}
		delete(ids, item.TargetID)
	}
	if len(ids) != 0 {
		t.Fatalf("lost original targets: %v", ids)
	}
	if _, _, err = h.s.ListFleetTargets(h.ctx(), "invalid"); err == nil {
		t.Fatal("invalid cursor accepted")
	}
	forged := fleetTargetDirectoryCursor(1, "tgt_"+strings.Repeat("0", 64))
	if _, _, err = h.s.ListFleetTargets(h.ctx(), forged); err == nil {
		t.Fatal("cursor for absent target accepted")
	}
	target, err := h.s.GetFleetTarget(h.ctx(), first[0].TargetID)
	if err != nil || target == nil {
		t.Fatalf("target: %v", err)
	}
	target.ProviderAccount = "tampered"
	raw, _ := json.Marshal(target)
	if _, err = h.s.kv.Put(h.ctx(), h.s.fleetTargetKey(target.TargetID), string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.ListFleetTargets(h.ctx(), ""); err == nil {
		t.Fatal("tampered target accepted")
	}
}

func TestFleetTargetDirectoryRejectsMissingRegistry(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	h.RegisterTarget("target-directory-registry")
	if _, err := h.s.kv.Delete(h.ctx(), h.s.fleetTargetRegistryKey()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.s.ListFleetTargets(h.ctx(), ""); err == nil {
		t.Fatal("missing registry accepted")
	}
}

func TestFleetTargetDirectoryRejectsAliasOwnerMismatch(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	id := h.RegisterTarget("target-directory-alias")
	target, err := h.s.GetFleetTarget(h.ctx(), id)
	if err != nil || len(target.Aliases) != 1 {
		t.Fatalf("target: %+v %v", target, err)
	}
	if _, err = h.s.kv.Put(h.ctx(), h.s.fleetTargetAliasKey(target.Aliases[0]), "another-target"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.ListFleetTargets(h.ctx(), ""); err == nil {
		t.Fatal("inconsistent alias accepted")
	}
}
