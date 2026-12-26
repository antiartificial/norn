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
	"norn/v2/api/fleet/lifecycle"
)

type lifecycleReviewTargetStore struct {
	challenge      etcdstore.LifecycleApprovalChallenge
	challengeCalls int
	reviewReads    int
	reviewRunReads int
	reviewWrites   int
	denialReads    int
	denialWrites   int
	selections     int
}

func (s *lifecycleReviewTargetStore) ReadLifecycleApprovalChallenge(context.Context, string) (etcdstore.LifecycleApprovalChallenge, error) {
	s.challengeCalls++
	return s.challenge, nil
}
func (s *lifecycleReviewTargetStore) SelectLifecycleApprovalReview(_ context.Context, id string, run, replaces uint64, actor string) (etcdstore.LifecycleApprovalReviewSelection, bool, error) {
	s.selections++
	return etcdstore.LifecycleApprovalReviewSelection{OperationID: id, ReviewRunID: run, ReplacesReviewRunID: replaces, RequestedBy: actor}, false, nil
}
func (s *lifecycleReviewTargetStore) RecordLifecycleApprovalReview(context.Context, string, etcdstore.LifecycleApprovalReviewEvidence) (etcdstore.LifecycleApprovalReviewObservation, error) {
	s.reviewWrites++
	return etcdstore.LifecycleApprovalReviewObservation{}, nil
}
func (s *lifecycleReviewTargetStore) ReadLifecycleApprovalReview(context.Context, string) (etcdstore.LifecycleApprovalReviewObservation, error) {
	s.reviewReads++
	return etcdstore.LifecycleApprovalReviewObservation{}, nil
}
func (s *lifecycleReviewTargetStore) ReadLifecycleApprovalReviewRun(context.Context, string, uint64) (etcdstore.LifecycleApprovalReviewObservation, error) {
	s.reviewRunReads++
	return etcdstore.LifecycleApprovalReviewObservation{}, nil
}
func (s *lifecycleReviewTargetStore) ListLifecycleApprovalReviewSelections(context.Context, string) ([]etcdstore.LifecycleApprovalReviewSelection, string, error) {
	return nil, "", nil
}
func (s *lifecycleReviewTargetStore) ReadLifecycleApprovalDenial(context.Context, string) (etcdstore.LifecycleApprovalDenialObservation, error) {
	s.denialReads++
	return etcdstore.LifecycleApprovalDenialObservation{}, nil
}
func (s *lifecycleReviewTargetStore) RecordLifecycleApprovalDenial(context.Context, string, etcdstore.LifecycleApprovalDenialEvidence) (etcdstore.LifecycleApprovalDenialObservation, error) {
	s.denialWrites++
	return etcdstore.LifecycleApprovalDenialObservation{}, nil
}

type lifecycleReviewTargetStoreWithoutChallenge struct {
	inner *lifecycleReviewTargetStore
}

func (s *lifecycleReviewTargetStoreWithoutChallenge) SelectLifecycleApprovalReview(ctx context.Context, id string, run, replaces uint64, actor string) (etcdstore.LifecycleApprovalReviewSelection, bool, error) {
	return s.inner.SelectLifecycleApprovalReview(ctx, id, run, replaces, actor)
}
func (s *lifecycleReviewTargetStoreWithoutChallenge) RecordLifecycleApprovalReview(ctx context.Context, id string, evidence etcdstore.LifecycleApprovalReviewEvidence) (etcdstore.LifecycleApprovalReviewObservation, error) {
	return s.inner.RecordLifecycleApprovalReview(ctx, id, evidence)
}
func (s *lifecycleReviewTargetStoreWithoutChallenge) ReadLifecycleApprovalReview(ctx context.Context, id string) (etcdstore.LifecycleApprovalReviewObservation, error) {
	return s.inner.ReadLifecycleApprovalReview(ctx, id)
}
func (s *lifecycleReviewTargetStoreWithoutChallenge) ReadLifecycleApprovalReviewRun(ctx context.Context, id string, run uint64) (etcdstore.LifecycleApprovalReviewObservation, error) {
	return s.inner.ReadLifecycleApprovalReviewRun(ctx, id, run)
}
func (s *lifecycleReviewTargetStoreWithoutChallenge) ListLifecycleApprovalReviewSelections(ctx context.Context, cursor string) ([]etcdstore.LifecycleApprovalReviewSelection, string, error) {
	return s.inner.ListLifecycleApprovalReviewSelections(ctx, cursor)
}

type lifecycleDenialTargetStoreWithoutChallenge struct {
	inner *lifecycleReviewTargetStore
}

func (s *lifecycleDenialTargetStoreWithoutChallenge) ReadLifecycleApprovalDenial(ctx context.Context, id string) (etcdstore.LifecycleApprovalDenialObservation, error) {
	return s.inner.ReadLifecycleApprovalDenial(ctx, id)
}
func (s *lifecycleDenialTargetStoreWithoutChallenge) RecordLifecycleApprovalDenial(ctx context.Context, id string, evidence etcdstore.LifecycleApprovalDenialEvidence) (etcdstore.LifecycleApprovalDenialObservation, error) {
	return s.inner.RecordLifecycleApprovalDenial(ctx, id, evidence)
}

func reviewTargetChallenge(t *testing.T, id, provider, backend string) etcdstore.LifecycleApprovalChallenge {
	t.Helper()
	target := lifecycle.TargetIdentity{Provider: provider, ProviderAccount: "account", StateBackend: backend}
	canonical, targetID, err := lifecycle.CanonicalTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	return etcdstore.LifecycleApprovalChallenge{Binding: etcdstore.LifecycleApprovalBinding{OperationID: id, TargetID: targetID, Target: canonical}}
}

func reviewTargetVerifier() AccessPrincipal {
	return AccessPrincipal{Source: AccessPrincipalSourceManagedToken, Subject: "fleet-lifecycle-approval-review-verifier:work-staging", TokenID: "verifier", Scopes: []string{ScopeFleetLifecycleApprovalReviewVerify}, ExpiresAt: time.Now().Add(time.Hour)}
}

func reviewTargetRequest(router http.Handler, method, path, body string, principal AccessPrincipal) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = WithAccessPrincipal(req, &principal)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestFleetLifecycleApprovalReviewRejectsContainedTargetBeforePublicationOrReadback(t *testing.T) {
	id := uuid.NewString()
	paths := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/operations/" + id + "/review", ""},
		{http.MethodGet, "/operations/" + id + "/review/123", ""},
		{http.MethodPost, "/operations/" + id + "/review", `{}`},
	}
	targets := []struct {
		name     string
		provider string
		backend  string
	}{
		{"provider none", "none", "s3://bucket/state"},
		{"contained URI", "aws", "contained://qualification/state"},
	}
	for _, target := range targets {
		t.Run(target.name, func(t *testing.T) {
			for _, request := range paths {
				state := &lifecycleReviewTargetStore{challenge: reviewTargetChallenge(t, id, target.provider, target.backend)}
				router := chi.NewRouter()
				router.Get("/operations/{operationID}/review", FleetLifecycleApprovalReview(state))
				router.Get("/operations/{operationID}/review/{runID}", FleetLifecycleApprovalReview(state))
				router.Post("/operations/{operationID}/review", FleetLifecycleApprovalReview(state))
				rec := reviewTargetRequest(router, request.method, request.path, request.body, reviewTargetVerifier())
				if rec.Code != http.StatusForbidden || state.challengeCalls != 1 || state.reviewReads != 0 || state.reviewRunReads != 0 || state.reviewWrites != 0 {
					t.Fatalf("%s %s: status=%d challenge=%d reads=%d runReads=%d writes=%d body=%s", request.method, request.path, rec.Code, state.challengeCalls, state.reviewReads, state.reviewRunReads, state.reviewWrites, rec.Body)
				}
			}
		})
	}
}

func TestFleetLifecycleApprovalDenialRejectsContainedTargetBeforePublicationOrReadback(t *testing.T) {
	id := uuid.NewString()
	for _, request := range []struct {
		method string
		body   string
	}{{http.MethodGet, ""}, {http.MethodPost, `{}`}} {
		state := &lifecycleReviewTargetStore{challenge: reviewTargetChallenge(t, id, "none", "contained://qualification/state")}
		router := chi.NewRouter()
		router.Get("/operations/{operationID}/denial", FleetLifecycleApprovalDenial(state))
		router.Post("/operations/{operationID}/denial", FleetLifecycleApprovalDenial(state))
		rec := reviewTargetRequest(router, request.method, "/operations/"+id+"/denial", request.body, reviewTargetVerifier())
		if rec.Code != http.StatusForbidden || state.challengeCalls != 1 || state.denialReads != 0 || state.denialWrites != 0 {
			t.Fatalf("%s: status=%d challenge=%d reads=%d writes=%d body=%s", request.method, rec.Code, state.challengeCalls, state.denialReads, state.denialWrites, rec.Body)
		}
	}
}

func TestFleetLifecycleReviewTargetReaderIsRequiredAndNoncontainedTargetsContinue(t *testing.T) {
	id := uuid.NewString()
	missingStore := &lifecycleReviewTargetStore{}
	missing := &lifecycleReviewTargetStoreWithoutChallenge{inner: missingStore}
	router := chi.NewRouter()
	router.Get("/operations/{operationID}/review", FleetLifecycleApprovalReview(missing))
	rec := reviewTargetRequest(router, http.MethodGet, "/operations/"+id+"/review", "", reviewTargetVerifier())
	if rec.Code != http.StatusServiceUnavailable || missingStore.reviewReads != 0 {
		t.Fatalf("missing challenge reader: status=%d reads=%d body=%s", rec.Code, missingStore.reviewReads, rec.Body)
	}
	missingDenialStore := &lifecycleReviewTargetStore{}
	missingDenial := &lifecycleDenialTargetStoreWithoutChallenge{inner: missingDenialStore}
	router = chi.NewRouter()
	router.Get("/operations/{operationID}/denial", FleetLifecycleApprovalDenial(missingDenial))
	rec = reviewTargetRequest(router, http.MethodGet, "/operations/"+id+"/denial", "", reviewTargetVerifier())
	if rec.Code != http.StatusServiceUnavailable || missingDenialStore.denialReads != 0 {
		t.Fatalf("missing denial challenge reader: status=%d reads=%d body=%s", rec.Code, missingDenialStore.denialReads, rec.Body)
	}

	incompatible := &lifecycleReviewTargetStore{challenge: reviewTargetChallenge(t, id, "aws", "s3://bucket/state")}
	incompatible.challenge.Binding.TargetID = "tgt_incompatible"
	router = chi.NewRouter()
	router.Get("/operations/{operationID}/review", FleetLifecycleApprovalReview(incompatible))
	rec = reviewTargetRequest(router, http.MethodGet, "/operations/"+id+"/review", "", reviewTargetVerifier())
	if rec.Code != http.StatusServiceUnavailable || incompatible.challengeCalls != 1 || incompatible.reviewReads != 0 {
		t.Fatalf("incompatible challenge reader: status=%d challenge=%d reads=%d body=%s", rec.Code, incompatible.challengeCalls, incompatible.reviewReads, rec.Body)
	}

	state := &lifecycleReviewTargetStore{challenge: reviewTargetChallenge(t, id, "aws", "s3://bucket/state")}
	router = chi.NewRouter()
	router.Get("/operations/{operationID}/review", FleetLifecycleApprovalReview(state))
	router.Get("/operations/{operationID}/review/{runID}", FleetLifecycleApprovalReview(state))
	router.Post("/operations/{operationID}/review", FleetLifecycleApprovalReview(state))
	router.Get("/operations/{operationID}/denial", FleetLifecycleApprovalDenial(state))
	router.Post("/operations/{operationID}/denial", FleetLifecycleApprovalDenial(state))
	rec = reviewTargetRequest(router, http.MethodGet, "/operations/"+id+"/review", "", reviewTargetVerifier())
	if rec.Code != http.StatusOK {
		t.Fatalf("noncontained review read: status=%d body=%s", rec.Code, rec.Body)
	}
	rec = reviewTargetRequest(router, http.MethodGet, "/operations/"+id+"/review/123", "", reviewTargetVerifier())
	if rec.Code != http.StatusOK {
		t.Fatalf("noncontained exact review read: status=%d body=%s", rec.Code, rec.Body)
	}
	rec = reviewTargetRequest(router, http.MethodPost, "/operations/"+id+"/review", `{}`, reviewTargetVerifier())
	if rec.Code != http.StatusBadRequest || state.reviewWrites != 0 {
		t.Fatal("accepted empty review")
	}
	approval := `{"challengeSha256":"challenge","reviewRunId":123,"repositoryId":1,"environmentId":2,"reviewerId":3,"workflowSha256":"workflow","transcriptSha256":"transcript","sourceCommit":"source","observedAt":"2026-12-26T00:00:00Z"}`
	for _, invalid := range []string{`{"reviewRunId":1,` + approval[1:], `{"reviewRunID":123,` + approval[1:], approval + "{}"} {
		rec = reviewTargetRequest(router, http.MethodPost, "/operations/"+id+"/review", invalid, reviewTargetVerifier())
		if rec.Code != http.StatusBadRequest || state.reviewWrites != 0 {
			t.Fatal("ambiguous or duplicate fields accepted")
		}
	}
	rec = reviewTargetRequest(router, http.MethodPost, "/operations/"+id+"/review", approval, reviewTargetVerifier())
	if rec.Code != http.StatusCreated {
		t.Fatalf("noncontained review write: status=%d body=%s", rec.Code, rec.Body)
	}
	rec = reviewTargetRequest(router, http.MethodGet, "/operations/"+id+"/denial", "", reviewTargetVerifier())
	if rec.Code != http.StatusOK {
		t.Fatalf("noncontained denial read: status=%d body=%s", rec.Code, rec.Body)
	}
	denial := `{"decision":"deny","challengeSha256":"challenge","reviewRunId":123,"requestRunId":124,"repositoryId":1,"environmentId":2,"reviewerId":3,"workflowSha256":"workflow","transcriptSha256":"transcript","sourceCommit":"source","observedAt":"2026-12-26T00:00:00Z"}`
	rec = reviewTargetRequest(router, http.MethodPost, "/operations/"+id+"/denial", denial, reviewTargetVerifier())
	if rec.Code != http.StatusCreated {
		t.Fatalf("noncontained denial write: status=%d body=%s", rec.Code, rec.Body)
	}
	if state.challengeCalls != 9 || state.reviewReads != 1 || state.reviewRunReads != 1 || state.reviewWrites != 1 || state.denialReads != 1 || state.denialWrites != 1 {
		t.Fatalf("noncontained calls: challenge=%d reviewReads=%d runReads=%d reviewWrites=%d denialReads=%d denialWrites=%d", state.challengeCalls, state.reviewReads, state.reviewRunReads, state.reviewWrites, state.denialReads, state.denialWrites)
	}
}

func TestFleetLifecycleApprovalReviewSelectionRejectsContainedTarget(t *testing.T) {
	id := uuid.NewString()
	state := &lifecycleReviewTargetStore{challenge: reviewTargetChallenge(t, id, "none", "contained://qualification/state")}
	router := chi.NewRouter()
	router.Post("/operations/{operationID}/selection", FleetLifecycleApprovalReviewSelection(state))
	operator := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator", Scopes: []string{ScopePlatformOperate}, ExpiresAt: time.Now().Add(time.Hour)}
	rec := reviewTargetRequest(router, http.MethodPost, "/operations/"+id+"/selection", `{"reviewRunId":123,"replacesReviewRunId":0}`, operator)
	if rec.Code != http.StatusForbidden || state.selections != 0 || state.challengeCalls != 1 {
		t.Fatalf("selection: status=%d selections=%d challenge=%d body=%s", rec.Code, state.selections, state.challengeCalls, rec.Body)
	}
}
