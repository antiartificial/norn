package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"norn/v2/api/fleet/operator"
)

func TestLifecyclePlanSelectionIsSignedDurableAndConcurrent(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("plan-selection")
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "selection", Action: operator.Install, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make([]error, 2)
	runs := []uint64{100, 101}
	for i := range runs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _, results[i] = h.s.SelectLifecyclePlanRun(context.Background(), op.ID, runs[i], "operator")
		}(i)
	}
	wg.Wait()
	success := 0
	for _, result := range results {
		if result == nil {
			success++
		} else if !errors.Is(result, ErrLifecycleIntentConflict) {
			t.Fatalf("unexpected result: %v", result)
		}
	}
	if success != 1 {
		t.Fatalf("selection race: %v", results)
	}
	selection, err := h.s.ReadLifecyclePlanSelection(h.ctx(), op.ID)
	if err != nil || selection.TargetID != target || selection.AuthorizesApply {
		t.Fatalf("read selection: %+v %v", selection, err)
	}
	key := h.s.lifecyclePlanSelectionKey(op.ID)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil {
		t.Fatal(err)
	}
	var proof lifecyclePlanSelectionProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.PlanRunID++
	bad, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), key, string(bad)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecyclePlanSelection(h.ctx(), op.ID); err == nil {
		t.Fatal("forged selection accepted")
	}
}
