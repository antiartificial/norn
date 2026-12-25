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
)

type draftRevisionFake struct {
	calls int
	err   error
}

func (f *draftRevisionFake) RecordLifecycleDraftRevision(_ context.Context, old, draft, next, actor, digest string) (etcdstore.LifecycleDraftRevision, bool, error) {
	f.calls++
	return etcdstore.LifecycleDraftRevision{PredecessorID: old, DraftID: draft, SuccessorID: next, ReportedBy: actor, DocumentDigest: digest}, false, f.err
}
func (f *draftRevisionFake) ReadLifecycleDraftRevision(_ context.Context, old, draft, next string) (etcdstore.LifecycleDraftRevision, error) {
	f.calls++
	return etcdstore.LifecycleDraftRevision{PredecessorID: old, DraftID: draft, SuccessorID: next}, f.err
}
func TestDraftRevisionRouteRequiresDedicatedVerifierAndExactInput(t *testing.T) {
	f := &draftRevisionFake{}
	router := chi.NewRouter()
	route := "/operations/{operationID}/drafts/{draftID}/successors/{successorID}"
	router.Get(route, LifecycleDraftRevision(f))
	router.Post(route, LifecycleDraftRevision(f))
	old, draft, next := uuid.NewString(), uuid.NewString(), uuid.NewString()
	path := "/operations/" + old + "/drafts/" + draft + "/successors/" + next
	writer := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-draft-revision-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleDraftRevisionVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "reader", TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method string, p AccessPrincipal, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r = WithAccessPrincipal(r, &p)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	body := `{"documentDigest":"sha256:` + strings.Repeat("a", 64) + `"}`
	if w := call(http.MethodPost, reader, body); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("reader write: %d", w.Code)
	}
	for _, bad := range []string{`{"documentDigest":"x","documentDigest":"y"}`, `{"documentDigest":null}`, `{"documentDigest":"x","extra":1}`, body + ` {}`} {
		if w := call(http.MethodPost, writer, bad); w.Code != http.StatusBadRequest || f.calls != 0 {
			t.Fatalf("invalid input: %d %s", w.Code, w.Body)
		}
	}
	expired := writer
	expired.ExpiresAt = time.Now().Add(-time.Second)
	if w := call(http.MethodPost, expired, body); w.Code != http.StatusForbidden {
		t.Fatalf("expired verifier: %d", w.Code)
	}
	if w := call(http.MethodPost, writer, body); w.Code != http.StatusCreated || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodGet, reader, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("read: %d %s", w.Code, w.Body)
	}
	f.err = errors.New("uncertain")
	if w := call(http.MethodPost, writer, body); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inspect exact readback") {
		t.Fatalf("uncertain: %d %s", w.Code, w.Body)
	}
}
func TestDraftRevisionScopeRequiresDedicatedIdentity(t *testing.T) {
	name := "fleet-lifecycle-draft-revision-verifier:work-staging"
	if _, err := NewManagedAccessTokenRecord(name, []string{ScopeFleetLifecycleDraftRevisionVerify}, time.Hour, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		scopes []string
	}{{"other", []string{ScopeFleetLifecycleDraftRevisionVerify}}, {name, []string{ScopeFleetLifecycleDraftRevisionVerify, ScopeAPIRead}}} {
		if _, err := NewManagedAccessTokenRecord(test.name, test.scopes, time.Hour, time.Now()); err == nil {
			t.Fatal("invalid identity or combined scope accepted")
		}
	}
}
