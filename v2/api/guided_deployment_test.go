package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/handler"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchevidence"
	"norn/v2/api/internal/launchreview"
)

const deploymentArtifact = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestDeploymentHandlerStatusAndExplicitDeploy(t *testing.T) {
	api, review, receipt, _ := deploymentFixture(t)
	var calls []struct{ action, key, artifact string }
	execute := func(_ context.Context, actor string, stored launchreview.Review, got launchapproval.Receipt, action, key, artifact string) (deploymentResult, error) {
		if actor != "author" || stored.ID != review.ID || got != receipt {
			t.Fatalf("invalid callback binding: %q %#v %#v", actor, stored, got)
		}
		calls = append(calls, struct{ action, key, artifact string }{action, key, artifact})
		selectedArtifact := artifact
		if selectedArtifact == "" {
			selectedArtifact = deploymentArtifact
		}
		return validDeploymentResult(review, selectedArtifact), nil
	}
	router := deploymentRouter(api, execute)

	get := deploymentCall(router, review.ID, http.MethodGet, "operator", handler.ScopeAPIRead, "", "")
	if get.Code != http.StatusOK {
		t.Fatalf("GET returned %d: %s", get.Code, get.Body)
	}
	var result deploymentResult
	if err := json.Unmarshal(get.Body.Bytes(), &result); err != nil || result.ReviewID != review.ID || !result.CanDeploy {
		t.Fatalf("invalid GET result: %#v, %v", result, err)
	}
	if len(result.Timeline) != 2 || result.Timeline[0].Stage != "verified" {
		t.Fatalf("invalid GET timeline: %#v", result.Timeline)
	}
	if result.Diagnostics == nil || result.Diagnostics.Health != "healthy" {
		t.Fatalf("invalid GET diagnostics: %#v", result.Diagnostics)
	}

	body := `{"action":"deploy","digest":"` + review.Digest + `","revision":"` + review.Scenario.Plan.Intent.Revision + `","artifact":"` + deploymentArtifact + `","target":"local-guest"}`
	post := deploymentCall(router, review.ID, http.MethodPost, "operator", handler.ScopeAPIWrite, "deploy-1", body)
	if post.Code != http.StatusOK {
		t.Fatalf("POST returned %d: %s", post.Code, post.Body)
	}
	if len(calls) != 2 || calls[0].action != "status" || calls[0].key != "" || calls[1].action != "deploy" || calls[1].key != "deploy-1" || calls[1].artifact != deploymentArtifact {
		t.Fatalf("unexpected callback calls: %#v", calls)
	}

	denied := deploymentCall(router, review.ID, http.MethodGet, "different", handler.ScopeAPIRead, "", "")
	if denied.Code != http.StatusNotFound {
		t.Fatalf("cross-owner GET returned %d", denied.Code)
	}
}

func TestDeploymentHandlerRecoveryAllowsStaleEvidence(t *testing.T) {
	api, review, _, evidencePath := deploymentFixture(t)
	stale := launchevidence.OperatorEvidence{Version: launchevidence.EvidenceVersion, App: "go-http", Environment: "local", Revision: review.Scenario.Plan.Intent.Revision, ObservedAt: time.Now().Add(-time.Hour).UTC(), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{}}
	encoded, err := json.Marshal(stale)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidencePath, encoded, 0600); err != nil {
		t.Fatal(err)
	}

	called := ""
	execute := func(_ context.Context, _ string, _ launchreview.Review, _ launchapproval.Receipt, action, _, artifact string) (deploymentResult, error) {
		called = action
		if action == "status" {
			artifact = deploymentArtifact
		}
		return validDeploymentResult(review, artifact), nil
	}
	router := deploymentRouter(api, execute)
	bindings := `"digest":"` + review.Digest + `","revision":"` + review.Scenario.Plan.Intent.Revision + `","artifact":"` + deploymentArtifact + `","target":"local-guest"`

	deploy := deploymentCall(router, review.ID, http.MethodPost, "operator", handler.ScopeAPIWrite, "deploy-stale", `{"action":"deploy",`+bindings+`}`)
	if deploy.Code != http.StatusConflict || called != "" {
		t.Fatalf("stale deploy returned %d, callback %q", deploy.Code, called)
	}
	get := deploymentCall(router, review.ID, http.MethodGet, "operator", handler.ScopeAPIRead, "", "")
	var state deploymentResult
	if get.Code != http.StatusOK || json.Unmarshal(get.Body.Bytes(), &state) != nil || called != "status" ||
		state.CanDeploy || state.Status != "blocked" || state.Reason != "review_recheck_required" ||
		state.Diagnostics == nil || state.Diagnostics.Alert != "blocked" || len(state.Timeline) != 2 {
		t.Fatalf("stale review did not preserve history and hold deployment: %d %s", get.Code, get.Body)
	}
	recover := deploymentCall(router, review.ID, http.MethodPost, "operator", handler.ScopeAPIWrite, "recover-1", `{"action":"recover",`+bindings+`}`)
	if recover.Code != http.StatusOK || called != "recover" {
		t.Fatalf("recovery returned %d: %s, callback %q", recover.Code, recover.Body, called)
	}
}

func TestDeploymentHandlerRejectsInvalidRequestsAndCallbackState(t *testing.T) {
	api, review, _, _ := deploymentFixture(t)
	callbackCalls := 0
	execute := func(_ context.Context, _ string, _ launchreview.Review, _ launchapproval.Receipt, _, _, _ string) (deploymentResult, error) {
		callbackCalls++
		return validDeploymentResult(review, deploymentArtifact), nil
	}
	router := deploymentRouter(api, execute)
	base := `{"action":"recover","digest":"` + review.Digest + `","revision":"` + review.Scenario.Plan.Intent.Revision + `","artifact":"` + deploymentArtifact + `","target":"local-guest"}`
	for name, test := range map[string][2]string{
		"missing key":   {"", base},
		"wrong target":  {"attempt-1", strings.Replace(base, "local-guest", "remote", 1)},
		"unknown field": {"attempt-2", strings.TrimSuffix(base, "}") + `,"confirm":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			response := deploymentCall(router, review.ID, http.MethodPost, "operator", handler.ScopeAPIWrite, test[0], test[1])
			if response.Code < 400 || response.Code >= 500 {
				t.Fatalf("returned %d: %s", response.Code, response.Body)
			}
		})
	}
	if callbackCalls != 0 {
		t.Fatalf("invalid requests reached callback %d times", callbackCalls)
	}

	notFound := deploymentRouter(api, func(context.Context, string, launchreview.Review, launchapproval.Receipt, string, string, string) (deploymentResult, error) {
		return deploymentResult{}, errDeploymentNotFound
	})
	if response := deploymentCall(notFound, review.ID, http.MethodGet, "operator", handler.ScopeAPIRead, "", ""); response.Code != http.StatusNotFound {
		t.Fatalf("not-found callback returned %d", response.Code)
	}

	invalid := deploymentRouter(api, func(context.Context, string, launchreview.Review, launchapproval.Receipt, string, string, string) (deploymentResult, error) {
		result := validDeploymentResult(review, deploymentArtifact)
		result.ObservedAt = "2026-12-25T12:00:00-06:00"
		return result, nil
	})
	if response := deploymentCall(invalid, review.ID, http.MethodGet, "operator", handler.ScopeAPIRead, "", ""); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("invalid callback result returned %d", response.Code)
	}
}

func TestDeploymentHandlerRejectsInvalidTimeline(t *testing.T) {
	api, review, _, _ := deploymentFixture(t)
	tests := map[string][]deploymentEvent{
		"unsafe operation id": {{OperationID: "operation id", Stage: "verified", ObservedAt: "2026-12-25T18:00:00Z"}},
		"unknown stage":       {{OperationID: "operation-1", Stage: "complete", ObservedAt: "2026-12-25T18:00:00Z"}},
		"non utc time":        {{OperationID: "operation-1", Stage: "verified", ObservedAt: "2026-12-25T12:00:00-06:00"}},
		"unsafe reason":       {{OperationID: "operation-1", Stage: "blocked", ObservedAt: "2026-12-25T18:00:00Z", Reason: "secret detail"}},
		"oldest first": {
			{OperationID: "operation-1", Stage: "starting", ObservedAt: "2026-12-25T17:00:00Z"},
			{OperationID: "operation-1", Stage: "verified", ObservedAt: "2026-12-25T18:00:00Z"},
		},
	}
	tooLong := make([]deploymentEvent, 33)
	for index := range tooLong {
		tooLong[index] = deploymentEvent{OperationID: "operation-1", Stage: "verified", ObservedAt: "2026-12-25T18:00:00Z"}
	}
	tests["more than 32"] = tooLong

	for name, timeline := range tests {
		t.Run(name, func(t *testing.T) {
			router := deploymentRouter(api, func(context.Context, string, launchreview.Review, launchapproval.Receipt, string, string, string) (deploymentResult, error) {
				result := validDeploymentResult(review, deploymentArtifact)
				result.Timeline = timeline
				return result, nil
			})
			if response := deploymentCall(router, review.ID, http.MethodGet, "operator", handler.ScopeAPIRead, "", ""); response.Code != http.StatusServiceUnavailable {
				t.Fatalf("invalid timeline returned %d: %s", response.Code, response.Body)
			}
		})
	}
}

func TestDeploymentHandlerRejectsInvalidDiagnostics(t *testing.T) {
	api, review, _, _ := deploymentFixture(t)
	tests := map[string]deploymentDiagnostics{
		"health":     {Health: "good", CheckedAt: "2026-12-25T18:00:00Z", Repair: "manual", Alert: "none"},
		"checked at": {Health: "healthy", CheckedAt: "2026-12-25T12:00:00-06:00", Repair: "manual", Alert: "none"},
		"repair":     {Health: "healthy", CheckedAt: "2026-12-25T18:00:00Z", Repair: "automatic", Alert: "none"},
		"alert":      {Health: "healthy", CheckedAt: "2026-12-25T18:00:00Z", Repair: "manual", Alert: "sent"},
	}
	for name, diagnostics := range tests {
		t.Run(name, func(t *testing.T) {
			router := deploymentRouter(api, func(context.Context, string, launchreview.Review, launchapproval.Receipt, string, string, string) (deploymentResult, error) {
				result := validDeploymentResult(review, deploymentArtifact)
				result.Diagnostics = &diagnostics
				return result, nil
			})
			if response := deploymentCall(router, review.ID, http.MethodGet, "operator", handler.ScopeAPIRead, "", ""); response.Code != http.StatusServiceUnavailable {
				t.Fatalf("invalid diagnostics returned %d: %s", response.Code, response.Body)
			}
		})
	}
}

func deploymentFixture(t *testing.T) (launchAPI, launchreview.Review, launchapproval.Receipt, string) {
	t.Helper()
	cfg, configPath, revision := launchFixture(t)
	evidenceDir := filepath.Join(cfg.EvidenceDir, "go-http", "local")
	if err := os.MkdirAll(evidenceDir, 0700); err != nil {
		t.Fatal(err)
	}
	evidencePath := filepath.Join(evidenceDir, revision+".json")
	evidence := launchevidence.OperatorEvidence{Version: launchevidence.EvidenceVersion, App: "go-http", Environment: "local", Revision: revision, ObservedAt: time.Now().UTC(), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{}}
	encoded, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(evidencePath, encoded, 0600); err != nil {
		t.Fatal(err)
	}

	launch := launchRouter(t, configPath)
	create := deploymentLaunchCall(launch, http.MethodPost, "/api/v1/launch/reviews", "operator", handler.ScopeAPIWrite, "", `{"intent":{"name":"go-http","environment":"local","source":"`+launchURL+`","workloads":[]},"ref":"main","mappings":{}}`)
	if create.Code != http.StatusOK {
		t.Fatalf("create review: %d %s", create.Code, create.Body)
	}
	var review launchreview.Review
	if err := json.Unmarshal(create.Body.Bytes(), &review); err != nil {
		t.Fatal(err)
	}

	var receipt launchapproval.Receipt
	for _, step := range []struct{ actor, scope, action string }{
		{"operator", handler.ScopeAPIWrite, "request"},
		{"different", handler.ScopeAdmin, "approve"},
		{"operator", handler.ScopeAPIWrite, "submit"},
	} {
		body := `{"action":"` + step.action + `","digest":"` + review.Digest + `"}`
		response := deploymentLaunchCall(launch, http.MethodPost, "/api/v1/launch/reviews/"+review.ID+"/actions", step.actor, step.scope, step.action+"-1", body)
		if response.Code != http.StatusOK {
			t.Fatalf("%s review: %d %s", step.action, response.Code, response.Body)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil {
			t.Fatal(err)
		}
	}
	api := launchAPI{cfg: cfg, reviews: filepath.Join(cfg.StateDir, "reviews"), approvals: filepath.Join(cfg.StateDir, "approvals"), operations: filepath.Join(cfg.StateDir, "preflight")}
	return api, review, receipt, evidencePath
}

func deploymentRouter(api launchAPI, execute func(context.Context, string, launchreview.Review, launchapproval.Receipt, string, string, string) (deploymentResult, error)) http.Handler {
	router := chi.NewRouter()
	router.MethodFunc(http.MethodGet, "/api/v1/launch/reviews/{id}/deployment", api.deploymentHandler(execute))
	router.MethodFunc(http.MethodPost, "/api/v1/launch/reviews/{id}/deployment", api.deploymentHandler(execute))
	return router
}

func deploymentCall(router http.Handler, id, method, token, scope, key, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/api/v1/launch/reviews/"+id+"/deployment", strings.NewReader(body))
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", key)
	}
	request = handler.WithAccessPrincipal(request, &handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: "display", TokenID: token, Scopes: []string{scope}})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func deploymentLaunchCall(router http.Handler, method, path, token, scope, key, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	request = handler.WithAccessPrincipal(request, &handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: "display", TokenID: token, Scopes: []string{scope}})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func validDeploymentResult(review launchreview.Review, artifact string) deploymentResult {
	return deploymentResult{
		ReviewID:       review.ID,
		Digest:         review.Digest,
		Revision:       review.Scenario.Plan.Intent.Revision,
		Artifact:       artifact,
		Target:         "local-guest",
		Status:         "ready",
		OperationID:    "local-operation-1",
		ActiveRevision: "",
		ObservedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		Reason:         "",
		CanDeploy:      true,
		CanRecover:     false,
		Timeline: []deploymentEvent{
			{OperationID: "local-operation-1", Stage: "verified", ObservedAt: "2026-12-25T18:00:00Z", Reason: ""},
			{OperationID: "local-operation-1", Stage: "starting", ObservedAt: "2026-12-25T17:59:00Z", Reason: ""},
		},
		Diagnostics: &deploymentDiagnostics{Health: "healthy", CheckedAt: "2026-12-25T18:00:00Z", Repair: "manual", Alert: "none"},
	}
}
