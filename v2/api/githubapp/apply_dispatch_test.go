package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func testJSONResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func writeTestRSAKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der := x509.MarshalPKCS1PrivateKey(key)
	block := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})
	path := filepath.Join(t.TempDir(), "app.pem")
	if err := os.WriteFile(path, block, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestApplyWorkflowDefaultsAndDispatchInputsInProcess(t *testing.T) {
	keyPath := writeTestRSAKey(t)
	planID := "12121212-1212-4212-8212-121212121212"
	planSHA := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	nonce := strings.Repeat("c", 64)

	var dispatchedPath string
	var dispatchedBody map[string]any

	httpClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.Method == http.MethodPost && r.URL.Path == "/app/installations/5678/access_tokens":
				return testJSONResponse(http.StatusCreated, `{"token":"ghs_test","expires_at":"2099-01-01T00:00:00Z"}`), nil
			case r.Method == http.MethodGet && r.URL.Path == "/app":
				return testJSONResponse(http.StatusOK, `{"slug":"norn"}`), nil
			case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs"):
				return testJSONResponse(http.StatusOK, `{"workflow_runs":[]}`), nil
			case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/dispatches"):
				dispatchedPath = r.URL.Path
				_ = json.NewDecoder(r.Body).Decode(&dispatchedBody)
				return testJSONResponse(http.StatusOK, `{"workflow_run_id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93"}`), nil
			case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93":
				return testJSONResponse(http.StatusOK, fmt.Sprintf(
					`{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"run_attempt":1,"actor":{"login":"norn[bot]","type":"Bot"}}`,
					headSHA,
					"Apply staging/nyc3 pilot  Norn plan "+planID+" nonce "+nonce,
				)), nil
			default:
				return testJSONResponse(http.StatusNotFound, `{"message":"not found"}`), nil
			}
		}),
	}

	// Omit PlanWorkflow, ApplyWorkflow, RecoverWorkflow to verify defaults.
	client, err := New(Config{
		AppID:          "1234",
		InstallationID: 5678,
		PrivateKeyFile: keyPath,
		Repository:     "acme/norn-fleet",
		Environment:    "staging",
		ConfigPath:     "environments/staging/nyc3/cluster.yaml",
		APIBaseURL:     "https://api.github.com",
	}, httpClient)
	if err != nil {
		t.Fatalf("New() failed: %v", err)
	}
	if client.cfg.PlanWorkflow != "plan.yml" || client.cfg.ApplyWorkflow != "apply.yml" || client.cfg.RecoverWorkflow != "recover.yml" {
		t.Fatalf("unexpected default workflows: plan=%q apply=%q recover=%q",
			client.cfg.PlanWorkflow, client.cfg.ApplyWorkflow, client.cfg.RecoverWorkflow)
	}

	approved := &Dispatch{
		PlanRunID:       91,
		PlanSHA:         planSHA,
		ApprovedHeadSHA: headSHA,
	}
	result, err := client.DispatchBoundPlan(context.Background(), planID, "staging/nyc3", true, approved, nonce)
	if err != nil {
		t.Fatalf("DispatchBoundPlan() failed: %v", err)
	}
	if result.RunID != 93 {
		t.Fatalf("RunID = %d, want 93", result.RunID)
	}
	if dispatchedPath != "/repos/acme/norn-fleet/actions/workflows/apply.yml/dispatches" {
		t.Fatalf("dispatched path = %q", dispatchedPath)
	}
	inputs, _ := dispatchedBody["inputs"].(map[string]any)
	if inputs["environment"] != "staging" || inputs["allow_destructive"] != "true" || inputs["fleet_environment"] != "staging/nyc3" {
		t.Fatalf("unexpected dispatch inputs: %#v", inputs)
	}
}
