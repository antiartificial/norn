package launchexec

import (
	cp "norn/v2/api/internal/launchcheckpoint"
	"testing"
)

func TestDrillRestartDuringRollbackThenLostReply(t *testing.T) {
	for _, stage := range []string{"starting", "verifying", "promoting"} {
		t.Run(stage, func(t *testing.T) {
			r, f, a := interruptionRunner(t)
			b := interruptionTarget("b", 24002)
			stageInterruptedCandidate(t, r, f, a, b, stage, stage == "promoting")
			restart := func() Runner { return Runner{Dir: r.Dir, App: r.App, Runtime: f, Route: f, RetirePrevious: true} }
			f.failRemove[b.Worker] = true
			if restart().Recover(t.Context()) == nil {
				t.Fatal("ignored cleanup outage")
			}
			assertInterruptionCheckpoint(t, r, "attention", a, b)
			starts := f.starts
			if restart().Run(t.Context(), b, "") == nil || f.starts != starts {
				t.Fatal("duplicate bypassed hold")
			}
			delete(f.failRemove, b.Worker)
			_ = restart().Recover(t.Context())
			assertInterruptionCheckpoint(t, r, "rolled-back", a, cp.Target{})
			assertInterruptionActors(t, f, a, false)
			b.OperationID = "explicit-retry"
			if err := restart().Run(t.Context(), b, ""); err != nil {
				t.Fatal(err)
			}
			events, err := Events(r.Dir, r.App)
			if err != nil {
				t.Fatal(err)
			}
			if err := restart().Run(t.Context(), b, ""); err != nil {
				t.Fatal(err)
			}
			after, err := Events(r.Dir, r.App)
			if err != nil || len(after) != len(events) || f.starts != starts+2 || len(f.live) != 2 || f.routeRevision != b.Revision {
				t.Fatalf("duplicate execution: %v %+v", err, f)
			}
		})
	}
}
