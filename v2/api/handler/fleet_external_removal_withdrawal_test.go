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

type externalWithdrawalFake struct {
	calls int
	actor string
	err   error
}

func (f *externalWithdrawalFake) WithdrawExternalRemovalExecution(_ context.Context, _, actor string) (etcdstore.ExternalRemovalExecutionWithdrawal, bool, error) {
	f.calls++
	f.actor = actor
	return etcdstore.ExternalRemovalExecutionWithdrawal{}, false, f.err
}

func TestExternalRemovalWithdrawalRequiresManagedOperatorAndEmptyRequest(t *testing.T) {
	f := &externalWithdrawalFake{}
	router := chi.NewRouter()
	router.Post("/operations/{operationID}/withdraw", ExternalRemovalExecutionWithdrawal(f))
	path := "/operations/" + uuid.NewString() + "/withdraw"
	call := func(body string, p *AccessPrincipal) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		if p != nil {
			r = WithAccessPrincipal(r, p)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	op := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", DeviceID: "device", Scopes: []string{ScopePlatformOperate}}
	verifier := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "verifier", Scopes: []string{ScopeFleetExternalRemovalVerify}}
	if w := call("", verifier); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("verifier: %d", w.Code)
	}
	if w := call("{}", op); w.Code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("body: %d", w.Code)
	}
	if w := call("", op); w.Code != http.StatusCreated || f.actor != "device" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("operator: %d %s", w.Code, w.Body)
	}
	f.err = etcdstore.ErrLifecycleReservationConflict
	if w := call("", op); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "dispatch or start") {
		t.Fatalf("conflict: %d %s", w.Code, w.Body)
	}
	f.err = errors.New("lost reply")
	if w := call("", op); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "may be recorded") {
		t.Fatalf("unconfirmed: %d %s", w.Code, w.Body)
	}
}
