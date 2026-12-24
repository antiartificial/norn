package launchreview

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	c "norn/v2/api/internal/launchcontract"
)

const resolvedRevision = "0123456789abcdef0123456789abcdef01234567"

func TestCreateAndGetReviewAcrossHandlerRestart(t *testing.T) {
	dir := t.TempDir()
	planCalls := 0
	plan := func(_ context.Context, request Request) (c.Scenario, []string, error) {
		planCalls++
		if request.Ref != "main" || request.Mappings["web"] != "Dockerfile" {
			t.Fatalf("unexpected request: %#v", request)
		}
		return scenario(request.Intent, resolvedRevision), []string{"web"}, nil
	}
	h := Handler(dir, scope("tenant-a"), plan)

	request := httptest.NewRequest(http.MethodPost, collectionPath, strings.NewReader(`{
		"intent":{"name":"sample","source":"https://example.test/repo.git","revision":"","environment":"dev","workloads":[]},
		"ref":"main","mappings":{"web":"Dockerfile"}
	}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST status = %d, body = %s", response.Code, response.Body.String())
	}
	var created Review
	decodeJSON(t, response, &created)
	if created.ID == "" || !strings.HasPrefix(created.Digest, "sha256:") {
		t.Fatalf("created review lacks identity: %#v", created)
	}
	if created.Scenario.Plan.Intent.Revision != resolvedRevision {
		t.Fatalf("resolved revision = %q", created.Scenario.Plan.Intent.Revision)
	}

	restarted := Handler(dir, scope("tenant-a"), func(context.Context, Request) (c.Scenario, []string, error) {
		t.Fatal("GET called planner")
		return c.Scenario{}, nil, nil
	})
	get := httptest.NewRequest(http.MethodGet, collectionPath+"/"+created.ID, nil)
	getResponse := httptest.NewRecorder()
	restarted.ServeHTTP(getResponse, get)
	if getResponse.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body = %s", getResponse.Code, getResponse.Body.String())
	}
	var loaded Review
	decodeJSON(t, getResponse, &loaded)
	if loaded.ID != created.ID || loaded.Digest != created.Digest || planCalls != 1 {
		t.Fatalf("loaded review = %#v, plan calls = %d", loaded, planCalls)
	}
	loadedReview, loadedRequest, err := Load(dir, "tenant-a", created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loadedReview.ID != loaded.ID || loadedReview.Digest != loaded.Digest || loadedRequest.Ref != "main" || loadedRequest.Mappings["web"] != "Dockerfile" {
		t.Fatalf("Load returned review = %#v, request = %#v", loadedReview, loadedRequest)
	}
}

func TestLoadPreservesOriginalRequestWhenPlannerMutatesItsCopy(t *testing.T) {
	dir := t.TempDir()
	h := Handler(dir, scope("tenant"), func(_ context.Context, request Request) (c.Scenario, []string, error) {
		request.Mappings["web"] = "changed/Dockerfile"
		request.Intent.Workloads = append(request.Intent.Workloads, c.Workload{Name: "changed"})
		return scenario(request.Intent, resolvedRevision), []string{"web"}, nil
	})
	created := createReview(t, h)

	_, loaded, err := Load(dir, "tenant", created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Mappings["web"] != "Dockerfile" || len(loaded.Intent.Workloads) != 0 {
		t.Fatalf("stored request was changed by planner: %#v", loaded)
	}
}

func TestLoadRejectsTamperedOrMissingInputWhileGetStillWorks(t *testing.T) {
	t.Run("tampered", func(t *testing.T) {
		dir := t.TempDir()
		h := Handler(dir, scope("tenant"), successfulPlan)
		created := createReview(t, h)
		path := filepath.Join(h.(*handler).scopeDir("tenant"), created.ID+inputFileSuffix)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tampered := strings.Replace(string(data), `"ref":"main"`, `"ref":"other"`, 1)
		if tampered == string(data) {
			t.Fatal("test fixture did not contain request ref")
		}
		if err := os.WriteFile(path, []byte(tampered), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(dir, "tenant", created.ID); err == nil {
			t.Fatal("Load accepted tampered input")
		}
	})

	t.Run("missing or legacy", func(t *testing.T) {
		dir := t.TempDir()
		h := Handler(dir, scope("tenant"), successfulPlan)
		created := createReview(t, h)
		path := filepath.Join(h.(*handler).scopeDir("tenant"), created.ID+inputFileSuffix)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Load(dir, "tenant", created.ID); err == nil {
			t.Fatal("Load accepted review without original input")
		}

		response := httptest.NewRecorder()
		h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, collectionPath+"/"+created.ID, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("legacy GET status = %d, body = %s", response.Code, response.Body.String())
		}
	})
}

func TestReviewIsIsolatedByAuthorizedScope(t *testing.T) {
	dir := t.TempDir()
	h := Handler(dir, scope("tenant-a"), successfulPlan)
	created := createReview(t, h)

	other := Handler(dir, scope("tenant-b"), successfulPlan)
	request := httptest.NewRequest(http.MethodGet, collectionPath+"/"+created.ID, nil)
	response := httptest.NewRecorder()
	other.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("cross-scope GET status = %d, want 404", response.Code)
	}
}

func TestCreateRejectsUnknownAndOversizedInputBeforePlanning(t *testing.T) {
	called := false
	h := Handler(t.TempDir(), scope("tenant"), func(context.Context, Request) (c.Scenario, []string, error) {
		called = true
		return c.Scenario{}, nil, nil
	})
	tests := []struct {
		name string
		body string
	}{
		{"top-level unknown", `{"intent":{"workloads":[]},"ref":"main","mappings":{},"checks":{}}`},
		{"nested unknown", `{"intent":{"workloads":[],"secretKeys":[]},"ref":"main","mappings":{}}`},
		{"path escape", `{"intent":{"workloads":[]},"ref":"main","mappings":{"web":"../Dockerfile"}}`},
		{"second value", `{"intent":{"workloads":[]},"ref":"main","mappings":{}} {}`},
		{"oversized", `{"intent":{"workloads":[]},"ref":"main","mappings":{},"padding":"` + strings.Repeat("x", maxRequestBody) + `"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, collectionPath, strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			h.ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
			}
		})
	}
	if called {
		t.Fatal("planner called for invalid input")
	}
}

func TestCreateRequiresResolvedRevisionAndDoesNotPersistFailure(t *testing.T) {
	dir := t.TempDir()
	h := Handler(dir, scope("tenant"), func(_ context.Context, request Request) (c.Scenario, []string, error) {
		return scenario(request.Intent, "main"), nil, nil
	})
	request := validCreateRequest()
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("persisted entries after rejected plan: %v", entries)
	}
}

func TestGetDetectsStoredReviewTampering(t *testing.T) {
	dir := t.TempDir()
	h := Handler(dir, scope("tenant"), successfulPlan)
	created := createReview(t, h)
	path := filepath.Join(h.(*handler).scopeDir("tenant"), created.ID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(data), `"candidates":["web"]`, `"candidates":["worker"]`, 1)
	if tampered == string(data) {
		t.Fatal("test fixture did not contain candidate JSON")
	}
	if err := os.WriteFile(path, []byte(tampered), 0600); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodGet, collectionPath+"/"+created.ID, nil)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("tampered GET status = %d, body = %s", response.Code, response.Body.String())
	}
}

func TestAuthorizationAndExactRoutes(t *testing.T) {
	authErr := errors.New("denied")
	h := Handler(t.TempDir(), func(*http.Request) (string, error) { return "", authErr }, successfulPlan)
	request := httptest.NewRequest(http.MethodGet, collectionPath+"/not-an-id", nil)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("authorization status = %d", response.Code)
	}

	notFound := httptest.NewRecorder()
	h.ServeHTTP(notFound, httptest.NewRequest(http.MethodGet, "/api/v1/launch/other", nil))
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("unrelated route status = %d", notFound.Code)
	}
}

func successfulPlan(_ context.Context, request Request) (c.Scenario, []string, error) {
	return scenario(request.Intent, resolvedRevision), []string{"web"}, nil
}

func scenario(intent c.Intent, revision string) c.Scenario {
	intent.Revision = revision
	return c.Scenario{
		Version: c.Version,
		Plan:    c.Plan{Intent: intent},
	}
}

func scope(value string) func(*http.Request) (string, error) {
	return func(*http.Request) (string, error) { return value, nil }
}

func validCreateRequest() *http.Request {
	request := httptest.NewRequest(http.MethodPost, collectionPath, strings.NewReader(`{
		"intent":{"name":"sample","source":"https://example.test/repo.git","revision":"","environment":"dev","workloads":[]},
		"ref":"main","mappings":{"web":"Dockerfile"}
	}`))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func createReview(t *testing.T, h http.Handler) Review {
	t.Helper()
	response := httptest.NewRecorder()
	h.ServeHTTP(response, validCreateRequest())
	if response.Code != http.StatusOK {
		t.Fatalf("POST status = %d, body = %s", response.Code, response.Body.String())
	}
	var review Review
	decodeJSON(t, response, &review)
	return review
}

func decodeJSON(t *testing.T, response *httptest.ResponseRecorder, value any) {
	t.Helper()
	if err := json.NewDecoder(response.Body).Decode(value); err != nil {
		t.Fatal(err)
	}
}
