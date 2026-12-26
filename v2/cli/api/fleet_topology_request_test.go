package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFleetTopologyRequestRejectsMismatchedEvidenceAndRoutes(t *testing.T) {
	op, id := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef"
	caps := map[string]any{"features": []string{"fleet-lifecycle-topology-draft-request-v1", "fleet-lifecycle-request-actor-v1"}, "endpoints": map[string]string{"fleetLifecycleTopologyDraftRequest": topologyRequestPath, "fleetLifecycleRequestActor": "/api/v1/fleet/lifecycle/request-actor"}}
	item := map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft-request/v1", "operationId": op, "draftId": id, "targetId": stagingTopologyTarget, "sourceCommit": strings.Repeat("b", 40), "change": map[string]any{"pool": "app", "desired": 3}, "requestedBy": "operator", "requestedAt": "2026-12-23T12:00:00Z", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	duplicate := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_ = json.NewEncoder(w).Encode(caps)
		case "/api/v1/fleet/lifecycle/operations/" + op:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": op, "targetId": stagingTopologyTarget, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": strings.Repeat("b", 40)})
		case "/api/v1/fleet/lifecycle/operations/" + op + "/topology-draft-requests/" + id:
			if duplicate {
				raw, _ := json.Marshal(item)
				_, _ = w.Write(append(raw[:len(raw)-1], []byte(`,"authorizesApply":false}`)...))
				return
			}
			_ = json.NewEncoder(w).Encode(item)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(srv.URL)
	if _, err := c.FleetTopologyRequest(op, id); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key   string
		value any
	}{{"draftId", op}, {"targetId", "other"}, {"authorizesApply", true}, {"authorizesPlan", nil}, {"releasesFence", true}, {"requestedAt", "invalid"}, {"extra", true}, {"change", map[string]any{"pool": "app"}}} {
		t.Run(tc.key, func(t *testing.T) {
			old, ok := item[tc.key]
			item[tc.key] = tc.value
			defer func() {
				if ok {
					item[tc.key] = old
				} else {
					delete(item, tc.key)
				}
			}()
			if _, err := c.FleetTopologyRequest(op, id); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
	duplicate = true
	if _, err := c.FleetTopologyRequest(op, id); err == nil {
		t.Fatal("duplicate accepted")
	}
	duplicate = false
	caps["endpoints"] = map[string]string{"fleetLifecycleTopologyDraftRequest": "/wrong"}
	if _, err := c.FleetTopologyRequest(op, id); err == nil {
		t.Fatal("wrong route accepted")
	}
}
