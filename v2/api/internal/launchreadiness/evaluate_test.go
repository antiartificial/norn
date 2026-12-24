package launchreadiness

import (
	"encoding/json"
	c "norn/v2/api/internal/launchcontract"
	"reflect"
	"strings"
	"testing"
)

func fixture() (c.Plan, c.Checks) {
	sha := strings.Repeat("a", 40)
	return c.Plan{Intent: c.Intent{Name: "app", Source: "local/source", Environment: "test", Revision: sha, Workloads: []c.Workload{{Name: "web", Kind: "endpoint", Port: 8080}, {Name: "jobs", Kind: "worker"}}}, SpecYAML: `name: app
deploy: false
secrets: [TOKEN]
processes:
  web:
    port: 8080
    health: {path: /readyz}
    resources: {cpu: 100, memory: 64}
  jobs:
    resources: {cpu: 100, memory: 64}
`, SecretKeys: []string{"TOKEN"}}, c.Checks{Revision: sha, AvailableKeys: []string{"TOKEN"}, Results: map[string]string{"source": "pass", "build": "pass", "capacity": "pass", "dependencies": "pass", "admission": "pass"}}
}
func requireBlocked(t *testing.T, p c.Plan, checks c.Checks, code string) {
	t.Helper()
	r := Evaluate(p, checks)
	if r.Status != "blocked" {
		t.Fatalf("expected blocked: %+v", r)
	}
	for _, f := range r.Findings {
		if f.Code == code {
			return
		}
	}
	t.Fatalf("missing %s: %+v", code, r)
}
func TestReady(t *testing.T) {
	p, checks := fixture()
	got := Evaluate(p, checks)
	raw, err := json.Marshal(got)
	if err != nil || string(raw) != `{"status":"ready","findings":[]}` {
		t.Fatalf("%s %v", raw, err)
	}
	p.SpecYAML = strings.Replace(p.SpecYAML, "secrets: [TOKEN]", "secrets: []", 1)
	p.SecretKeys = nil
	checks.AvailableKeys = nil
	if Evaluate(p, checks).Status != "ready" {
		t.Fatal("empty key sets should pass")
	}
	p, checks = fixture()
	p.SecretKeys = []string{"TOKEN", "TOKEN"}
	checks.AvailableKeys = []string{"TOKEN", "EXTRA", "TOKEN"}
	checks.Results["future"] = "unknown"
	if Evaluate(p, checks).Status != "ready" {
		t.Fatal("key sets and extra checks")
	}
}
func TestRequiredChecks(t *testing.T) {
	for _, name := range []string{"source", "build", "capacity", "dependencies", "admission"} {
		for _, state := range []struct{ value, reason string }{{"absent", "missing"}, {"unknown", "unknown"}, {"fail", "failed"}, {"", "malformed"}, {"PASS", "malformed"}, {" pass ", "malformed"}, {"private-value", "malformed"}} {
			t.Run(name+"/"+state.value, func(t *testing.T) {
				p, checks := fixture()
				if state.value == "absent" {
					delete(checks.Results, name)
				} else {
					checks.Results[name] = state.value
				}
				requireBlocked(t, p, checks, "readiness.check."+name+"."+state.reason)
				raw, _ := json.Marshal(Evaluate(p, checks))
				if strings.Contains(string(raw), "private-value") {
					t.Fatal("evidence leaked")
				}
			})
		}
	}
}
func TestPlanValidation(t *testing.T) {
	tests := []struct {
		name, code string
		change     func(*c.Plan)
	}{
		{"empty", "workloads", func(p *c.Plan) { *p = c.Plan{} }},
		{"name", "intent", func(p *c.Plan) { p.Intent.Name = "" }},
		{"source", "intent", func(p *c.Plan) { p.Intent.Source = " " }},
		{"environment", "intent", func(p *c.Plan) { p.Intent.Environment = "" }},
		{"sha short", "revision", func(p *c.Plan) { p.Intent.Revision = "abc" }},
		{"sha uppercase", "revision", func(p *c.Plan) { p.Intent.Revision = strings.Repeat("A", 40) }},
		{"sha nonhex", "revision", func(p *c.Plan) { p.Intent.Revision = strings.Repeat("z", 40) }},
		{"no workloads", "workloads", func(p *c.Plan) { p.Intent.Workloads = nil }},
		{"duplicate", "duplicate", func(p *c.Plan) { p.Intent.Workloads[1].Name = "web" }},
		{"unnamed", "workload", func(p *c.Plan) { p.Intent.Workloads[0].Name = "" }},
		{"kind", "workload", func(p *c.Plan) { p.Intent.Workloads[0].Kind = "service" }},
		{"no port", "workload", func(p *c.Plan) { p.Intent.Workloads[0].Port = 0 }},
		{"negative port", "workload", func(p *c.Plan) { p.Intent.Workloads[0].Port = -1 }},
		{"high port", "workload", func(p *c.Plan) { p.Intent.Workloads[0].Port = 65536 }},
		{"worker port", "workload", func(p *c.Plan) { p.Intent.Workloads[1].Port = 80 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, checks := fixture()
			tt.change(&p)
			requireBlocked(t, p, checks, "readiness.plan."+tt.code)
		})
	}
	for _, spec := range []string{"name: wrong", "unexpected: value", "", " ", "{}", "app: [", "scalar", "[]", "app: a\n---\napp: b", "app: a\n---\n", "app: a\napp: b"} {
		t.Run("spec/"+spec, func(t *testing.T) {
			p, checks := fixture()
			p.SpecYAML = spec
			requireBlocked(t, p, checks, "readiness.plan.spec")
		})
	}
}
func TestRevisionAndKeys(t *testing.T) {
	for _, revision := range []string{"", "abc", strings.Repeat("A", 40), strings.Repeat("z", 40)} {
		p, checks := fixture()
		checks.Revision = revision
		requireBlocked(t, p, checks, "readiness.checks.revision")
	}
	p, checks := fixture()
	checks.Revision = strings.Repeat("b", 40)
	requireBlocked(t, p, checks, "readiness.checks.mismatch")
	p, checks = fixture()
	checks.AvailableKeys = nil
	requireBlocked(t, p, checks, "readiness.keys.missing")
	for _, key := range []string{"", " TOKEN", "TOKEN=private-value", "1TOKEN", "TOKEN\n"} {
		p, checks = fixture()
		p.SecretKeys = []string{key}
		requireBlocked(t, p, checks, "readiness.keys.invalid")
		p, checks = fixture()
		checks.AvailableKeys = []string{key}
		requireBlocked(t, p, checks, "readiness.keys.invalid")
		raw, _ := json.Marshal(Evaluate(p, checks))
		if strings.Contains(string(raw), "private-value") {
			t.Fatal("key value leaked")
		}
	}
}
func TestFindings(t *testing.T) {
	valid := c.Finding{Code: "plan.issue", Severity: "block", Message: "Plan invalid.", Action: "Repair plan."}
	p, checks := fixture()
	p.Findings = []c.Finding{valid}
	requireBlocked(t, p, checks, valid.Code)
	for _, field := range []string{"code", "severity", "message", "action"} {
		p, checks = fixture()
		f := valid
		switch field {
		case "code":
			f.Code = "bad code"
		case "severity":
			f.Severity = "error"
		case "message":
			f.Message = ""
		case "action":
			f.Action = ""
		}
		p.Findings = []c.Finding{f}
		requireBlocked(t, p, checks, "readiness.plan.findings")
	}
}
func TestMultipleFailuresAndStableOrder(t *testing.T) {
	p, checks := fixture()
	checks.Results = nil
	checks.AvailableKeys = nil
	checks.Revision = ""
	r := Evaluate(p, checks)
	if r.Status != "blocked" || len(r.Findings) != 7 {
		t.Fatalf("%+v", r)
	}
	for _, f := range r.Findings {
		if !codePattern.MatchString(f.Code) || f.Severity != "block" || f.Message == "" || f.Action == "" {
			t.Fatalf("%+v", f)
		}
	}
	p, checks = fixture()
	p.Findings = []c.Finding{{Code: "plan.z", Severity: "warn", Message: "Review source.", Action: "Review it."}, {Code: "plan.a", Severity: "info", Message: "Plan supplied.", Action: "Inspect it."}}
	before, _ := json.Marshal(p)
	first := Evaluate(p, checks)
	after, _ := json.Marshal(p)
	if first.Status != "ready" || len(first.Findings) != 2 || string(before) != string(after) {
		t.Fatalf("preservation: %+v", first)
	}
	p.Findings[0], p.Findings[1] = p.Findings[1], p.Findings[0]
	p.Intent.Workloads[0], p.Intent.Workloads[1] = p.Intent.Workloads[1], p.Intent.Workloads[0]
	if !reflect.DeepEqual(first, Evaluate(p, checks)) {
		t.Fatal("order changed")
	}
	first.Findings[0].Message = "changed"
	if p.Findings[0].Message == "changed" {
		t.Fatal("aliased findings")
	}
	checks.Results = map[string]string{"source": "fail", "build": "unknown"}
	p.SecretKeys = []string{"Z", "A"}
	checks.AvailableKeys = []string{"Y", "X"}
	failed := Evaluate(p, checks)
	checks.Results = map[string]string{"build": "unknown", "source": "fail"}
	p.SecretKeys = []string{"A", "Z"}
	checks.AvailableKeys = []string{"X", "Y"}
	if !reflect.DeepEqual(failed, Evaluate(p, checks)) {
		t.Fatal("failure order changed")
	}
}
