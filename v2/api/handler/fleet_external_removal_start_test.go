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

type externalStartFake struct {
	calls int
	err   error
}

func (f *externalStartFake) RecordExternalRemovalEffectStart(_ context.Context, id, binding, preflight string, expires time.Time) (etcdstore.LifecycleEffectStart, error) {
	f.calls++
	return etcdstore.LifecycleEffectStart{SchemaVersion: "norn.fleet-lifecycle-effect-start/v1", OperationID: id, BindingSHA256: binding, PreflightSHA256: preflight, ExpiresAt: expires}, f.err
}
func (f *externalStartFake) ReadExternalRemovalEffectStart(_ context.Context, id string) (etcdstore.LifecycleEffectStart, error) {
	f.calls++
	return etcdstore.LifecycleEffectStart{OperationID: id}, f.err
}

func TestExternalRemovalStartOnlyAcceptsDedicatedVerifier(t *testing.T) {
	state := &externalStartFake{}
	router := chi.NewRouter()
	path := "/operations/{operationID}/start"
	router.Post(path, ExternalRemovalStart(state))
	router.Get(path, ExternalRemovalStart(state))
	id := uuid.NewString()
	body := `{"bindingSha256":"` + strings.Repeat("a", 64) + `","preflightSha256":"` + strings.Repeat("b", 64) + `","expiresAt":"` + time.Now().Add(30*time.Second).UTC().Format(time.RFC3339) + `"}`
	good := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: externalRemovalVerifierSubject, TokenID: "verifier", Scopes: []string{ScopeFleetExternalRemovalVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method string, p AccessPrincipal, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/operations/"+id+"/start", strings.NewReader(payload))
		req = WithAccessPrincipal(req, &p)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	for _, p := range []AccessPrincipal{
		{Source: AccessPrincipalSourceManagedToken, Subject: "operator", TokenID: "x", Scopes: []string{ScopeAdmin}, ExpiresAt: time.Now().Add(time.Hour)},
		{Source: AccessPrincipalSourceManagedToken, Subject: externalRemovalVerifierSubject, TokenID: "x", Scopes: []string{ScopeFleetExternalRemovalVerify, ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)},
		{Source: AccessPrincipalSourceManagedToken, Subject: externalRemovalVerifierSubject, TokenID: "x", Scopes: []string{ScopeFleetExternalRemovalVerify}, ExpiresAt: time.Now().Add(-time.Second)},
		{Source: AccessPrincipalSourceManagedToken, Subject: externalRemovalVerifierSubject, TokenID: "x", DeviceID: "device", Scopes: []string{ScopeFleetExternalRemovalVerify}, ExpiresAt: time.Now().Add(time.Hour)},
	} {
		if rec := call(http.MethodPost, p, body); rec.Code != http.StatusForbidden || state.calls != 0 {
			t.Fatalf("unexpected access: %d", rec.Code)
		}
	}
	if rec := call(http.MethodPost, good, body[:len(body)-1]+`,"unknown":true}`); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	if rec := call(http.MethodPost, good, body); rec.Code != http.StatusCreated || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodGet, good, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("readback: %d %s", rec.Code, rec.Body)
	}
	state.err = etcdstore.ErrLifecycleReservationConflict
	if rec := call(http.MethodPost, good, body); rec.Code != http.StatusConflict {
		t.Fatalf("replay: %d", rec.Code)
	}
	state.err = errors.New("uncertain reply")
	if rec := call(http.MethodPost, good, body); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "do not replay") {
		t.Fatalf("uncertain: %d %s", rec.Code, rec.Body)
	}
}
