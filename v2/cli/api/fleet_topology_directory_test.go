package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFleetTopologyDirectoryValidatesBindingsAndOrdering(t *testing.T) {
	op, id := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef"
	caps := map[string]any{"features": []string{"fleet-lifecycle-topology-draft-directory-v1"}, "endpoints": map[string]string{"fleetLifecycleTopologyDraftDirectory": topologyDirectoryPath}}
	item := map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft-request/v1", "operationId": op, "draftId": id, "targetId": stagingTopologyTarget, "sourceCommit": strings.Repeat("b", 40), "change": map[string]any{"pool": "app", "desired": 3}, "requestedBy": "operator", "requestedAt": "2026-12-23T12:00:00Z", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	page := map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft-directory/v1", "operationId": op, "items": []any{item}, "nextCursor": "", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_ = json.NewEncoder(w).Encode(caps)
		case "/api/v1/fleet/lifecycle/operations/" + op:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": op, "targetId": stagingTopologyTarget, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": strings.Repeat("b", 40)})
		case "/api/v1/fleet/lifecycle/operations/" + op + "/topology-draft-requests":
			_ = json.NewEncoder(w).Encode(page)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := New(srv.URL)
	items, next, err := c.FleetTopologyRequests(op, "")
	if err != nil || len(items) != 1 || items[0].DraftID != id || next != "" {
		t.Fatalf("valid: %+v %s %v", items, next, err)
	}
	for _, tc := range []struct {
		key   string
		value any
	}{{"authorizesApply", true}, {"releasesFence", nil}, {"nextCursor", id}, {"operationId", id}, {"extra", true}, {"items", []any{item, item}}} {
		t.Run(tc.key, func(t *testing.T) {
			old, ok := page[tc.key]
			page[tc.key] = tc.value
			defer func() {
				if ok {
					page[tc.key] = old
				} else {
					delete(page, tc.key)
				}
			}()
			if _, _, err := c.FleetTopologyRequests(op, ""); err == nil {
				t.Fatal("invalid page accepted")
			}
		})
	}
	item["authorizesApply"] = true
	if _, _, err = c.FleetTopologyRequests(op, ""); err == nil {
		t.Fatal("invalid item accepted")
	}
	item["authorizesApply"] = false
	caps["endpoints"] = map[string]string{"fleetLifecycleTopologyDraftDirectory": "/wrong"}
	if _, _, err = c.FleetTopologyRequests(op, ""); err == nil {
		t.Fatal("wrong route accepted")
	}
}
