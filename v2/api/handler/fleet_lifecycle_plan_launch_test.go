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

type launchStoreFake struct {
	calls []string
	err   error
}

func (f *launchStoreFake) RequestLifecyclePlanLaunch(_ context.Context, id, actor string) (etcdstore.LifecyclePlanLaunchView, bool, error) {
	f.calls = append(f.calls, "request:"+actor)
	return etcdstore.LifecyclePlanLaunchView{Status: "queued"}, false, f.err
}
func (f *launchStoreFake) ClaimLifecyclePlanLaunch(_ context.Context, id, actor string) (etcdstore.LifecyclePlanLaunchView, error) {
	f.calls = append(f.calls, "claim:"+actor)
	return etcdstore.LifecyclePlanLaunchView{Status: "dispatch_unconfirmed"}, f.err
}
func (f *launchStoreFake) RecordLifecyclePlanLaunchReport(_ context.Context, id, attempt string, run uint64, actor string) (etcdstore.LifecyclePlanLaunchView, bool, error) {
	f.calls = append(f.calls, "report:"+actor)
	return etcdstore.LifecyclePlanLaunchView{Status: "dispatch_reported"}, false, f.err
}
func (f *launchStoreFake) ListLifecyclePlanLaunches(_ context.Context, cursor string) ([]etcdstore.LifecyclePlanLaunchView, string, error) {
	f.calls = append(f.calls, "queue:"+cursor)
	return []etcdstore.LifecyclePlanLaunchView{}, "", f.err
}

func TestLifecyclePlanLaunchSeparatesOperatorAndLauncher(t *testing.T) {
	f := &launchStoreFake{}
	r := chi.NewRouter()
	r.Post("/operations/{operationID}/launch", FleetLifecyclePlanLaunch(f, false))
	r.Post("/operations/{operationID}/launch/claim", FleetLifecyclePlanLaunch(f, true))
	r.Post("/operations/{operationID}/launch/report", FleetLifecyclePlanLaunchReport(f))
	r.Get("/launches", FleetLifecyclePlanLaunchQueue(f))
	id := uuid.NewString()
	operator := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator-token", DeviceID: "operator-device", Scopes: []string{ScopePlatformOperate}}
	launcher := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "launcher-token", Subject: "fleet-lifecycle-plan-launcher:work-staging", Scopes: []string{ScopeFleetLifecyclePlanLaunch}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method, path, body string, p *AccessPrincipal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if p != nil {
			req = WithAccessPrincipal(req, p)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	if w := call("POST", "/operations/"+id+"/launch", "", operator); w.Code != http.StatusCreated || f.calls[0] != "request:operator-device" {
		t.Fatalf("operator request: %d %s %v", w.Code, w.Body, f.calls)
	}
	if w := call("POST", "/operations/"+id+"/launch/claim", "", operator); w.Code != http.StatusForbidden || len(f.calls) != 1 {
		t.Fatalf("operator claim: %d %v", w.Code, f.calls)
	}
	if w := call("POST", "/operations/"+id+"/launch", "", launcher); w.Code < 400 || len(f.calls) != 1 {
		t.Fatalf("launcher request: %d %v", w.Code, f.calls)
	}
	if w := call("POST", "/operations/"+id+"/launch/claim", "{}", launcher); w.Code != http.StatusBadRequest || len(f.calls) != 1 {
		t.Fatalf("claim body: %d %v", w.Code, f.calls)
	}
	if w := call("POST", "/operations/"+id+"/launch/claim", "", launcher); w.Code != http.StatusCreated || f.calls[1] != "claim:launcher-token" || !strings.Contains(w.Body.String(), "dispatch_unconfirmed") {
		t.Fatalf("launcher claim: %d %s %v", w.Code, w.Body, f.calls)
	}
	reportBody := `{"attemptId":"` + uuid.NewString() + `","runId":123}`
	if w := call("POST", "/operations/"+id+"/launch/report", reportBody, operator); w.Code != http.StatusForbidden {
		t.Fatalf("operator report: %d", w.Code)
	}
	if w := call("POST", "/operations/"+id+"/launch/report", reportBody, launcher); w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), "dispatch_reported") {
		t.Fatalf("launcher report: %d %s", w.Code, w.Body)
	}
	if w := call("GET", "/launches", "", launcher); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "plan-launch-queue/v1") || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("queue: %d %s", w.Code, w.Body)
	}
	bad := *launcher
	bad.Scopes = []string{ScopeFleetLifecyclePlanLaunch, ScopeAPIRead}
	if w := call("GET", "/launches", "", &bad); w.Code != http.StatusForbidden {
		t.Fatalf("mixed credential: %d", w.Code)
	}
	bad = *launcher
	bad.ExpiresAt = time.Now().Add(-time.Second)
	if w := call("GET", "/launches", "", &bad); w.Code != http.StatusForbidden {
		t.Fatalf("expired credential: %d", w.Code)
	}
	f.err = errors.New("timeout")
	if w := call("POST", "/operations/"+id+"/launch/claim", "", launcher); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "may be recorded") {
		t.Fatalf("ambiguous: %d %s", w.Code, w.Body)
	}
}
