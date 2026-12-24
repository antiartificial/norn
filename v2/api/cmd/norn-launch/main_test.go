package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/model"
)

func TestOfflineLaunch(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ fixture, name, signal string }{
		{"go-http", "root-endpoint", "route"},
		{"python-worker", "root-worker", "canary"},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			req := request{
				Intent:       c.Intent{Name: "demo", Source: "https://github.com/example/demo.git", Revision: sha, Environment: "local"},
				Checks:       c.Checks{Revision: sha, Results: map[string]string{"source": "pass", "build": "pass", "dependencies": "pass", "capacity": "pass", "admission": "pass"}},
				Observations: []c.Observation{{Name: tc.name, Revision: sha, ObservedAt: now.Format(time.RFC3339), Signal: tc.signal, Result: "pass"}},
			}
			check := func(wantReady, wantVerified string) c.Scenario {
				t.Helper()
				data, err := json.Marshal(req)
				if err != nil {
					t.Fatal(err)
				}
				var buf bytes.Buffer
				if err := run("../../internal/launchlab/testdata/"+tc.fixture+"/repo", bytes.NewReader(data), &buf, now); err != nil {
					t.Fatal(err)
				}
				var got c.Scenario
				if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				if got.Version != c.Version || got.Readiness.Status != wantReady || got.Verification.Status != wantVerified {
					t.Fatalf("unexpected report: %s", buf.String())
				}
				return got
			}
			s := check("ready", "verified")
			spec, err := model.ParseInfraSpecDocument([]byte(s.Plan.SpecYAML))
			if err != nil || !model.ValidateSpec(spec).Valid || spec.App != "demo" {
				t.Fatalf("invalid spec %v: %s", err, s.Plan.SpecYAML)
			}
			req.Observations[0].Result = "fail"
			check("ready", "failed")
			req.Observations[0].Result = "pass"
			req.Observations[0].ObservedAt = now.Add(-6 * time.Minute).Format(time.RFC3339)
			check("ready", "unknown")
			req.Observations[0].ObservedAt = now.Format(time.RFC3339)
			req.Observations[0].Revision = strings.Repeat("a", 40)
			check("ready", "unknown")
			req.Observations[0].Revision = sha
			delete(req.Checks.Results, "admission")
			check("blocked", "unknown")
		})
	}
}

func TestRejectUnexpectedInput(t *testing.T) {
	for _, raw := range []string{`{"deploy":true}`, `{"checks":{"availableKeys":["TOKEN=private"]}}`, `{} {}`, strings.Repeat(" ", 1<<20+1)} {
		var out bytes.Buffer
		if err := run(".", strings.NewReader(raw), &out, time.Now()); err == nil || out.Len() != 0 {
			t.Fatal("accepted invalid input")
		}
	}
}

func TestRejectedSourceIsRedacted(t *testing.T) {
	var out bytes.Buffer
	if err := run("../../internal/launchlab/testdata/go-http/repo", strings.NewReader(`{"intent":{"source":"https://private@example.invalid/demo.git"}}`), &out, time.Now()); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out.Bytes(), []byte("private")) {
		t.Fatal("rejected URL was echoed")
	}
}
