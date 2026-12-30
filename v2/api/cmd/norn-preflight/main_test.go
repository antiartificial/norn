package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)

func validFixture() fixture {
	f := fixture{Version: 1, Mode: "synthetic", Binding: binding{"fixture-run", "fixture-revision", "fixture-target"}}
	for _, area := range areas {
		f.Proofs = append(f.Proofs, proof{area, f.Binding, testNow.Add(-time.Minute), testNow.Add(time.Hour), "pass", "fixture:" + area})
	}
	return f
}
func TestEvaluate(t *testing.T) {
	cases := []struct {
		name, want string
		change     func(*fixture)
	}{
		{"valid", "", func(f *fixture) {}},
		{"missing", "identity: missing", func(f *fixture) { f.Proofs = f.Proofs[1:] }},
		{"stale", "identity: stale", func(f *fixture) { f.Proofs[0].ObservedAt = testNow.Add(-5 * time.Minute) }},
		{"expired", "identity: stale", func(f *fixture) { f.Proofs[0].ExpiresAt = testNow }},
		{"future", "identity: invalid", func(f *fixture) { f.Proofs[0].ObservedAt = testNow.Add(time.Minute) }},
		{"inverted", "identity: invalid", func(f *fixture) { f.Proofs[0].ExpiresAt = f.Proofs[0].ObservedAt }},
		{"timestamp", "identity: missing proof timestamps", func(f *fixture) { f.Proofs[0].ObservedAt = time.Time{} }},
		{"mixed-run", "identity: mixed", func(f *fixture) { f.Proofs[0].Binding.Run = "other" }},
		{"mixed-candidate", "identity: mixed", func(f *fixture) { f.Proofs[0].Binding.Candidate = "other" }},
		{"mixed-target", "identity: mixed", func(f *fixture) { f.Proofs[0].Binding.Target = "other" }},
		{"duplicate", "identity: duplicate", func(f *fixture) { f.Proofs = append(f.Proofs, f.Proofs[0]) }},
		{"failed", "identity: proof is not pass", func(f *fixture) { f.Proofs[0].Status = "fail" }},
		{"no-reference", "identity: missing fixture", func(f *fixture) { f.Proofs[0].Evidence = " " }},
		{"mode", "mode must be synthetic", func(f *fixture) { f.Mode = "live" }},
		{"version", "unsupported version", func(f *fixture) { f.Version = 2 }},
		{"binding", "missing run", func(f *fixture) { f.Binding.Run = "" }},
		{"unknown", "unknown proof area", func(f *fixture) { f.Proofs[0].Area = "extra" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := validFixture()
			tc.change(&f)
			r := evaluate(f, testNow)
			if r.LiveActionsAuthorized {
				t.Fatal("live authority must always be false")
			}
			if tc.want == "" {
				if !r.FixtureConsistent {
					t.Fatal(r.Blockers)
				}
			} else if r.FixtureConsistent || !strings.Contains(strings.Join(r.Blockers, "\n"), tc.want) {
				t.Fatal(r.Blockers)
			}
		})
	}
	r := evaluate(fixture{}, testNow)
	for _, area := range areas {
		if !strings.Contains(strings.Join(r.Blockers, "\n"), area+": missing proof") {
			t.Fatal(area)
		}
	}
}
func TestStrictJSON(t *testing.T) {
	for _, data := range []string{`{`, `{} {}`, `{"unknown":1}`, `{"version":1,"version":1}`, `{"binding":{"run":"a","run":"b"}}`, `{"proofs":[{"area":"db","area":"runtime"}]}`} {
		if _, err := decode([]byte(data)); err == nil {
			t.Fatalf("accepted %s", data)
		}
	}
}
func TestCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.json")
	data, err := json.Marshal(validFixture())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"-evidence", path}, 0},
		{[]string{"-evidence", path, "-at", testNow.Add(48 * time.Hour).Format(time.RFC3339)}, 1},
		{nil, 2}, {[]string{"-evidence", path, "-at", "bad"}, 2},
		{[]string{"-evidence", path, "--live"}, 2}, {[]string{"-evidence", path, "extra"}, 2},
	} {
		var out, stderr bytes.Buffer
		code := run(tc.args, &out, &stderr, testNow)
		if code != tc.code {
			t.Fatalf("%v: %d %s", tc.args, code, stderr.String())
		}
		if code < 2 && !strings.Contains(out.String(), `"live_actions_authorized": false`) {
			t.Fatal(out.String())
		}
	}
}
