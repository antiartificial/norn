package cmd

import (
	"bytes"
	"strings"
	"testing"

	"norn/v2/cli/api"
)

func TestFleetLifecycleApprovalDenialIsTerminalAndNonAuthorizing(t *testing.T) {
	denial := &api.LifecycleApprovalDenialObservation{
		Evidence:   api.LifecycleApprovalDenialEvidence{Decision: "deny", RequestRunID: 100, ReviewRunID: 200, ObservedAt: "2026-12-26T12:00:00Z"},
		RecordedAt: "2026-12-26T12:00:01Z",
	}
	var output bytes.Buffer
	printLifecycleApprovalDenial(&output, denial, func(value string) string { return value })

	got := output.String()
	for _, expected := range []string{"Approval denied", "does not authorize execution or retry", "establish freshness", "widen scope", "release either fence", "decision deny", "request run 100", "selected review run 200"} {
		if !strings.Contains(got, expected) {
			t.Fatalf("denial output %q does not contain %q", got, expected)
		}
	}
	for _, forbidden := range []string{"pending", "not yet recorded", "Create a new operation", "replacement"} {
		if strings.Contains(got, forbidden) {
			t.Fatalf("denial output contains guidance %q: %q", forbidden, got)
		}
	}
}
