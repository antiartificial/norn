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

type reportedPlanFake struct {
	launch     etcdstore.LifecyclePlanLaunchView
	selected   uint64
	requested  int
	requestErr error
}

func (f *reportedPlanFake) ReadLifecyclePlanLaunch(context.Context, string) (etcdstore.LifecyclePlanLaunchView, error) {
	return f.launch, nil
}
func (f *reportedPlanFake) ListLifecycleReportedPlanLaunches(context.Context, string) ([]etcdstore.LifecyclePlanLaunchView, string, error) {
	return []etcdstore.LifecyclePlanLaunchView{f.launch}, "", nil
}
func (f *reportedPlanFake) SelectLifecyclePlanRun(_ context.Context, _ string, id uint64, _ string) (etcdstore.LifecyclePlanSelection, bool, error) {
	f.selected = id
	return etcdstore.LifecyclePlanSelection{PlanRunID: id}, false, nil
}
func (f *reportedPlanFake) RequestLifecyclePlanVerification(context.Context, string, string) (etcdstore.LifecyclePlanVerificationView, bool, error) {
	f.requested++
	return etcdstore.LifecyclePlanVerificationView{Status: "queued"}, false, f.requestErr
}

func TestReportedPlanHandoffPartialRequestCanBeRetried(t *testing.T) {
	id, attempt := uuid.NewString(), uuid.NewString()
	f := &reportedPlanFake{launch: etcdstore.LifecyclePlanLaunchView{Claim: &etcdstore.LifecyclePlanLaunchClaim{AttemptID: attempt}, Report: &etcdstore.LifecyclePlanLaunchReport{AttemptID: attempt, RunID: 123}}, requestErr: errors.New("timeout")}
	router := chi.NewRouter()
	router.Post("/operations/{operationID}/reported", FleetLifecycleReportedPlanSelection(f))
	verifier := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "verifier", Subject: "fleet-lifecycle-plan-verifier:work-staging", Scopes: []string{ScopeFleetLifecyclePlanVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func() *httptest.ResponseRecorder {
		body := `{"attemptId":"` + attempt + `","planRunId":123}`
		req := WithAccessPrincipal(httptest.NewRequest(http.MethodPost, "/operations/"+id+"/reported", strings.NewReader(body)), verifier)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	if w := call(); w.Code != http.StatusServiceUnavailable || f.selected != 123 || !strings.Contains(w.Body.String(), "selection is recorded") {
		t.Fatalf("partial handoff: %d %s", w.Code, w.Body)
	}
	f.requestErr = nil
	if w := call(); w.Code != http.StatusOK || f.requested != 2 {
		t.Fatalf("retried handoff: %d %s", w.Code, w.Body)
	}
}

func TestReportedPlanHandoffRequiresVerifierAndExactReport(t *testing.T) {
	id, attempt := uuid.NewString(), uuid.NewString()
	f := &reportedPlanFake{launch: etcdstore.LifecyclePlanLaunchView{Claim: &etcdstore.LifecyclePlanLaunchClaim{AttemptID: attempt}, Report: &etcdstore.LifecyclePlanLaunchReport{AttemptID: attempt, RunID: 123}}}
	router := chi.NewRouter()
	router.Post("/operations/{operationID}/reported", FleetLifecycleReportedPlanSelection(f))
	router.Get("/queue", FleetLifecycleReportedPlanQueue(f))
	verifier := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "verifier", Subject: "fleet-lifecycle-plan-verifier:work-staging", Scopes: []string{ScopeFleetLifecyclePlanVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	operator := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", Scopes: []string{ScopePlatformOperate}}
	call := func(path, body string, p *AccessPrincipal) *httptest.ResponseRecorder {
		req := WithAccessPrincipal(httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)), p)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}
	path := "/operations/" + id + "/reported"
	body := `{"attemptId":"` + attempt + `","planRunId":123}`
	if w := call(path, body, operator); w.Code != http.StatusForbidden || f.selected != 0 {
		t.Fatalf("operator: %d", w.Code)
	}
	if w := call(path, `{"attemptId":"`+attempt+`","planRunId":124}`, verifier); w.Code != http.StatusConflict || f.selected != 0 {
		t.Fatalf("wrong run: %d", w.Code)
	}
	if w := call(path, body, verifier); w.Code != http.StatusOK || f.selected != 123 || f.requested != 1 || !strings.Contains(w.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("handoff: %d %s", w.Code, w.Body)
	}
}
