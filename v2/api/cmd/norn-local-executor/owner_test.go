package main

import (
	"context"
	cp "norn/v2/api/internal/launchcheckpoint"
	"norn/v2/api/internal/launchfence"
	"testing"
)

func TestInterruptedHandoffAcceptsOnlyCheckpointOwners(t *testing.T) {
	dir := t.TempDir()
	if err := launchfence.Init(dir); err != nil {
		t.Fatal(err)
	}
	d := newDaemon(dir, newFakeRuntime(), newFakeRoute(t), "")
	d.runner.Authorize = func(context.Context, cp.Target) error { return nil }
	old := namespace + "-0123456789abcdef-w"
	current := namespace + "-1123456789abcdef-w"
	s := cp.State{Active: cp.Target{Worker: current}, Retiring: cp.Target{Worker: old}, Stage: "verified"}
	for _, owner := range []string{"", namespace + "-2123456789abcdef-w", old, current} {
		if err := launchfence.Set(t.Context(), dir, owner); err != nil {
			t.Fatal(err)
		}
		if d.canRepairOwner(s) != (owner == old || owner == current) {
			t.Fatalf("unexpected owner acceptance %q", owner)
		}
		if d.ownsWork(s) != (owner == current) {
			t.Fatal("previous owner reported as active")
		}
	}
}
