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

type markerRequestFake struct {
	calls  int
	actor  string
	replay bool
	err    error
}

func (f *markerRequestFake) RequestExternalRemovalMarkerPlan(_ context.Context, id, candidate, actor string) (etcdstore.ExternalRemovalMarkerRequest, bool, error) {
	f.calls++
	f.actor = actor
	return etcdstore.ExternalRemovalMarkerRequest{OperationID: id, CandidateID: candidate}, f.replay, f.err
}
func (f *markerRequestFake) ReadExternalRemovalMarkerRequest(_ context.Context, id, candidate string) (etcdstore.ExternalRemovalMarkerRequest, error) {
	f.calls++
	return etcdstore.ExternalRemovalMarkerRequest{OperationID: id, CandidateID: candidate}, f.err
}

func TestExternalRemovalMarkerRequestIsInertAndRequiresManagedOperator(t *testing.T) {
	state := &markerRequestFake{}
	router := chi.NewRouter()
	path := "/operations/{operationID}/marker"
	router.Post(path, ExternalRemovalMarkerRequest(state))
	router.Get(path+"/{candidateID}", ExternalRemovalMarkerRequest(state))
	id, candidate := uuid.NewString(), uuid.NewString()
	operator := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "operator", TokenID: "operator-token", Scopes: []string{ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour)}
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "reader", TokenID: "reader-token", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method string, principal AccessPrincipal, body string, keys ...string) *httptest.ResponseRecorder {
		u := "/operations/" + id + "/marker"
		if method == http.MethodGet {
			u += "/" + candidate
		}
		req := httptest.NewRequest(method, u, strings.NewReader(body))
		for _, key := range keys {
			req.Header.Add("Idempotency-Key", key)
		}
		req = WithAccessPrincipal(req, &principal)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(http.MethodPost, reader, "", candidate); rec.Code != http.StatusForbidden || state.calls != 0 {
		t.Fatalf("reader post: %d", rec.Code)
	}
	if rec := call(http.MethodPost, operator, "", candidate, candidate); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("duplicate idempotency: %d", rec.Code)
	}
	if rec := call(http.MethodPost, operator, "{}", candidate); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("body accepted: %d", rec.Code)
	}
	if rec := call(http.MethodPost, operator, "", candidate); rec.Code != http.StatusCreated || state.actor != "operator-token" || !strings.Contains(rec.Body.String(), `"authorizesApply":false`) || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("request: %d %s", rec.Code, rec.Body)
	}
	state.replay = true
	if rec := call(http.MethodPost, operator, "", candidate); rec.Code != http.StatusOK {
		t.Fatalf("replay: %d", rec.Code)
	}
	if rec := call(http.MethodGet, reader, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"releasesFence":false`) {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	state.err = etcdstore.ErrLifecycleReservationConflict
	if rec := call(http.MethodPost, operator, "", candidate); rec.Code != http.StatusConflict {
		t.Fatalf("conflict: %d", rec.Code)
	}
	state.err = errors.New("unconfirmed")
	if rec := call(http.MethodPost, operator, "", candidate); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "reopen this candidate") {
		t.Fatalf("uncertain: %d %s", rec.Code, rec.Body)
	}
}
