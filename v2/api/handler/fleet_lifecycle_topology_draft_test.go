package handler

import (
	"bytes"
	"context"
	"encoding/json"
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

type topologyDraftFake struct {
	calls int
	err   error
}

func (f *topologyDraftFake) RecordLifecycleTopologyDraft(_ context.Context, op, id, actor string, source []byte, sourceDigest, resultDigest string, change fleet.PoolProposal) (etcdstore.LifecycleTopologyDraft, bool, error) {
	f.calls++
	return etcdstore.LifecycleTopologyDraft{OperationID: op, DraftID: id, ReportedBy: actor, RequiresNewCommit: true}, false, f.err
}
func (f *topologyDraftFake) ReadLifecycleTopologyDraft(_ context.Context, op, id string) (etcdstore.LifecycleTopologyDraft, error) {
	f.calls++
	return etcdstore.LifecycleTopologyDraft{OperationID: op, DraftID: id, RequiresNewCommit: true}, f.err
}
func TestLifecycleTopologyDraftScopesAndInput(t *testing.T) {
	f := &topologyDraftFake{}
	router := chi.NewRouter()
	path := "/operations/{operationID}/drafts/{draftID}"
	router.Get(path, LifecycleTopologyDraft(f))
	router.Post(path, LifecycleTopologyDraft(f))
	op, id := uuid.NewString(), uuid.NewString()
	p := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-topology-draft-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleTopologyDraftVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	read := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "operator", TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	body := `{"source":"eA==","sourceDigest":"a","resultDigest":"b","change":{"pool":"app","desired":3}}`
	call := func(method string, principal AccessPrincipal, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/operations/"+op+"/drafts/"+id, strings.NewReader(body))
		r = WithAccessPrincipal(r, &principal)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call(http.MethodPost, read, body); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("reader write: %d", w.Code)
	}
	for _, bad := range []string{strings.Replace(body, `"desired":3`, `"desired":3,"desired":4`, 1), strings.Replace(body, `"desired":3`, `"desired":null`, 1), strings.Replace(body, `"desired":3`, `"evil":3`, 1), body + ` {}`} {
		if w := call(http.MethodPost, p, bad); w.Code != http.StatusBadRequest || f.calls != 0 {
			t.Fatalf("invalid body: %d %s", w.Code, w.Body)
		}
	}
	large, _ := json.Marshal(map[string]any{"source": bytes.Repeat([]byte("x"), 20000), "sourceDigest": "a", "resultDigest": "b", "change": map[string]any{"pool": "app", "desired": 3}})
	if w := call(http.MethodPost, p, string(large)); w.Code != http.StatusCreated {
		t.Fatalf("bounded large source rejected: %d", w.Code)
	}
	if w := call(http.MethodPost, p, body); w.Code != http.StatusCreated || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodGet, read, ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"requiresNewCommit":true`) {
		t.Fatalf("read: %d %s", w.Code, w.Body)
	}
	f.err = errors.New("uncertain")
	if w := call(http.MethodPost, p, body); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "inspect exact readback") {
		t.Fatalf("uncertain: %d %s", w.Code, w.Body)
	}
}
func TestTopologyDraftScopeRequiresDedicatedIdentity(t *testing.T) {
	name := "fleet-lifecycle-topology-draft-verifier:work-staging"
	if _, err := NewManagedAccessTokenRecord(name, []string{ScopeFleetLifecycleTopologyDraftVerify}, time.Hour, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		name   string
		scopes []string
	}{{"other", []string{ScopeFleetLifecycleTopologyDraftVerify}}, {name, []string{ScopeFleetLifecycleTopologyDraftVerify, ScopeAPIRead}}} {
		if _, err := NewManagedAccessTokenRecord(v.name, v.scopes, time.Hour, time.Now()); err == nil {
			t.Fatal("scope accepted for invalid identity")
		}
	}
}
