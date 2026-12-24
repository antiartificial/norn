package launchverification

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	c "norn/v2/api/internal/launchcontract"
)

const revision = "0123456789abcdef0123456789abcdef01234567"

var currentTime = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func plan() c.Plan {
	return c.Plan{Intent: c.Intent{Revision: revision, Workloads: []c.Workload{{Name: "web", Kind: "endpoint"}}}}
}

func observation(name, signal, result string, age time.Duration) c.Observation {
	return c.Observation{Name: name, Revision: revision, ObservedAt: currentTime.Add(-age).Format(time.RFC3339Nano), Signal: signal, Result: result}
}

func TestVerifyEvidence(t *testing.T) {
	pass := observation("web", "route", "pass", time.Minute)
	fail := observation("web", "route", "fail", 0)
	changed := func(o c.Observation, edit func(*c.Observation)) c.Observation { edit(&o); return o }
	tests := []struct {
		name   string
		obs    []c.Observation
		status string
		code   string
	}{
		{"fresh pass", []c.Observation{pass}, "verified", ""},
		{"missing", nil, "unknown", "evidence.missing"},
		{"at now", []c.Observation{observation("web", "route", "pass", 0)}, "verified", ""},
		{"at cutoff", []c.Observation{observation("web", "route", "pass", 5*time.Minute)}, "verified", ""},
		{"before cutoff", []c.Observation{observation("web", "route", "pass", 5*time.Minute+time.Nanosecond)}, "unknown", "evidence.stale"},
		{"after now", []c.Observation{observation("web", "route", "pass", -time.Nanosecond)}, "unknown", "evidence.future"},
		{"future cannot hide behind pass", []c.Observation{pass, observation("web", "route", "pass", -time.Second)}, "unknown", "evidence.future"},
		{"old pass then fail", []c.Observation{pass, fail}, "failed", "evidence.failed"},
		{"old fail then pass", []c.Observation{observation("web", "route", "fail", 2*time.Minute), pass}, "verified", ""},
		{"old pass then unknown", []c.Observation{pass, observation("web", "route", "unknown", 0)}, "unknown", "evidence.unknown"},
		{"old fail then unknown", []c.Observation{observation("web", "route", "fail", 2*time.Minute), observation("web", "route", "unknown", 0)}, "unknown", "evidence.unknown"},
		{"stale failure", []c.Observation{observation("web", "route", "fail", 6*time.Minute)}, "unknown", "evidence.stale"},
		{"future failure", []c.Observation{observation("web", "route", "fail", -time.Second)}, "unknown", "evidence.future"},
		{"wrong revision", []c.Observation{changed(pass, func(o *c.Observation) { o.Revision = strings.Repeat("a", 40) })}, "unknown", "evidence.revision"},
		{"new wrong revision supersedes pass", []c.Observation{pass, changed(fail, func(o *c.Observation) { o.Revision = strings.Repeat("a", 40) })}, "unknown", "evidence.revision"},
		{"older wrong revision superseded", []c.Observation{changed(observation("web", "route", "fail", 2*time.Minute), func(o *c.Observation) { o.Revision = strings.Repeat("a", 40) }), pass}, "verified", ""},
		{"uppercase revision", []c.Observation{changed(pass, func(o *c.Observation) { o.Revision = strings.ToUpper(revision) })}, "unknown", "evidence.revision"},
		{"short revision", []c.Observation{changed(pass, func(o *c.Observation) { o.Revision = revision[:7] })}, "unknown", "evidence.revision"},
		{"unsupported result", []c.Observation{changed(pass, func(o *c.Observation) { o.Result = "success" })}, "unknown", "evidence.result"},
		{"unsupported signal", []c.Observation{changed(pass, func(o *c.Observation) { o.Signal = "health" })}, "unknown", "evidence.signal"},
		{"wrong signal", []c.Observation{changed(pass, func(o *c.Observation) { o.Signal = "canary" })}, "unknown", "evidence.signal"},
		{"invalid timestamp", []c.Observation{changed(pass, func(o *c.Observation) { o.ObservedAt = "yesterday" }), pass}, "unknown", "evidence.timestamp"},
		{"non UTC timestamp", []c.Observation{changed(pass, func(o *c.Observation) { o.ObservedAt = "2026-12-24T06:00:00-06:00" })}, "unknown", "evidence.timestamp"},
		{"zero offset timestamp", []c.Observation{changed(pass, func(o *c.Observation) { o.ObservedAt = "2026-12-24T12:00:00+00:00" })}, "verified", ""},
		{"duplicate pass", []c.Observation{pass, pass}, "verified", ""},
		{"tied pass unknown", []c.Observation{pass, changed(pass, func(o *c.Observation) { o.Result = "unknown" })}, "unknown", "evidence.conflict"},
		{"tied pass fail", []c.Observation{pass, changed(pass, func(o *c.Observation) { o.Result = "fail" })}, "failed", "evidence.conflict"},
		{"tied fail unknown", []c.Observation{fail, observation("web", "route", "unknown", 0)}, "failed", "evidence.failed"},
		{"tied revisions", []c.Observation{pass, changed(pass, func(o *c.Observation) { o.Revision = strings.Repeat("b", 40) })}, "unknown", "evidence.conflict"},
		{"unrelated evidence ignored", []c.Observation{pass, {Name: "other", Signal: "invalid", ObservedAt: "invalid"}}, "verified", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Verify(plan(), tt.obs, currentTime, 5*time.Minute)
			assertReport(t, got, tt.status, tt.code)
			reversed := slices.Clone(tt.obs)
			slices.Reverse(reversed)
			if other := Verify(plan(), reversed, currentTime, 5*time.Minute); !reflect.DeepEqual(got, other) {
				t.Fatalf("observation order changed report: %+v != %+v", got, other)
			}
		})
	}
}

func TestVerifyPlan(t *testing.T) {
	tests := []struct {
		name string
		edit func(*c.Plan)
		code string
	}{
		{"empty", func(p *c.Plan) { p.Intent.Workloads = nil }, "plan.empty"},
		{"blocked", func(p *c.Plan) { p.Findings = []c.Finding{{Severity: "block"}} }, "plan.blocked"},
		{"invalid revision", func(p *c.Plan) { p.Intent.Revision = "HEAD" }, "plan.revision"},
		{"uppercase revision", func(p *c.Plan) { p.Intent.Revision = strings.ToUpper(revision) }, "plan.revision"},
		{"nonhex revision", func(p *c.Plan) { p.Intent.Revision = strings.Repeat("z", 40) }, "plan.revision"},
		{"empty name", func(p *c.Plan) { p.Intent.Workloads[0].Name = " " }, "workload.name"},
		{"unsupported kind", func(p *c.Plan) { p.Intent.Workloads[0].Kind = "job" }, "workload.kind"},
		{"duplicate", func(p *c.Plan) { p.Intent.Workloads = append(p.Intent.Workloads, p.Intent.Workloads[0]) }, "workload.duplicate"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := plan()
			tt.edit(&p)
			assertReport(t, Verify(p, []c.Observation{observation("web", "route", "pass", 0)}, currentTime, time.Minute), "unknown", tt.code)
		})
	}
	p := plan()
	p.Findings = []c.Finding{{Severity: "warn"}, {Severity: "info"}}
	assertReport(t, Verify(p, []c.Observation{observation("web", "route", "pass", 0)}, currentTime, time.Minute), "verified", "")
}

func TestVerifyMixedWorkloads(t *testing.T) {
	p := plan()
	p.Intent.Workloads = append(p.Intent.Workloads, c.Workload{Name: "jobs", Kind: "worker"})
	web := observation("web", "route", "pass", 0)
	jobs := observation("jobs", "canary", "pass", 0)
	assertReport(t, Verify(p, []c.Observation{web, jobs}, currentTime, time.Minute), "verified", "")
	assertReport(t, Verify(p, []c.Observation{web}, currentTime, time.Minute), "unknown", "evidence.missing")
	jobs.Result = "fail"
	assertReport(t, Verify(p, []c.Observation{jobs}, currentTime, time.Minute), "failed", "evidence.missing")
	jobs.Signal = "route"
	assertReport(t, Verify(p, []c.Observation{web, jobs}, currentTime, time.Minute), "unknown", "evidence.signal")
	jobs.Signal = "canary"
	web.Result = "unknown"
	obs := []c.Observation{web, jobs}
	beforePlan, _ := json.Marshal(p)
	beforeObs, _ := json.Marshal(obs)
	got := Verify(p, obs, currentTime, time.Minute)
	assertReport(t, got, "failed", "evidence.unknown")
	afterPlan, _ := json.Marshal(p)
	afterObs, _ := json.Marshal(obs)
	if string(beforePlan) != string(afterPlan) || string(beforeObs) != string(afterObs) {
		t.Fatal("Verify mutated its inputs")
	}
	slices.Reverse(p.Intent.Workloads)
	slices.Reverse(obs)
	if other := Verify(p, obs, currentTime, time.Minute); !reflect.DeepEqual(got, other) {
		t.Fatalf("input ordering changed report: %+v != %+v", got, other)
	}
}

func TestVerifyWindowAndJSON(t *testing.T) {
	obs := []c.Observation{observation("web", "route", "pass", 0)}
	assertReport(t, Verify(plan(), obs, time.Time{}, time.Minute), "unknown", "window.invalid")
	assertReport(t, Verify(plan(), obs, currentTime, -time.Nanosecond), "unknown", "window.invalid")
	assertReport(t, Verify(plan(), obs, currentTime, 0), "verified", "")
	assertReport(t, Verify(plan(), []c.Observation{observation("web", "route", "pass", time.Nanosecond)}, currentTime, 0), "unknown", "evidence.stale")
	data, err := json.Marshal(Verify(plan(), obs, currentTime, time.Minute))
	if err != nil || string(data) != `{"status":"verified","findings":[]}` {
		t.Fatalf("unexpected JSON: %s (%v)", data, err)
	}
}

func assertReport(t *testing.T, got c.Report, status, code string) {
	t.Helper()
	if got.Status != status {
		t.Fatalf("status = %q, want %q; findings: %+v", got.Status, status, got.Findings)
	}
	if got.Findings == nil {
		t.Fatal("findings must be a nonnil list")
	}
	found := code == ""
	for _, finding := range got.Findings {
		if finding.Code == "verification."+code {
			found = true
		}
		if finding.Severity != "block" || finding.Message == "" || finding.Action == "" || !strings.HasPrefix(finding.Code, "verification.") {
			t.Fatalf("invalid finding: %+v", finding)
		}
	}
	if !found {
		t.Fatalf("missing code %q in %+v", code, got.Findings)
	}
	if status == "verified" && len(got.Findings) != 0 {
		t.Fatalf("verified with blocking findings: %+v", got)
	}
}
