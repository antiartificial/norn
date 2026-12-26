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

type retireClaimFake struct {
	calls          int
	actor, attempt string
	replay         bool
	err            error
}

func (f *retireClaimFake) RetireLifecycleExecutionClaim(_ context.Context, id, attempt, actor string) (etcdstore.LifecycleExecutionRequestView, bool, error) {
	f.calls++
	f.actor = actor
	f.attempt = attempt
	return etcdstore.LifecycleExecutionRequestView{Status: "withdrawn"}, f.replay, f.err
}
func TestFleetLifecycleRetireClaimRequiresOperatorAndExactAttempt(t *testing.T) {
	f := &retireClaimFake{}
	r := chi.NewRouter()
	r.Post("/operations/{operationID}/retire", FleetLifecycleRetireClaim(f))
	id, attempt := uuid.NewString(), uuid.NewString()
	p := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", Scopes: []string{ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(principal AccessPrincipal, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/operations/"+id+"/retire", strings.NewReader(body))
		req = WithAccessPrincipal(req, &principal)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	bad := p
	bad.Scopes = []string{ScopeAPIRead}
	if out := call(bad, `{"attemptId":"`+attempt+`"}`); out.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("unauthorized: %d", out.Code)
	}
	for _, body := range []string{`{}`, `{"attemptId":"` + attempt + `","attemptId":"` + attempt + `"}`, `{"attemptId":"` + attempt + `","extra":1}`, `{"attemptId":"INVALID"}`} {
		if out := call(p, body); out.Code != http.StatusBadRequest || f.calls != 0 {
			t.Fatalf("invalid: %d %s", out.Code, body)
		}
	}
	if out := call(p, `{"attemptId":"`+attempt+`"}`); out.Code != http.StatusCreated || f.actor != "operator" || f.attempt != attempt || !strings.Contains(out.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("create: %d %s", out.Code, out.Body)
	}
	f.replay = true
	if out := call(p, `{"attemptId":"`+attempt+`"}`); out.Code != http.StatusOK {
		t.Fatalf("replay: %d", out.Code)
	}
	f.err = etcdstore.ErrLifecycleReservationConflict
	if out := call(p, `{"attemptId":"`+attempt+`"}`); out.Code != http.StatusConflict {
		t.Fatalf("reservation: %d", out.Code)
	}
	f.err = errors.New("unknown")
	if out := call(p, `{"attemptId":"`+attempt+`"}`); out.Code != http.StatusServiceUnavailable || !strings.Contains(out.Body.String(), "reopen") {
		t.Fatalf("uncertain: %d %s", out.Code, out.Body)
	}
}
