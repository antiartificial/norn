package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFleetTopologyDraftChecksBindingDigestsAndGates(t *testing.T) {
	op, id := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef"
	source, document := []byte("original"), []byte("draft")
	report := map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft/v1", "operationId": op, "draftId": id, "targetId": stagingTopologyTarget, "sourceCommit": strings.Repeat("b", 40), "repository": "antiartificial/norn-fleet", "sourcePath": "environments/staging/nyc3/cluster.yaml", "sourceDigest": fmt.Sprintf("sha256:%x", sha256.Sum256(source)), "resultDigest": fmt.Sprintf("sha256:%x", sha256.Sum256(document)), "source": source, "document": document, "change": map[string]any{"pool": "app", "desired": 3}, "changes": []any{map[string]any{"field": "desired", "before": 2, "after": 3}}, "reportedBy": "verifier", "recordedAt": "2026-12-23T12:00:00Z", "requiresNewCommit": true, "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	caps := map[string]any{"features": []string{"fleet-lifecycle-topology-draft-v1"}, "endpoints": map[string]string{"fleetLifecycleTopologyDraft": topologyDraftPath}}
	duplicate := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_ = json.NewEncoder(w).Encode(caps)
		case "/api/v1/fleet/lifecycle/operations/" + op:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": op, "targetId": stagingTopologyTarget, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": strings.Repeat("b", 40)})
		case "/api/v1/fleet/lifecycle/operations/" + op + "/topology-drafts/" + id:
			if duplicate {
				raw, _ := json.Marshal(report)
				_, _ = w.Write(append(raw[:len(raw)-1], []byte(`,"authorizesApply":false}`)...))
				return
			}
			_ = json.NewEncoder(w).Encode(report)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := New(server.URL)
	got, err := c.FleetTopologyDraft(op, id)
	if err != nil || string(got.Document) != "draft" {
		t.Fatalf("valid: %+v %v", got, err)
	}
	for _, tc := range []struct {
		field string
		bad   any
	}{{"authorizesApply", true}, {"releasesFence", nil}, {"targetId", "tgt_" + strings.Repeat("a", 64)}, {"resultDigest", "sha256:" + strings.Repeat("a", 64)}, {"unknown", true}, {"changes", []any{map[string]any{"field": "desired", "before": 2, "after": 4}}}} {
		t.Run(tc.field, func(t *testing.T) {
			old, exists := report[tc.field]
			report[tc.field] = tc.bad
			defer func() {
				if exists {
					report[tc.field] = old
				} else {
					delete(report, tc.field)
				}
			}()
			if _, err := c.FleetTopologyDraft(op, id); err == nil {
				t.Fatal("invalid report accepted")
			}
		})
	}
	duplicate = true
	if _, err := c.FleetTopologyDraft(op, id); err == nil {
		t.Fatal("duplicate accepted")
	}
	duplicate = false
	caps["endpoints"] = map[string]string{"fleetLifecycleTopologyDraft": "/wrong"}
	if _, err := c.FleetTopologyDraft(op, id); err == nil {
		t.Fatal("incorrect capability accepted")
	}
}
