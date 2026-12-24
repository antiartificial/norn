package launchrecovery

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"norn/v2/api/internal/launchcontract"
)

const (
	candidateRevision = "0123456789abcdef0123456789abcdef01234567"
	previousRevision  = "abcdef0123456789abcdef0123456789abcdef01"
)

var decisionTime = time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)

func recoveryPlan() launchcontract.Plan {
	return launchcontract.Plan{
		Intent: launchcontract.Intent{
			Name:        "sample",
			Source:      "https://example.invalid/sample.git",
			Revision:    candidateRevision,
			Environment: "local",
			Workloads: []launchcontract.Workload{
				{Name: "web", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"},
				{Name: "jobs", Kind: "worker", Dockerfile: "Dockerfile"},
			},
		},
		SpecYAML: "name: sample\nrepo:\n  url: https://example.invalid/sample.git\n  branch: " + candidateRevision + "\n  autoDeploy: false\nbuild:\n  dockerfile: Dockerfile\nprocesses:\n  web:\n    port: 8080\n  jobs: {}\ndeploy: false\n",
	}
}

func recoveryObservations(result string, age time.Duration) []launchcontract.Observation {
	at := decisionTime.Add(-age).Format(time.RFC3339Nano)
	return []launchcontract.Observation{
		{Name: "web", Revision: candidateRevision, Signal: "route", Result: result, ObservedAt: at},
		{Name: "jobs", Revision: candidateRevision, Signal: "canary", Result: result, ObservedAt: at},
	}
}

func TestDecideVerifiedCandidate(t *testing.T) {
	got := Decide(previousRevision, recoveryPlan(), recoveryObservations("pass", time.Minute), decisionTime)
	assertDecision(t, got, "verified", candidateRevision, "verified")
}

func TestDecideRollsBackToKnownGoodRevision(t *testing.T) {
	tests := []struct {
		name string
		edit func(*launchcontract.Plan, *[]launchcontract.Observation)
		want string
	}{
		{"failed canary", func(_ *launchcontract.Plan, obs *[]launchcontract.Observation) { (*obs)[1].Result = "fail" }, "failed"},
		{"stale", func(_ *launchcontract.Plan, obs *[]launchcontract.Observation) {
			for i := range *obs {
				(*obs)[i].ObservedAt = decisionTime.Add(-5*time.Minute - time.Nanosecond).Format(time.RFC3339Nano)
			}
		}, "unknown"},
		{"wrong SHA", func(_ *launchcontract.Plan, obs *[]launchcontract.Observation) { (*obs)[0].Revision = previousRevision }, "unknown"},
		{"conflicting observations", func(_ *launchcontract.Plan, obs *[]launchcontract.Observation) {
			conflict := (*obs)[0]
			conflict.Result = "fail"
			*obs = append(*obs, conflict)
		}, "failed"},
		{"blocking plan finding", func(plan *launchcontract.Plan, _ *[]launchcontract.Observation) {
			plan.Findings = []launchcontract.Finding{{Code: "plan.blocked", Severity: "block", Message: "blocked", Action: "fix"}}
		}, "unknown"},
		{"enabled spec", func(plan *launchcontract.Plan, _ *[]launchcontract.Observation) {
			plan.SpecYAML = strings.Replace(plan.SpecYAML, "deploy: false", "deploy: true", 1)
		}, "unknown"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := recoveryPlan()
			observations := recoveryObservations("pass", 0)
			tt.edit(&plan, &observations)
			got := Decide(previousRevision, plan, observations, decisionTime)
			assertDecision(t, got, "rolled-back", previousRevision, tt.want)
		})
	}
}

func TestDecideBlocksWithoutKnownGoodRevision(t *testing.T) {
	for _, previous := range []string{"", "HEAD"} {
		t.Run(previous, func(t *testing.T) {
			got := Decide(previous, recoveryPlan(), recoveryObservations("fail", 0), decisionTime)
			assertDecision(t, got, "blocked", "", "failed")
		})
	}
}

func TestDecideRejectsNonLocalOrMismatchedSpec(t *testing.T) {
	tests := []struct {
		name string
		edit func(*launchcontract.Plan)
	}{
		{"environment", func(plan *launchcontract.Plan) { plan.Intent.Environment = "staging" }},
		{"missing spec", func(plan *launchcontract.Plan) { plan.SpecYAML = "" }},
		{"source", func(plan *launchcontract.Plan) {
			plan.SpecYAML = strings.Replace(plan.SpecYAML, plan.Intent.Source, "https://example.invalid/other.git", 1)
		}},
		{"revision", func(plan *launchcontract.Plan) {
			plan.SpecYAML = strings.Replace(plan.SpecYAML, candidateRevision, previousRevision, 1)
		}},
		{"workload", func(plan *launchcontract.Plan) {
			plan.SpecYAML = strings.Replace(plan.SpecYAML, "port: 8080", "port: 8081", 1)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := recoveryPlan()
			tt.edit(&plan)
			got := Decide(previousRevision, plan, recoveryObservations("pass", 0), decisionTime)
			assertDecision(t, got, "rolled-back", previousRevision, "unknown")
			assertFinding(t, got.Verification, "recovery.plan.local_spec")
		})
	}
}

func TestDecideIsDeterministicAndDoesNotMutateInputs(t *testing.T) {
	plan := recoveryPlan()
	observations := recoveryObservations("pass", 0)
	beforePlan := plan
	beforePlan.Intent.Workloads = slices.Clone(plan.Intent.Workloads)
	beforeObservations := slices.Clone(observations)
	first := Decide(previousRevision, plan, observations, decisionTime)
	slices.Reverse(observations)
	second := Decide(previousRevision, plan, observations, decisionTime)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("observation order changed decision:\n%+v\n%+v", first, second)
	}
	slices.Reverse(observations)
	if !reflect.DeepEqual(plan, beforePlan) || !reflect.DeepEqual(observations, beforeObservations) {
		t.Fatal("Decide mutated its inputs")
	}
}

func assertDecision(t *testing.T, got Decision, status, activeRevision, verificationStatus string) {
	t.Helper()
	if got.Status != status || got.ActiveRevision != activeRevision || got.Verification.Status != verificationStatus {
		t.Fatalf("unexpected decision: %+v", got)
	}
	if got.Verification.Findings == nil || len(got.Events) == 0 {
		t.Fatalf("decision lists must be nonnil and events nonempty: %+v", got)
	}
	for _, event := range got.Events {
		if !strings.Contains(event, "local simulation") {
			t.Fatalf("event does not identify local simulation: %q", event)
		}
	}
}

func assertFinding(t *testing.T, report launchcontract.Report, code string) {
	t.Helper()
	for _, finding := range report.Findings {
		if finding.Code == code {
			return
		}
	}
	t.Fatalf("missing finding %q in %+v", code, report.Findings)
}
