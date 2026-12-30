package launchexec

import (
	"testing"

	"norn/v2/api/internal/labtopology"
	cp "norn/v2/api/internal/launchcheckpoint"
)

// These are synthetic continuity observations at phase boundaries, not a real
// scheduler, endpoint request, or background job execution.
func TestQualifiedRecoveryDuringScale(t *testing.T) {
	for _, stage := range []string{"starting", "verifying", "promoting"} {
		t.Run(stage, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			pool, err := labtopology.New([]labtopology.Node{
				{ID: "a", Domain: "east", Capacity: 4, Ready: true},
				{ID: "b", Domain: "west", Capacity: 4, Ready: true},
			}, 7, 1)
			must(err)
			r, actors, baseline := interruptionRunner(t)
			candidate := interruptionTarget("b", 24002)
			observe := func(active cp.Target, count int) {
				t.Helper()
				must(pool.CheckContinuity())
				if len(pool.Nodes()) != count {
					t.Fatalf("workers = %d, want %d", len(pool.Nodes()), count)
				}
				assertInterruptionActors(t, actors, active, true)
				revision, err := actors.ProbeWorker(t.Context(), active.Worker)
				must(err)
				if revision != active.Revision {
					t.Fatal("workload revision changed")
				}
				endpoint, ok := actors.live[active.Endpoint]
				if !ok || endpoint.role != "endpoint" || endpoint.revision != active.Revision {
					t.Fatal("active endpoint lost")
				}
			}
			observe(baseline, 2)
			must(pool.Add(labtopology.Node{ID: "c", Domain: "east", Capacity: 4}))
			observe(baseline, 3)
			// A failed scale-up candidate cannot displace the serving baseline.
			actors.failProbe[candidate.Worker] = true
			if r.Run(t.Context(), candidate, "") == nil {
				t.Fatal("failed canary accepted")
			}
			assertInterruptionCheckpoint(t, r, "rolled-back", baseline, cp.Target{})
			observe(baseline, 3)
			delete(actors.failProbe, candidate.Worker)
			candidate.OperationID = "interrupted-retry"
			stageInterruptedCandidate(t, r, actors, baseline, candidate, stage, stage == "promoting")
			// Recreate the runner using the same durable checkpoint after interruption.
			restarted := Runner{Dir: r.Dir, App: r.App, Runtime: actors, Route: actors, RetirePrevious: true}
			actors.failRemove[candidate.Worker] = true
			if restarted.Recover(t.Context()) == nil {
				t.Fatal("cleanup failure accepted")
			}
			assertInterruptionCheckpoint(t, restarted, "attention", baseline, candidate)
			observe(baseline, 3)
			delete(actors.failRemove, candidate.Worker)
			if restarted.Recover(t.Context()) == nil {
				t.Fatal("interrupted attempt lost its failure result")
			}
			assertInterruptionCheckpoint(t, restarted, "rolled-back", baseline, cp.Target{})
			assertInterruptionEvent(t, restarted, "rolled-back", "interrupted_attempt", candidate.OperationID, 2)
			assertInterruptionActors(t, actors, baseline, false)
			observe(baseline, 3)
			must(pool.SetReady("c", true))
			must(pool.Drain("a"))
			observe(baseline, 3)
			must(pool.Remove("a"))
			observe(baseline, 2)
			candidate.OperationID = "qualified-retry"
			must(restarted.Run(t.Context(), candidate, ""))
			assertInterruptionCheckpoint(t, restarted, "verified", candidate, cp.Target{})
			assertInterruptionActors(t, actors, candidate, false)
			observe(candidate, 2)
		})
	}
}

func TestQualifiedRecoveryRequiresExecutedEffects(t *testing.T) {
	for _, conclusion := range []string{"skipped", "cancelled", "failure", "success-with-skipped-effects", "success"} {
		t.Run(conclusion, func(t *testing.T) {
			r, actors, baseline := interruptionRunner(t)
			candidate := interruptionTarget("b", 24002)
			stageInterruptedCandidate(t, r, actors, baseline, candidate, "promoting", true)
			starts, promotions := actors.starts, actors.promotions
			// A job conclusion is metadata; only executing recovery changes evidence.
			if conclusion == "success" {
				if r.Recover(t.Context()) == nil {
					t.Fatal("interrupted attempt reported success")
				}
			}
			state, err := cp.Read(r.Dir, r.App)
			if err != nil {
				t.Fatal(err)
			}
			qualified := state.Stage == "rolled-back" && state.Pending == (cp.Target{}) &&
				actors.routeRevision == baseline.Revision && len(actors.live) == 2
			if qualified != (conclusion == "success") {
				t.Fatalf("%s: recovery qualified=%v", conclusion, qualified)
			}
			if conclusion != "success" {
				assertInterruptionCheckpoint(t, r, "promoting", baseline, candidate)
				if actors.starts != starts || actors.promotions != promotions {
					t.Fatal("unexecuted job changed runtime")
				}
			} else {
				assertInterruptionEvent(t, r, "rolled-back", "interrupted_attempt", candidate.OperationID, 1)
				assertInterruptionActors(t, actors, baseline, false)
			}
		})
	}
}
