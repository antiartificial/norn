package main

import (
	"context"
	"github.com/go-chi/chi/v5"
	"net/http"
	"net/http/httptest"
	"norn/v2/api/config"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/etcdstore"
	"norn/v2/api/handler"
)

// Verify the actual registry decisions before publication and again after both
// worker processes have exited. Only the test's own two managed tokens retire.
func checkObservationCredentials(t *testing.T, client *clientv3.Client, prefix string, cfg *config.Config, routes http.Handler, base, reader, verifier, readerID, verifierID string) {
	t.Helper()
	path := base + "/workload-observation"
	check := func(ctx context.Context, route, bearer string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, route, nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+bearer)
		result := httptest.NewRecorder()
		routes.ServeHTTP(result, r)
		if result.Code != want {
			t.Errorf("managed observation route %s returned %d, want %d", route, result.Code, want)
		}
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		registry := etcdstore.NewAuthStore(client, prefix)
		credentials := chi.NewRouter()
		registerEtcdFleetCredentialRoutes(credentials, cfg, registry, false)
		retire := func(bearer, id string) {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/revoke", nil).WithContext(ctx)
			r.Header.Set("Authorization", "Bearer "+bearer)
			response := httptest.NewRecorder()
			credentials.ServeHTTP(response, r)
			if response.Code != http.StatusNoContent {
				t.Errorf("self retirement failed: %d", response.Code)
				if _, err := registry.RevokeAccessToken(ctx, id); err != nil {
					t.Error(err)
				}
			}
		}
		retire(verifier, verifierID)
		check(ctx, path, verifier, http.StatusUnauthorized)
		check(ctx, base, reader, http.StatusOK)
		retire(reader, readerID)
		check(ctx, base, reader, http.StatusUnauthorized)
		for _, id := range []string{readerID, verifierID} {
			active, err := registry.AccessTokenActive(ctx, id)
			if err != nil || active {
				t.Error("retirement was not durable")
			}
		}
		if !t.Failed() {
			t.Log("managed verifier and reader self-revoked independently and rejected")
		}
	})
	unknown, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-workload-verifier:work-staging", []string{handler.ScopeFleetLifecycleWorkloadVerify}, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	unregistered, err := handler.SignManagedAccessToken(cfg.APIToken, unknown)
	if err != nil {
		t.Fatal(err)
	}
	check(t.Context(), path, unregistered, http.StatusUnauthorized)
	check(t.Context(), path, reader, http.StatusForbidden)
	check(t.Context(), base, verifier, http.StatusForbidden)
	check(t.Context(), base, reader, http.StatusOK)
	check(t.Context(), path, verifier, http.StatusNotFound)
	if t.Failed() {
		t.FailNow()
	}
}
