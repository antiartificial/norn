package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"norn/v2/cli/api"
	"strings"
	"testing"
)

func TestFleetTopologyDiagnosticDisplaysHistoricalWarning(t *testing.T) {
	op, id := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef"
	target := "tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []string{"fleet-lifecycle-topology-draft-diagnostic-v1"}, "endpoints": map[string]string{"fleetLifecycleTopologyDraftDiagnostic": "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests/{draftID}/diagnostic"}})
		case "/api/v1/fleet/lifecycle/operations/" + op:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": op, "targetId": target, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": strings.Repeat("b", 40)})
		case "/api/v1/fleet/lifecycle/operations/" + op + "/topology-draft-requests/" + id + "/diagnostic":
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft-diagnostic/v1", "operationId": op, "draftId": id, "targetId": target, "code": "publication_unconfirmed", "reportedBy": "verifier", "recordedAt": "2026-12-23T12:00:00Z", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	output, _, err := frRun(t, fleetTopologyDiagnosticCmd, op, id)
	if err != nil || !strings.Contains(output, "publication_unconfirmed") || !strings.Contains(output, "historical evidence may be superseded") || !strings.Contains(output, "before considering a retry") {
		t.Fatalf("display %q: %v", output, err)
	}
}
