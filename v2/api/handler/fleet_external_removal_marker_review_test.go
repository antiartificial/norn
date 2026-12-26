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

type markerReviewFake struct {
	calls    int
	reporter string
	replay   bool
	err      error
}

func (f *markerReviewFake) RecordExternalRemovalMarkerReview(_ context.Context, id, candidate, reporter string, e etcdstore.ExternalRemovalMarkerReviewEvidence) (etcdstore.ExternalRemovalMarkerReview, bool, error) {
	f.calls++
	f.reporter = reporter
	return etcdstore.ExternalRemovalMarkerReview{OperationID: id, CandidateID: candidate, Evidence: e}, f.replay, f.err
}
func (f *markerReviewFake) ReadExternalRemovalMarkerReview(_ context.Context, id, candidate string) (etcdstore.ExternalRemovalMarkerReview, error) {
	f.calls++
	return etcdstore.ExternalRemovalMarkerReview{OperationID: id, CandidateID: candidate}, f.err
}

func TestExternalRemovalMarkerReviewRequiresDedicatedVerifierAndExplicitSensitivity(t *testing.T) {
	state := &markerReviewFake{}
	router := chi.NewRouter()
	path := "/operations/{operationID}/marker/{candidateID}/review"
	router.Post(path, ExternalRemovalMarkerReview(state))
	router.Get(path, ExternalRemovalMarkerReview(state))
	id, candidate := uuid.NewString(), uuid.NewString()
	verifier := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: externalRemovalVerifierSubject, TokenID: "verifier", Scopes: []string{ScopeFleetExternalRemovalVerify}, ExpiresAt: time.Now().Add(time.Hour)}
	reader := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "reader", TokenID: "reader", Scopes: []string{ScopeAPIRead}, ExpiresAt: time.Now().Add(time.Hour)}
	call := func(method string, p AccessPrincipal, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/operations/"+id+"/marker/"+candidate+"/review", strings.NewReader(body))
		req = WithAccessPrincipal(req, &p)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	valid := `{"planSha256":"` + strings.Repeat("1", 64) + `","planJsonSha256":"` + strings.Repeat("2", 64) + `","markerIdSha256":"` + strings.Repeat("3", 64) + `","outputs":[{"name":"secret","sensitive":true}]}`
	if rec := call(http.MethodPost, reader, valid); rec.Code != http.StatusForbidden || state.calls != 0 {
		t.Fatalf("reader post: %d", rec.Code)
	}
	if rec := call(http.MethodPost, verifier, strings.Replace(valid, `,"sensitive":true`, "", 1)); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("missing sensitivity: %d", rec.Code)
	}
	if rec := call(http.MethodPost, verifier, strings.Replace(valid, `"sensitive":true`, `"sensitive":null`, 1)); rec.Code != http.StatusBadRequest || state.calls != 0 {
		t.Fatalf("null sensitivity: %d", rec.Code)
	}
	if rec := call(http.MethodPost, verifier, valid); rec.Code != http.StatusCreated || state.reporter != "verifier" || !strings.Contains(rec.Body.String(), `"authorizesApply":false`) || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("report: %d %s", rec.Code, rec.Body)
	}
	state.replay = true
	if rec := call(http.MethodPost, verifier, valid); rec.Code != http.StatusOK {
		t.Fatalf("replay: %d", rec.Code)
	}
	if rec := call(http.MethodGet, reader, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"releasesFence":false`) {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	state.err = errors.New("uncertain")
	if rec := call(http.MethodPost, verifier, valid); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "reopen the candidate") {
		t.Fatalf("uncertain: %d %s", rec.Code, rec.Body)
	}
}
