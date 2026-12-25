package launchhealth

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"norn/v2/api/internal/launchcheckpoint"
)

var testNow = time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)

func TestAssessClassifiesCheckpointStages(t *testing.T) {
	tests := []struct {
		stage  string
		status string
		next   string
	}{
		{"starting", "starting", "Wait for the isolated-fixture checkpoint to advance."},
		{"verifying", "verifying", "Wait for the isolated-fixture checkpoint to advance."},
		{"promoting", "promoting", "Wait for the isolated-fixture checkpoint to advance."},
		{"attention", "rollback-failed", "Inspect the retained fixture bindings, then retry isolated recovery."},
		{"interrupted", "interrupted", "Recover the interrupted isolated-fixture attempt before retrying."},
		{"verified", "verified", "Re-probe the isolated fixture; this observation does not establish shared deployment health."},
		{"rolled-back", "rolled-back", "Review the isolated-fixture result before another rehearsal."},
		{"blocked", "blocked", "Establish a verified isolated-fixture baseline before retrying."},
	}
	for _, test := range tests {
		t.Run(test.stage, func(t *testing.T) {
			got := Assess(stateFor(test.stage), testNow)
			if got != (Report{Status: test.status, Next: test.next}) {
				t.Fatalf("Assess() = %#v", got)
			}
		})
	}
}

func TestAssessAbsentAndStalled(t *testing.T) {
	if got := Assess(launchcheckpoint.State{}, time.Time{}); got.Status != "absent" {
		t.Fatalf("zero state = %#v", got)
	}
	for _, stage := range []string{"starting", "verifying", "promoting"} {
		t.Run(stage, func(t *testing.T) {
			state := stateFor(stage)
			state.UpdatedAt = testNow.Add(-2*time.Minute + time.Nanosecond)
			if got := Assess(state, testNow); got.Status != stage {
				t.Fatalf("fresh state = %#v", got)
			}
			state.UpdatedAt = testNow.Add(-2 * time.Minute)
			if got := Assess(state, testNow); got.Status != "stalled" {
				t.Fatalf("two-minute state = %#v", got)
			}
		})
	}
}

func TestAssessRejectsInvalidStateAndBindings(t *testing.T) {
	tests := []struct {
		name   string
		change func(*launchcheckpoint.State)
	}{
		{"missing timestamp", func(state *launchcheckpoint.State) { state.UpdatedAt = time.Time{} }},
		{"future timestamp", func(state *launchcheckpoint.State) { state.UpdatedAt = testNow.Add(time.Nanosecond) }},
		{"unknown stage", func(state *launchcheckpoint.State) { state.Stage = "private-stage" }},
		{"missing pending", func(state *launchcheckpoint.State) { state.Pending = launchcheckpoint.Target{} }},
		{"missing operation", func(state *launchcheckpoint.State) { state.Pending.OperationID = "" }},
		{"unsafe operation", func(state *launchcheckpoint.State) { state.Pending.OperationID = " secret " }},
		{"bad revision", func(state *launchcheckpoint.State) { state.Pending.Revision = "private-revision" }},
		{"bad digest", func(state *launchcheckpoint.State) { state.Pending.Digest = "private-digest" }},
		{"missing role", func(state *launchcheckpoint.State) {
			state.Pending.Endpoint = ""
			state.Pending.Worker = ""
			state.Pending.Port = 0
		}},
		{"bad endpoint port", func(state *launchcheckpoint.State) { state.Pending.Port = 19999 }},
		{"worker port", func(state *launchcheckpoint.State) {
			state.Pending.Endpoint = ""
			state.Pending.Port = 20000
		}},
		{"duplicate role binding", func(state *launchcheckpoint.State) { state.Pending.Worker = state.Pending.Endpoint }},
		{"same operation", func(state *launchcheckpoint.State) { state.Pending.OperationID = state.Active.OperationID }},
		{"role shape changed", func(state *launchcheckpoint.State) { state.Pending.Worker = "" }},
		{"endpoint collision", func(state *launchcheckpoint.State) { state.Pending.Endpoint = state.Active.Endpoint }},
		{"cross-role collision", func(state *launchcheckpoint.State) { state.Pending.Worker = state.Active.Endpoint }},
		{"port collision", func(state *launchcheckpoint.State) { state.Pending.Port = state.Active.Port }},
		{"terminal pending", func(state *launchcheckpoint.State) { state.Stage = "verified" }},
		{"blocked active", func(state *launchcheckpoint.State) {
			state.Stage = "blocked"
			state.Pending = launchcheckpoint.Target{}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := stateFor("starting")
			state.Active = target("active", "a", 24000)
			test.change(&state)
			got := Assess(state, testNow)
			if got.Status != "invalid" {
				t.Fatalf("Assess() = %#v", got)
			}
		})
	}
}

func TestAssessDoesNotExportReasonOrBindings(t *testing.T) {
	state := stateFor("attention")
	state.Reason = "secret source and runtime failure detail"
	raw, err := json.Marshal(Assess(state, testNow))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"status":"rollback-failed","next":"Inspect the retained fixture bindings, then retry isolated recovery."}` {
		t.Fatalf("unexpected JSON: %s", raw)
	}
	for _, private := range []string{state.Reason, state.Pending.OperationID, state.Pending.Revision, state.Pending.Digest, state.Pending.Endpoint, state.Pending.Worker} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("report leaked checkpoint data %q: %s", private, raw)
		}
	}
}

func stateFor(stage string) launchcheckpoint.State {
	state := launchcheckpoint.State{Stage: stage, UpdatedAt: testNow.Add(-time.Minute)}
	switch stage {
	case "starting", "verifying", "promoting", "attention", "interrupted":
		state.Pending = target("pending", "b", 25000)
	case "verified", "rolled-back":
		state.Active = target("active", "a", 24000)
	}
	return state
}

func target(operation, digit string, port int) launchcheckpoint.Target {
	return launchcheckpoint.Target{
		OperationID: operation,
		Revision:    strings.Repeat(digit, 40),
		Digest:      "sha256:" + strings.Repeat(digit, 64),
		Endpoint:    operation + "-endpoint",
		Worker:      operation + "-worker",
		Port:        port,
	}
}
