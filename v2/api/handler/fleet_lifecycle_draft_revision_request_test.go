package handler

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http/httptest"
	"norn/v2/api/etcdstore"
	"strings"
	"testing"
	"time"
)

type revisionRequestFake struct {
	calls int
	err   error
}

func (f *revisionRequestFake) RequestLifecycleDraftRevision(_ context.Context, a, b, c, actor string) (etcdstore.LifecycleDraftRevisionRequest, bool, error) {
	f.calls++
	return etcdstore.LifecycleDraftRevisionRequest{PredecessorID: a, DraftID: b, SuccessorID: c, RequestedBy: actor}, false, f.err
}
func (f *revisionRequestFake) ReadLifecycleDraftRevisionRequest(_ context.Context, a, b, c string) (etcdstore.LifecycleDraftRevisionRequest, error) {
	f.calls++
	return etcdstore.LifecycleDraftRevisionRequest{PredecessorID: a, DraftID: b, SuccessorID: c}, f.err
}
func (f *revisionRequestFake) ListLifecycleDraftRevisionRequests(_ context.Context, _ string) ([]etcdstore.LifecycleDraftRevisionRequest, string, error) {
	f.calls++
	return []etcdstore.LifecycleDraftRevisionRequest{}, "", f.err
}
func TestDraftRevisionRequestAuthorizationAndQueue(t *testing.T) {
	f := &revisionRequestFake{}
	router := chi.NewRouter()
	route := "/operations/{operationID}/drafts/{draftID}/successors/{successorID}"
	router.Get(route, LifecycleDraftRevisionRequest(f))
	router.Post(route, LifecycleDraftRevisionRequest(f))
	router.Get("/queue", LifecycleDraftRevisionQueue(f))
	old, draft, next := uuid.NewString(), uuid.NewString(), uuid.NewString()
	path := "/operations/" + old + "/drafts/" + draft + "/successors/" + next
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	operator := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", Scopes: []string{ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour)}
	verifier := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-draft-revision-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleDraftRevisionVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method, url, body string, p AccessPrincipal, actor string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, url, strings.NewReader(body))
		if actor != "" {
			r.Header.Set("X-Norn-Lifecycle-Request-Actor", actor)
		}
		r = WithAccessPrincipal(r, &p)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call("POST", path, "", reader, ""); w.Code != 403 || f.calls != 0 {
		t.Fatalf("reader write: %d", w.Code)
	}
	if w := call("POST", path, "", operator, strings.Repeat("a", 64)); w.Code != 409 || f.calls != 0 {
		t.Fatalf("changed actor: %d", w.Code)
	}
	if w := call("POST", path, "x", operator, ""); w.Code != 400 || f.calls != 0 {
		t.Fatalf("nonempty body: %d", w.Code)
	}
	if w := call("POST", path, "", operator, ""); w.Code != 201 || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("request: %d %s", w.Code, w.Body)
	}
	if w := call("GET", path, "", reader, ""); w.Code != 200 {
		t.Fatalf("read: %d", w.Code)
	}
	if w := call("GET", "/queue", "", reader, ""); w.Code != 403 {
		t.Fatalf("queue reader: %d", w.Code)
	}
	if w := call("GET", "/queue?cursor=a&cursor=b", "", verifier, ""); w.Code != 400 {
		t.Fatalf("queue cursor: %d", w.Code)
	}
	if w := call("GET", "/queue", "", verifier, ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("queue: %d %s", w.Code, w.Body)
	}
	f.err = errors.New("unknown")
	if w := call("POST", path, "", operator, ""); w.Code != 503 || !strings.Contains(w.Body.String(), "reopen exact readback") {
		t.Fatalf("unconfirmed: %d %s", w.Code, w.Body)
	}
}
