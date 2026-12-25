package launchexec

import (
	"context"
	"errors"
	"strings"
	"testing"

	cp "norn/v2/api/internal/launchcheckpoint"
)

type interruptionActor struct {
	revision string
	role     string
}

type interruptionActors struct {
	live          map[string]interruptionActor
	failProbe     map[string]bool
	failRemove    map[string]bool
	failPromotion map[string]bool
	routeRevision string
	routePort     int
	starts        int
	promotions    int
}

func newInterruptionActors() *interruptionActors {
	return &interruptionActors{
		live:          make(map[string]interruptionActor),
		failProbe:     make(map[string]bool),
		failRemove:    make(map[string]bool),
		failPromotion: make(map[string]bool),
	}
}

func (f *interruptionActors) Start(_ context.Context, name, revision, role, _ string, _ int) error {
	f.starts++
	f.live[name] = interruptionActor{revision: revision, role: role}
	return nil
}

func (f *interruptionActors) ProbeWorker(_ context.Context, name string) (string, error) {
	actor, ok := f.live[name]
	if !ok || actor.role != "worker" || f.failProbe[name] {
		return "", errors.New("worker unavailable")
	}
	return actor.revision, nil
}

func (f *interruptionActors) Remove(_ context.Context, name string) error {
	if f.failRemove[name] {
		return errors.New("remove failed")
	}
	delete(f.live, name)
	return nil
}

func (f *interruptionActors) Promote(_ context.Context, port int, revision string) error {
	f.promotions++
	if f.failPromotion[revision] {
		return errors.New("promotion failed")
	}
	f.routePort = port
	f.routeRevision = revision
	return nil
}

func interruptionTarget(seed string, port int) cp.Target {
	return cp.Target{
		OperationID: "op-" + seed,
		Revision:    strings.Repeat(seed, 40),
		Digest:      "sha256:" + strings.Repeat(seed, 64),
		Endpoint:    "endpoint-" + seed,
		Worker:      "worker-" + seed,
		Port:        port,
	}
}

func interruptionRunner(t *testing.T) (Runner, *interruptionActors, cp.Target) {
	t.Helper()
	actors := newInterruptionActors()
	runner := Runner{Dir: t.TempDir(), App: "orders", Runtime: actors, Route: actors}
	baseline := interruptionTarget("a", 24001)
	if err := runner.Run(t.Context(), baseline, ""); err != nil {
		t.Fatal(err)
	}
	assertInterruptionActors(t, actors, baseline, true)
	return runner, actors, baseline
}

func stageInterruptedCandidate(t *testing.T, runner Runner, actors *interruptionActors, baseline, candidate cp.Target, stage string, promote bool) {
	t.Helper()
	if err := actors.Start(t.Context(), candidate.Endpoint, candidate.Revision, "endpoint", "", candidate.Port); err != nil {
		t.Fatal(err)
	}
	if err := actors.Start(t.Context(), candidate.Worker, candidate.Revision, "worker", "", 0); err != nil {
		t.Fatal(err)
	}
	if promote {
		if err := actors.Promote(t.Context(), candidate.Port, candidate.Revision); err != nil {
			t.Fatal(err)
		}
	}
	if err := runner.transition(t.Context(), baseline, candidate, baseline, candidate, stage, "", 0); err != nil {
		t.Fatal(err)
	}
}

func assertInterruptionCheckpoint(t *testing.T, runner Runner, stage string, active, pending cp.Target) {
	t.Helper()
	state, err := cp.Read(runner.Dir, runner.App)
	if err != nil {
		t.Fatal(err)
	}
	if state.Stage != stage || state.Active != active || state.Pending != pending {
		t.Fatalf("unexpected checkpoint: %+v", state)
	}
}

func assertInterruptionActors(t *testing.T, actors *interruptionActors, active cp.Target, candidatesPresent bool) {
	t.Helper()
	if actors.routeRevision != active.Revision || actors.routePort != active.Port {
		t.Fatalf("route = (%d, %s), want (%d, %s)", actors.routePort, actors.routeRevision, active.Port, active.Revision)
	}
	worker, ok := actors.live[active.Worker]
	if !ok || worker.role != "worker" || worker.revision != active.Revision {
		t.Fatalf("active worker = %+v, present = %v", worker, ok)
	}
	if candidatesPresent {
		return
	}
	for name, actor := range actors.live {
		if name != active.Endpoint && name != active.Worker {
			t.Fatalf("candidate actor %q remains live: %+v", name, actor)
		}
	}
}

func assertInterruptionEvent(t *testing.T, runner Runner, stage, reason, operation string, attempts int) {
	t.Helper()
	events, err := Events(runner.Dir, runner.App)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) == 0 {
		t.Fatal("missing event evidence")
	}
	latest := events[0]
	if latest.Stage != stage || latest.ReasonCode != reason || latest.Operation != operation || latest.RecoveryAttempts != attempts {
		t.Fatalf("unexpected latest event: %+v", latest)
	}
}

func TestInterruptedPromotionRecoversAfterRunnerRestart(t *testing.T) {
	runner, actors, baseline := interruptionRunner(t)
	candidate := interruptionTarget("b", 24002)
	stageInterruptedCandidate(t, runner, actors, baseline, candidate, "promoting", true)

	restarted := Runner{Dir: runner.Dir, App: runner.App, Runtime: actors, Route: actors}
	if err := restarted.Recover(t.Context()); err == nil {
		t.Fatal("interrupted promotion reported success")
	}

	assertInterruptionCheckpoint(t, restarted, "rolled-back", baseline, cp.Target{})
	assertInterruptionActors(t, actors, baseline, false)
	assertInterruptionEvent(t, restarted, "rolled-back", "interrupted_attempt", candidate.OperationID, 1)
}

func TestCandidateCleanupFailureRetainsPendingUntilRetry(t *testing.T) {
	runner, actors, baseline := interruptionRunner(t)
	candidate := interruptionTarget("b", 24002)
	stageInterruptedCandidate(t, runner, actors, baseline, candidate, "promoting", true)
	actors.failRemove[candidate.Endpoint] = true

	if err := runner.Recover(t.Context()); err == nil {
		t.Fatal("cleanup failure reported success")
	}
	assertInterruptionCheckpoint(t, runner, "attention", baseline, candidate)
	assertInterruptionActors(t, actors, baseline, true)
	if _, ok := actors.live[candidate.Endpoint]; !ok {
		t.Fatal("failed candidate cleanup did not retain endpoint")
	}
	if _, ok := actors.live[candidate.Worker]; !ok {
		t.Fatal("failed candidate cleanup did not retain worker")
	}
	assertInterruptionEvent(t, runner, "attention", "candidate_cleanup_failed", candidate.OperationID, 1)

	delete(actors.failRemove, candidate.Endpoint)
	if err := runner.Recover(t.Context()); err == nil {
		t.Fatal("recovered interrupted attempt omitted its terminal result")
	}
	assertInterruptionCheckpoint(t, runner, "rolled-back", baseline, cp.Target{})
	assertInterruptionActors(t, actors, baseline, false)
	assertInterruptionEvent(t, runner, "rolled-back", "interrupted_attempt", candidate.OperationID, 2)
}

func TestRollbackFailurePreservesCandidateForRecovery(t *testing.T) {
	runner, actors, baseline := interruptionRunner(t)
	candidate := interruptionTarget("b", 24002)
	stageInterruptedCandidate(t, runner, actors, baseline, candidate, "promoting", true)
	actors.failPromotion[baseline.Revision] = true

	if err := runner.Recover(t.Context()); err == nil {
		t.Fatal("rollback failure reported success")
	}
	assertInterruptionCheckpoint(t, runner, "attention", baseline, candidate)
	if actors.routeRevision != candidate.Revision || actors.routePort != candidate.Port {
		t.Fatalf("failed rollback changed route: (%d, %s)", actors.routePort, actors.routeRevision)
	}
	if worker := actors.live[baseline.Worker]; worker.revision != baseline.Revision || worker.role != "worker" {
		t.Fatalf("baseline worker was not retained: %+v", worker)
	}
	if _, ok := actors.live[candidate.Worker]; !ok {
		t.Fatal("candidate worker was removed before rollback verification")
	}
	assertInterruptionEvent(t, runner, "attention", "rollback_verification_failed", candidate.OperationID, 1)

	delete(actors.failPromotion, baseline.Revision)
	if err := runner.Recover(t.Context()); err == nil {
		t.Fatal("recovered interrupted attempt omitted its terminal result")
	}
	assertInterruptionCheckpoint(t, runner, "rolled-back", baseline, cp.Target{})
	assertInterruptionActors(t, actors, baseline, false)
	assertInterruptionEvent(t, runner, "rolled-back", "interrupted_attempt", candidate.OperationID, 2)
}

func TestMissingBaselineBlocksAndCleansFailedFirstCandidate(t *testing.T) {
	actors := newInterruptionActors()
	runner := Runner{Dir: t.TempDir(), App: "orders", Runtime: actors, Route: actors}
	candidate := interruptionTarget("a", 24001)
	actors.failProbe[candidate.Worker] = true

	if err := runner.Run(t.Context(), candidate, ""); err == nil {
		t.Fatal("failed first candidate reported success")
	}
	assertInterruptionCheckpoint(t, runner, "blocked", cp.Target{}, cp.Target{})
	if actors.routeRevision != "" || actors.routePort != 0 || len(actors.live) != 0 {
		t.Fatalf("missing-baseline rollback left actors: route=(%d, %s) live=%+v", actors.routePort, actors.routeRevision, actors.live)
	}
	assertInterruptionEvent(t, runner, "blocked", "worker_canary_failed", candidate.OperationID, 1)

	if err := runner.Recover(t.Context()); err == nil {
		t.Fatal("recovery accepted a missing baseline")
	}
	assertInterruptionCheckpoint(t, runner, "blocked", cp.Target{}, cp.Target{})
}

func TestStalePendingStartingCheckpointRollsBackWithoutCandidateActors(t *testing.T) {
	runner, actors, baseline := interruptionRunner(t)
	candidate := interruptionTarget("b", 24002)
	if err := runner.transition(t.Context(), baseline, candidate, baseline, candidate, "starting", "", 0); err != nil {
		t.Fatal(err)
	}

	restarted := Runner{Dir: runner.Dir, App: runner.App, Runtime: actors, Route: actors}
	if err := restarted.Recover(t.Context()); err == nil {
		t.Fatal("stale pending attempt reported success")
	}
	assertInterruptionCheckpoint(t, restarted, "rolled-back", baseline, cp.Target{})
	assertInterruptionActors(t, actors, baseline, false)
	assertInterruptionEvent(t, restarted, "rolled-back", "interrupted_attempt", candidate.OperationID, 1)
}

func TestDuplicateSubmitAfterLostResponseDoesNotRestartActors(t *testing.T) {
	runner, actors, _ := interruptionRunner(t)
	candidate := interruptionTarget("b", 24002)
	if err := runner.Run(t.Context(), candidate, ""); err != nil {
		t.Fatal(err)
	}
	starts := actors.starts
	events, err := Events(runner.Dir, runner.App)
	if err != nil {
		t.Fatal(err)
	}

	restarted := Runner{Dir: runner.Dir, App: runner.App, Runtime: actors, Route: actors}
	if err := restarted.Run(t.Context(), candidate, ""); err != nil {
		t.Fatal(err)
	}
	if actors.starts != starts {
		t.Fatalf("duplicate submit started actors: got %d starts, want %d", actors.starts, starts)
	}
	assertInterruptionCheckpoint(t, restarted, "verified", candidate, cp.Target{})
	assertInterruptionActors(t, actors, candidate, true)
	after, err := Events(restarted.Dir, restarted.App)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(events) {
		t.Fatalf("duplicate submit appended evidence: got %d events, want %d", len(after), len(events))
	}
	assertInterruptionEvent(t, restarted, "verified", "", candidate.OperationID, 0)
}

func TestCandidateCannotReuseActorAcrossRoles(t *testing.T) {
	runner, actors, baseline := interruptionRunner(t)

	for _, candidate := range []cp.Target{
		func() cp.Target {
			candidate := interruptionTarget("b", 24002)
			candidate.Worker = baseline.Endpoint
			return candidate
		}(),
		func() cp.Target {
			candidate := interruptionTarget("b", 24002)
			candidate.Endpoint = baseline.Worker
			return candidate
		}(),
		func() cp.Target {
			candidate := interruptionTarget("b", 24002)
			candidate.Worker = candidate.Endpoint
			return candidate
		}(),
	} {
		starts := actors.starts
		if err := runner.Run(t.Context(), candidate, ""); err == nil {
			t.Fatal("candidate with duplicate role actor was accepted")
		}
		if actors.starts != starts {
			t.Fatal("rejected candidate started an actor")
		}
		assertInterruptionCheckpoint(t, runner, "verified", baseline, cp.Target{})
		assertInterruptionActors(t, actors, baseline, false)
	}
}

func TestRetirementResumesAfterFirstRoleWasRemoved(t *testing.T) {
	runner, actors, baseline := interruptionRunner(t)
	runner.RetirePrevious = true
	candidate := interruptionTarget("b", 24002)
	actors.failRemove[baseline.Endpoint] = true

	if err := runner.Run(t.Context(), candidate, ""); err == nil {
		t.Fatal("interrupted retirement reported success")
	}
	if _, ok := actors.live[baseline.Worker]; ok {
		t.Fatal("first retired role remains live")
	}
	if _, ok := actors.live[baseline.Endpoint]; !ok {
		t.Fatal("failed retired role was lost")
	}

	delete(actors.failRemove, baseline.Endpoint)
	restarted := Runner{Dir: runner.Dir, App: runner.App, Runtime: actors, Route: actors, RetirePrevious: true}
	if err := restarted.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertInterruptionCheckpoint(t, restarted, "verified", candidate, cp.Target{})
	assertInterruptionActors(t, actors, candidate, false)
}
