package handler

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"norn/v2/api/etcdstore"
	"strings"
	"testing"
	"time"
)

type topologyDiagnosticFake struct{ calls int }

func (f *topologyDiagnosticFake) ReadLifecycleTopologyDraftDiagnostic(_ context.Context, op, id string) (etcdstore.LifecycleTopologyDraftDiagnostic, error) {
	f.calls++
	return etcdstore.LifecycleTopologyDraftDiagnostic{OperationID: op, DraftID: id}, nil
}
func (f *topologyDiagnosticFake) RecordLifecycleTopologyDraftDiagnostic(_ context.Context, op, id, actor, code string) (etcdstore.LifecycleTopologyDraftDiagnostic, error) {
	f.calls++
	return etcdstore.LifecycleTopologyDraftDiagnostic{OperationID: op, DraftID: id, ReportedBy: actor, Code: code}, nil
}
func TestLifecycleTopologyDiagnosticScopesAndInput(t *testing.T) {
	f := &topologyDiagnosticFake{}
	router := chi.NewRouter()
	path := "/operations/{operationID}/drafts/{draftID}/diagnostic"
	router.Get(path, LifecycleTopologyDraftDiagnostic(f))
	router.Post(path, LifecycleTopologyDraftDiagnostic(f))
	op, id := uuid.NewString(), uuid.NewString()
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	verifier := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-topology-draft-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleTopologyDraftVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method, body string, p AccessPrincipal) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/operations/"+op+"/drafts/"+id+"/diagnostic", strings.NewReader(body))
		r = WithAccessPrincipal(r, &p)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call(http.MethodPost, `{"code":"draft_unconfirmed"}`, reader); w.Code != 403 || f.calls != 0 {
		t.Fatalf("reader write: %d", w.Code)
	}
	for _, body := range []string{`{"code":"draft_unconfirmed","code":"publication_unconfirmed"}`, `{"code":null}`, `{"code":"draft_unconfirmed","other":1}`} {
		if w := call(http.MethodPost, body, verifier); w.Code != 400 || f.calls != 0 {
			t.Fatalf("invalid input: %d %s", w.Code, w.Body)
		}
	}
	if w := call(http.MethodPost, `{"code":"publication_unconfirmed"}`, verifier); w.Code != 201 || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("record: %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodGet, "", reader); w.Code != 200 {
		t.Fatalf("read: %d", w.Code)
	}
}
