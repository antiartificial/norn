package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet"
)

type topologyRequestFake struct {
	calls int
	err   error
}

func (f *topologyRequestFake) ListLifecycleTopologyDraftRequests(_ context.Context, _ string) ([]etcdstore.LifecycleTopologyDraftRequest, string, error) {
	f.calls++
	return []etcdstore.LifecycleTopologyDraftRequest{}, "", f.err
}

func (f *topologyRequestFake) RequestLifecycleTopologyDraft(_ context.Context, op, id, actor string, change fleet.PoolProposal) (etcdstore.LifecycleTopologyDraftRequest, bool, error) {
	f.calls++
	return etcdstore.LifecycleTopologyDraftRequest{OperationID: op, DraftID: id, RequestedBy: actor, Change: change}, false, f.err
}
func (f *topologyRequestFake) ReadLifecycleTopologyDraftRequest(_ context.Context, op, id string) (etcdstore.LifecycleTopologyDraftRequest, error) {
	f.calls++
	return etcdstore.LifecycleTopologyDraftRequest{OperationID: op, DraftID: id}, f.err
}
func TestLifecycleTopologyRequestInputAndScopes(t *testing.T) {
	f := &topologyRequestFake{}
	router := chi.NewRouter()
	route := "/operations/{operationID}/requests/{draftID}"
	router.Get(route, LifecycleTopologyRequest(f))
	router.Post(route, LifecycleTopologyRequest(f))
	op, id := uuid.NewString(), uuid.NewString()
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	operator := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", Scopes: []string{ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method string, p AccessPrincipal, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/operations/"+op+"/requests/"+id, strings.NewReader(body))
		r = WithAccessPrincipal(r, &p)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	body := `{"change":{"pool":"app","desired":3}}`
	changed := httptest.NewRequest(http.MethodPost, "/operations/"+op+"/requests/"+id, strings.NewReader(body))
	changed.Header.Set("X-Norn-Lifecycle-Request-Actor", strings.Repeat("a", 64))
	changed = WithAccessPrincipal(changed, &operator)
	changedResponse := httptest.NewRecorder()
	router.ServeHTTP(changedResponse, changed)
	if changedResponse.Code != http.StatusConflict || f.calls != 0 {
		t.Fatalf("changed actor %d", changedResponse.Code)
	}
	if w := call(http.MethodPost, reader, body); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("reader write %d", w.Code)
	}
	for _, bad := range []string{`{"change":{"pool":"app","desired":3,"desired":4}}`, `{"change":{"pool":"app","desired":null}}`, `{"change":{"pool":"app"}}`, `{"change":{"pool":"app","unknown":4}}`, body + ` {}`} {
		if w := call(http.MethodPost, operator, bad); w.Code != http.StatusBadRequest || f.calls != 0 {
			t.Fatalf("invalid %d %s", w.Code, w.Body)
		}
	}
	if w := call(http.MethodPost, operator, body); w.Code != http.StatusCreated || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("write %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodGet, reader, ""); w.Code != http.StatusOK {
		t.Fatalf("read %d %s", w.Code, w.Body)
	}
	f.err = errors.New("lost")
	if w := call(http.MethodPost, operator, body); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "reopen the exact draft ID") {
		t.Fatalf("unconfirmed %d %s", w.Code, w.Body)
	}
}

func TestLifecycleTopologyQueueRequiresDedicatedVerifier(t *testing.T) {
	f := &topologyRequestFake{}
	read := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	verifier := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-topology-draft-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleTopologyDraftVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(p AccessPrincipal, query string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/queue"+query, nil)
		r = WithAccessPrincipal(r, &p)
		w := httptest.NewRecorder()
		LifecycleTopologyRequestQueue(f)(w, r)
		return w
	}
	if w := call(read, ""); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("reader: %d", w.Code)
	}
	if w := call(verifier, "?cursor=a&cursor=b"); w.Code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("cursor: %d", w.Code)
	}
	if w := call(verifier, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"authorizesApply":false`) || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("queue: %d %s", w.Code, w.Body)
	}
}
