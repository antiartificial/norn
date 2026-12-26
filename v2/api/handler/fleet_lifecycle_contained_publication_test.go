package handler

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http/httptest"
	"norn/v2/api/etcdstore"
	"norn/v2/api/store"
	"strings"
	"testing"
	"time"
)

type publicationFake struct {
	calls     int
	id, actor string
	evidence  any
	err       error
}

func (f *publicationFake) PublishContainedDecision(_ context.Context, id, actor string, e any) (etcdstore.LifecycleApprovalReviewSelection, error) {
	f.calls++
	f.id = id
	f.actor = actor
	f.evidence = e
	return etcdstore.LifecycleApprovalReviewSelection{OperationID: id, ReviewRunID: 456}, f.err
}
func TestContainedPublicationHandler(t *testing.T) {
	id := uuid.NewString()
	const approval = `{"challengeSha256":"c","reviewRunId":456,"repositoryId":1,"environmentId":2,"reviewerId":3,"workflowSha256":"w","transcriptSha256":"t","sourceCommit":"s","observedAt":"2026-12-26T12:00:00Z"}`
	denial := `{"decision":"deny","requestRunId":455,` + approval[1:]
	principal := AccessPrincipal{Subject: "fleet-contained-review-verifier:qualification", TokenID: "publisher-identity", Scopes: []string{ScopeFleetContainedReviewVerify}, Source: AccessPrincipalSourceManagedToken, ExpiresAt: time.Now().Add(time.Hour)}
	run := func(p AccessPrincipal, deny bool, body, suffix string, headers int, err error, want int) {
		t.Helper()
		f := &publicationFake{err: err}
		router := chi.NewRouter()
		router.Post("/{operationID}", FleetContainedPublication(f, deny))
		req := httptest.NewRequest("POST", "/"+id+suffix, strings.NewReader(body))
		for i := 0; i < headers; i++ {
			req.Header.Add("X-Norn-Contained-Review", "test-receipt")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, WithAccessPrincipal(req, &p))
		if rec.Code != want || strings.Contains(rec.Body.String(), "publisher-identity") {
			t.Fatalf("status %d want %d: %s", rec.Code, want, rec.Body.String())
		}
		if want == 400 || want == 403 {
			if f.calls != 0 {
				t.Fatal("invalid request reached authority")
			}
			return
		}
		if f.calls != 1 || f.id != id || f.actor != principal.TokenID {
			t.Fatal("incorrect caller binding")
		}
		_, isDenial := f.evidence.(etcdstore.LifecycleApprovalDenialEvidence)
		if isDenial != deny {
			t.Fatal("decision changed")
		}
	}
	run(principal, false, approval, "", 1, nil, 201)
	run(principal, true, denial, "", 1, nil, 201)
	run(principal, false, approval, "", 1, etcdstore.ErrLifecycleIntentConflict, 409)
	run(principal, true, denial, "", 1, &store.AcceptanceIndeterminateError{}, 503)
	run(principal, false, denial, "", 1, nil, 400)
	run(principal, true, approval, "", 1, nil, 400)
	run(principal, true, strings.Replace(denial, "deny", "approve", 1), "", 1, nil, 400)
	for _, prefix := range []string{`"reviewRunId":455,`, `"publisher":"x",`, `"ReviewRunId":456,`} {
		run(principal, false, "{"+prefix+approval[1:], "", 1, nil, 400)
	}
	for _, n := range []int{0, 2} {
		run(principal, false, approval, "", n, nil, 400)
	}
	run(principal, false, approval, "?actor=x", 1, nil, 400)
	for _, change := range []func(*AccessPrincipal){
		func(p *AccessPrincipal) { p.Legacy = true }, func(p *AccessPrincipal) { p.CI = &CIIdentity{} }, func(p *AccessPrincipal) { p.DeviceID = "x" }, func(p *AccessPrincipal) { p.TokenID = "" }, func(p *AccessPrincipal) { p.ExpiresAt = time.Now().Add(-time.Hour) }, func(p *AccessPrincipal) { p.Subject = "operator" }, func(p *AccessPrincipal) { p.Scopes = []string{ScopePlatformOperate} }, func(p *AccessPrincipal) { p.Scopes = []string{ScopeFleetContainedReviewVerify, ScopeAdmin} }, func(p *AccessPrincipal) { p.Source = "" }} {
		p := principal
		change(&p)
		run(p, false, approval, "", 1, nil, 403)
	}
}
