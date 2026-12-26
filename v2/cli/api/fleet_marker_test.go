package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMarkerRequestAndReviewAreBoundAndNonAuthorizing(t *testing.T) {
	op, candidate, lineage := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef", "21234567-89ab-4cde-8123-456789abcdef"
	request := map[string]any{"schemaVersion": "norn.external-removal-marker-request/v1", "operationId": op, "candidateId": candidate, "targetId": "tgt_" + strings.Repeat("a", 64), "sourceCommit": strings.Repeat("b", 40), "terminalEvidenceSha256": strings.Repeat("c", 64), "postStateSha256": strings.Repeat("d", 64), "postBackendVersionId": "v2", "postLineage": lineage, "postSerial": 2, "requestedBy": "operator", "requestedAt": "2026-12-23T12:00:00Z", "authorizesApply": false, "releasesFence": false}
	review := map[string]any{"schemaVersion": "norn.external-removal-marker-review/v1", "operationId": op, "candidateId": candidate, "targetId": request["targetId"], "account": "account", "stateBackend": "s3://fixture/state", "sourceCommit": request["sourceCommit"], "terminalEvidenceSha256": request["terminalEvidenceSha256"], "postStateSha256": request["postStateSha256"], "postBackendVersionId": "v2", "postLineage": lineage, "postSerial": 2, "fenceGeneration": 1, "authorityEpoch": 1, "evidence": map[string]any{"planSha256": strings.Repeat("1", 64), "planJsonSha256": strings.Repeat("2", 64), "markerIdSha256": strings.Repeat("3", 64), "outputs": []any{map[string]any{"name": "private", "sensitive": true}}}, "reportedBy": "verifier", "recordedAt": "2026-12-23T12:01:00Z", "authorizesApply": false, "releasesFence": false}
	base := "/api/v1/fleet/lifecycle/operations/" + op + "/external-removal-marker-requests"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if r.URL.Path != base || r.Header.Get("Idempotency-Key") != candidate || r.ContentLength != 0 {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(request)
			return
		}
		if r.URL.Path == base+"/"+candidate+"/review" {
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		if r.URL.Path == base+"/"+candidate {
			_ = json.NewEncoder(w).Encode(request)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	c := New(server.URL)
	if _, err := c.RequestFleetMarker(op, candidate); err != nil {
		t.Fatal(err)
	}
	got, err := c.FleetMarkerRequest(op, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.FleetMarkerReview(got); err != nil {
		t.Fatal(err)
	}
	review["postStateSha256"] = strings.Repeat("e", 64)
	if _, err = c.FleetMarkerReview(got); err == nil {
		t.Fatal("mismatched review accepted")
	}
	review["postStateSha256"] = request["postStateSha256"]
	review["authorizesApply"] = true
	if _, err = c.FleetMarkerReview(got); err == nil {
		t.Fatal("authorizing review accepted")
	}
	request["releasesFence"] = nil
	if _, err = c.FleetMarkerRequest(op, candidate); err == nil {
		t.Fatal("missing fence assertion accepted")
	}
	if _, err = c.RequestFleetMarker(op, op); err == nil {
		t.Fatal("same operation and candidate accepted")
	}
}
