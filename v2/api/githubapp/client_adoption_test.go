package githubapp

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestStagingDatabaseAdoptionResolvesOnlyExactManualImport(t *testing.T) {
	planID := "e281fe7c-70f2-41a2-a299-d0d775ffd6ea"
	target := "25ec8204-a981-4217-b2dc-b05175581acf"
	head := strings.Repeat("a", 40)
	cluster := `module.application_databases.digitalocean_database_cluster.database["application-postgres"]`
	db := `module.application_databases.digitalocean_database_db.database["application-postgres"]`
	firewall := `module.application_databases.digitalocean_database_firewall.database["application-postgres"]`
	for _, tc := range []struct {
		name, imported string
		attempt        int
		want           bool
	}{
		{"exact adoption", target, 1, true},
		{"wrong import", "f3c4579c-28d0-4c9d-97d2-a0a285a9c47b", 1, false},
		{"rerun", target, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			receipt, _ := json.Marshal(map[string]any{
				"schemaVersion": "norn.fleet-plan-review-receipt/v2", "planID": planID,
				"action": "reconcile", "nodePool": "control",
				"protectedApplyPrestate":       map[string]any{"providerTargetId": target, "providerTargetState": "present"},
				"protectedApplyTransitionRule": map[string]any{"providerTargetState": "present", "stateChange": "write"},
			})
			summary, _ := json.Marshal(map[string]any{
				"destructive": false, "createdNodeCount": 0,
				"imports": map[string]string{cluster: tc.imported},
				"changes": map[string][]string{cluster: {"import"}, db: {"create"}, firewall: {"create"}},
			})
			var archive bytes.Buffer
			z := zip.NewWriter(&archive)
			for name, content := range map[string][]byte{"fleet-plan.sha256": []byte(strings.Repeat("b", 64) + "\n"), "fleet-plan-summary.json": summary} {
				entry, err := z.Create(name)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := entry.Write(content); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.Close(); err != nil {
				t.Fatal(err)
			}
			client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
					return
				}
				switch {
				case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
					fmt.Fprint(w, `[{"number":8,"html_url":"https://github.com/acme/norn-fleet/pull/8","state":"closed","merged_at":"2026-12-17T17:53:40Z"}]`)
				case r.URL.Path == "/repos/acme/norn-fleet/pulls/8":
					fmt.Fprintf(w, `{"merge_commit_sha":%q,"merged_at":"2026-12-17T17:53:40Z"}`, head)
				case strings.Contains(r.URL.Path, "/actions/workflows/plan.yml/runs"):
					if r.URL.Query().Get("event") == "push" || r.URL.Query().Has("status") {
						fmt.Fprint(w, `{"workflow_runs":[]}`)
					} else {
						fmt.Fprintf(w, `{"workflow_runs":[{"id":91,"head_sha":%q,"status":"completed","conclusion":"success"}]}`, head)
					}
				case strings.Contains(r.URL.Path, "/contents/.norn/fleet-plan-receipts/"):
					fmt.Fprintf(w, `{"content":%q,"encoding":"base64","size":%d}`, base64.StdEncoding.EncodeToString(receipt), len(receipt))
				case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/91":
					fmt.Fprintf(w, `{"id":91,"event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/plan.yml@main","run_attempt":%d}`, head, tc.attempt)
				case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/91/artifacts":
					fmt.Fprint(w, `{"artifacts":[{"id":92,"name":"fleet-plan-staging-nyc3-91","expired":false}]}`)
				case r.URL.Path == "/repos/acme/norn-fleet/actions/artifacts/92/zip":
					_, _ = w.Write(archive.Bytes())
				default:
					http.NotFound(w, r)
				}
			}))
			client.cfg.Environment = "staging"
			client.cfg.ConfigPath = "environments/staging/nyc3/cluster.yaml"
			approved, err := client.ResolveApprovedPlan(context.Background(), planID, "staging/nyc3")
			if tc.want {
				if err != nil || approved.PlanRunID != 91 || approved.ApprovedHeadSHA != head {
					t.Fatalf("approved=%+v err=%v", approved, err)
				}
			} else if err != ErrNotReady {
				t.Fatalf("expected refusal, got approved=%+v err=%v", approved, err)
			}
		})
	}
}
