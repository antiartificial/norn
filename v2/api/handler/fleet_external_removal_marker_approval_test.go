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

type markerApprovalFake struct {
	calls int
	actor string
}

func (f *markerApprovalFake) SelectExternalRemovalMarkerReview(_ context.Context, id, candidate string, run, replaces uint64, actor string) (etcdstore.ExternalRemovalMarkerReviewSelection, bool, error) {
	f.calls++
	f.actor = actor
	return etcdstore.ExternalRemovalMarkerReviewSelection{OperationID: id, CandidateID: candidate, ReviewRunID: run, ReplacesReviewRunID: replaces}, false, nil
}
func (f *markerApprovalFake) ReadExternalRemovalMarkerSelection(_ context.Context, id, candidate string) (etcdstore.ExternalRemovalMarkerReviewSelection, error) {
	f.calls++
	return etcdstore.ExternalRemovalMarkerReviewSelection{OperationID: id, CandidateID: candidate}, nil
}
func (f *markerApprovalFake) RecordExternalRemovalMarkerApproval(_ context.Context, id, candidate string, e etcdstore.ExternalRemovalMarkerApprovalEvidence) (etcdstore.ExternalRemovalMarkerApprovalObservation, error) {
	f.calls++
	return etcdstore.ExternalRemovalMarkerApprovalObservation{OperationID: id, CandidateID: candidate, Evidence: e, RequiresFreshStateVerification: true, RequiresFreshContainmentVerification: true}, nil
}
func (f *markerApprovalFake) ReadExternalRemovalMarkerApproval(_ context.Context, id, candidate string) (etcdstore.ExternalRemovalMarkerApprovalObservation, error) {
	f.calls++
	return etcdstore.ExternalRemovalMarkerApprovalObservation{OperationID: id, CandidateID: candidate}, nil
}
func (f *markerApprovalFake) ReadExternalRemovalMarkerApprovalRun(_ context.Context, id, candidate string, run uint64) (etcdstore.ExternalRemovalMarkerApprovalObservation, error) {
	f.calls++
	return etcdstore.ExternalRemovalMarkerApprovalObservation{OperationID: id, CandidateID: candidate, Evidence: etcdstore.ExternalRemovalMarkerApprovalEvidence{ReviewRunID: run}}, nil
}

func TestMarkerApprovalRequiresDedicatedVerifierAndExactSelection(t *testing.T) {
	state := &markerApprovalFake{}
	router := chi.NewRouter()
	path := "/operations/{operationID}/marker/{candidateID}"
	router.Post(path+"/selection", ExternalRemovalMarkerReviewSelection(state))
	router.Get(path+"/selection", ExternalRemovalMarkerReviewSelection(state))
	router.Post(path+"/observation", ExternalRemovalMarkerApproval(state))
	router.Get(path+"/observation/{runID}", ExternalRemovalMarkerApproval(state))
	id, candidate := uuid.NewString(), uuid.NewString()
	operator := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", Scopes: []string{ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour)}
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	verifier := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-approval-review-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleApprovalReviewVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method, suffix, body string, p AccessPrincipal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/operations/"+id+"/marker/"+candidate+suffix, strings.NewReader(body))
		req = WithAccessPrincipal(req, &p)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(http.MethodPost, "/selection", `{"reviewRunId":123}`, operator); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("missing prior selection: %d", rec.Code)
	}
	if rec := call(http.MethodPost, "/selection", `{"reviewRunId":123,"replacesReviewRunId":0}`, operator); rec.Code != http.StatusCreated || state.actor != "operator" || !strings.Contains(rec.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("selection: %d %s", rec.Code, rec.Body)
	}
	before := state.calls
	if rec := call(http.MethodPost, "/observation", `{}`, operator); rec.Code != http.StatusForbidden || state.calls != before {
		t.Fatalf("operator published: %d", rec.Code)
	}
	wrong := verifier
	wrong.Scopes = []string{ScopeFleetLifecycleApprovalReviewVerify, ScopeAPIRead}
	if rec := call(http.MethodPost, "/observation", `{}`, wrong); rec.Code != http.StatusForbidden || state.calls != before {
		t.Fatalf("broad verifier published: %d", rec.Code)
	}
	if rec := call(http.MethodPost, "/observation", `{"reviewRunId":123}`, verifier); rec.Code != http.StatusCreated || !strings.Contains(rec.Body.String(), `"requiresFreshContainmentVerification":true`) || !strings.Contains(rec.Body.String(), `"releasesFence":false`) {
		t.Fatalf("observation: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodGet, "/observation/0123", "", reader); rec.Code != http.StatusBadRequest {
		t.Fatalf("noncanonical run: %d", rec.Code)
	}
	if rec := call(http.MethodGet, "/observation/123", "", reader); rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("reader: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodGet, "/selection", "", verifier); rec.Code != http.StatusOK {
		t.Fatalf("verifier selection read: %d", rec.Code)
	}
}

type markerApprovalQueueFake struct {
	calls  int
	cursor string
}

func (f *markerApprovalQueueFake) ListExternalRemovalMarkerReviewSelections(_ context.Context, cursor string) ([]etcdstore.ExternalRemovalMarkerReviewSelection, string, error) {
	f.calls++
	f.cursor = cursor
	return []etcdstore.ExternalRemovalMarkerReviewSelection{}, "", nil
}

func TestMarkerApprovalQueueRequiresDedicatedVerifier(t *testing.T) {
	state := &markerApprovalQueueFake{}
	router := chi.NewRouter()
	router.Get("/queue", ExternalRemovalMarkerApprovalQueue(state))
	verifier := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-approval-review-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleApprovalReviewVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(path string, p AccessPrincipal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req = WithAccessPrincipal(req, &p)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := call("/queue", reader); rec.Code != http.StatusForbidden || state.calls != 0 {
		t.Fatalf("reader: %d", rec.Code)
	}
	if rec := call("/queue?cursor=", verifier); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("empty cursor: %d", rec.Code)
	}
	if rec := call("/queue?cursor=a&cursor=b", verifier); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("repeated cursor: %d", rec.Code)
	}
	if rec := call("/queue", verifier); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"authorizesApply":false`) || !strings.Contains(rec.Body.String(), `"releasesFence":false`) || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("queue: %d %s", rec.Code, rec.Body)
	}
}
