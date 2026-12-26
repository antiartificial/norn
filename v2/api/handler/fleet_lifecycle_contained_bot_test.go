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

type containedBotFake struct {
	calls     int
	id, actor string
	receipt   etcdstore.ContainedBotReceipt
	err       error
}

func (f *containedBotFake) RecordBotRequest(_ context.Context, id, actor string, receipt etcdstore.ContainedBotReceipt) error {
	f.calls++
	f.id, f.actor, f.receipt = id, actor, receipt
	return f.err
}

func TestContainedBotRequest(t *testing.T) {
	id := uuid.NewString()
	body := `{"operationId":"` + id + `","targetId":"target","challengeSha256":"challenge","requestRunId":123,"observedUnixMicros":456,"signature":"secret-signature"}`
	principal := AccessPrincipal{
		Source: AccessPrincipalSourceManagedToken, Subject: "fleet-contained-review-operator:qualification",
		TokenID: "original-jti", Scopes: []string{ScopeAPIRead, ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour),
	}
	call := func(p AccessPrincipal, body, suffix string, store *containedBotFake) *httptest.ResponseRecorder {
		t.Helper()
		router := chi.NewRouter()
		router.Post("/{operationID}", FleetContainedBotRequest(store))
		req := httptest.NewRequest(http.MethodPost, "/"+id+suffix, strings.NewReader(body))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, WithAccessPrincipal(req, &p))
		return rec
	}

	fake := &containedBotFake{}
	rec := call(principal, body, "", fake)
	if rec.Code != http.StatusCreated || fake.calls != 1 || fake.id != id || fake.actor != principal.TokenID || fake.receipt.OperationID != id {
		t.Fatalf("request: status=%d calls=%d body=%s", rec.Code, fake.calls, rec.Body)
	}
	if response := rec.Body.String(); strings.Contains(response, "secret-signature") || strings.Contains(response, principal.TokenID) ||
		!strings.Contains(response, `"authorizesApply":false`) || !strings.Contains(response, `"releasesFence":false`) ||
		!strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("unsafe result: %s", response)
	}
}

func TestContainedBotRejectsInvalidInputAndPrincipal(t *testing.T) {
	id := uuid.NewString()
	validBody := `{"operationId":"` + id + `","targetId":"target","challengeSha256":"challenge","requestRunId":123,"observedUnixMicros":456,"signature":"signature"}`
	principal := AccessPrincipal{
		Source: AccessPrincipalSourceManagedToken, Subject: "fleet-contained-review-operator:qualification",
		TokenID: "original-jti", Scopes: []string{ScopePlatformOperate, ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour),
	}
	call := func(p AccessPrincipal, body, suffix string) (*httptest.ResponseRecorder, *containedBotFake) {
		t.Helper()
		fake := &containedBotFake{}
		router := chi.NewRouter()
		router.Post("/{operationID}", FleetContainedBotRequest(fake))
		req := httptest.NewRequest(http.MethodPost, "/"+id+suffix, strings.NewReader(body))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, WithAccessPrincipal(req, &p))
		return rec, fake
	}

	for _, invalid := range []string{
		strings.Replace(validBody, `"operationId":"`+id+`"`, `"operationId":"`+uuid.NewString()+`"`, 1),
		strings.Replace(validBody, `"targetId"`, `"TargetId"`, 1),
		strings.Replace(validBody, `"signature":"signature"`, `"signature":null`, 1),
		strings.TrimSuffix(validBody, "}") + `,"signature":"again"}`,
		strings.TrimSuffix(validBody, "}") + `,"actor":"forged"}`,
		validBody + `{}`,
	} {
		if rec, fake := call(principal, invalid, ""); rec.Code != http.StatusBadRequest || fake.calls != 0 {
			t.Fatalf("invalid input reached store: status=%d body=%s", rec.Code, rec.Body)
		}
	}
	if rec, fake := call(principal, validBody, "?retry=true"); rec.Code != http.StatusBadRequest || fake.calls != 0 {
		t.Fatalf("query reached store: status=%d body=%s", rec.Code, rec.Body)
	}

	changes := []func(*AccessPrincipal){
		func(p *AccessPrincipal) { p.Source = "" },
		func(p *AccessPrincipal) { p.Subject = "operator" },
		func(p *AccessPrincipal) { p.TokenID = "" },
		func(p *AccessPrincipal) { p.Scopes = []string{ScopePlatformOperate} },
		func(p *AccessPrincipal) { p.Scopes = []string{ScopeAPIRead, ScopePlatformOperate, ScopeAdmin} },
		func(p *AccessPrincipal) { p.Legacy = true },
		func(p *AccessPrincipal) { p.CI = &CIIdentity{} },
		func(p *AccessPrincipal) { p.DeviceID = "device" },
		func(p *AccessPrincipal) { p.ExpiresAt = time.Now().Add(-time.Second) },
		func(p *AccessPrincipal) { p.ExpiresAt = time.Time{} },
	}
	for _, change := range changes {
		p := principal
		change(&p)
		if rec, fake := call(p, validBody, ""); rec.Code != http.StatusForbidden || fake.calls != 0 {
			t.Fatalf("invalid principal reached store: status=%d body=%s", rec.Code, rec.Body)
		}
	}
}

func TestContainedBotConflictAndIndeterminateAreSingleAttempt(t *testing.T) {
	id := uuid.NewString()
	body := `{"operationId":"` + id + `","targetId":"target","challengeSha256":"challenge","requestRunId":123,"observedUnixMicros":456,"signature":"secret"}`
	principal := AccessPrincipal{
		Source: AccessPrincipalSourceManagedToken, Subject: "fleet-contained-review-operator:qualification",
		TokenID: "original-jti", Scopes: []string{ScopeAPIRead, ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour),
	}
	call := func(store *containedBotFake) *httptest.ResponseRecorder {
		t.Helper()
		router := chi.NewRouter()
		router.Post("/{operationID}", FleetContainedBotRequest(store))
		req := WithAccessPrincipal(httptest.NewRequest(http.MethodPost, "/"+id, strings.NewReader(body)), &principal)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct {
		err  error
		want int
	}{
		{etcdstore.ErrLifecycleIntentConflict, http.StatusConflict},
		{etcdstore.ErrNotFound, http.StatusConflict},
		{errors.New("indeterminate"), http.StatusServiceUnavailable},
	} {
		fake := &containedBotFake{err: tc.err}
		rec := call(fake)
		if rec.Code != tc.want || fake.calls != 1 || strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("error result: status=%d calls=%d body=%s", rec.Code, fake.calls, rec.Body)
		}
	}
}
