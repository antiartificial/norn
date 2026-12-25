package launchrun

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	c "norn/v2/api/internal/launchcontract"
)

func diagnosticResult(status, verification, active string) Result {
	return Result{
		ReviewID:       "review-1",
		OperationID:    "launch-rehearsal-0123456789abcdef0123456789abcdef",
		Revision:       secondRevision,
		ActiveRevision: active,
		Status:         status,
		Verification:   c.Report{Status: verification},
		UpdatedAt:      "2026-12-24T18:00:00Z",
	}
}

func TestDiagnosticsSummarizesCandidateAndRollbackEvidence(t *testing.T) {
	r := diagnosticResult("rolled-back", "failed", firstRevision)
	r.Observations = []c.Observation{
		{Name: "unsafe/source/path", Revision: secondRevision, ObservedAt: "2026-12-24T17:59:58Z", Signal: "route", Result: "pass"},
		{Name: "contains-a-secret", Revision: secondRevision, ObservedAt: "2026-12-24T17:59:59Z", Signal: "canary", Result: "fail"},
		{Name: "old-api", Revision: firstRevision, ObservedAt: "2026-12-24T17:59:59Z", Signal: "route", Result: "pass"},
	}
	r.Events = []string{"raw error: credential=/tmp/token"}
	r.Verification.Findings = []c.Finding{{Message: "unknown payload /private/path", Action: "print $TOKEN"}}

	got, err := Diagnostics(r)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Simulation || got.ObservedAt != r.UpdatedAt || got.Status != "rolled-back" || got.ActiveRevision != firstRevision {
		t.Fatalf("diagnostic = %+v", got)
	}
	joined := strings.Join(got.Signals, " ") + " " + got.Next
	for _, want := range []string{
		"Saved local simulation",
		"recorded at observedAt",
		"candidate route: pass=1 fail=0 unknown=0",
		"candidate canary: pass=0 fail=1 unknown=0",
		"retained checkpoint route: pass=1 fail=0 unknown=0",
		"candidate was not retained",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("diagnostic %q missing %q", joined, want)
		}
	}
	for _, leaked := range []string{"unsafe/source/path", "contains-a-secret", "credential", "/tmp/token", "/private/path", "$TOKEN"} {
		if strings.Contains(joined, leaked) {
			t.Errorf("diagnostic leaked %q: %q", leaked, joined)
		}
	}
}

func TestDiagnosticsJSONHasOnlyAllowlistedFields(t *testing.T) {
	r := diagnosticResult("verified", "verified", secondRevision)
	r.Observations = []c.Observation{{Revision: secondRevision, ObservedAt: "2026-12-24T17:59:59Z", Signal: "route", Result: "pass"}}
	got, err := Diagnostics(r)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	want := []string{"activeRevision", "next", "observedAt", "operationId", "reviewId", "revision", "signals", "simulation", "status"}
	gotFields := make([]string, 0, len(fields))
	for field := range fields {
		gotFields = append(gotFields, field)
	}
	for i := range gotFields {
		for j := i + 1; j < len(gotFields); j++ {
			if gotFields[j] < gotFields[i] {
				gotFields[i], gotFields[j] = gotFields[j], gotFields[i]
			}
		}
	}
	if !reflect.DeepEqual(gotFields, want) {
		t.Fatalf("JSON fields = %v, want %v", gotFields, want)
	}
}

func TestDiagnosticsInterruptedHistoryIsNotHealth(t *testing.T) {
	r := diagnosticResult("interrupted", "unknown", firstRevision)
	got, err := Diagnostics(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Next, "not a health result") {
		t.Fatalf("next = %q", got.Next)
	}
}

func TestDiagnosticsRejectsUnboundedOrInconsistentResults(t *testing.T) {
	valid := diagnosticResult("verified", "verified", secondRevision)
	valid.Observations = []c.Observation{{Revision: secondRevision, ObservedAt: "2026-12-24T17:59:59Z", Signal: "route", Result: "pass"}}
	tests := map[string]func(*Result){
		"unknown status":        func(r *Result) { r.Status = "deployed" },
		"invalid revision":      func(r *Result) { r.Revision = "HEAD" },
		"future observation":    func(r *Result) { r.Observations[0].ObservedAt = "2026-12-24T18:00:01Z" },
		"unknown signal":        func(r *Result) { r.Observations[0].Signal = "credential" },
		"foreign revision":      func(r *Result) { r.Observations[0].Revision = firstRevision },
		"inconsistent verified": func(r *Result) { r.ActiveRevision = firstRevision },
		"too many observations": func(r *Result) {
			r.Observations = make([]c.Observation, maxDiagnosticObservations+1)
		},
	}
	for name, edit := range tests {
		t.Run(name, func(t *testing.T) {
			r := valid
			r.Observations = append([]c.Observation(nil), valid.Observations...)
			edit(&r)
			if _, err := Diagnostics(r); err == nil {
				t.Fatal("expected diagnostics validation error")
			}
		})
	}
}
