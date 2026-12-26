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

type executionRequestFake struct {
	calls []string
	err   error
}

func (f *executionRequestFake) RequestLifecycleExecution(_ context.Context, id, actor string) (etcdstore.LifecycleExecutionRequestView, bool, error) {
	f.calls = append(f.calls, "request:"+actor)
	return etcdstore.LifecycleExecutionRequestView{Status: "queued"}, false, f.err
}
func (f *executionRequestFake) ClaimLifecycleExecution(_ context.Context, id, actor string) (etcdstore.LifecycleExecutionRequestView, error) {
	f.calls = append(f.calls, "claim:"+actor)
	return etcdstore.LifecycleExecutionRequestView{Status: "dispatch_unconfirmed"}, f.err
}
func (f *executionRequestFake) WithdrawLifecycleExecution(_ context.Context, id, actor string) (etcdstore.LifecycleExecutionRequestView, bool, error) {
	f.calls = append(f.calls, "withdraw:"+actor)
	return etcdstore.LifecycleExecutionRequestView{Status: "withdrawn"}, false, f.err
}
func (f *executionRequestFake) ListLifecycleExecutionRequests(_ context.Context, cursor string) ([]etcdstore.LifecycleExecutionRequestView, string, error) {
	f.calls = append(f.calls, "queue")
	return []etcdstore.LifecycleExecutionRequestView{}, "", f.err
}

func TestLifecycleExecutionRequestSeparatesOperatorAndVerifier(t *testing.T) {
	f := &executionRequestFake{}
	router := chi.NewRouter()
	router.Post("/operations/{operationID}/execution", FleetLifecycleExecutionRequest(f, false))
	router.Post("/operations/{operationID}/execution/claim", FleetLifecycleExecutionRequest(f, true))
	router.Post("/operations/{operationID}/execution/withdraw", FleetLifecycleExecutionWithdrawal(f))
	router.Get("/queue", FleetLifecycleExecutionQueue(f))
	id := uuid.NewString()
	op := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", DeviceID: "device", Scopes: []string{ScopePlatformOperate}}
	verifier := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "verifier", Subject: "fleet-lifecycle-execution-verifier:work-staging", Scopes: []string{ScopeFleetLifecycleExecutionVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method, path, body string, p *AccessPrincipal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if p != nil {
			req = WithAccessPrincipal(req, p)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	path := "/operations/" + id + "/execution"
	if w := call("POST", path, "", op); w.Code != http.StatusCreated || f.calls[0] != "request:device" {
		t.Fatalf("request: %d %s", w.Code, w.Body)
	}
	if w := call("POST", path+"/claim", "", op); w.Code != http.StatusForbidden || len(f.calls) != 1 {
		t.Fatalf("operator claim: %d", w.Code)
	}
	if w := call("POST", path, "", verifier); w.Code < 400 || len(f.calls) != 1 {
		t.Fatalf("verifier request: %d", w.Code)
	}
	if w := call("POST", path+"/claim", "{}", verifier); w.Code != http.StatusBadRequest || len(f.calls) != 1 {
		t.Fatalf("claim body: %d", w.Code)
	}
	if w := call("POST", path+"/claim", "", verifier); w.Code != http.StatusCreated || f.calls[1] != "claim:verifier" {
		t.Fatalf("verifier claim: %d %s", w.Code, w.Body)
	}
	if w := call("POST", path+"/withdraw", "", verifier); w.Code != http.StatusForbidden {
		t.Fatalf("verifier withdrawal: %d", w.Code)
	}
	if w := call("POST", path+"/withdraw", "{}", op); w.Code != http.StatusBadRequest {
		t.Fatalf("withdrawal body: %d", w.Code)
	}
	if w := call("POST", path+"/withdraw", "", op); w.Code != http.StatusCreated || f.calls[2] != "withdraw:device" {
		t.Fatalf("withdrawal: %d %s", w.Code, w.Body)
	}
	if w := call("GET", "/queue", "", verifier); w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("queue: %d", w.Code)
	}
	f.err = errors.New("timeout")
	if w := call("POST", path+"/claim", "", verifier); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "may be recorded") {
		t.Fatalf("lost claim: %d %s", w.Code, w.Body)
	}
}

type executionPreflightDetailFake struct {
	calls int
	code  string
}

func (f *executionPreflightDetailFake) RecordLifecycleExecutionPreflight(_ context.Context, id, actor, code string) (etcdstore.LifecycleExecutionPreflightObservation, error) {
	f.calls++
	f.code = code
	return etcdstore.LifecycleExecutionPreflightObservation{OperationID: id, Code: "protected_scope_unconfirmed"}, nil
}
func (f *executionPreflightDetailFake) ReadLifecycleExecutionPreflightDetail(_ context.Context, _ string, _ etcdstore.LifecycleExecutionPreflightObservation) (etcdstore.LifecycleExecutionPreflightDetail, error) {
	return etcdstore.LifecycleExecutionPreflightDetail{Code: f.code}, nil
}
func TestLifecycleProtectionDetailsRequireExplicitGate(t *testing.T) {
	f := &executionPreflightDetailFake{}
	id := uuid.NewString()
	principal := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "verifier", Subject: "fleet-lifecycle-execution-verifier:work-staging", Scopes: []string{ScopeFleetLifecycleExecutionVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(enabled bool, code string) *httptest.ResponseRecorder {
		router := chi.NewRouter()
		router.Post("/operations/{operationID}/preflight", FleetLifecycleExecutionPreflight(f, enabled))
		req := WithAccessPrincipal(httptest.NewRequest(http.MethodPost, "/operations/"+id+"/preflight", strings.NewReader(`{"code":"`+code+`"}`)), principal)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	for _, code := range []string{"load_balancer_vpc_unknown", "load_balancer_vpc_protected"} {
		if w := call(false, code); w.Code != http.StatusBadRequest || f.calls != 0 {
			t.Fatalf("disabled detail: %d %s", w.Code, w.Body)
		}
		if w := call(true, code); w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"code":"protected_scope_unconfirmed"`) || !strings.Contains(w.Body.String(), `"detail":"`+code+`"`) {
			t.Fatalf("enabled detail: %d %s", w.Code, w.Body)
		}
		f.calls = 0
	}
}

func TestLifecycleStateReviewDiagnosticRequiresExplicitGate(t *testing.T) {
	id, attempt := uuid.NewString(), uuid.NewString()
	principal := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "verifier", Subject: "fleet-lifecycle-plan-verifier:work-staging", Scopes: []string{ScopeFleetLifecyclePlanVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(enabled bool, code string) *httptest.ResponseRecorder {
		router := chi.NewRouter()
		router.Post("/operations/{operationID}/diagnostic", FleetLifecyclePlanVerificationDiagnostic(nil, enabled))
		req := WithAccessPrincipal(httptest.NewRequest(http.MethodPost, "/operations/"+id+"/diagnostic", strings.NewReader(`{"attemptId":"`+attempt+`","code":"`+code+`"}`)), principal)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	if w := call(false, "plan_state_review_required"); w.Code != http.StatusBadRequest {
		t.Fatalf("disabled diagnostic: %d %s", w.Code, w.Body)
	}
	if w := call(true, "plan_state_review_required"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("enabled diagnostic did not reach store: %d %s", w.Code, w.Body)
	}
	if w := call(false, "plan_checks_unqualified"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("legacy diagnostic changed: %d %s", w.Code, w.Body)
	}
}

func TestLifecyclePlanInputDiagnosticRequiresSeparateGate(t *testing.T) {
	id, attempt := uuid.NewString(), uuid.NewString()
	principal := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "verifier", Subject: "fleet-lifecycle-plan-verifier:work-staging", Scopes: []string{ScopeFleetLifecyclePlanVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	for _, tc := range []struct {
		stateReview, inputChange bool
		want                     int
	}{
		{false, false, http.StatusBadRequest}, {true, false, http.StatusBadRequest},
		{false, true, http.StatusServiceUnavailable}, {true, true, http.StatusServiceUnavailable},
	} {
		router := chi.NewRouter()
		router.Post("/operations/{operationID}/diagnostic", FleetLifecyclePlanVerificationDiagnostic(nil, tc.stateReview, tc.inputChange))
		req := WithAccessPrincipal(httptest.NewRequest(http.MethodPost, "/operations/"+id+"/diagnostic", strings.NewReader(`{"attemptId":"`+attempt+`","code":"plan_inputs_changed"}`)), principal)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Fatalf("gates %+v: %d %s", tc, w.Code, w.Body)
		}
	}
}
