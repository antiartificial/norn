package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"norn/v2/cli/api"
)

func TestFleetTopologyRequestRetainsAndReopensAfterLostResponse(t *testing.T) {
	op, id := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef"
	target := "tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801"
	actor := strings.Repeat("a", 64)
	posts := 0
	recorded := false
	request := map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft-request/v1", "operationId": op, "draftId": id, "targetId": target, "sourceCommit": strings.Repeat("b", 40), "change": map[string]any{"pool": "app", "desired": 3}, "requestedBy": "operator", "requestedAt": "2026-12-23T12:00:00Z", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []string{"fleet-lifecycle-topology-draft-request-v1", "fleet-lifecycle-request-actor-v1"}, "endpoints": map[string]string{"fleetLifecycleTopologyDraftRequest": "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests/{draftID}", "fleetLifecycleRequestActor": "/api/v1/fleet/lifecycle/request-actor"}})
		case "/api/v1/fleet/lifecycle/operations/" + op:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": op, "targetId": target, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": strings.Repeat("b", 40)})
		case "/api/v1/fleet/lifecycle/request-actor":
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-request-actor/v1", "actorSha256": actor, "authorizesApply": false})
		case "/api/v1/fleet/lifecycle/operations/" + op + "/topology-draft-requests/" + id:
			if r.Method == http.MethodPost {
				posts++
				if r.Header.Get("X-Norn-Lifecycle-Request-Actor") != actor {
					t.Error("actor missing")
				}
				var input map[string]any
				_ = json.NewDecoder(r.Body).Decode(&input)
				if v, ok := input["change"].(map[string]any); !ok || v["pool"] != "app" || v["desired"] != float64(3) {
					t.Error("change differs")
				}
				recorded = true
				if posts == 1 {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						_ = conn.Close()
					}
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"request": request, "replayed": true})
				return
			}
			if !recorded {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(request)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	path := filepath.Join(t.TempDir(), "request.json")
	_, _, err := frRun(t, fleetTopologyRequestCmd, op, id, "--retry-file", path, "--pool", "app", "--desired", "3")
	if err == nil || !strings.Contains(err.Error(), "may be recorded") {
		t.Fatalf("lost response not unconfirmed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("custody mode: %v %v", info, err)
	}
	out, _, err := frRun(t, fleetTopologyRequestInspectCmd, op, id)
	if err != nil || !strings.Contains(out, "is recorded") {
		t.Fatalf("readback %q: %v", out, err)
	}
	_, _, err = frRun(t, fleetTopologyRequestCmd, op, id, "--retry-file", path, "--pool", "app", "--desired", "3")
	if err != nil || posts != 2 {
		t.Fatalf("retry: %v posts %d", err, posts)
	}
	_, _, err = frRun(t, fleetTopologyRequestCmd, op, id, "--retry-file", path, "--pool", "app", "--desired", "4")
	if err == nil || posts != 2 {
		t.Fatalf("changed request sent: %v posts %d", err, posts)
	}
}
