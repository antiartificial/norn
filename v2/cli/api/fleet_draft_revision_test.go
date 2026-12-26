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

func TestFleetDraftRevisionChecksClaimAndSuccessor(t *testing.T) {
	old, draft, next := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef", "21234567-89ab-4cde-8123-456789abcdef"
	src, doc := []byte("original"), []byte("draft")
	report := map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft/v1", "operationId": old, "draftId": draft, "targetId": stagingTopologyTarget, "sourceCommit": strings.Repeat("a", 40), "repository": "antiartificial/norn-fleet", "sourcePath": "environments/staging/nyc3/cluster.yaml", "sourceDigest": fmt.Sprintf("sha256:%x", sha256.Sum256(src)), "resultDigest": fmt.Sprintf("sha256:%x", sha256.Sum256(doc)), "source": src, "document": doc, "change": map[string]any{"pool": "app", "desired": 3}, "changes": []any{map[string]any{"field": "desired", "before": 2, "after": 3}}, "reportedBy": "draft-verifier", "recordedAt": "2026-12-23T12:00:00Z", "requiresNewCommit": true, "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	claim := map[string]any{"schemaVersion": "norn.fleet-lifecycle-draft-revision/v1", "predecessorId": old, "draftId": draft, "successorId": next, "targetId": stagingTopologyTarget, "sourceCommit": strings.Repeat("b", 40), "sourcePath": "environments/staging/nyc3/cluster.yaml", "documentDigest": report["resultDigest"], "reportedBy": "revision-verifier", "recordedAt": "2026-12-23T12:00:00Z", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	caps := map[string]any{"features": []string{"fleet-lifecycle-topology-draft-v1", "fleet-lifecycle-draft-revision-v1"}, "endpoints": map[string]string{"fleetLifecycleTopologyDraft": topologyDraftPath, "fleetLifecycleDraftRevision": draftRevisionPath}}
	nextCommit := strings.Repeat("b", 40)
	duplicate := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_ = json.NewEncoder(w).Encode(caps)
		case "/api/v1/fleet/lifecycle/operations/" + old:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": old, "targetId": stagingTopologyTarget, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": strings.Repeat("a", 40)})
		case "/api/v1/fleet/lifecycle/operations/" + next:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": next, "targetId": stagingTopologyTarget, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": nextCommit})
		case "/api/v1/fleet/lifecycle/operations/" + old + "/topology-drafts/" + draft:
			_ = json.NewEncoder(w).Encode(report)
		case "/api/v1/fleet/lifecycle/operations/" + old + "/topology-drafts/" + draft + "/successors/" + next + "/revision-report":
			if duplicate {
				raw, _ := json.Marshal(claim)
				_, _ = w.Write(append(raw[:len(raw)-1], []byte(`,"authorizesApply":false}`)...))
				return
			}
			_ = json.NewEncoder(w).Encode(claim)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	c := New(server.URL)
	got, err := c.FleetDraftRevision(old, draft, next)
	if err != nil || got.DocumentDigest != report["resultDigest"] {
		t.Fatalf("valid: %+v %v", got, err)
	}
	for _, tc := range []struct {
		field string
		value any
	}{{"documentDigest", "sha256:" + strings.Repeat("0", 64)}, {"successorId", old}, {"authorizesApply", true}, {"releasesFence", nil}, {"extra", true}} {
		t.Run(tc.field, func(t *testing.T) {
			original, exists := claim[tc.field]
			claim[tc.field] = tc.value
			defer func() {
				if exists {
					claim[tc.field] = original
				} else {
					delete(claim, tc.field)
				}
			}()
			if _, err := c.FleetDraftRevision(old, draft, next); err == nil {
				t.Fatal("invalid claim accepted")
			}
		})
	}
	duplicate = true
	if _, err := c.FleetDraftRevision(old, draft, next); err == nil {
		t.Fatal("duplicate accepted")
	}
	duplicate = false
	nextCommit = strings.Repeat("c", 40)
	if _, err := c.FleetDraftRevision(old, draft, next); err == nil {
		t.Fatal("different successor accepted")
	}
	nextCommit = strings.Repeat("b", 40)
	caps["endpoints"] = map[string]string{"fleetLifecycleTopologyDraft": topologyDraftPath, "fleetLifecycleDraftRevision": "/wrong"}
	if _, err := c.FleetDraftRevision(old, draft, next); err == nil {
		t.Fatal("wrong capability accepted")
	}
}
