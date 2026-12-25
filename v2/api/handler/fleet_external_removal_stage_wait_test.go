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

type stageWaitFake struct {
	ExternalRemovalStageStore
	calls int
}

func (f *stageWaitFake) RecordExternalRemovalStageWait(_ context.Context, id, stage, verifier, code string) (etcdstore.ExternalRemovalStageView, error) {
	f.calls++
	return etcdstore.ExternalRemovalStageView{WaitObservation: &etcdstore.ExternalRemovalStageWait{SchemaVersion: "norn.external-removal-stage-wait/v1", OperationID: id, Stage: stage, Code: code, ReportedBy: verifier, RecordedAt: time.Now()}}, nil
}
func TestExternalRemovalStageWaitRequiresDedicatedVerifier(t *testing.T) {
	state := &stageWaitFake{}
	router := chi.NewRouter()
	router.Post("/operations/{operationID}/stages/{stage}/wait-observation", ExternalRemovalStageWait(state))
	id := uuid.NewString()
	good := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: externalRemovalVerifierSubject, TokenID: "verifier", Scopes: []string{ScopeFleetExternalRemovalVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(principal AccessPrincipal, stage, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/operations/"+id+"/stages/"+stage+"/wait-observation", strings.NewReader(body))
		req = WithAccessPrincipal(req, &principal)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	bad := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "operator", TokenID: "operator", Scopes: []string{ScopeAdmin}, ExpiresAt: time.Now().Add(time.Hour)}
	if rec := call(bad, "admit", `{"code":"implementation_unavailable"}`); rec.Code != http.StatusForbidden || state.calls != 0 {
		t.Fatalf("authorization: %d", rec.Code)
	}
	if rec := call(good, "reserve", `{"code":"implementation_unavailable"}`); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("stage: %d", rec.Code)
	}
	if rec := call(good, "admit", `{"code":"implementation_unavailable","extra":true}`); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("payload: %d", rec.Code)
	}
	if rec := call(good, "admit", `{"code":"implementation_unavailable"}`); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"authorizesApply":false`) || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("wait: %d %s", rec.Code, rec.Body)
	}
}

func TestRefreshInputWaitRequiresSeparateFeatureGate(t *testing.T) {
	state := &stageWaitFake{}
	id := uuid.NewString()
	principal := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: externalRemovalVerifierSubject, TokenID: "verifier", Scopes: []string{ScopeFleetExternalRemovalVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	for _, enabled := range []bool{false, true} {
		router := chi.NewRouter()
		router.Post("/operations/{operationID}/stages/{stage}/wait-observation", ExternalRemovalStageWait(state, enabled))
		req := httptest.NewRequest(http.MethodPost, "/operations/"+id+"/stages/refresh-inputs/wait-observation", strings.NewReader(`{"code":"implementation_unavailable"}`))
		req = WithAccessPrincipal(req, &principal)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if !enabled && rec.Code != http.StatusNotFound {
			t.Fatalf("disabled: %d", rec.Code)
		}
		if enabled && rec.Code != http.StatusCreated {
			t.Fatalf("enabled: %d %s", rec.Code, rec.Body)
		}
	}
	if state.calls != 1 {
		t.Fatalf("calls=%d", state.calls)
	}
}
