package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/config"
)

func TestLifecycleWorkloadObservationRouteRequiresTerminalGatesAndExactPins(t *testing.T) {
	target := "tgt_" + strings.Repeat("a", 64)
	contract := strings.Repeat("b", 64)
	base := config.Config{
		FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true,
		FleetLifecycleApprovalReviewVerifierEnabled: true, FleetLifecycleExecutionVerifierEnabled: true,
		FleetLifecycleTerminalVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet",
		FleetLifecycleWorkloadTargetID: target, FleetLifecycleWorkloadContractSHA256: contract,
	}
	for _, tc := range []struct {
		name   string
		mutate func(*config.Config)
		want   bool
	}{
		{"all", func(*config.Config) {}, true},
		{"plan", func(c *config.Config) { c.FleetLifecyclePlanVerifierEnabled = false }, false},
		{"challenge", func(c *config.Config) { c.FleetLifecycleApprovalChallengeEnabled = false }, false},
		{"review", func(c *config.Config) { c.FleetLifecycleApprovalReviewVerifierEnabled = false }, false},
		{"execution", func(c *config.Config) { c.FleetLifecycleExecutionVerifierEnabled = false }, false},
		{"terminal", func(c *config.Config) { c.FleetLifecycleTerminalVerifierEnabled = false }, false},
		{"repository", func(c *config.Config) { c.FleetGitHubRepository = "other/repo" }, false},
		{"missing target", func(c *config.Config) { c.FleetLifecycleWorkloadTargetID = "" }, false},
		{"bad target", func(c *config.Config) { c.FleetLifecycleWorkloadTargetID = strings.ToUpper(target) }, false},
		{"missing contract", func(c *config.Config) { c.FleetLifecycleWorkloadContractSHA256 = "" }, false},
		{"bad contract", func(c *config.Config) { c.FleetLifecycleWorkloadContractSHA256 = strings.ToUpper(contract) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.mutate(&cfg)
			router := chi.NewRouter()
			registerEtcdFleetTargetRoutes(router, &cfg, nil, nil, nil)
			path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/workload-observation"
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				if matched := router.Match(chi.NewRouteContext(), method, path); matched != tc.want {
					t.Fatalf("method=%s matched=%t want=%t", method, matched, tc.want)
				}
			}
			if router.Match(chi.NewRouteContext(), http.MethodPut, path) {
				t.Fatal("unexpected workload observation method")
			}
		})
	}
}
