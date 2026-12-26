package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFleetDraftRevisionPollRequiresExactHistoricalEvidence(t *testing.T) {
	body := `{"report":null,"recency":"never_recorded","readiness":"not_checked","authorizesPlan":false,"authorizesApply":false,"releasesFence":false}`
	endpoint := draftRevisionPollPath
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/capabilities" {
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []string{"fleet-lifecycle-draft-revision-poll-v1"}, "endpoints": map[string]string{"fleetLifecycleDraftRevisionPoll": endpoint}})
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	client := New(srv.URL)
	empty, err := client.FleetDraftRevisionPoll()
	if err != nil || empty.Report != nil {
		t.Fatalf("empty: %+v %v", empty, err)
	}
	report := `{"schemaVersion":"norn.fleet-lifecycle-draft-revision-controller-poll/v1","status":"poll_incomplete","reportedBy":"verifier","recordedAt":"2026-12-23T12:00:00Z","authorizesPlan":false,"authorizesApply":false,"releasesFence":false}`
	body = `{"report":` + report + `,"recency":"stale","readiness":"not_checked","authorizesPlan":false,"authorizesApply":false,"releasesFence":false}`
	got, err := client.FleetDraftRevisionPoll()
	if err != nil || got.Report == nil || got.Report.Status != "poll_incomplete" || got.Recency != "stale" {
		t.Fatalf("report: %+v %v", got, err)
	}
	for _, bad := range []string{strings.Replace(body, `"authorizesApply":false`, `"authorizesApply":true`, 1), strings.Replace(body, `"poll_incomplete"`, `"ready"`, 1), strings.Replace(body, `"readiness":"not_checked"`, `"readiness":"ready"`, 1), strings.Replace(body, `"recency":"stale"`, `"recency":"stale","recency":"recent"`, 1), strings.Replace(body, `"report":`+report+`,`, ``, 1)} {
		body = bad
		if _, err = client.FleetDraftRevisionPoll(); err == nil {
			t.Fatal("invalid evidence accepted")
		}
		body = `{"report":` + report + `,"recency":"stale","readiness":"not_checked","authorizesPlan":false,"authorizesApply":false,"releasesFence":false}`
	}
	endpoint = "/wrong"
	if _, err = client.FleetDraftRevisionPoll(); err == nil {
		t.Fatal("wrong capability accepted")
	}
}
