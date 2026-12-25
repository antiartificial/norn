package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"norn/v2/api/handler"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchreview"
)

func TestGuidedInboxRequiresSeparateAdmin(t *testing.T) {
	cfg, path, _ := launchFixture(t)
	const payload = `{"intent":{"name":"go-http","source":"https://github.com/example/norn-demo.git","environment":"local","workloads":[]},"ref":"main","mappings":{}}`
	request := httptest.NewRequest(http.MethodPost, "/api/v1/launch/reviews", bytes.NewBufferString(payload))
	request.Header.Set("Content-Type", "application/json")
	request = handler.WithAccessPrincipal(request, &handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: "operator", TokenID: "operator", Scopes: []string{handler.ScopeAPIWrite}})
	response := httptest.NewRecorder()
	launchRouter(t, path).ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("create review: %d %s", response.Code, response.Body)
	}
	var review launchreview.Review
	if err := json.Unmarshal(response.Body.Bytes(), &review); err != nil {
		t.Fatal(err)
	}
	approvals := filepath.Join(cfg.StateDir, "approvals")
	if _, err := launchapproval.Apply(t.Context(), approvals, launchapproval.Input{ReviewID: review.ID, Digest: review.Digest, Action: "request", Actor: "author", Key: "request"}, func(context.Context) error { return nil }, nil); err != nil {
		t.Fatal(err)
	}

	call := func(token string, scopes ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/v1/launch/inbox", nil)
		r = handler.WithAccessPrincipal(r, &handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: token, TokenID: token, Scopes: scopes})
		w := httptest.NewRecorder()
		launchRouter(t, path).ServeHTTP(w, r)
		return w
	}
	if got := call("operator", handler.ScopeAPIRead); got.Code != http.StatusForbidden {
		t.Fatalf("non-admin status = %d, want 403", got.Code)
	}
	if got := call("alternate", handler.ScopeAdmin); got.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(got.Body.Bytes()), []byte(`{"reviews":[]}`)) {
		t.Fatalf("requester's alternate credential saw own request: %d %s", got.Code, got.Body)
	}
	got := call("different", handler.ScopeAdmin)
	if got.Code != http.StatusOK {
		t.Fatalf("separate admin status = %d: %s", got.Code, got.Body)
	}
	var envelope struct {
		Reviews []launchSummary `json:"reviews"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if len(envelope.Reviews) != 1 || envelope.Reviews[0].ReviewID != review.ID || envelope.Reviews[0].Requester != "author" || envelope.Reviews[0].Status != "pending" {
		t.Fatalf("unexpected inbox: %#v", envelope.Reviews)
	}
}
