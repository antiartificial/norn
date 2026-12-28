package launchexec

import (
	cp "norn/v2/api/internal/launchcheckpoint"
	"testing"
)

func TestQualificationCanaryToRetry(t *testing.T) { qualifyCanaryToRetry(t) }

func qualifyCanaryToRetry(t *testing.T) {
	r, f, a := interruptionRunner(t)
	r.RetirePrevious = true
	b := interruptionTarget("b", 24002)
	f.failProbe[b.Worker] = true
	if r.Run(t.Context(), b, "canary") == nil {
		t.Fatal("bad worker promoted")
	}
	assertInterruptionCheckpoint(t, r, "rolled-back", a, cp.Target{})
	assertInterruptionActors(t, f, a, false)
	delete(f.failProbe, b.Worker)
	b.OperationID = "retry-b"
	if err := r.Run(t.Context(), b, ""); err != nil {
		t.Fatal(err)
	}
	assertInterruptionCheckpoint(t, r, "verified", b, cp.Target{})
	if f.routeRevision != b.Revision || f.routePort != b.Port || len(f.live) != 2 || f.live[b.Worker].revision != b.Revision || f.live[b.Endpoint].revision != b.Revision {
		t.Fatalf("cutover incomplete: %+v", f)
	}
	events, err := Events(r.Dir, r.App)
	if err != nil {
		t.Fatal(err)
	}
	var terminals []string
	for _, e := range events {
		if e.Stage == "verified" || e.Stage == "rolled-back" {
			terminals = append(terminals, e.Operation+"/"+e.Stage)
			t.Log(e.Operation, e.Stage, e.ReasonCode)
		}
	}
	if len(terminals) < 3 || terminals[0] != "retry-b/verified" || terminals[len(terminals)-1] != "op-a/verified" {
		t.Fatal(terminals)
	}
	count := 0
	for _, s := range terminals {
		if s == "op-b/rolled-back" {
			count++
		}
	}
	if count != 1 {
		t.Fatal(terminals)
	}
}
