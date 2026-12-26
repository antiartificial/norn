package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
)

type containedHistoryReaderFake struct {
	history etcdstore.ContainedHistory
	err     error
	calls   int
	id      string
}

func (s *containedHistoryReaderFake) ReadContainedHistory(_ context.Context, id string) (etcdstore.ContainedHistory, error) {
	s.calls++
	s.id = id
	return s.history, s.err
}

func containedHistoryRequest(handler http.HandlerFunc, method, path, body string, principal *AccessPrincipal) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.Method(method, "/contained/operations/{operationID}/start-history", handler)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if principal != nil {
		req = WithAccessPrincipal(req, principal)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func containedHistoryReaderPrincipal() *AccessPrincipal {
	return &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "operator", TokenID: "reader", Scopes: []string{ScopeAPIRead}}
}

func TestFleetContainedStartHistoryReadsOnlyAfterManagedReaderAndContainedTarget(t *testing.T) {
	id := uuid.NewString()
	state := &containedHistoryReaderFake{history: etcdstore.ContainedHistory{SchemaVersion: "norn.contained-lifecycle-start-history/v1", OperationID: id}}
	targetCalls := 0
	target := func(_ http.ResponseWriter, _ *http.Request, gotState any, gotID string) bool {
		targetCalls++
		if gotState != state || gotID != id || state.calls != 0 {
			t.Fatalf("target check ordering: state=%T id=%q reads=%d", gotState, gotID, state.calls)
		}
		return true
	}
	rec := containedHistoryRequest(fleetContainedStartHistory(state, target), http.MethodGet, "/contained/operations/"+id+"/start-history", "", containedHistoryReaderPrincipal())
	if rec.Code != http.StatusOK || targetCalls != 1 || state.calls != 1 || state.id != id {
		t.Fatalf("history read: status=%d target=%d reads=%d id=%q body=%s", rec.Code, targetCalls, state.calls, state.id, rec.Body)
	}
	if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") || !strings.Contains(rec.Body.String(), `"authorizesApply":false`) || !strings.Contains(rec.Body.String(), `"releasesFence":false`) {
		t.Fatalf("unsafe response: cache=%q body=%s", rec.Header().Get("Cache-Control"), rec.Body)
	}
}

func TestFleetContainedStartHistoryRejectsUnauthorizedAndInvalidReads(t *testing.T) {
	id := uuid.NewString()
	reader := containedHistoryReaderPrincipal()
	verifier := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-contained-review-verifier:qualification", TokenID: "verifier", Scopes: []string{ScopeFleetContainedReviewVerify}}
	mixedVerifier := *verifier
	mixedVerifier.Scopes = []string{ScopeFleetContainedReviewVerify, ScopeAPIRead}
	ci := *reader
	ci.CI = &CIIdentity{}
	legacy := *reader
	legacy.Source = AccessPrincipalSourceUnmanagedLegacy
	legacy.Legacy = true

	tests := []struct {
		name      string
		method    string
		path      string
		body      string
		principal *AccessPrincipal
		status    int
	}{
		{name: "unauthenticated", method: http.MethodGet, path: "/contained/operations/" + id + "/start-history", principal: nil, status: http.StatusUnauthorized},
		{name: "verifier", method: http.MethodGet, path: "/contained/operations/" + id + "/start-history", principal: verifier, status: http.StatusForbidden},
		{name: "mixed verifier", method: http.MethodGet, path: "/contained/operations/" + id + "/start-history", principal: &mixedVerifier, status: http.StatusForbidden},
		{name: "CI", method: http.MethodGet, path: "/contained/operations/" + id + "/start-history", principal: &ci, status: http.StatusForbidden},
		{name: "legacy", method: http.MethodGet, path: "/contained/operations/" + id + "/start-history", principal: &legacy, status: http.StatusForbidden},
		{name: "method", method: http.MethodPost, path: "/contained/operations/" + id + "/start-history", principal: reader, status: http.StatusMethodNotAllowed},
		{name: "query", method: http.MethodGet, path: "/contained/operations/" + id + "/start-history?cursor=x", principal: reader, status: http.StatusBadRequest},
		{name: "body", method: http.MethodGet, path: "/contained/operations/" + id + "/start-history", body: `{}`, principal: reader, status: http.StatusBadRequest},
		{name: "noncanonical ID", method: http.MethodGet, path: "/contained/operations/" + strings.ToUpper(id) + "/start-history", principal: reader, status: http.StatusBadRequest},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			state := &containedHistoryReaderFake{}
			targetCalls := 0
			target := func(http.ResponseWriter, *http.Request, any, string) bool { targetCalls++; return true }
			rec := containedHistoryRequest(fleetContainedStartHistory(state, target), test.method, test.path, test.body, test.principal)
			if rec.Code != test.status || targetCalls != 0 || state.calls != 0 {
				t.Fatalf("status=%d want=%d target=%d reads=%d body=%s", rec.Code, test.status, targetCalls, state.calls, rec.Body)
			}
		})
	}
}

func TestFleetContainedStartHistoryFailsClosedOnTargetAndReadErrors(t *testing.T) {
	id := uuid.NewString()
	tests := []struct {
		name       string
		state      *containedHistoryReaderFake
		targetPass bool
		status     int
		reads      int
	}{
		{name: "identity mismatch", state: &containedHistoryReaderFake{}, targetPass: false, status: http.StatusForbidden, reads: 0},
		{name: "not found", state: &containedHistoryReaderFake{err: etcdstore.ErrNotFound}, targetPass: true, status: http.StatusNotFound, reads: 1},
		{name: "invalid history", state: &containedHistoryReaderFake{err: etcdstore.ErrLifecycleReservationConflict}, targetPass: true, status: http.StatusServiceUnavailable, reads: 1},
		{name: "read failure", state: &containedHistoryReaderFake{err: errors.New("offline read failed")}, targetPass: true, status: http.StatusServiceUnavailable, reads: 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := func(w http.ResponseWriter, r *http.Request, _ any, _ string) bool {
				if !test.targetPass {
					WriteControlProblem(w, r, http.StatusForbidden, "contained_review_target_forbidden", "verified isolated review scope required")
				}
				return test.targetPass
			}
			rec := containedHistoryRequest(fleetContainedStartHistory(test.state, target), http.MethodGet, "/contained/operations/"+id+"/start-history", "", containedHistoryReaderPrincipal())
			if rec.Code != test.status || test.state.calls != test.reads {
				t.Fatalf("status=%d want=%d reads=%d want=%d body=%s", rec.Code, test.status, test.state.calls, test.reads, rec.Body)
			}
		})
	}
}

func TestFleetContainedStartHistoryRequiresAvailableStoreAndTargetCheck(t *testing.T) {
	id := uuid.NewString()
	path := "/contained/operations/" + id + "/start-history"
	if rec := containedHistoryRequest(fleetContainedStartHistory(nil, func(http.ResponseWriter, *http.Request, any, string) bool { return true }), http.MethodGet, path, "", containedHistoryReaderPrincipal()); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil store: status=%d body=%s", rec.Code, rec.Body)
	}
	state := &containedHistoryReaderFake{}
	if rec := containedHistoryRequest(fleetContainedStartHistory(state, nil), http.MethodGet, path, "", containedHistoryReaderPrincipal()); rec.Code != http.StatusServiceUnavailable || state.calls != 0 {
		t.Fatalf("nil target: status=%d reads=%d body=%s", rec.Code, state.calls, rec.Body)
	}
}

func TestFleetContainedStartHistoryRejectsSubstitutedResponse(t *testing.T) {
	id := uuid.NewString()
	for _, record := range []etcdstore.ContainedHistory{
		{SchemaVersion: "norn.contained-lifecycle-start-history/v1", OperationID: uuid.NewString()},
		{SchemaVersion: "norn.contained-lifecycle-start-history/v1", OperationID: id, AuthorizesApply: true},
		{SchemaVersion: "norn.contained-lifecycle-start-history/v1", OperationID: id, ReleasesFence: true},
		{SchemaVersion: "other", OperationID: id},
	} {
		state := &containedHistoryReaderFake{history: record}
		check := func(http.ResponseWriter, *http.Request, any, string) bool { return true }
		rec := containedHistoryRequest(fleetContainedStartHistory(state, check), http.MethodGet, "/contained/operations/"+id+"/start-history", "", containedHistoryReaderPrincipal())
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("unexpected status %d", rec.Code)
		}
	}
}
