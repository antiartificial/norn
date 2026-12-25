package main

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/config"
)

func TestLifecycleInterruptionRoutesRequireBothGatesAndExactRepository(t *testing.T) {
	for _, test := range []struct {
		name                string
		inspector, verifier bool
		repo                string
		want                bool
	}{
		{"default", false, false, "antiartificial/norn-fleet", false},
		{"inspector alone", true, false, "antiartificial/norn-fleet", false},
		{"verifier alone", false, true, "antiartificial/norn-fleet", false},
		{"wrong repository", true, true, "other/repo", false},
		{"explicit staging", true, true, "antiartificial/norn-fleet", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			router := chi.NewRouter()
			cfg := &config.Config{FleetLifecycleInterruptionInspectorEnabled: test.inspector, FleetLifecycleExecutionVerifierEnabled: test.verifier, FleetGitHubRepository: test.repo}
			registerEtcdLifecycleInterruptionInspectorRoutes(router, cfg, activeManagedIdentity{}, nil)
			for _, route := range []struct{ method, path string }{
				{http.MethodPost, "/api/v1/fleet/lifecycle/operations/01234567-89ab-4cde-8123-456789abcdef/interruption-inspection"},
				{http.MethodGet, "/api/v1/fleet/lifecycle/interruption-inspection-queue"},
				{http.MethodPost, "/api/v1/fleet/lifecycle/operations/01234567-89ab-4cde-8123-456789abcdef/interruption-observation"},
			} {
				if got := router.Match(chi.NewRouteContext(), route.method, route.path); got != test.want {
					t.Fatalf("%s %s: got %v", route.method, route.path, got)
				}
			}
		})
	}
}
