package launchpolicy

import (
	"context"
	"errors"
	"strings"
	"testing"

	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
)

const testRevision = "0123456789abcdef0123456789abcdef01234567"

func TestRecheckAcceptsUnchangedReadyLocalReview(t *testing.T) {
	stored, req := readyReview()
	called := false
	err := Recheck(context.Background(), stored, req, func(context.Context, launchreview.Request) (c.Scenario, []string, error) {
		called = true
		return stored.Scenario, append([]string(nil), stored.Candidates...), nil
	})
	if err != nil {
		t.Fatalf("Recheck() error = %v", err)
	}
	if !called {
		t.Fatal("planner was not called")
	}
}

func TestRecheckRejectsNonLocalBeforePlanning(t *testing.T) {
	stored, req := readyReview()
	req.Intent.Environment = "production"
	called := false
	err := Recheck(context.Background(), stored, req, func(context.Context, launchreview.Request) (c.Scenario, []string, error) {
		called = true
		return stored.Scenario, stored.Candidates, nil
	})
	if err == nil || !strings.Contains(err.Error(), "local") {
		t.Fatalf("Recheck() error = %v, want local-environment rejection", err)
	}
	if called {
		t.Fatal("planner called for a nonlocal request")
	}
}

func TestRecheckRejectsPlannerFailure(t *testing.T) {
	stored, req := readyReview()
	want := errors.New("planner failed")
	err := Recheck(context.Background(), stored, req, func(context.Context, launchreview.Request) (c.Scenario, []string, error) {
		return c.Scenario{}, nil, want
	})
	if !errors.Is(err, want) {
		t.Fatalf("Recheck() error = %v, want wrapped planner error", err)
	}
}

func TestRecheckRejectsSecurityRelevantDrift(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*c.Scenario, *[]string)
	}{
		{name: "branch head", mutate: func(s *c.Scenario, _ *[]string) {
			s.Plan.Intent.Revision = strings.Repeat("a", 40)
			s.Checks.Revision = s.Plan.Intent.Revision
		}},
		{name: "source", mutate: func(s *c.Scenario, _ *[]string) { s.Plan.Intent.Source = "https://example.invalid/other.git" }},
		{name: "selection", mutate: func(s *c.Scenario, _ *[]string) { s.Plan.Intent.Workloads[0].Port++ }},
		{name: "build mapping", mutate: func(s *c.Scenario, _ *[]string) { s.Plan.Intent.Workloads[0].Dockerfile = "Dockerfile.other" }},
		{name: "plan", mutate: func(s *c.Scenario, _ *[]string) { s.Plan.SpecYAML += "# changed\n" }},
		{name: "discovery", mutate: func(s *c.Scenario, _ *[]string) { s.Discovery.SecretKeys = append(s.Discovery.SecretKeys, "OTHER") }},
		{name: "candidates", mutate: func(_ *c.Scenario, candidates *[]string) { *candidates = append(*candidates, "Dockerfile.other") }},
		{name: "checks", mutate: func(s *c.Scenario, _ *[]string) { s.Checks.AvailableKeys = append(s.Checks.AvailableKeys, "OTHER") }},
		{name: "readiness", mutate: func(s *c.Scenario, _ *[]string) {
			s.Readiness.Findings = append(s.Readiness.Findings, c.Finding{Code: "readiness.changed", Severity: "warn"})
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			stored, req := readyReview()
			fresh := cloneScenario(stored.Scenario)
			candidates := append([]string(nil), stored.Candidates...)
			test.mutate(&fresh, &candidates)
			err := Recheck(context.Background(), stored, req, func(context.Context, launchreview.Request) (c.Scenario, []string, error) {
				return fresh, candidates, nil
			})
			if err == nil {
				t.Fatal("Recheck() error = nil, want drift rejection")
			}
		})
	}
}

func TestRecheckRejectsMissingStaleOrFailedFreshEvidence(t *testing.T) {
	for _, result := range []string{"", "fail", "unknown"} {
		t.Run(result, func(t *testing.T) {
			stored, req := readyReview()
			fresh := cloneScenario(stored.Scenario)
			fresh.Checks.Results["capacity"] = result
			stored.Scenario.Checks.Results["capacity"] = result
			fresh.Readiness.Status = "blocked"
			stored.Scenario.Readiness.Status = "blocked"
			err := Recheck(context.Background(), stored, req, func(context.Context, launchreview.Request) (c.Scenario, []string, error) {
				return fresh, stored.Candidates, nil
			})
			if err == nil || !strings.Contains(err.Error(), "evidence") {
				t.Fatalf("Recheck() error = %v, want evidence rejection", err)
			}
		})
	}
}

func readyReview() (launchreview.Review, launchreview.Request) {
	workload := c.Workload{Name: "api", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"}
	checks := c.Checks{
		Revision: testRevision,
		Results: map[string]string{
			"source": "pass", "build": "pass", "capacity": "pass",
			"dependencies": "pass", "admission": "pass",
		},
		AvailableKeys: []string{"TOKEN"},
	}
	scenario := c.Scenario{
		Version: c.Version,
		Discovery: c.Discovery{
			Workloads: []c.Workload{workload}, SecretKeys: []string{"TOKEN"},
			Evidence: []string{"Dockerfile"}, Findings: []c.Finding{},
		},
		Plan: c.Plan{
			Intent:   c.Intent{Name: "example", Source: "https://example.invalid/repo.git", Revision: testRevision, Environment: "local", Workloads: []c.Workload{workload}},
			SpecYAML: "apiVersion: norn/v1\n", SecretKeys: []string{"TOKEN"}, Findings: []c.Finding{},
		},
		Checks: checks, Observations: []c.Observation{},
		Readiness:    c.Report{Status: "ready", Findings: []c.Finding{}},
		Verification: c.Report{Status: "unknown", Findings: []c.Finding{}},
	}
	return launchreview.Review{ID: "review", Digest: "digest", Scenario: scenario, Candidates: []string{"Dockerfile"}}, launchreview.Request{
		Intent: c.Intent{Name: "example", Source: "https://example.invalid/repo.git", Environment: "local", Workloads: []c.Workload{{Name: "api"}}},
		Ref:    "main", Mappings: map[string]string{"api": "Dockerfile"},
	}
}

func cloneScenario(s c.Scenario) c.Scenario {
	results := s.Checks.Results
	s.Discovery.Workloads = append([]c.Workload{}, s.Discovery.Workloads...)
	s.Discovery.SecretKeys = append([]string{}, s.Discovery.SecretKeys...)
	s.Discovery.Evidence = append([]string{}, s.Discovery.Evidence...)
	s.Discovery.Findings = append([]c.Finding{}, s.Discovery.Findings...)
	s.Plan.Intent.Workloads = append([]c.Workload{}, s.Plan.Intent.Workloads...)
	s.Plan.SecretKeys = append([]string{}, s.Plan.SecretKeys...)
	s.Plan.Findings = append([]c.Finding{}, s.Plan.Findings...)
	s.Checks.Results = map[string]string{}
	for name, result := range results {
		s.Checks.Results[name] = result
	}
	s.Checks.AvailableKeys = append([]string{}, s.Checks.AvailableKeys...)
	s.Readiness.Findings = append([]c.Finding{}, s.Readiness.Findings...)
	return s
}
