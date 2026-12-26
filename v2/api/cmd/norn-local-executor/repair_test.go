package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"norn/v2/api/internal/launchcheckpoint"
	"norn/v2/api/internal/launchfence"
)

func TestRepairOnceRollsBackInterruptedCandidate(t *testing.T) {
	dir := t.TempDir()
	runtime := newFakeRuntime()
	d := newDaemon(dir, runtime, newFakeRoute(t), "")
	baseline := repairRequest("29ddc7dc-7095-4ae9-9671-e679d3330389", "a", "1", "0000000000000001")
	candidate := repairRequest("fef10b9d-dbc9-4870-bb0e-cae09cd6f71c", "b", "2", "0000000000000002")
	repairDeploy(t, d, baseline)
	repairArchive(t, d, candidate)

	runtime.failing[targetFor(candidate).Worker] = true
	runtime.failingRemove[targetFor(candidate).Endpoint] = true
	if state, err := d.deploy(t.Context(), candidate); err != nil || state.Pending != targetFor(candidate) {
		t.Fatalf("interrupted deploy state=%+v err=%v", state, err)
	}
	delete(runtime.failingRemove, targetFor(candidate).Endpoint)
	starts := runtime.starts
	if err := d.repairOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := launchcheckpoint.Read(dir, checkpointApp)
	if err != nil || state.Active != targetFor(baseline) || state.Pending != (launchcheckpoint.Target{}) || state.Retiring != (launchcheckpoint.Target{}) || state.Stage != "rolled-back" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if runtime.starts != starts {
		t.Fatalf("repair started a target: before=%d after=%d", starts, runtime.starts)
	}
}

func TestRepairOnceFinishesRetirementWithoutDeploying(t *testing.T) {
	dir := t.TempDir()
	runtime := newFakeRuntime()
	d := newDaemon(dir, runtime, newFakeRoute(t), "")
	baseline := repairRequest("29ddc7dc-7095-4ae9-9671-e679d3330389", "a", "1", "0000000000000001")
	candidate := repairRequest("fef10b9d-dbc9-4870-bb0e-cae09cd6f71c", "b", "2", "0000000000000002")
	repairDeploy(t, d, baseline)
	repairArchive(t, d, candidate)
	runtime.failingRemove[targetFor(baseline).Worker] = true
	if _, err := d.deploy(t.Context(), candidate); err == nil {
		t.Fatal("deploy with interrupted retirement unexpectedly succeeded")
	}
	delete(runtime.failingRemove, targetFor(baseline).Worker)
	starts := runtime.starts
	if err := d.repairOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	state, err := launchcheckpoint.Read(dir, checkpointApp)
	if err != nil || state.Active != targetFor(candidate) || state.Pending != (launchcheckpoint.Target{}) || state.Retiring != (launchcheckpoint.Target{}) || state.Stage != "verified" {
		t.Fatalf("state=%+v err=%v", state, err)
	}
	if runtime.starts != starts {
		t.Fatalf("repair started a target: before=%d after=%d", starts, runtime.starts)
	}
}

func TestRepairOnceNoWorkAndBusyAreNoOps(t *testing.T) {
	d := newDaemon(t.TempDir(), newFakeRuntime(), newFakeRoute(t), "")
	d.mu.Lock()
	if err := d.repairOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.mu.Unlock()
	if err := d.repairOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestRepairOnceRejectsMalformedOrUnownedTargetsBeforeRemoval(t *testing.T) {
	for _, test := range []struct {
		name    string
		mutate  func(*launchcheckpoint.State) error
		unowned bool
	}{
		{name: "malformed role", mutate: func(state *launchcheckpoint.State) error {
			state.Pending.Worker = "other-0000000000000002-w"
			return nil
		}},
		{name: "unowned", unowned: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			runtime := newFakeRuntime()
			d := newDaemon(dir, runtime, newFakeRoute(t), "")
			baseline := repairRequest("29ddc7dc-7095-4ae9-9671-e679d3330389", "a", "1", "0000000000000001")
			candidate := repairRequest("fef10b9d-dbc9-4870-bb0e-cae09cd6f71c", "b", "2", "0000000000000002")
			repairDeploy(t, d, baseline)
			repairArchive(t, d, candidate)
			runtime.failing[targetFor(candidate).Worker] = true
			runtime.failingRemove[targetFor(candidate).Endpoint] = true
			if state, err := d.deploy(t.Context(), candidate); err != nil || state.Pending != targetFor(candidate) {
				t.Fatalf("interrupted deploy state=%+v err=%v", state, err)
			}
			if test.mutate != nil {
				if err := launchcheckpoint.Update(t.Context(), dir, checkpointApp, test.mutate); err != nil {
					t.Fatal(err)
				}
			}
			if test.unowned {
				if err := launchfence.Init(dir); err != nil {
					t.Fatal(err)
				}
				if err := launchfence.Set(t.Context(), dir, targetFor(candidate).Worker); err != nil {
					t.Fatal(err)
				}
				d.runner.Authorize = func(context.Context, launchcheckpoint.Target) error { return nil }
			}
			before := len(runtime.live)
			if err := d.repairOnce(t.Context()); err == nil {
				t.Fatal("unsafe repair unexpectedly succeeded")
			}
			if len(runtime.live) != before {
				t.Fatalf("repair removed an unsafe target: before=%d after=%d", before, len(runtime.live))
			}
		})
	}
}

func repairRequest(operation, revisionDigit, digestDigit, attempt string) runRequest {
	return runRequest{OperationID: operation, Revision: strings.Repeat(revisionDigit, 40), Artifact: "sha256:" + strings.Repeat(digestDigit, 64), Attempt: attempt}
}

func repairDeploy(t *testing.T, d *daemon, input runRequest) {
	t.Helper()
	repairArchive(t, d, input)
	if _, err := d.deploy(t.Context(), input); err != nil {
		t.Fatal(err)
	}
}

func repairArchive(t *testing.T, d *daemon, input runRequest) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(d.dir, input.Revision+".tar"), []byte("trusted"), 0o600); err != nil {
		t.Fatal(err)
	}
}
