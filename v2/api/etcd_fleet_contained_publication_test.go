package main

import (
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/config"
	"strings"
	"testing"
)

func TestContainedPublicationRouter(t *testing.T) {
	cfg := config.Config{EnvironmentExplicit: true, Environment: "development", Profile: "development", FleetContainedReviewPublicKey: strings.Repeat("a", 64), FleetContainedReviewVerifierEnabled: true, FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true}
	for i, change := range []func(*config.Config){
		func(c *config.Config) {}, func(c *config.Config) { c.EnvironmentExplicit = false }, func(c *config.Config) { c.Profile = "production" }, func(c *config.Config) { c.Environment = "staging" }, func(c *config.Config) { c.FleetContainedReviewPublicKey = "" }, func(c *config.Config) { c.FleetContainedReviewVerifierEnabled = false }, func(c *config.Config) { c.FleetLifecyclePlanVerifierEnabled = false }, func(c *config.Config) { c.FleetLifecycleApprovalChallengeEnabled = false }} {
		c := cfg
		change(&c)
		local, ordinary := chi.NewRouter(), chi.NewRouter()
		registerContainedReviewRoutes(local, &c, nil, nil)
		registerEtcdFleetTargetRoutes(ordinary, &c, nil, nil, nil)
		for _, name := range []string{"publish-approval", "publish-denial"} {
			path := "/api/v1/fleet/lifecycle/contained/operations/" + uuid.NewString() + "/" + name
			if local.Match(chi.NewRouteContext(), "POST", path) != (i == 0) || local.Match(chi.NewRouteContext(), "GET", path) || ordinary.Match(chi.NewRouteContext(), "POST", path) {
				t.Fatalf("route exposure %s gate %d", name, i)
			}
		}
	}
}
