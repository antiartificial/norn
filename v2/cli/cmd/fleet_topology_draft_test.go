package cmd

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"norn/v2/cli/api"
)

func TestFleetTopologyDraftDisplaysAndExportsWithoutOverwrite(t *testing.T) {
	op, id := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef"
	target := "tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801"
	source, document := []byte("original"), []byte("draft")
	report := map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft/v1", "operationId": op, "draftId": id, "targetId": target, "sourceCommit": strings.Repeat("b", 40), "repository": "antiartificial/norn-fleet", "sourcePath": "environments/staging/nyc3/cluster.yaml", "sourceDigest": fmt.Sprintf("sha256:%x", sha256.Sum256(source)), "resultDigest": fmt.Sprintf("sha256:%x", sha256.Sum256(document)), "source": source, "document": document, "change": map[string]any{"pool": "app", "desired": 3}, "changes": []any{map[string]any{"field": "desired", "before": 2, "after": 3}}, "reportedBy": "verifier", "recordedAt": "2026-12-23T12:00:00Z", "requiresNewCommit": true, "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{"features": []string{"fleet-lifecycle-topology-draft-v1"}, "endpoints": map[string]string{"fleetLifecycleTopologyDraft": "/api/v1/fleet/lifecycle/operations/{operationID}/topology-drafts/{draftID}"}})
		case "/api/v1/fleet/lifecycle/operations/" + op:
			_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": op, "targetId": target, "action": "change", "phase": "requested", "revision": 1, "sourceCommit": strings.Repeat("b", 40)})
		case "/api/v1/fleet/lifecycle/operations/" + op + "/topology-drafts/" + id:
			_ = json.NewEncoder(w).Encode(report)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	output := filepath.Join(t.TempDir(), "draft.yaml")
	display, _, err := frRun(t, fleetTopologyDraftCmd, op, id, "--output", output)
	if err != nil || !strings.Contains(display, "desired: 2 -> 3") || !strings.Contains(display, "does not verify current protected main") || !strings.Contains(display, "create a new change request") || !strings.Contains(display, "operation remains bound to its original commit") {
		t.Fatalf("display %q: %v", display, err)
	}
	raw, err := os.ReadFile(output)
	if err != nil || string(raw) != "draft" {
		t.Fatalf("file %q: %v", raw, err)
	}
	info, err := os.Stat(output)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode: %v %v", info, err)
	}
	if _, _, err = frRun(t, fleetTopologyDraftCmd, op, id, "--output", output); err == nil {
		t.Fatal("overwrote existing file")
	}
	link := filepath.Join(t.TempDir(), "draft-link.yaml")
	if err = os.Symlink(output, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err = frRun(t, fleetTopologyDraftCmd, op, id, "--output", link); err == nil {
		t.Fatal("followed existing output symlink")
	}
	raw, err = os.ReadFile(output)
	if err != nil || string(raw) != "draft" {
		t.Fatal("existing file changed")
	}
	report["authorizesApply"] = true
	other := filepath.Join(t.TempDir(), "untrusted.yaml")
	if _, _, err = frRun(t, fleetTopologyDraftCmd, op, id, "--output", other); err == nil {
		t.Fatal("invalid report accepted")
	}
	if _, err = os.Stat(other); !os.IsNotExist(err) {
		t.Fatalf("untrusted output created: %v", err)
	}
}
