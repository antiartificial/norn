package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFleetTopologyDiagnosticChecksGatesAndEvidence(t *testing.T) {
	op, id := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef"
	caps := map[string]any{"features": []string{"fleet-lifecycle-topology-draft-diagnostic-v1"}, "endpoints": map[string]string{"fleetLifecycleTopologyDraftDiagnostic": topologyDiagnosticPath}}
	result := map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft-diagnostic/v1", "operationId": op, "draftId": id, "targetId": stagingTopologyTarget, "code": "publication_unconfirmed", "reportedBy": "verifier", "recordedAt": "2026-12-23T12:00:00Z", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	duplicate := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_ = json.NewEncoder(w).Encode(caps)
		case "/api/v1/fleet/lifecycle/operations/" + op:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": op, "targetId": stagingTopologyTarget, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": strings.Repeat("b", 40)})
		case "/api/v1/fleet/lifecycle/operations/" + op + "/topology-draft-requests/" + id + "/diagnostic":
			if r.Header.Get("Cache-Control") != "no-store" {
				t.Error("missing no-store")
			}
			if duplicate {
				raw, _ := json.Marshal(result)
				_, _ = w.Write(append(raw[:len(raw)-1], []byte(`,"authorizesApply":false}`)...))
				return
			}
			_ = json.NewEncoder(w).Encode(result)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := New(server.URL)
	if got, err := c.FleetTopologyDraftDiagnostic(op, id); err != nil || got.Code != "publication_unconfirmed" {
		t.Fatalf("valid diagnostic: %+v %v", got, err)
	}
	for _, tc := range []struct {
		field string
		value any
	}{{"code", "unknown"}, {"targetId", "other"}, {"draftId", op}, {"authorizesPlan", true}, {"authorizesApply", nil}, {"releasesFence", true}, {"recordedAt", "invalid"}, {"extra", true}} {
		t.Run(tc.field, func(t *testing.T) {
			old, exists := result[tc.field]
			result[tc.field] = tc.value
			defer func() {
				if exists {
					result[tc.field] = old
				} else {
					delete(result, tc.field)
				}
			}()
			if _, err := c.FleetTopologyDraftDiagnostic(op, id); err == nil {
				t.Fatal("accepted invalid evidence")
			}
		})
	}
	duplicate = true
	if _, err := c.FleetTopologyDraftDiagnostic(op, id); err == nil {
		t.Fatal("accepted duplicate field")
	}
	duplicate = false
	caps["endpoints"] = map[string]string{"fleetLifecycleTopologyDraftDiagnostic": "/wrong"}
	if _, err := c.FleetTopologyDraftDiagnostic(op, id); err == nil {
		t.Fatal("accepted wrong capability")
	}
}
