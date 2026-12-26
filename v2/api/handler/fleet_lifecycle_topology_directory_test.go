package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
)

type topologyDirectoryFake struct{ calls int }

func (f *topologyDirectoryFake) ListLifecycleTopologyRequestsForOperation(_ context.Context, _, _ string) ([]etcdstore.LifecycleTopologyDraftRequest, string, error) {
	f.calls++
	return []etcdstore.LifecycleTopologyDraftRequest{}, "", nil
}
func TestLifecycleTopologyDirectoryRequiresReaderAndExactQuery(t *testing.T) {
	f := &topologyDirectoryFake{}
	r := chi.NewRouter()
	r.Get("/operations/{operationID}/requests", LifecycleTopologyDirectory(f))
	id := uuid.NewString()
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	operator := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", Scopes: []string{ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(p AccessPrincipal, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = WithAccessPrincipal(req, &p)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	path := "/operations/" + id + "/requests"
	if w := call(operator, path); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("scope: %d", w.Code)
	}
	if w := call(reader, path+"?cursor=a&cursor=b"); w.Code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("query: %d", w.Code)
	}
	if w := call(reader, path); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"authorizesApply":false`) || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("directory: %d %s", w.Code, w.Body)
	}
}
