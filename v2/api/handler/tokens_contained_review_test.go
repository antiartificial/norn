package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"norn/v2/api/store"
)

func TestContainedReviewTokenIsPrivateAndExclusive(t *testing.T) {
	const subject = "fleet-contained-review-verifier:qualification"
	now := time.Now()

	t.Run("principal binding", func(t *testing.T) {
		record, err := NewManagedAccessTokenRecord(subject, []string{ScopeFleetContainedReviewVerify}, time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		if record.Subject != subject || len(record.Scopes) != 1 || record.Scopes[0] != ScopeFleetContainedReviewVerify {
			t.Fatalf("record subject=%q scopes=%v", record.Subject, record.Scopes)
		}
		if _, err := NewManagedAccessTokenRecord("fleet-contained-review-verifier:work-staging", []string{ScopeFleetContainedReviewVerify}, time.Hour, now); err == nil {
			t.Fatal("contained review scope accepted the wrong principal")
		}
	})

	t.Run("mixed scope", func(t *testing.T) {
		if _, err := NewManagedAccessTokenRecord(subject, []string{ScopeFleetContainedReviewVerify, ScopeAPIRead}, time.Hour, now); err == nil {
			t.Fatal("contained review scope accepted a mixed scope grant")
		}
	})

	t.Run("public issuance refusal", func(t *testing.T) {
		h := &Handler{db: &store.DB{}}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tokens", strings.NewReader(`{"ttl":"1h","note":"fleet-contained-review-verifier:qualification","scopes":["fleet:contained-review-verify"]}`))
		req = WithAccessPrincipal(req, &AccessPrincipal{Scopes: []string{ScopeAdmin}})
		rec := httptest.NewRecorder()

		h.CreateAccessToken(rec, req)

		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "not grantable through the public token API") {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	})
}
