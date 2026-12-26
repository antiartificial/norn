package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"norn/v2/cli/api"
)

func TestFleetMarkerCandidateShowsHistoricalReviewWithoutClaimingApproval(t *testing.T) {
	op, candidate, lineage := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef", "21234567-89ab-4cde-8123-456789abcdef"
	request := map[string]any{"schemaVersion": "norn.external-removal-marker-request/v1", "operationId": op, "candidateId": candidate, "targetId": "tgt_" + strings.Repeat("a", 64), "sourceCommit": strings.Repeat("b", 40), "terminalEvidenceSha256": strings.Repeat("c", 64), "postStateSha256": strings.Repeat("d", 64), "postBackendVersionId": "v2", "postLineage": lineage, "postSerial": 2, "requestedBy": "operator", "requestedAt": "2026-12-23T12:00:00Z", "authorizesApply": false, "releasesFence": false}
	review := map[string]any{"schemaVersion": "norn.external-removal-marker-review/v1", "operationId": op, "candidateId": candidate, "targetId": request["targetId"], "account": "account", "stateBackend": "s3://fixture/state", "sourceCommit": request["sourceCommit"], "terminalEvidenceSha256": request["terminalEvidenceSha256"], "postStateSha256": request["postStateSha256"], "postBackendVersionId": "v2", "postLineage": lineage, "postSerial": 2, "fenceGeneration": 1, "authorityEpoch": 1, "evidence": map[string]any{"planSha256": strings.Repeat("1", 64), "planJsonSha256": strings.Repeat("2", 64), "markerIdSha256": strings.Repeat("3", 64), "outputs": []any{map[string]any{"name": "private", "sensitive": true}}}, "reportedBy": "verifier", "recordedAt": "2026-12-23T12:01:00Z", "authorizesApply": false, "releasesFence": false}
	missing := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/review") {
			if missing {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		_ = json.NewEncoder(w).Encode(request)
	}))
	defer server.Close()
	previous := client
	client = api.New(server.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetMarkerCandidateCmd, op, candidate)
	if err != nil || !strings.Contains(out, "Historical verifier report") || !strings.Contains(out, "private (sensitive; value withheld)") || !strings.Contains(out, "Current state and fence ownership are unconfirmed") || !strings.Contains(out, "no apply or fence release is authorized") {
		t.Fatalf("display=%q err=%v", out, err)
	}
	missing = true
	out, _, err = frRun(t, fleetMarkerCandidateCmd, op, candidate)
	if err == nil || !strings.Contains(err.Error(), "review status is unconfirmed") || !strings.Contains(out, "Recorded request") {
		t.Fatalf("missing review display=%q err=%v", out, err)
	}
}

func TestFleetMarkerReviewHandoffBindsExactChallengeAndRun(t *testing.T) {
	op, candidate, lineage := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef", "21234567-89ab-4cde-8123-456789abcdef"
	request := map[string]any{"schemaVersion": "norn.external-removal-marker-request/v1", "operationId": op, "candidateId": candidate, "targetId": "tgt_" + strings.Repeat("a", 64), "sourceCommit": strings.Repeat("b", 40), "terminalEvidenceSha256": strings.Repeat("c", 64), "postStateSha256": strings.Repeat("d", 64), "postBackendVersionId": "v2", "postLineage": lineage, "postSerial": 2, "requestedBy": "operator", "requestedAt": "2026-12-23T12:00:00Z", "authorizesApply": false, "releasesFence": false}
	review := map[string]any{"schemaVersion": "norn.external-removal-marker-review/v1", "operationId": op, "candidateId": candidate, "targetId": request["targetId"], "account": "17f40050233d1cd4962b44050e82a0dd01f8dff7", "stateBackend": "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate", "sourceCommit": request["sourceCommit"], "terminalEvidenceSha256": request["terminalEvidenceSha256"], "postStateSha256": request["postStateSha256"], "postBackendVersionId": "v2", "postLineage": lineage, "postSerial": 2, "fenceGeneration": 1, "authorityEpoch": 1, "evidence": map[string]any{"planSha256": strings.Repeat("1", 64), "planJsonSha256": strings.Repeat("2", 64), "markerIdSha256": strings.Repeat("3", 64), "outputs": []any{map[string]any{"name": "private", "sensitive": true}}}, "reportedBy": "verifier", "recordedAt": "2026-12-23T12:01:00Z", "authorizesApply": false, "releasesFence": false}
	binding := map[string]any{"schemaVersion": "norn.external-removal-marker-approval-binding/v1", "operationId": op, "candidateId": candidate, "review": review}
	bindingBytes, _ := json.Marshal(binding)
	sum := sha256.Sum256(bindingBytes)
	digest := hex.EncodeToString(sum[:])
	challenge := map[string]any{"schemaVersion": "norn.external-removal-marker-challenge/v1", "binding": binding, "bindingJson": string(bindingBytes), "bindingSha256": digest, "requestedBy": "operator", "requestedAt": "2026-12-23T12:02:00Z", "requiresFreshStateVerification": true, "requiresFreshContainmentVerification": true, "approved": false, "authorizesApply": false, "releasesFence": false}
	base := "/api/v1/fleet/lifecycle/operations/" + op + "/external-removal-marker-requests/" + candidate
	selected := 0
	selectionReads := 0
	changeDuringRead := false
	selection := map[string]any{"schemaVersion": "norn.external-removal-marker-review-selection/v1", "operationId": op, "candidateId": candidate, "targetId": request["targetId"], "challengeSha256": digest, "reviewRunId": 42, "replacesReviewRunId": 0, "requestedBy": "operator", "requestedAt": "2026-12-23T12:03:00Z", "authorizesApply": false, "releasesFence": false}
	observation := map[string]any{"schemaVersion": "norn.external-removal-marker-approval-observation/v1", "operationId": op, "candidateId": candidate, "targetId": request["targetId"], "evidence": map[string]any{"challengeSha256": digest, "reviewRunId": 42, "repositoryId": 7, "environmentId": 10, "reviewerId": 9, "workflowSha256": "8aa9139dca1be24cf1b4993478675594b10d015cf2977fbb450f285b63600978", "workflowCommit": strings.Repeat("e", 40), "transcriptSha256": strings.Repeat("f", 64), "sourceCommit": request["sourceCommit"], "observedAt": "2026-12-23T12:04:00Z"}, "recordedAt": "2026-12-23T12:04:01Z", "requiresFreshStateVerification": true, "requiresFreshContainmentVerification": true, "authorizesApply": false, "releasesFence": false}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case base:
			_ = json.NewEncoder(w).Encode(request)
		case base + "/review":
			_ = json.NewEncoder(w).Encode(review)
		case base + "/approval-challenge":
			_ = json.NewEncoder(w).Encode(challenge)
		case base + "/review-selection":
			if r.Method == http.MethodPost {
				selected++
				var body map[string]uint64
				if json.NewDecoder(r.Body).Decode(&body) != nil || body["reviewRunId"] != 42 || body["replacesReviewRunId"] != 0 {
					t.Errorf("selection body: %v", body)
				}
			}
			if r.Method == http.MethodGet {
				selectionReads++
				if changeDuringRead && selectionReads > 1 {
					changed := make(map[string]any, len(selection))
					for key, value := range selection {
						changed[key] = value
					}
					changed["reviewRunId"] = 43
					changed["replacesReviewRunId"] = 42
					_ = json.NewEncoder(w).Encode(changed)
					break
				}
			}
			_ = json.NewEncoder(w).Encode(selection)
		case base + "/review-observation":
			_ = json.NewEncoder(w).Encode(observation)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	previous := client
	client = api.New(server.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetMarkerPrepareReviewCmd, op, candidate)
	if err != nil || !strings.Contains(out, digest) || !strings.Contains(out, "does not approve an apply") || !strings.Contains(out, "challenge_sha256="+digest+", decision=request, request_run_id=0") || !strings.Contains(out, "run name marker-review-request-0-"+digest) || !strings.Contains(out, "antiartificial (ID 3674118)") || !strings.Contains(out, "Submit only the human decision run ID") || !strings.Contains(out, "never submit the bot request run") {
		t.Fatalf("prepare: %q %v", out, err)
	}
	out, _, err = frRun(t, fleetMarkerSelectReviewCmd, op, candidate, "42")
	if err != nil || !strings.Contains(out, "not yet confirmed") || selected != 1 {
		t.Fatalf("selection: %q %v calls %d", out, err, selected)
	}
	out, _, err = frRun(t, fleetMarkerReviewStatusCmd, op, candidate)
	if err != nil || !strings.Contains(out, "Historical independent review observed") || !strings.Contains(out, "does not authorize an apply") {
		t.Fatalf("status: %q %v", out, err)
	}
	observation["authorizesApply"] = true
	if _, _, err = frRun(t, fleetMarkerReviewStatusCmd, op, candidate); err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatalf("authorizing observation accepted: %v", err)
	}
	observation["authorizesApply"] = false
	selectionReads = 0
	changeDuringRead = true
	if _, _, err = frRun(t, fleetMarkerReviewStatusCmd, op, candidate); err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatalf("changed selection accepted: %v", err)
	}
	changeDuringRead = false
	challenge["bindingSha256"] = strings.Repeat("f", 64)
	if _, _, err = frRun(t, fleetMarkerSelectReviewCmd, op, candidate, "42"); err == nil || selected != 1 {
		t.Fatalf("tampered challenge sent selection: %v", err)
	}
	challenge["bindingSha256"] = digest
	review["unreviewedField"] = "unexpected"
	expanded, _ := json.Marshal(binding)
	expandedSum := sha256.Sum256(expanded)
	challenge["bindingJson"] = string(expanded)
	challenge["bindingSha256"] = hex.EncodeToString(expandedSum[:])
	if _, _, err = frRun(t, fleetMarkerSelectReviewCmd, op, candidate, "42"); err == nil || selected != 1 {
		t.Fatalf("unknown bound review field accepted: %v", err)
	}
	delete(review, "unreviewedField")
	challenge["bindingJson"] = string(bindingBytes)
	challenge["bindingSha256"] = digest
	review["account"] = "other"
	if _, _, err = frRun(t, fleetMarkerPrepareReviewCmd, op, candidate); err == nil {
		t.Fatal("foreign scope accepted")
	}
}
