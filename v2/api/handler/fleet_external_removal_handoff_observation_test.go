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

type handoffObservationFake struct {
	calls int
	err   error
}

func (f *handoffObservationFake) RecordExternalRemovalHandoffObservation(_ context.Context, id, inspector string, e etcdstore.ExternalRemovalHandoffEvidence) (etcdstore.ExternalRemovalHandoffObservation, error) {
	f.calls++
	return etcdstore.ExternalRemovalHandoffObservation{OperationID: id, ReportedBy: inspector, Evidence: e}, f.err
}
func (f *handoffObservationFake) ReadExternalRemovalHandoffObservation(_ context.Context, id string) (etcdstore.ExternalRemovalHandoffObservation, error) {
	f.calls++
	return etcdstore.ExternalRemovalHandoffObservation{OperationID: id}, f.err
}

func TestExternalRemovalHandoffObservationRequiresDedicatedInspector(t *testing.T) {
	state := &handoffObservationFake{}
	router := chi.NewRouter()
	path := "/operations/{operationID}/handoff"
	router.Post(path, ExternalRemovalHandoffObservation(state))
	router.Get(path, ExternalRemovalHandoffObservation(state))
	id := uuid.NewString()
	good := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-external-removal-inspector:work-staging", TokenID: "inspector", Scopes: []string{ScopeFleetExternalRemovalInspect}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method string, p AccessPrincipal, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/operations/"+id+"/handoff", strings.NewReader(body))
		req = WithAccessPrincipal(req, &p)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	for _, p := range []AccessPrincipal{
		{Source: AccessPrincipalSourceManagedToken, Subject: "operator", TokenID: "x", Scopes: []string{ScopeAdmin}, ExpiresAt: time.Now().Add(time.Hour)},
		{Source: AccessPrincipalSourceManagedToken, Subject: good.Subject, TokenID: "x", Scopes: []string{ScopeFleetExternalRemovalInspect, ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)},
		{Source: AccessPrincipalSourceManagedToken, Subject: good.Subject, TokenID: "x", Scopes: []string{ScopeFleetExternalRemovalInspect}, ExpiresAt: time.Now().Add(-time.Second)},
	} {
		if rec := call(http.MethodPost, p, "{}"); rec.Code != http.StatusForbidden || state.calls != 0 {
			t.Fatalf("unexpected access: %d", rec.Code)
		}
	}
	if rec := call(http.MethodPost, good, `{"unknown":true}`); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	if rec := call(http.MethodPost, good, "{}"); rec.Code != http.StatusCreated || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") || !strings.Contains(rec.Body.String(), `"authorizesRelease":false`) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodGet, good, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	state.err = etcdstore.ErrLifecycleReservationConflict
	if rec := call(http.MethodPost, good, "{}"); rec.Code != http.StatusConflict {
		t.Fatalf("conflict: %d", rec.Code)
	}
	state.err = errors.New("uncertain")
	if rec := call(http.MethodPost, good, "{}"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "inspect readback") {
		t.Fatalf("uncertain: %d %s", rec.Code, rec.Body)
	}
}
