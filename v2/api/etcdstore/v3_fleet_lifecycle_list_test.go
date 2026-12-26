package etcdstore

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"norn/v2/api/fleet/operator"
)

func TestLifecycleDirectoryPaginatesSignedRequestsAndRejectsTampering(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("lifecycle-directory")
	req := LifecycleIntentRequest{TargetID: target, Actor: "operator", Action: operator.Refresh, SourceCommit: strings.Repeat("a", 40)}
	ids := map[string]bool{}
	for i := 0; i < 52; i++ {
		req.IdempotencyKey = fmt.Sprintf("directory-%d", i)
		op, _, err := signedLifecycle(h, h.ctx(), req)
		if err != nil {
			t.Fatal(err)
		}
		ids[op.ID] = true
	}
	first, next, err := h.s.ListFleetLifecycleIntents(h.ctx(), "")
	if err != nil || len(first) != 50 || next != first[49].ID {
		t.Fatalf("first page %d %q %v", len(first), next, err)
	}
	req.IdempotencyKey = "concurrent-new"
	if _, _, err = signedLifecycle(h, h.ctx(), req); err != nil {
		t.Fatal(err)
	}
	second, end, err := h.s.ListFleetLifecycleIntents(h.ctx(), next)
	if err != nil || len(second) != 2 || end != "" {
		t.Fatalf("second page %d %q %v", len(second), end, err)
	}
	for _, entry := range append(first, second...) {
		if !ids[entry.ID] {
			t.Fatalf("missing or duplicate %s", entry.ID)
		}
		delete(ids, entry.ID)
	}
	if len(ids) != 0 {
		t.Fatal("lost older entries")
	}
	if _, _, err = h.s.ListFleetLifecycleIntents(h.ctx(), "invalid"); err == nil {
		t.Fatal("invalid cursor accepted")
	}
	op, err := h.s.GetFleetLifecycleIntent(h.ctx(), first[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	// Moving the mutable operation and index together must not change signed acceptance time.
	shifted := op
	shifted.CreatedAt = shifted.CreatedAt.Add(time.Hour)
	shiftedRaw, _ := json.Marshal(shifted)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleIntentKey(op.ID), string(shiftedRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.GetFleetLifecycleIntent(h.ctx(), op.ID); err == nil {
		t.Fatal("tampered acceptance time accepted")
	}
	op.Action = operator.Teardown
	raw, _ := json.Marshal(op)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleIntentKey(op.ID), string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.ListFleetLifecycleIntents(h.ctx(), ""); err == nil {
		t.Fatal("tampered directory entry accepted")
	}
}
