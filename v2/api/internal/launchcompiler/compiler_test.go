package launchcompiler

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchdiscovery"
	"norn/v2/api/model"
)

const testRevision = "ABCDEF0123456789ABCDEF0123456789ABCDEF01"

func TestCompileResolvesOverridesAndRoundTripsInfraSpec(t *testing.T) {
	discoveryFinding := c.Finding{
		Code:     "discovery.package.detected",
		Severity: "info",
		Message:  "A package manifest was detected.",
		Action:   "Review the selected workload.",
	}
	plan, err := Compile(c.Intent{
		Name:        " billing-api ",
		Source:      " https://github.com/acme/billing-api.git ",
		Revision:    testRevision,
		Environment: " staging ",
		Workloads: []c.Workload{
			{Name: "jobs", Kind: "worker", Dockerfile: "Dockerfile"},
			{Name: "web", Port: 9090},
		},
	}, c.Discovery{
		Workloads: []c.Workload{
			{Name: "web", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"},
			{Name: "jobs", Dockerfile: "docker/jobs.Dockerfile"},
		},
		SecretKeys: []string{"TOKEN", "DATABASE_URL", "TOKEN"},
		Findings:   []c.Finding{discoveryFinding},
	})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if plan.SpecYAML == "" {
		t.Fatalf("expected spec, findings: %+v", plan.Findings)
	}
	if plan.Intent.Name != "billing-api" || plan.Intent.Environment != "staging" || plan.Intent.Revision != strings.ToLower(testRevision) {
		t.Fatalf("normalized intent: %+v", plan.Intent)
	}
	if !reflect.DeepEqual(plan.Intent.Workloads, []c.Workload{
		{Name: "jobs", Kind: "worker", Dockerfile: "Dockerfile"},
		{Name: "web", Kind: "endpoint", Port: 9090, Dockerfile: "Dockerfile"},
	}) {
		t.Fatalf("resolved workloads: %+v", plan.Intent.Workloads)
	}
	if !reflect.DeepEqual(plan.SecretKeys, []string{"DATABASE_URL", "TOKEN"}) {
		t.Fatalf("secret keys: %#v", plan.SecretKeys)
	}
	if len(plan.Findings) == 0 || plan.Findings[0] != discoveryFinding {
		t.Fatalf("discovery finding not preserved first: %+v", plan.Findings)
	}

	spec, err := model.ParseInfraSpecDocument([]byte(plan.SpecYAML))
	if err != nil {
		t.Fatalf("parse compiled InfraSpec: %v\n%s", err, plan.SpecYAML)
	}
	if spec.App != "billing-api" || spec.Repo == nil || spec.Repo.URL != "https://github.com/acme/billing-api.git" || spec.Repo.Branch != strings.ToLower(testRevision) {
		t.Fatalf("source binding: %+v", spec)
	}
	if spec.Repo.AutoDeploy || spec.Deploy {
		t.Fatalf("compiler enabled deployment: repo=%+v deploy=%v", spec.Repo, spec.Deploy)
	}
	if spec.Build == nil || spec.Build.Dockerfile != "Dockerfile" {
		t.Fatalf("explicit Dockerfile override was not compiled: %+v", spec.Build)
	}
	if spec.Processes["web"].Port != 9090 || spec.Processes["jobs"].Port != 0 {
		t.Fatalf("compiled processes: %+v", spec.Processes)
	}
	if len(spec.Endpoints) != 0 {
		t.Fatalf("compiler inferred public exposure: %+v", spec.Endpoints)
	}
	if !reflect.DeepEqual(spec.Secrets, []string{"DATABASE_URL", "TOKEN"}) {
		t.Fatalf("compiled secret keys: %#v", spec.Secrets)
	}

	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	var roundTrip c.Plan
	if err := json.Unmarshal(encoded, &roundTrip); err != nil {
		t.Fatalf("unmarshal plan: %v", err)
	}
	if !reflect.DeepEqual(plan, roundTrip) {
		t.Fatalf("plan JSON round trip changed value:\nwant: %#v\n got: %#v", plan, roundTrip)
	}
}

func TestCompilePreservesValidatedMappedSelectionWithoutEnablingDeploy(t *testing.T) {
	root := filepath.Join("..", "launchlab", "testdata", "combined", "repo")
	discovery, _, err := launchdiscovery.Mapped(root, map[string]string{
		"root-endpoint": "Dockerfile.api",
		"root-worker":   "Dockerfile.worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	intent := validIntent()
	intent.Workloads = []c.Workload{{Name: "root-endpoint"}}
	plan, err := Compile(intent, discovery)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plan.Intent.Workloads, []c.Workload{{
		Name: "root-endpoint", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile.api",
	}}) {
		t.Fatalf("mapped selection changed during compile: %+v", plan.Intent.Workloads)
	}
	if plan.SpecYAML == "" {
		t.Fatalf("mapped selection did not compile: %+v", plan.Findings)
	}
	spec, err := model.ParseInfraSpecDocument([]byte(plan.SpecYAML))
	if err != nil {
		t.Fatal(err)
	}
	if spec.Build == nil || spec.Build.Dockerfile != "Dockerfile.api" {
		t.Fatalf("root-context Dockerfile selection lost: %+v", spec.Build)
	}
	if spec.Deploy || spec.Repo == nil || spec.Repo.AutoDeploy {
		t.Fatalf("mapped review enabled deployment: %+v", spec)
	}

	allIntent := validIntent()
	allPlan, err := Compile(allIntent, discovery)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(allPlan.Intent.Workloads, discovery.Workloads) {
		t.Fatalf("multi-service selections changed during compile: %+v", allPlan.Intent.Workloads)
	}
	if allPlan.SpecYAML != "" || !hasCode(allPlan.Findings, "build.context.ambiguous") {
		t.Fatalf("multi-image review was not kept deployment-blocked: %+v", allPlan)
	}
}

func TestCompileEmptySelectionUsesAllUnambiguousDiscoveryInStableOrder(t *testing.T) {
	intent := c.Intent{
		Name:     "orders",
		Source:   "git@github.com:acme/orders.git",
		Revision: strings.Repeat("a", 40),
	}
	discovery := c.Discovery{Workloads: []c.Workload{
		{Name: "worker", Kind: "worker", Dockerfile: "Dockerfile"},
		{Name: "metrics", Kind: "endpoint", Port: 9090, Dockerfile: "Dockerfile"},
		{Name: "api", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"},
	}}

	first, err := Compile(intent, discovery)
	if err != nil {
		t.Fatalf("first compile: %v", err)
	}
	for iteration := 0; iteration < 20; iteration++ {
		next, err := Compile(intent, discovery)
		if err != nil {
			t.Fatalf("compile %d: %v", iteration, err)
		}
		if !reflect.DeepEqual(first, next) {
			t.Fatalf("compile %d was unstable:\nfirst=%#v\nnext=%#v", iteration, first, next)
		}
	}
	if got := first.Intent.Workloads; !reflect.DeepEqual(got, []c.Workload{
		{Name: "api", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"},
		{Name: "metrics", Kind: "endpoint", Port: 9090, Dockerfile: "Dockerfile"},
		{Name: "worker", Kind: "worker", Dockerfile: "Dockerfile"},
	}) {
		t.Fatalf("discovery order was not canonical: %+v", got)
	}
	if !strings.Contains(first.SpecYAML, "deploy: false\n") {
		t.Fatalf("deploy false missing from YAML:\n%s", first.SpecYAML)
	}
}

func TestCompileExpectedInputProblemsAreBlockingFindings(t *testing.T) {
	tests := map[string]struct {
		intent    c.Intent
		discovery c.Discovery
		codes     []string
	}{
		"missing input": {
			codes: []string{"input.name.required", "input.source.invalid", "input.revision.non_immutable", "workload.required"},
		},
		"invalid source and mutable revision": {
			intent: c.Intent{
				Name:      "demo",
				Source:    "../local-repository",
				Revision:  "main",
				Workloads: []c.Workload{{Name: "web", Kind: "endpoint", Port: 8080}},
			},
			codes: []string{"input.source.invalid", "input.revision.non_immutable"},
		},
		"duplicate discovery": {
			intent: validIntent(),
			discovery: c.Discovery{Workloads: []c.Workload{
				{Name: "web", Kind: "endpoint", Port: 8080},
				{Name: "web", Kind: "endpoint", Port: 9090},
			}},
			codes: []string{"workload.name.duplicate"},
		},
		"duplicate selection": {
			intent: c.Intent{
				Name:     "demo",
				Source:   "https://example.com/acme/demo.git",
				Revision: strings.Repeat("b", 40),
				Workloads: []c.Workload{
					{Name: "jobs", Kind: "worker"},
					{Name: "jobs", Kind: "worker"},
				},
			},
			codes: []string{"workload.name.duplicate"},
		},
		"unsupported combinations": {
			intent: c.Intent{
				Name:     "demo",
				Source:   "ssh://git@example.com/acme/demo.git",
				Revision: strings.Repeat("c", 40),
				Workloads: []c.Workload{
					{Name: "jobs", Kind: "worker", Port: 9000, Dockerfile: "worker.Dockerfile"},
					{Name: "web", Kind: "endpoint", Dockerfile: "web.Dockerfile"},
				},
			},
			codes: []string{"workload.worker.port_unsupported", "workload.endpoint.port_required", "build.context.ambiguous"},
		},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			plan, err := Compile(test.intent, test.discovery)
			if err != nil {
				t.Fatalf("expected findings, got error: %v", err)
			}
			if plan.SpecYAML != "" {
				t.Fatalf("blocked plan emitted YAML:\n%s", plan.SpecYAML)
			}
			for _, code := range test.codes {
				if !hasCode(plan.Findings, code) {
					t.Errorf("missing finding %q in %+v", code, plan.Findings)
				}
			}
		})
	}
}

func TestCompileBlockedPlanKeepsEmptyArraysAndDiscoveryFinding(t *testing.T) {
	discoveryFinding := c.Finding{Code: "discovery.unavailable", Severity: "block", Message: "Discovery is unavailable.", Action: "Run discovery again."}
	plan, err := Compile(validIntent(), c.Discovery{Findings: []c.Finding{discoveryFinding}})
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	if plan.SpecYAML != "" || len(plan.Findings) == 0 || plan.Findings[0] != discoveryFinding {
		t.Fatalf("blocked discovery result: %+v", plan)
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(encoded)
	if !strings.Contains(text, `"workloads":[]`) || !strings.Contains(text, `"secretKeys":[]`) {
		t.Fatalf("empty arrays were not encoded as lists: %s", text)
	}
}

func validIntent() c.Intent {
	return c.Intent{
		Name:     "demo",
		Source:   "https://example.com/acme/demo.git",
		Revision: strings.Repeat("d", 40),
	}
}

func hasCode(findings []c.Finding, code string) bool {
	for _, finding := range findings {
		if finding.Code == code {
			return true
		}
	}
	return false
}
