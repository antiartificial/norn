package launchadmission

import (
	"strings"
	"testing"
	"time"

	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
)

const testRevision = "0123456789abcdef0123456789abcdef01234567"

func TestCheckAcceptsBoundDisposableLabExecution(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	if err := Check(validInput(now), now); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRejectsMismatchedBindings(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		mutate func(*Input)
	}{
		{"execution authorization", func(in *Input) { in.LocalExecution = false }},
		{"receipt status", func(in *Input) { in.Receipt.Status = "approved" }},
		{"receipt review", func(in *Input) { in.Receipt.ReviewID = "different" }},
		{"receipt digest", func(in *Input) { in.Receipt.Digest = "sha256:" + strings.Repeat("f", 64) }},
		{"receipt actor", func(in *Input) { in.Receipt.Requester = "different" }},
		{"non-independent decider", func(in *Input) { in.Receipt.Decider = in.Actor }},
		{"revision", func(in *Input) { in.Revision = strings.Repeat("f", 40) }},
		{"source", func(in *Input) { in.Source = "https://example.invalid/other.git" }},
		{"app", func(in *Input) { in.App = "other" }},
		{"actor", func(in *Input) { in.Actor = "other" }},
		{"artifact digest", func(in *Input) { in.Digest = "latest" }},
		{"review contents", func(in *Input) { in.Review.Candidates = append(in.Review.Candidates, "other") }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := validInput(now)
			test.mutate(&in)
			if err := Check(in, now); err == nil {
				t.Fatal("mismatch was admitted")
			}
		})
	}
}

func TestCheckRejectsHoldsAndEnabledSpec(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		mutate func(*Input)
	}{
		{"plan hold", func(in *Input) {
			in.Review.Scenario.Plan.Findings = []launchcontract.Finding{{Code: "demo.hold", Severity: "block", Message: "held", Action: "review"}}
			refreshDigest(in)
		}},
		{"verification hold", func(in *Input) {
			in.Review.Scenario.Verification.Status = "failed"
			refreshDigest(in)
		}},
		{"enabled spec", func(in *Input) {
			in.Review.Scenario.Plan.SpecYAML = strings.Replace(in.Review.Scenario.Plan.SpecYAML, "deploy: false", "deploy: true", 1)
			refreshDigest(in)
		}},
		{"missing worker", func(in *Input) {
			in.Review.Scenario.Plan.Intent.Workloads = in.Review.Scenario.Plan.Intent.Workloads[:1]
			refreshDigest(in)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := validInput(now)
			test.mutate(&in)
			if err := Check(in, now); err == nil {
				t.Fatal("unsafe review was admitted")
			}
		})
	}
}

func TestCheckRequiresFreshSufficientInventory(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		mutate func(*Input)
	}{
		{"missing observation", func(in *Input) { in.ObservedAt = time.Time{} }},
		{"future observation", func(in *Input) { in.ObservedAt = now.Add(time.Nanosecond) }},
		{"two minutes old", func(in *Input) { in.ObservedAt = now.Add(-2 * time.Minute) }},
		{"low storage", func(in *Input) { in.FreeBytes = (256 << 20) - 1 }},
		{"low memory", func(in *Input) { in.FreeMemoryBytes = (128 << 20) - 1 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			in := validInput(now)
			test.mutate(&in)
			if err := Check(in, now); err == nil {
				t.Fatal("insufficient or stale inventory was admitted")
			}
		})
	}
}

func TestCheckRequiresSecretKeyNamesWithoutDisclosingThem(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	for _, available := range [][]string{nil, {"OTHER"}, {"TOKEN=value"}} {
		in := validInput(now)
		in.AvailableKeys = available
		err := Check(in, now)
		if err == nil {
			t.Fatalf("available keys %#v were admitted", available)
		}
		if strings.Contains(err.Error(), "TOKEN") || strings.Contains(err.Error(), "OTHER") {
			t.Fatalf("error disclosed a key name: %v", err)
		}
	}
}

func validInput(now time.Time) Input {
	plan := launchcontract.Plan{
		Intent: launchcontract.Intent{
			Name:        demoApp,
			Source:      demoSource,
			Revision:    testRevision,
			Environment: "local",
			Workloads: []launchcontract.Workload{
				{Name: "api", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"},
				{Name: "worker", Kind: "worker", Dockerfile: "Dockerfile"},
			},
		},
		SpecYAML:   "name: orders\nrepo:\n  url: https://github.com/example/norn-demo.git\n  branch: " + testRevision + "\n  autoDeploy: false\nbuild:\n  dockerfile: Dockerfile\nprocesses:\n  api:\n    port: 8080\n  worker: {}\nsecrets:\n  - TOKEN\ndeploy: false\n",
		SecretKeys: []string{"TOKEN"},
		Findings:   []launchcontract.Finding{},
	}
	review := launchreview.Review{
		ID: "0123456789abcdef0123456789abcdef",
		Scenario: launchcontract.Scenario{
			Version:      launchcontract.Version,
			Plan:         plan,
			Checks:       launchcontract.Checks{Revision: testRevision},
			Readiness:    launchcontract.Report{Status: "ready", Findings: []launchcontract.Finding{}},
			Verification: launchcontract.Report{Status: "unknown", Findings: []launchcontract.Finding{}},
		},
		Candidates: []string{"api", "worker"},
	}
	review.Digest = reviewDigest(review)
	receipt := launchapproval.Receipt{
		ReviewID:    review.ID,
		Digest:      review.Digest,
		Status:      "rehearsed",
		Requester:   "operator",
		Decider:     "admin",
		OperationID: "launch-rehearsal-0123456789abcdef0123456789abcdef",
	}
	return Input{
		Review:          review,
		Receipt:         receipt,
		Revision:        testRevision,
		Source:          demoSource,
		App:             demoApp,
		Actor:           "operator",
		Digest:          "sha256:" + strings.Repeat("a", 64),
		LocalExecution:  true,
		AvailableKeys:   []string{"TOKEN"},
		FreeBytes:       256 << 20,
		FreeMemoryBytes: 128 << 20,
		ObservedAt:      now.Add(-time.Minute),
	}
}

func refreshDigest(in *Input) {
	in.Review.Digest = reviewDigest(in.Review)
	in.Receipt.Digest = in.Review.Digest
}
