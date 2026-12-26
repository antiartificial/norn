package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFleetLifecycleControllerPollValidatesHistoricalEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, body   string
		valid, empty bool
	}{
		{"empty", `{"report":null,"recency":"never_recorded","readiness":"not_checked","authorizesApply":false}`, true, true},
		{"completed", `{"report":{"schemaVersion":"norn.fleet-lifecycle-controller-poll/v1","status":"poll_completed","reportedBy":"controller","recordedAt":"2026-12-23T12:00:00Z","authorizesApply":false},"recency":"recent","readiness":"not_checked","authorizesApply":false}`, true, false},
		{"missing report", `{"recency":"never_recorded","readiness":"not_checked","authorizesApply":false}`, false, false},
		{"wrong null recency", `{"report":null,"recency":"recent","readiness":"not_checked","authorizesApply":false}`, false, false},
		{"false readiness", `{"report":null,"recency":"never_recorded","readiness":"ready","authorizesApply":false}`, false, false},
		{"apply grant", `{"report":null,"recency":"never_recorded","readiness":"not_checked","authorizesApply":true}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/fleet/lifecycle/execution-controller/poll" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			value, err := New(srv.URL).FleetLifecycleControllerPoll()
			if (err == nil) != tc.valid || (err == nil && (value.Report == nil) != tc.empty) {
				t.Fatalf("result=%+v err=%v", value, err)
			}
		})
	}
}
