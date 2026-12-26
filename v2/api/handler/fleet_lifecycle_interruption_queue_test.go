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

type lifecycleInspectionFake struct{ calls []string }

func (f *lifecycleInspectionFake) RequestReviewedLifecycleInterruptionInspection(_ context.Context, id, attempt, prior, actor string) (etcdstore.ReviewedLifecycleInterruptionInspectionView, bool, error) {
	f.calls = append(f.calls, "request:"+actor)
	return etcdstore.ReviewedLifecycleInterruptionInspectionView{Status: "queued"}, false, nil
}
func (f *lifecycleInspectionFake) ClaimReviewedLifecycleInterruptionInspection(_ context.Context, id, attempt, actor string) (etcdstore.ReviewedLifecycleInterruptionInspectionView, error) {
	f.calls = append(f.calls, "claim:"+actor)
	return etcdstore.ReviewedLifecycleInterruptionInspectionView{Status: "inspection_unconfirmed"}, nil
}
func (f *lifecycleInspectionFake) ListReviewedLifecycleInterruptionInspections(_ context.Context, cursor string) ([]etcdstore.ReviewedLifecycleInterruptionInspectionView, string, error) {
	f.calls = append(f.calls, "list")
	return []etcdstore.ReviewedLifecycleInterruptionInspectionView{}, "", nil
}
func (f *lifecycleInspectionFake) RecordReviewedLifecycleInterruptionInspectionFailure(_ context.Context, id, attempt, actor, code string) (etcdstore.ReviewedLifecycleInterruptionInspectionView, error) {
	f.calls = append(f.calls, "failure")
	return etcdstore.ReviewedLifecycleInterruptionInspectionView{}, nil
}

func TestLifecycleInterruptionInspectionSeparatesOperatorAndInspector(t *testing.T) {
	f := &lifecycleInspectionFake{}
	router := chi.NewRouter()
	router.Post("/operations/{operationID}/inspection", ReviewedLifecycleInterruptionInspectionRequest(f))
	router.Post("/operations/{operationID}/inspection/{attemptID}/claim", ReviewedLifecycleInterruptionInspectionClaim(f))
	router.Get("/queue", ReviewedLifecycleInterruptionInspectionQueue(f))
	id, attempt := uuid.NewString(), uuid.NewString()
	path := "/operations/" + id + "/inspection"
	op := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", DeviceID: "device", Scopes: []string{ScopePlatformOperate}}
	inspector := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "inspector", Subject: "fleet-lifecycle-interruption-inspector:work-staging", Scopes: []string{ScopeFleetLifecycleInterruptionInspect}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method, path, body string, p *AccessPrincipal) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Idempotency-Key", attempt)
		r = WithAccessPrincipal(r, p)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call("POST", path, `{"replacesAttemptId":""}`, op); w.Code != http.StatusCreated || f.calls[0] != "request:device" {
		t.Fatalf("operator: %d %s", w.Code, w.Body)
	}
	if w := call("POST", path+"/"+attempt+"/claim", "", op); w.Code != http.StatusForbidden {
		t.Fatalf("operator claimed: %d", w.Code)
	}
	if w := call("POST", path, `{"replacesAttemptId":""}`, inspector); w.Code != http.StatusForbidden {
		t.Fatalf("inspector requested: %d", w.Code)
	}
	if w := call("POST", path+"/"+attempt+"/claim", "", inspector); w.Code != http.StatusCreated || f.calls[1] != "claim:inspector" {
		t.Fatalf("inspector claim: %d %s", w.Code, w.Body)
	}
	if w := call("GET", "/queue", "", inspector); w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("queue: %d", w.Code)
	}
	expired := *inspector
	expired.ExpiresAt = time.Now().Add(-time.Second)
	if w := call("GET", "/queue", "", &expired); w.Code != http.StatusForbidden {
		t.Fatalf("expired inspector: %d", w.Code)
	}
}
