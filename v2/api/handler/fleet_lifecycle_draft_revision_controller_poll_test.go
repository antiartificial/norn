package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"norn/v2/api/etcdstore"
	"strings"
	"testing"
	"time"
)

type draftRevisionPollFake struct {
	status string
	writes int
}

func (f *draftRevisionPollFake) ReadLifecycleDraftRevisionControllerPoll(context.Context) (etcdstore.LifecycleDraftRevisionControllerPoll, error) {
	return etcdstore.LifecycleDraftRevisionControllerPoll{}, etcdstore.ErrNotFound
}
func (f *draftRevisionPollFake) RecordLifecycleDraftRevisionControllerPoll(_ context.Context, actor, status string) (etcdstore.LifecycleDraftRevisionControllerPoll, error) {
	f.writes++
	f.status = status
	return etcdstore.LifecycleDraftRevisionControllerPoll{SchemaVersion: "norn.fleet-lifecycle-draft-revision-controller-poll/v1", ReportedBy: actor, Status: status, RecordedAt: time.Now()}, nil
}
func TestLifecycleDraftRevisionControllerPollScopesAndInput(t *testing.T) {
	f := &draftRevisionPollFake{}
	read := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	writer := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-draft-revision-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleDraftRevisionVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method, body string, p AccessPrincipal) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/poll", strings.NewReader(body))
		r = WithAccessPrincipal(r, &p)
		w := httptest.NewRecorder()
		FleetLifecycleDraftRevisionControllerPoll(f)(w, r)
		return w
	}
	if w := call(http.MethodGet, "", read); w.Code != 200 || !strings.Contains(w.Body.String(), `"never_recorded"`) || !strings.Contains(w.Body.String(), `"releasesFence":false`) {
		t.Fatalf("empty %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodPost, `{"status":"poll_completed"}`, read); w.Code != 403 || f.writes != 0 {
		t.Fatalf("reader write %d", w.Code)
	}
	for _, bad := range []string{`{"status":"poll_completed","status":"poll_failed"}`, `{"status":"poll_failed","x":1}`, `{"status":null}`} {
		if w := call(http.MethodPost, bad, writer); w.Code != 400 || f.writes != 0 {
			t.Fatalf("invalid %d %s", w.Code, w.Body)
		}
	}
	if w := call(http.MethodPost, `{"status":"poll_incomplete"}`, writer); w.Code != 201 || f.status != "poll_incomplete" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("write %d %s", w.Code, w.Body)
	}
}
