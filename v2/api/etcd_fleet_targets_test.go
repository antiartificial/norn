package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"norn/v2/api/internal/containedreview"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"

	"norn/v2/api/config"
	"norn/v2/api/etcdstore"
	fleetlifecycle "norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/handler"
	"norn/v2/api/store"
)

func TestLifecyclePlanRetryCapabilityRequiresProtectedVerifier(t *testing.T) {
	for _, tc := range []struct {
		cfg     *config.Config
		enabled bool
	}{
		{&config.Config{}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetGitHubRepository: "other/repository"}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		capabilities := etcdFleetCapabilities(tc.cfg, false)
		present := containsCapability(capabilities["features"].([]string), "fleet-lifecycle-plan-verification-retry-v1")
		endpoint := capabilities["endpoints"].(map[string]string)["fleetLifecyclePlanVerificationRetry"]
		if present != tc.enabled || (endpoint != "") != tc.enabled {
			t.Fatalf("retry capability enabled=%t feature=%t endpoint=%q", tc.enabled, present, endpoint)
		}
	}
}

func TestExternalRemovalDisclosureCapabilityRequiresTerminalGate(t *testing.T) {
	for _, tc := range []struct {
		cfg  *config.Config
		want bool
	}{
		{&config.Config{}, false},
		{&config.Config{FleetExternalRemovalTerminalVerifierEnabled: true, FleetGitHubRepository: "other/repository"}, false},
		{&config.Config{FleetGitHubRepository: "antiartificial/norn-fleet"}, false},
		{&config.Config{FleetExternalRemovalTerminalVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		caps := etcdFleetCapabilities(tc.cfg, false)
		if got := containsCapability(caps["features"].([]string), "fleet-external-removal-contract-disclosure-v1"); got != tc.want {
			t.Fatalf("disclosure capability=%t want=%t", got, tc.want)
		}
	}
}

func TestTargetRegistrationActorCapabilityAndRouteRequireGate(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := &config.Config{FleetTargetRegistrationActorEnabled: enabled}
		caps := etcdFleetCapabilities(cfg, false)
		feature := containsCapability(caps["features"].([]string), "fleet-target-registration-actor-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetTargetRegistrationActor"]
		if feature != enabled || (endpoint != "") != enabled {
			t.Fatalf("target actor capability enabled=%t feature=%t endpoint=%q", enabled, feature, endpoint)
		}
		router := chi.NewRouter()
		registerEtcdFleetTargetRoutes(router, cfg, nil, nil, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/fleet/target-registration-actor", nil))
		if (!enabled && w.Code != http.StatusNotFound) || (enabled && (w.Code == http.StatusNotFound || w.Code == http.StatusOK)) {
			t.Fatalf("target actor route enabled=%t status=%d", enabled, w.Code)
		}
	}
}

func TestLifecycleRequestActorCapabilityAndRouteRequireGate(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		cfg := &config.Config{FleetLifecycleRequestActorEnabled: enabled}
		caps := etcdFleetCapabilities(cfg, false)
		feature := containsCapability(caps["features"].([]string), "fleet-lifecycle-request-actor-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetLifecycleRequestActor"]
		if feature != enabled || (endpoint != "") != enabled {
			t.Fatalf("actor capability enabled=%t feature=%t endpoint=%q", enabled, feature, endpoint)
		}
		router := chi.NewRouter()
		registerEtcdFleetTargetRoutes(router, cfg, nil, nil, nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/fleet/lifecycle/request-actor", nil))
		if (!enabled && w.Code != http.StatusNotFound) || (enabled && (w.Code == http.StatusNotFound || w.Code == http.StatusOK)) {
			t.Fatalf("actor route enabled=%t status=%d", enabled, w.Code)
		}
	}
}

func TestLifecyclePlanLaunchCapabilityRequiresBothGatesAndRepository(t *testing.T) {
	for _, tc := range []struct {
		cfg     *config.Config
		enabled bool
	}{
		{&config.Config{}, false},
		{&config.Config{FleetLifecyclePlanLauncherEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecyclePlanLauncherEnabled: true, FleetGitHubRepository: "other/repository"}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecyclePlanLauncherEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		caps := etcdFleetCapabilities(tc.cfg, false)
		feature := containsCapability(caps["features"].([]string), "fleet-lifecycle-plan-launch-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetLifecyclePlanLaunch"]
		if feature != tc.enabled || (endpoint != "") != tc.enabled {
			t.Fatalf("launch capability enabled=%t feature=%t endpoint=%q", tc.enabled, feature, endpoint)
		}
	}
}

func TestLifecycleExecutionRequestCapabilityRequiresProtectedGates(t *testing.T) {
	base := config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetLifecycleExecutionVerifierEnabled: true, FleetLifecycleExecutionRequestEnabled: true, FleetLifecycleExecutionWithdrawalEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}
	for _, missing := range []string{"none", "request", "execution", "review", "challenge", "plan", "repository"} {
		cfg := base
		switch missing {
		case "request":
			cfg.FleetLifecycleExecutionRequestEnabled = false
		case "execution":
			cfg.FleetLifecycleExecutionVerifierEnabled = false
		case "review":
			cfg.FleetLifecycleApprovalReviewVerifierEnabled = false
		case "challenge":
			cfg.FleetLifecycleApprovalChallengeEnabled = false
		case "plan":
			cfg.FleetLifecyclePlanVerifierEnabled = false
		case "repository":
			cfg.FleetGitHubRepository = "other/repo"
		}
		caps := etcdFleetCapabilities(&cfg, false)
		present := containsCapability(caps["features"].([]string), "fleet-lifecycle-execution-request-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetLifecycleExecutionRequest"]
		if present != (missing == "none") || (endpoint != "") != present {
			t.Fatalf("missing=%s feature=%t endpoint=%q", missing, present, endpoint)
		}
		withdrawal := containsCapability(caps["features"].([]string), "fleet-lifecycle-execution-withdrawal-v1")
		withdrawalEndpoint := caps["endpoints"].(map[string]string)["fleetLifecycleExecutionWithdrawal"]
		if withdrawal != present || (withdrawalEndpoint != "") != withdrawal {
			t.Fatalf("missing=%s withdrawal=%t endpoint=%q", missing, withdrawal, withdrawalEndpoint)
		}
	}
	base.FleetLifecycleExecutionWithdrawalEnabled = false
	caps := etcdFleetCapabilities(&base, false)
	if containsCapability(caps["features"].([]string), "fleet-lifecycle-execution-withdrawal-v1") || caps["endpoints"].(map[string]string)["fleetLifecycleExecutionWithdrawal"] != "" {
		t.Fatal("withdrawal advertised without its independent gate")
	}
}

func TestLifecycleClaimRetirementRouteRequiresEveryGate(t *testing.T) {
	base := config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetLifecycleExecutionVerifierEnabled: true, FleetLifecycleExecutionRequestEnabled: true, FleetLifecycleExecutionClaimRetirementEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}
	for _, tc := range []struct {
		name   string
		mutate func(*config.Config)
		want   bool
	}{
		{"all", func(*config.Config) {}, true}, {"retirement", func(c *config.Config) { c.FleetLifecycleExecutionClaimRetirementEnabled = false }, false},
		{"execution", func(c *config.Config) { c.FleetLifecycleExecutionRequestEnabled = false }, false}, {"execution-verifier", func(c *config.Config) { c.FleetLifecycleExecutionVerifierEnabled = false }, false},
		{"review", func(c *config.Config) { c.FleetLifecycleApprovalReviewVerifierEnabled = false }, false}, {"challenge", func(c *config.Config) { c.FleetLifecycleApprovalChallengeEnabled = false }, false},
		{"plan", func(c *config.Config) { c.FleetLifecyclePlanVerifierEnabled = false }, false}, {"repository", func(c *config.Config) { c.FleetGitHubRepository = "other/repo" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			tc.mutate(&cfg)
			router := chi.NewRouter()
			registerEtcdFleetTargetRoutes(router, &cfg, nil, nil, nil)
			path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/execution-request/retire-claim"
			matched := router.Match(chi.NewRouteContext(), http.MethodPost, path)
			caps := etcdFleetCapabilities(&cfg, false)
			feature := containsCapability(caps["features"].([]string), "fleet-lifecycle-execution-claim-retirement-v1")
			endpoint := caps["endpoints"].(map[string]string)["fleetLifecycleExecutionClaimRetirement"]
			if matched != tc.want || feature != tc.want || (endpoint != "") != tc.want {
				t.Fatalf("matched=%t feature=%t endpoint=%q", matched, feature, endpoint)
			}
		})
	}
}

func TestExternalRemovalWithdrawalCapabilityRequiresIndependentGate(t *testing.T) {
	base := config.Config{FleetExternalRemovalVerifierEnabled: true, FleetExternalRemovalExecutionEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}
	for _, tc := range []struct {
		enabled, execution, verifier bool
		want                         bool
	}{{false, true, true, false}, {true, true, true, true}, {true, false, true, false}, {true, true, false, false}} {
		cfg := base
		cfg.FleetExternalRemovalExecutionWithdrawalEnabled = tc.enabled
		cfg.FleetExternalRemovalExecutionEnabled = tc.execution
		cfg.FleetExternalRemovalVerifierEnabled = tc.verifier
		caps := etcdFleetCapabilities(&cfg, false)
		feature := containsCapability(caps["features"].([]string), "fleet-external-removal-execution-withdrawal-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetExternalRemovalExecutionWithdrawal"]
		if feature != tc.want || (endpoint != "") != tc.want {
			t.Fatalf("config=%+v feature=%t endpoint=%q", tc, feature, endpoint)
		}
	}
}

func TestExternalRemovalHandoffObservationRequiresIndependentGate(t *testing.T) {
	path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/external-removal-handoff-observation"
	for _, tc := range []struct {
		inspector, handoff bool
		repository         string
		want               bool
	}{
		{false, false, "antiartificial/norn-fleet", false},
		{true, false, "antiartificial/norn-fleet", false},
		{false, true, "antiartificial/norn-fleet", false},
		{true, true, "other/repo", false},
		{true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := config.Config{FleetExternalRemovalInspectorEnabled: tc.inspector, FleetExternalRemovalHandoffObservationEnabled: tc.handoff, FleetGitHubRepository: tc.repository}
		router := chi.NewRouter()
		registerEtcdExternalRemovalInspectorRoutes(router, &cfg, nil, nil)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if matched := router.Match(chi.NewRouteContext(), method, path); matched != tc.want {
				t.Fatalf("config=%+v method=%s matched=%t", tc, method, matched)
			}
		}
		caps := etcdFleetCapabilities(&cfg, false)
		feature := containsCapability(caps["features"].([]string), "fleet-external-removal-handoff-observation-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetExternalRemovalHandoffObservation"]
		if feature != tc.want || (endpoint != "") != tc.want {
			t.Fatalf("config=%+v feature=%t endpoint=%q", tc, feature, endpoint)
		}
	}
}

func TestExternalRemovalMarkerRequestsRequireIndependentGate(t *testing.T) {
	id, candidate := uuid.NewString(), uuid.NewString()
	base := "/api/v1/fleet/lifecycle/operations/" + id + "/external-removal-marker-requests"
	for _, tc := range []struct {
		marker, verifier, terminal bool
		repository                 string
		want                       bool
	}{
		{false, true, true, "antiartificial/norn-fleet", false},
		{true, false, true, "antiartificial/norn-fleet", false},
		{true, true, false, "antiartificial/norn-fleet", false},
		{true, true, true, "other/repo", false},
		{true, true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := config.Config{FleetExternalRemovalMarkerRequestEnabled: tc.marker, FleetExternalRemovalVerifierEnabled: tc.verifier,
			FleetExternalRemovalTerminalVerifierEnabled: tc.terminal, FleetGitHubRepository: tc.repository}
		router := chi.NewRouter()
		registerEtcdExternalRemovalMarkerRoutes(router, &cfg, nil, nil)
		for _, route := range []struct{ method, path string }{{http.MethodPost, base}, {http.MethodGet, base + "/" + candidate}, {http.MethodPost, base + "/" + candidate + "/review"}, {http.MethodGet, base + "/" + candidate + "/review"}, {http.MethodPost, base + "/" + candidate + "/approval-challenge"}, {http.MethodGet, base + "/" + candidate + "/approval-challenge"}} {
			if matched := router.Match(chi.NewRouteContext(), route.method, route.path); matched != tc.want {
				t.Fatalf("config=%+v route=%+v matched=%t", tc, route, matched)
			}
		}
		caps := etcdFleetCapabilities(&cfg, false)
		feature := containsCapability(caps["features"].([]string), "fleet-external-removal-marker-request-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetExternalRemovalMarkerRequests"]
		if feature != tc.want || (endpoint != "") != tc.want {
			t.Fatalf("config=%+v feature=%t endpoint=%q", tc, feature, endpoint)
		}
		reviewFeature := containsCapability(caps["features"].([]string), "fleet-external-removal-marker-review-v1")
		reviewEndpoint := caps["endpoints"].(map[string]string)["fleetExternalRemovalMarkerReview"]
		if reviewFeature != tc.want || (reviewEndpoint != "") != tc.want {
			t.Fatalf("config=%+v review feature=%t endpoint=%q", tc, reviewFeature, reviewEndpoint)
		}
		challengeFeature := containsCapability(caps["features"].([]string), "fleet-external-removal-marker-challenge-v1")
		challengeEndpoint := caps["endpoints"].(map[string]string)["fleetExternalRemovalMarkerChallenge"]
		if challengeFeature != tc.want || (challengeEndpoint != "") != tc.want {
			t.Fatalf("config=%+v challenge feature=%t endpoint=%q", tc, challengeFeature, challengeEndpoint)
		}
	}
}

func TestExternalRemovalCatalogIntentRequiresIndependentGate(t *testing.T) {
	path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/external-removal-catalog-intent"
	for _, tc := range []struct {
		inspector, catalog bool
		repository         string
		want               bool
	}{
		{false, false, "antiartificial/norn-fleet", false}, {true, false, "antiartificial/norn-fleet", false},
		{false, true, "antiartificial/norn-fleet", false}, {true, true, "other/repo", false}, {true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := config.Config{FleetExternalRemovalInspectorEnabled: tc.inspector, FleetExternalRemovalCatalogIntentEnabled: tc.catalog, FleetGitHubRepository: tc.repository}
		router := chi.NewRouter()
		registerEtcdExternalRemovalInspectorRoutes(router, &cfg, nil, nil)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if matched := router.Match(chi.NewRouteContext(), method, path); matched != tc.want {
				t.Fatalf("config=%+v method=%s matched=%t", tc, method, matched)
			}
		}
		caps := etcdFleetCapabilities(&cfg, false)
		feature := containsCapability(caps["features"].([]string), "fleet-external-removal-catalog-intent-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetExternalRemovalCatalogIntent"]
		if feature != tc.want || (endpoint != "") != tc.want {
			t.Fatalf("config=%+v feature=%t endpoint=%q", tc, feature, endpoint)
		}
	}
}

func TestReviewedLifecycleReservationRouteIsReadOnlyAndGated(t *testing.T) {
	path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/reviewed-reservation"
	for _, tc := range []struct {
		cfg     *config.Config
		enabled bool
	}{
		{&config.Config{}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetGitHubRepository: "other/repository"}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		router := chi.NewRouter()
		registerEtcdFleetTargetRoutes(router, tc.cfg, nil, nil, nil)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			matched := router.Match(chi.NewRouteContext(), method, path)
			if matched != (tc.enabled && method == http.MethodGet) {
				t.Fatalf("enabled=%t method=%s matched=%t", tc.enabled, method, matched)
			}
		}
	}
}

func TestReviewedLifecycleExecutionRouteRequiresAllGates(t *testing.T) {
	path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/reviewed-execution-start"
	for _, tc := range []struct {
		cfg     *config.Config
		enabled bool
	}{
		{&config.Config{}, false},
		{&config.Config{FleetLifecycleExecutionVerifierEnabled: true}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetLifecycleExecutionVerifierEnabled: true, FleetGitHubRepository: "other/repository"}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetLifecycleExecutionVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		router := chi.NewRouter()
		registerEtcdFleetTargetRoutes(router, tc.cfg, nil, nil, nil)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if matched := router.Match(chi.NewRouteContext(), method, path); matched != tc.enabled {
				t.Fatalf("enabled=%t method=%s matched=%t", tc.enabled, method, matched)
			}
		}
	}
}

func TestReviewedLifecycleTerminalRouteRequiresAllGates(t *testing.T) {
	path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/reviewed-scoped-terminal"
	for _, tc := range []struct {
		cfg     *config.Config
		enabled bool
	}{
		{&config.Config{}, false},
		{&config.Config{FleetLifecycleTerminalVerifierEnabled: true}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetLifecycleExecutionVerifierEnabled: true, FleetLifecycleTerminalVerifierEnabled: true, FleetGitHubRepository: "other/repository"}, false},
		{&config.Config{FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetLifecycleExecutionVerifierEnabled: true, FleetLifecycleTerminalVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		router := chi.NewRouter()
		registerEtcdFleetTargetRoutes(router, tc.cfg, nil, nil, nil)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if matched := router.Match(chi.NewRouteContext(), method, path); matched != tc.enabled {
				t.Fatalf("enabled=%t method=%s matched=%t", tc.enabled, method, matched)
			}
		}
	}
}

// TestFleetTargetControlScopeAttemptsMatcher pins M17 at the router: only plan-scoped paths defer
// their scope decision to the handler through the /attempts and
// /reconciliations matcher. A resource or target named attempts-* (or ending
// in /reconciliations) must still face the generic scope check.
func TestFleetTargetControlScopeAttemptsMatcher(t *testing.T) {
	scope := func(method, path string) string {
		return controlScopeForRequest(httptest.NewRequest(method, path, nil))
	}
	for _, path := range []string{
		"/api/v1/fleet/plans/p/attempts", "/api/v1/fleet/plans/p/attempts/a/heartbeat", "/api/v1/fleet/plans/p/reconciliations",
	} {
		if got := scope(http.MethodPost, path); got != "" {
			t.Fatalf("POST %s must still defer to the handler, got %q", path, got)
		}
	}
	for _, path := range []string{
		"/api/v1/fleet/resources/attempts-prod/desired", "/api/v1/fleet/resources/attempts/observations",
		"/api/v1/fleet/resources/x/reconciliations", "/api/v1/fleet/targets/attempts-x/fence/release-x",
		"/api/v1/fleet/plans/x/attempts-foo", "/api/v1/fleet/plans/x/attempts/", "/api/v1/fleet/plans/x/../attempts",
		"/api/v1/fleet/plans/x%2Fy/attempts", "/api/v1/fleet/plans/attempts-x/github/dispatch", "/api/v1/fleet/node-pools/attempts/plan",
	} {
		if got := scope(http.MethodPost, path); got != handler.ScopeAPIWrite {
			t.Fatalf("POST %s skipped the scope check: %q", path, got)
		}
	}
	if got := scope(http.MethodPost, "/api/v1/fleet/targets"); got != handler.ScopePlatformOperate {
		t.Fatalf("register scope = %q", got)
	}
	for _, path := range []string{"/api/v1/fleet/targets/abandon-plan", "/api/v1/fleet/targets/tgt_x/fence/release"} {
		if got := scope(http.MethodPost, path); got != handler.ScopeAdmin {
			t.Fatalf("POST %s scope = %q", path, got)
		}
	}
	if got := scope(http.MethodGet, "/api/v1/fleet/targets/tgt_x"); got != handler.ScopeAPIRead {
		t.Fatalf("GET target scope = %q", got)
	}
}

// TestEtcdFleetTargetRoutesEtcd drives the real route mount
// (registerEtcdFleetTargetRoutes) with managed-token auth against real etcd.
func TestEtcdFleetTargetRoutesEtcd(t *testing.T) {
	endpoints := strings.TrimSpace(os.Getenv("NORN_TEST_ETCD_ENDPOINTS"))
	if endpoints == "" {
		if os.Getenv("NORN_TEST_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("NORN_TEST_ETCD_ENDPOINTS is required")
		}
		t.Skip("NORN_TEST_ETCD_ENDPOINTS is not set")
	}
	client, err := clientv3.New(clientv3.Config{Endpoints: strings.Split(endpoints, ","), DialTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	prefix := "/norn-test/fleet-target-routes/" + uuid.NewString()
	t.Cleanup(func() { _, _ = client.Delete(context.Background(), prefix, clientv3.WithPrefix()) })
	signer, err := store.NewHMACAcceptanceSigner("fleet-target-routes-test-key-0000000")
	if err != nil {
		t.Fatal(err)
	}
	storeAuthority := uuid.NewString()
	operations, err := etcdstore.NewV3OperationStore(client, prefix, storeAuthority, signer)
	if err != nil {
		t.Fatal(err)
	}
	secret := uuid.NewString() + uuid.NewString()
	// Test credentials must be active in this run's registry, including when
	// a worker reconnects to the authority after an ambiguous publication.
	identities := etcdstore.NewAuthStore(client, prefix)
	registerCredential := func(record *store.AccessToken) (string, error) {
		if err := identities.RecordAccessToken(t.Context(), record); err != nil {
			return "", err
		}
		return handler.SignManagedAccessToken(secret, record)
	}
	cfg := &config.Config{APIToken: secret, FleetExternalRemovalVerifierEnabled: true, FleetExternalRemovalExecutionEnabled: true, FleetExternalRemovalExecutionWithdrawalEnabled: true, FleetExternalRemovalStageControllerEnabled: true, FleetExternalRemovalRefreshInputEnabled: true, FleetExternalRemovalTerminalVerifierEnabled: true, FleetExternalRemovalInspectorEnabled: true, FleetExternalRemovalHandoffObservationEnabled: true, FleetExternalRemovalCatalogIntentEnabled: true, FleetExternalRemovalInterruptionInspectorEnabled: true, FleetLifecyclePlanVerifierEnabled: true, FleetLifecyclePlanLauncherEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetLifecycleApprovalReviewVerifierEnabled: true, FleetLifecycleExecutionVerifierEnabled: true, FleetLifecycleExecutionRequestEnabled: true, FleetLifecycleExecutionWithdrawalEnabled: true, FleetLifecycleTerminalVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}
	cfg.FleetLifecycleRequestActorEnabled = true
	cfg.Profile = "development"
	cfg.FleetContainedReviewVerifierEnabled = true
	pub, collector, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg.FleetContainedReviewPublicKey = hex.EncodeToString(pub)
	cfg.FleetLifecycleExecutionClaimRetirementEnabled = true
	cfg.FleetExternalRemovalMarkerRequestEnabled = true
	cfg.FleetLifecycleStateReviewDiagnosticEnabled = true
	cfg.FleetLifecyclePlanInputDiagnosticEnabled = true
	cfg.FleetTargetRegistrationActorEnabled = true
	cfg.FleetLifecycleProtectionDetailsEnabled = true
	cfg.FleetLifecycleInterruptionInspectorEnabled = true
	router := chi.NewRouter()
	router.Get("/api/v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
		writeEtcdSourceJSON(w, http.StatusOK, etcdFleetCapabilities(cfg, false))
	})
	registerEtcdFleetTargetRoutes(router, cfg, identities, operations, nil)
	localCfg := *cfg
	localCfg.EnvironmentExplicit = true
	localCfg.Environment = "development"
	localCfg.FleetGitHubRepository = ""
	registerContainedReviewRoutes(router, &localCfg, identities, operations)
	registerEtcdExternalRemovalVerifierRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalExecutionRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalTerminalRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalInspectorRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalMarkerRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalInterruptionInspectorRoutes(router, cfg, identities, operations)
	registerEtcdLifecycleInterruptionInspectorRoutes(router, cfg, identities, operations)
	tokens := map[string]string{}
	token := func(scopes ...string) string {
		// One stable token per scope set: the actor is the token ID, so a
		// replay needs the same credential.
		if cached, ok := tokens[strings.Join(scopes, ",")]; ok {
			return cached
		}
		record, err := handler.NewManagedAccessTokenRecord("operator", scopes, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		signed, err := registerCredential(record)
		if err != nil {
			t.Fatal(err)
		}
		tokens[strings.Join(scopes, ",")] = signed
		return signed
	}
	call := func(method, path, key, bearer string, body interface{}) *httptest.ResponseRecorder {
		t.Helper()
		encoded, _ := json.Marshal(body)
		if body == nil {
			encoded = nil
		}
		req := httptest.NewRequest(method, path, bytes.NewReader(encoded))
		req.Header.Set("Authorization", "Bearer "+bearer)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	register := map[string]interface{}{"provider": "digitalocean", "providerAccount": "acct", "stateBackend": "s3://bucket/state", "aliases": []string{"cluster:fleet-routes"}}
	if rec := call(http.MethodPost, "/api/v1/fleet/targets", "reg-1", token(handler.ScopeAPIWrite), register); rec.Code != http.StatusForbidden {
		t.Fatalf("register without platform:operate: %d", rec.Code)
	}
	rec := call(http.MethodPost, "/api/v1/fleet/targets", "reg-1", token(handler.ScopePlatformOperate), register)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register: %d %s", rec.Code, rec.Body)
	}
	var operation struct {
		Ref string `json:"ref"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &operation); err != nil || !strings.HasPrefix(operation.Ref, "tgt_") {
		t.Fatalf("register body: %s %v", rec.Body, err)
	}
	t.Run("target_registration_actor_binding", func(t *testing.T) {
		original := token(handler.ScopePlatformOperate)
		other := token(handler.ScopePlatformOperate, handler.ScopeAPIRead)
		actor := call(http.MethodGet, "/api/v1/fleet/target-registration-actor", "", original, nil)
		var binding struct {
			ActorSHA256     string `json:"actorSha256"`
			AuthorizesApply *bool  `json:"authorizesApply"`
		}
		if actor.Code != http.StatusOK || json.Unmarshal(actor.Body.Bytes(), &binding) != nil || len(binding.ActorSHA256) != 64 || binding.AuthorizesApply == nil || *binding.AuthorizesApply || !strings.Contains(actor.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("target actor binding: %d %s", actor.Code, actor.Body)
		}
		body, _ := json.Marshal(map[string]interface{}{"provider": "digitalocean", "providerAccount": "actor-test", "stateBackend": "s3://actor-bucket/state", "aliases": []string{"environment:actor-test"}})
		post := func(credential string, extra bool, router http.Handler) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/fleet/targets", bytes.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+credential)
			r.Header.Set("Idempotency-Key", "actor-bound-registration")
			r.Header.Set("X-Norn-Target-Registration-Actor", binding.ActorSHA256)
			if extra {
				r.Header.Add("X-Norn-Target-Registration-Actor", binding.ActorSHA256)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			return w
		}
		if denied := post(other, false, router); denied.Code != http.StatusConflict {
			t.Fatalf("different registration actor: %d %s", denied.Code, denied.Body)
		}
		if denied := post(original, true, router); denied.Code != http.StatusConflict {
			t.Fatalf("ambiguous registration binding: %d %s", denied.Code, denied.Body)
		}
		disabledConfig := *cfg
		disabledConfig.FleetTargetRegistrationActorEnabled = false
		disabledRouter := chi.NewRouter()
		registerEtcdFleetTargetRoutes(disabledRouter, &disabledConfig, identities, operations, nil)
		if denied := post(other, false, disabledRouter); denied.Code != http.StatusConflict {
			t.Fatalf("disabled discovery bypassed target precondition: %d %s", denied.Code, denied.Body)
		}
		first := post(original, false, router)
		if first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), `"targetActorSha256":"`+binding.ActorSHA256+`"`) {
			t.Fatalf("bound target registration: %d %s", first.Code, first.Body)
		}
		replay := post(original, false, router)
		if replay.Code != http.StatusOK || replay.Header().Get("Location") != first.Header().Get("Location") || !strings.Contains(replay.Body.String(), `"targetActorSha256":"`+binding.ActorSHA256+`"`) {
			t.Fatalf("target registration replay: %d %s", replay.Code, replay.Body)
		}
	})
	t.Run("lifecycle_retry_actor_binding", func(t *testing.T) {
		original := token(handler.ScopePlatformOperate)
		other := token(handler.ScopePlatformOperate, handler.ScopeAPIRead)
		actor := call(http.MethodGet, "/api/v1/fleet/lifecycle/request-actor", "", original, nil)
		var binding struct {
			ActorSHA256     string `json:"actorSha256"`
			AuthorizesApply bool   `json:"authorizesApply"`
		}
		if actor.Code != http.StatusOK || json.Unmarshal(actor.Body.Bytes(), &binding) != nil || len(binding.ActorSHA256) != 64 || binding.AuthorizesApply {
			t.Fatalf("actor binding: %d %s", actor.Code, actor.Body)
		}
		body, _ := json.Marshal(map[string]interface{}{"targetId": operation.Ref, "action": "refresh", "sourceCommit": strings.Repeat("a", 40)})
		post := func(credential string) *httptest.ResponseRecorder {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/fleet/lifecycle/requests", bytes.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+credential)
			r.Header.Set("Idempotency-Key", "actor-bound-retry")
			r.Header.Set("X-Norn-Lifecycle-Request-Actor", binding.ActorSHA256)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			return w
		}
		if got := post(other); got.Code != http.StatusConflict {
			t.Fatalf("different actor accepted: %d %s", got.Code, got.Body)
		}
		disabledConfig := *cfg
		disabledConfig.FleetLifecycleRequestActorEnabled = false
		disabledRouter := chi.NewRouter()
		registerEtcdFleetTargetRoutes(disabledRouter, &disabledConfig, identities, operations, nil)
		discovery := httptest.NewRecorder()
		disabledRouter.ServeHTTP(discovery, httptest.NewRequest(http.MethodGet, "/api/v1/fleet/lifecycle/request-actor", nil))
		if discovery.Code != http.StatusNotFound {
			t.Fatalf("disabled discovery: %d", discovery.Code)
		}
		disabledRequest := httptest.NewRequest(http.MethodPost, "/api/v1/fleet/lifecycle/requests", bytes.NewReader(body))
		disabledRequest.Header.Set("Authorization", "Bearer "+other)
		disabledRequest.Header.Set("Idempotency-Key", "actor-bound-retry")
		disabledRequest.Header.Set("X-Norn-Lifecycle-Request-Actor", binding.ActorSHA256)
		disabledResponse := httptest.NewRecorder()
		disabledRouter.ServeHTTP(disabledResponse, disabledRequest)
		if disabledResponse.Code != http.StatusConflict {
			t.Fatalf("disabled discovery bypassed enforcement: %d %s", disabledResponse.Code, disabledResponse.Body)
		}
		first := post(original)
		if first.Code != http.StatusCreated || !strings.Contains(first.Body.String(), `"requestActorSha256":"`+binding.ActorSHA256+`"`) {
			t.Fatalf("bound request: %d %s", first.Code, first.Body)
		}
		replay := post(original)
		if replay.Code != http.StatusOK || replay.Header().Get("Location") != first.Header().Get("Location") || !strings.Contains(replay.Body.String(), `"requestActorSha256":"`+binding.ActorSHA256+`"`) {
			t.Fatalf("bound replay: %d %s", replay.Code, replay.Body)
		}
	})
	t.Run("cli_lifecycle_actor_retry", func(t *testing.T) {
		binary := os.Getenv("NORN_TEST_CLI_BIN")
		if binary == "" {
			t.Skip("set NORN_TEST_CLI_BIN to the locally built CLI")
		}
		accepted := make(chan string, 1)
		var drop atomic.Bool
		drop.Store(true)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/lifecycle/requests" && drop.CompareAndSwap(true, false) {
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, r)
				if recorder.Code != http.StatusCreated {
					accepted <- ""
				} else {
					accepted <- recorder.Header().Get("Location")
				}
				http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}))
		defer server.Close()
		path := filepath.Join(t.TempDir(), "cli-request.json")
		run := func(credential string) ([]byte, error) {
			cmd := exec.Command(binary, "--api", server.URL, "fleet", "request", operation.Ref, "--action", "refresh", "--source-commit", strings.Repeat("d", 40), "--retry-file", path)
			for _, item := range os.Environ() {
				if !strings.HasPrefix(item, "NORN_TOKEN=") && !strings.HasPrefix(item, "NORN_API_TOKEN=") && !strings.HasPrefix(item, "NORN_URL=") {
					cmd.Env = append(cmd.Env, item)
				}
			}
			cmd.Env = append(cmd.Env, "NORN_TOKEN="+credential)
			return cmd.CombinedOutput()
		}
		original := token(handler.ScopePlatformOperate)
		other := token(handler.ScopePlatformOperate, handler.ScopeAPIRead)
		if output, err := run(original); err == nil {
			t.Fatalf("lost response confirmed: %s", output)
		}
		location := <-accepted
		if !strings.HasPrefix(location, "/api/v1/fleet/lifecycle/operations/") {
			t.Fatalf("initial request was not accepted: %q", location)
		}
		if output, err := run(other); err == nil || !strings.Contains(string(output), "409") {
			t.Fatalf("changed actor did not fail: %v %s", err, output)
		}
		if output, err := run(original); err != nil || !strings.Contains(string(output), strings.TrimPrefix(location, "/api/v1/fleet/lifecycle/operations/")) {
			t.Fatalf("original actor did not reopen accepted request: %v %s", err, output)
		}
		if read := call(http.MethodGet, location, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"phase":"requested"`) {
			t.Fatalf("accepted operation unavailable: %d %s", read.Code, read.Body)
		}
	})
	t.Run("cli_target_registration_actor_retry", func(t *testing.T) {
		binary := os.Getenv("NORN_TEST_CLI_BIN")
		if binary == "" {
			t.Skip("set NORN_TEST_CLI_BIN to the locally built CLI")
		}
		accepted := make(chan string, 1)
		var posts atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/targets" && posts.Add(1) == 1 {
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, r)
				var receipt struct {
					Ref string `json:"ref"`
				}
				if recorder.Code == http.StatusCreated && json.Unmarshal(recorder.Body.Bytes(), &receipt) == nil {
					accepted <- receipt.Ref
				} else {
					accepted <- ""
				}
				http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}))
		defer server.Close()
		path := filepath.Join(t.TempDir(), "cli-registration.json")
		run := func(credential string) ([]byte, error) {
			cmd := exec.Command(binary, "--api", server.URL, "fleet", "register-target", "--account", "cli-actor-account", "--state-backend", "s3://cli-actor-bucket/state", "--alias", "environment:cli-actor", "--retry-file", path)
			for _, item := range os.Environ() {
				if !strings.HasPrefix(item, "NORN_TOKEN=") && !strings.HasPrefix(item, "NORN_API_TOKEN=") && !strings.HasPrefix(item, "NORN_URL=") {
					cmd.Env = append(cmd.Env, item)
				}
			}
			cmd.Env = append(cmd.Env, "NORN_TOKEN="+credential)
			return cmd.CombinedOutput()
		}
		original := token(handler.ScopePlatformOperate, handler.ScopeAPIRead)
		other := token(handler.ScopePlatformOperate, handler.ScopeAPIRead, handler.ScopeAPIWrite)
		if output, err := run(original); err == nil {
			t.Fatalf("lost response confirmed: %s", output)
		}
		id := <-accepted
		if !strings.HasPrefix(id, "tgt_") {
			t.Fatalf("initial registration was not accepted: %q", id)
		}
		if output, err := run(other); err == nil || !strings.Contains(string(output), "409") {
			t.Fatalf("changed token did not fail: %v %s", err, output)
		}
		if output, err := run(original); err != nil || !strings.Contains(string(output), id) {
			t.Fatalf("original token did not reopen registration: %v %s", err, output)
		}
		if posts.Load() != 3 {
			t.Fatalf("unexpected registration post count: %d", posts.Load())
		}
		if read := call(http.MethodGet, "/api/v1/fleet/targets/"+id, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), "cli-actor-account") {
			t.Fatalf("registered target unavailable: %d %s", read.Code, read.Body)
		}
	})
	t.Run("web_lifecycle_actor_retry", func(t *testing.T) {
		node := os.Getenv("NORN_TEST_WEB_NODE")
		if node == "" {
			t.Skip("set NORN_TEST_WEB_NODE to the local Node 24 binary")
		}
		var posts atomic.Int32
		accepted := make(chan string, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/lifecycle/requests" && posts.Add(1) == 1 {
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, r)
				if recorder.Code != http.StatusCreated {
					accepted <- ""
				} else {
					accepted <- recorder.Header().Get("Location")
				}
				http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}))
		defer server.Close()
		ui := filepath.Join("..", "ui")
		cmd := exec.Command(node, "node_modules/vitest/vitest.mjs", "run", "src/components/FleetLifecycleActorIntegration.test.tsx")
		cmd.Dir = ui
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_WEB_ACTOR_") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		cmd.Env = append(cmd.Env, "NORN_TEST_WEB_ACTOR_ORIGIN="+server.URL,
			"NORN_TEST_WEB_ACTOR_PRIMARY="+token(handler.ScopePlatformOperate, handler.ScopeAPIRead),
			"NORN_TEST_WEB_ACTOR_OTHER="+token(handler.ScopePlatformOperate, handler.ScopeAPIRead, handler.ScopeAPIWrite),
			"NORN_TEST_WEB_ACTOR_TARGET="+operation.Ref)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("web retry rehearsal: %v\n%s", err, output)
		}
		var location string
		select {
		case location = <-accepted:
		case <-time.After(2 * time.Second):
			t.Fatal("web test did not submit a lifecycle request")
		}
		if !strings.HasPrefix(location, "/api/v1/fleet/lifecycle/operations/") || posts.Load() != 2 {
			t.Fatalf("unexpected accepted request or submission count: %q %d", location, posts.Load())
		}
		if read := call(http.MethodGet, location, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"phase":"requested"`) {
			t.Fatalf("accepted operation unavailable: %d %s", read.Code, read.Body)
		}
	})
	t.Run("web_target_registration_actor_retry", func(t *testing.T) {
		node := os.Getenv("NORN_TEST_WEB_NODE")
		if node == "" {
			t.Skip("set NORN_TEST_WEB_NODE to the local Node 24 binary")
		}
		var posts atomic.Int32
		accepted := make(chan string, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/targets" && posts.Add(1) == 1 {
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, r)
				var receipt struct {
					Ref string `json:"ref"`
				}
				if recorder.Code != http.StatusCreated || json.Unmarshal(recorder.Body.Bytes(), &receipt) != nil {
					accepted <- ""
				} else {
					accepted <- receipt.Ref
				}
				http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}))
		defer server.Close()
		cmd := exec.Command(node, "node_modules/vitest/vitest.mjs", "run", "src/components/FleetLifecycleActorIntegration.test.tsx")
		cmd.Dir = filepath.Join("..", "ui")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_WEB_ACTOR_") && !strings.HasPrefix(item, "NORN_TEST_WEB_TARGET_ACTOR_") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		cmd.Env = append(cmd.Env, "NORN_TEST_WEB_TARGET_ACTOR_ORIGIN="+server.URL,
			"NORN_TEST_WEB_TARGET_ACTOR_PRIMARY="+token(handler.ScopePlatformOperate, handler.ScopeAPIRead),
			"NORN_TEST_WEB_TARGET_ACTOR_OTHER="+token(handler.ScopePlatformOperate, handler.ScopeAPIRead, handler.ScopeAPIWrite))
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("web target retry rehearsal: %v\n%s", err, output)
		}
		var target string
		select {
		case target = <-accepted:
		case <-time.After(2 * time.Second):
			t.Fatal("web test did not submit a registration")
		}
		if !strings.HasPrefix(target, "tgt_") || posts.Load() != 2 {
			t.Fatalf("unexpected registered target or submission count: %q %d", target, posts.Load())
		}
		if read := call(http.MethodGet, "/api/v1/fleet/targets/"+target, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"providerAccount":"web-actor-fixture"`) {
			t.Fatalf("registered target unavailable: %d %s", read.Code, read.Body)
		}
	})
	t.Run("macos_lifecycle_actor_retry", func(t *testing.T) {
		project := os.Getenv("NORN_TEST_NATIVE_PROJECT")
		if project == "" {
			t.Skip("set NORN_TEST_NATIVE_PROJECT to the local NornUI worktree")
		}
		if !filepath.IsAbs(project) {
			t.Fatal("native project path must be absolute")
		}
		var posts atomic.Int32
		accepted := make(chan string, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/lifecycle/requests" && posts.Add(1) == 1 {
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, r)
				if recorder.Code != http.StatusCreated {
					accepted <- ""
				} else {
					accepted <- recorder.Header().Get("Location")
				}
				http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}))
		defer server.Close()
		derived := os.Getenv("NORN_TEST_NATIVE_DERIVED")
		if derived == "" {
			derived = filepath.Join(t.TempDir(), "derived")
		}
		if !filepath.IsAbs(derived) {
			t.Fatal("native derived data path must be absolute")
		}
		cmd := exec.Command("xcodebuild", "-project", filepath.Join(project, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64", "-derivedDataPath", derived, "-only-testing:NornUITests/NornClientTests/testLoopbackLifecycleActorBoundRetry", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_NATIVE_ACTOR_") && !strings.HasPrefix(item, "TEST_RUNNER_NORN_TEST_NATIVE_ACTOR_") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		values := map[string]string{"ORIGIN": server.URL, "PRIMARY": token(handler.ScopePlatformOperate, handler.ScopeAPIRead), "OTHER": token(handler.ScopePlatformOperate, handler.ScopeAPIRead, handler.ScopeAPIWrite), "TARGET": operation.Ref}
		for name, value := range values {
			cmd.Env = append(cmd.Env, "NORN_TEST_NATIVE_ACTOR_"+name+"="+value, "TEST_RUNNER_NORN_TEST_NATIVE_ACTOR_"+name+"="+value)
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native retry rehearsal: %v\n%s", err, output)
		}
		var location string
		select {
		case location = <-accepted:
		case <-time.After(2 * time.Second):
			t.Fatal("native test did not send the expected request")
		}
		if !strings.HasPrefix(location, "/api/v1/fleet/lifecycle/operations/") || posts.Load() != 3 {
			t.Fatalf("unexpected accepted request or submission count: %q %d", location, posts.Load())
		}
		if read := call(http.MethodGet, location, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"phase":"requested"`) {
			t.Fatalf("accepted operation unavailable: %d %s", read.Code, read.Body)
		}
	})
	t.Run("macos_target_registration_actor_retry", func(t *testing.T) {
		project := os.Getenv("NORN_TEST_NATIVE_PROJECT")
		if project == "" {
			t.Skip("set NORN_TEST_NATIVE_PROJECT to the local NornUI worktree")
		}
		if !filepath.IsAbs(project) {
			t.Fatal("native project path must be absolute")
		}
		var posts atomic.Int32
		accepted := make(chan string, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/targets" && posts.Add(1) == 1 {
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, r)
				var receipt struct {
					Ref string `json:"ref"`
				}
				if recorder.Code != http.StatusCreated || json.Unmarshal(recorder.Body.Bytes(), &receipt) != nil {
					accepted <- ""
				} else {
					accepted <- receipt.Ref
				}
				http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}))
		defer server.Close()
		derived := os.Getenv("NORN_TEST_NATIVE_DERIVED")
		if derived == "" {
			derived = filepath.Join(t.TempDir(), "derived")
		}
		if !filepath.IsAbs(derived) {
			t.Fatal("native derived data path must be absolute")
		}
		cmd := exec.Command("xcodebuild", "-project", filepath.Join(project, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64", "-derivedDataPath", derived, "-only-testing:NornUITests/NornClientTests/testLoopbackTargetRegistrationActorBoundRetry", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_NATIVE_TARGET_ACTOR_") && !strings.HasPrefix(item, "TEST_RUNNER_NORN_TEST_NATIVE_TARGET_ACTOR_") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		values := map[string]string{"ORIGIN": server.URL, "PRIMARY": token(handler.ScopePlatformOperate, handler.ScopeAPIRead), "OTHER": token(handler.ScopePlatformOperate, handler.ScopeAPIRead, handler.ScopeAPIWrite)}
		for name, value := range values {
			cmd.Env = append(cmd.Env, "NORN_TEST_NATIVE_TARGET_ACTOR_"+name+"="+value, "TEST_RUNNER_NORN_TEST_NATIVE_TARGET_ACTOR_"+name+"="+value)
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native registration retry rehearsal: %v\n%s", err, output)
		}
		var target string
		select {
		case target = <-accepted:
		case <-time.After(2 * time.Second):
			t.Fatal("native test did not submit a registration")
		}
		if !strings.HasPrefix(target, "tgt_") || posts.Load() != 3 {
			t.Fatalf("unexpected registered target or submission count: %q %d", target, posts.Load())
		}
		if read := call(http.MethodGet, "/api/v1/fleet/targets/"+target, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"providerAccount":"native-registration-fixture"`) {
			t.Fatalf("registered target unavailable: %d %s", read.Code, read.Body)
		}
	})
	if list := call(http.MethodGet, "/api/v1/fleet/targets", "", token(handler.ScopeAPIRead), nil); list.Code != http.StatusOK || !strings.Contains(list.Body.String(), operation.Ref) || !strings.Contains(list.Body.String(), `"schemaVersion":"norn.fleet-target-directory/v1"`) || strings.Contains(list.Body.String(), `"occupancy"`) {
		t.Fatalf("target directory: %d %s", list.Code, list.Body)
	}
	if denied := call(http.MethodGet, "/api/v1/fleet/targets", "", token(handler.ScopeFleetOperate), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("target directory without read: %d", denied.Code)
	}
	if invalid := call(http.MethodGet, "/api/v1/fleet/targets?cursor=bad", "", token(handler.ScopeAPIRead), nil); invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid target cursor: %d", invalid.Code)
	}
	lifecycleBody := map[string]interface{}{"targetId": operation.Ref, "action": "refresh", "sourceCommit": strings.Repeat("a", 40)}
	if denied := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "life-1", token(handler.ScopeAPIRead), lifecycleBody); denied.Code != http.StatusForbidden {
		t.Fatalf("lifecycle read-only principal: %d", denied.Code)
	}
	created := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "life-1", token(handler.ScopePlatformOperate), lifecycleBody)
	if created.Code != http.StatusCreated {
		t.Fatalf("lifecycle request: %d %s", created.Code, created.Body)
	}
	var lifecycle struct {
		ID    string `json:"id"`
		Phase string `json:"phase"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &lifecycle); err != nil || lifecycle.ID == "" || lifecycle.Phase != "requested" {
		t.Fatalf("lifecycle response: %s %v", created.Body, err)
	}
	lifecycleInspectorRecord, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-interruption-inspector:work-staging", []string{handler.ScopeFleetLifecycleInterruptionInspect}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lifecycleInspectorToken, err := registerCredential(lifecycleInspectorRecord)
	if err != nil {
		t.Fatal(err)
	}
	inspectionQueue := "/api/v1/fleet/lifecycle/interruption-inspection-queue"
	if got := call(http.MethodGet, inspectionQueue, "", lifecycleInspectorToken, nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"authorizesRelease":false`) {
		t.Fatalf("inspector queue: %d %s", got.Code, got.Body)
	}
	if got := call(http.MethodGet, inspectionQueue, "", token(handler.ScopeAdmin), nil); got.Code != http.StatusForbidden {
		t.Fatalf("admin accessed inspector queue: %d", got.Code)
	}
	inspectionPath := "/api/v1/fleet/lifecycle/operations/" + lifecycle.ID + "/interruption-inspection"
	if got := call(http.MethodPost, inspectionPath, uuid.NewString(), token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": ""}); got.Code != http.StatusConflict {
		t.Fatalf("inspection without admission: %d %s", got.Code, got.Body)
	}
	if got := call(http.MethodPost, inspectionPath, uuid.NewString(), lifecycleInspectorToken, map[string]string{"replacesAttemptId": ""}); got.Code != http.StatusForbidden {
		t.Fatalf("inspector requested work: %d", got.Code)
	}
	if replay := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "life-1", token(handler.ScopePlatformOperate), lifecycleBody); replay.Code != http.StatusOK {
		t.Fatalf("lifecycle replay: %d %s", replay.Code, replay.Body)
	}
	if list := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations", "", token(handler.ScopeAPIRead), nil); list.Code != http.StatusOK || !strings.Contains(list.Body.String(), lifecycle.ID) || !strings.Contains(list.Body.String(), `"schemaVersion":"norn.fleet-lifecycle-directory/v1"`) || strings.Contains(list.Body.String(), `"phase"`) {
		t.Fatalf("lifecycle directory: %d %s", list.Code, list.Body)
	}
	if denied := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations", "", token(handler.ScopeFleetOperate), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("directory without read: %d", denied.Code)
	}
	if read := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+lifecycle.ID, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"phase":"requested"`) {
		t.Fatalf("lifecycle read: %d %s", read.Code, read.Body)
	}
	if replay := call(http.MethodPost, "/api/v1/fleet/targets", "reg-1", token(handler.ScopePlatformOperate), register); replay.Code != http.StatusOK {
		t.Fatalf("register replay: %d", replay.Code)
	}
	targetPath := "/api/v1/fleet/targets/" + operation.Ref
	if rec := call(http.MethodGet, targetPath, "", token(handler.ScopeFleetOperate), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("get without api:read: %d", rec.Code)
	}
	view := call(http.MethodGet, targetPath, "", token(handler.ScopeAPIRead), nil)
	var target handler.FleetTargetView
	if view.Code != http.StatusOK || json.Unmarshal(view.Body.Bytes(), &target) != nil || target.TargetID != operation.Ref || target.Fence.Held || target.Fence.Occupancy != "Free" {
		t.Fatalf("get target: %d %s", view.Code, view.Body)
	}
	if fence := call(http.MethodGet, targetPath+"/fence", "", token(handler.ScopeAPIRead), nil); fence.Code != http.StatusOK || !strings.Contains(fence.Body.String(), `"occupancy":"Free"`) {
		t.Fatalf("get fence: %d %s", fence.Code, fence.Body)
	}
	release := map[string]interface{}{"mode": "abandon", "expectedGeneration": target.Fence.Generation, "reason": "test"}
	if rec := call(http.MethodPost, targetPath+"/fence/release", "rel-1", token(handler.ScopePlatformOperate), release); rec.Code != http.StatusForbidden {
		t.Fatalf("release without admin: %d", rec.Code)
	}
	if rec := call(http.MethodPost, "/api/v1/fleet/targets/abandon-plan", "ap-1", token(handler.ScopePlatformOperate), map[string]interface{}{"planId": uuid.NewString()}); rec.Code != http.StatusForbidden {
		t.Fatalf("abandon-plan without admin: %d", rec.Code)
	}
	free := call(http.MethodPost, targetPath+"/fence/release", "rel-1", token(handler.ScopeAdmin), release)
	if free.Code != http.StatusConflict || !strings.Contains(free.Body.String(), "fleet_target_fence_not_held") {
		t.Fatalf("release of a free fence: %d %s", free.Code, free.Body)
	}
	stale := map[string]interface{}{"mode": "abandon", "expectedGeneration": target.Fence.Generation + 5}
	if rec := call(http.MethodPost, targetPath+"/fence/release", "rel-2", token(handler.ScopeAdmin), stale); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "fleet_target_expected_generation_mismatch") {
		t.Fatalf("stale generation: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodPost, "/api/v1/fleet/targets/abandon-plan", "ap-2", token(handler.ScopeAdmin), map[string]interface{}{"planId": uuid.NewString()}); rec.Code != http.StatusNotFound {
		t.Fatalf("abandon-plan of an unknown plan: %d %s", rec.Code, rec.Body)
	}
	recoveryBody := map[string]interface{}{"targetId": operation.Ref, "action": "reconcile_external_removal", "sourceCommit": strings.Repeat("a", 40)}
	recoveryResponse := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "recovery", token(handler.ScopePlatformOperate), recoveryBody)
	var recovery struct {
		ID string `json:"id"`
	}
	if recoveryResponse.Code != http.StatusCreated || json.Unmarshal(recoveryResponse.Body.Bytes(), &recovery) != nil || recovery.ID == "" {
		t.Fatalf("recovery request: %d %s", recoveryResponse.Code, recoveryResponse.Body)
	}
	digest := strings.Repeat("b", 64)
	plan := operator.Plan{Digest: digest, Account: "acct", SourceCommit: strings.Repeat("a", 40), State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 1, BackendVersion: "v1", SnapshotSHA256: digest}, ResourceReviewSHA256: digest, DatabaseScopeSHA256: digest}
	verifierRecord, err := handler.NewManagedAccessTokenRecord("fleet-external-removal-verifier:work-staging", []string{handler.ScopeFleetExternalRemovalVerify}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	verifierToken, err := registerCredential(verifierRecord)
	if err != nil {
		t.Fatal(err)
	}
	stagePath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-stages/plan"
	if denied := call(http.MethodPost, stagePath, "", token(handler.ScopeAPIRead), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("read-only stage request: %d", denied.Code)
	}
	if invalid := call(http.MethodPost, stagePath, "", token(handler.ScopePlatformOperate), map[string]interface{}{"stage": "admit"}); invalid.Code != http.StatusBadRequest {
		t.Fatalf("stage body accepted: %d", invalid.Code)
	}
	if queued := call(http.MethodPost, stagePath, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated || !strings.Contains(queued.Body.String(), `"status":"queued"`) {
		t.Fatalf("stage request: %d %s", queued.Code, queued.Body)
	}
	if replay := call(http.MethodPost, stagePath, "", token(handler.ScopePlatformOperate), nil); replay.Code != http.StatusOK {
		t.Fatalf("stage request replay: %d %s", replay.Code, replay.Body)
	}
	queuePath := "/api/v1/fleet/external-removal/stage-queue"
	if denied := call(http.MethodGet, queuePath, "", token(handler.ScopeAdmin), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("admin queue: %d", denied.Code)
	}
	if queue := call(http.MethodGet, queuePath, "", verifierToken, nil); queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), recovery.ID) {
		t.Fatalf("stage queue: %d %s", queue.Code, queue.Body)
	}
	if claimed := call(http.MethodPost, stagePath+"/claim", "", verifierToken, nil); claimed.Code != http.StatusCreated || !strings.Contains(claimed.Body.String(), `"dispatch_unconfirmed"`) {
		t.Fatalf("stage claim: %d %s", claimed.Code, claimed.Body)
	}
	if replay := call(http.MethodPost, stagePath+"/claim", "", verifierToken, nil); replay.Code != http.StatusConflict {
		t.Fatalf("stage claim replay: %d", replay.Code)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"dispatch_unconfirmed"`) {
		t.Fatalf("stage lifecycle view: %d %s", view.Code, view.Body)
	}
	planPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-plan"
	review := operator.PlanReview{SchemaVersion: "norn.external-removal-plan-review/v1", ReviewSHA256: digest,
		Resources: []operator.ReviewResource{{Address: "digitalocean_droplet.example", Type: "digitalocean_droplet", ID: "123", Change: "state_forget_external_absence"}},
		Outputs:   []operator.ReviewOutput{{Name: "endpoint", BeforeJSON: `"old"`, AfterJSON: `null`}, {Name: "password", Sensitive: true}}, DatabaseAddresses: []string{}}
	planBody := map[string]interface{}{"expectedRevision": 1, "plan": plan, "review": review}
	generalTarget, err := operations.RegisterFleetTarget(context.Background(), fleetlifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "acct", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"cluster:general-lifecycle-qualification"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	otherBody := map[string]interface{}{"targetId": generalTarget.TargetID, "action": "refresh", "sourceCommit": strings.Repeat("a", 40)}
	otherResponse := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "normal-refresh", token(handler.ScopePlatformOperate), otherBody)
	var other struct {
		ID string `json:"id"`
	}
	if otherResponse.Code != http.StatusCreated || json.Unmarshal(otherResponse.Body.Bytes(), &other) != nil {
		t.Fatalf("normal request: %d %s", otherResponse.Code, otherResponse.Body)
	}
	launchPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/plan-launch"
	if queued := call(http.MethodPost, launchPath, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated || !strings.Contains(queued.Body.String(), `"status":"queued"`) {
		t.Fatalf("plan launch request: %d %s", queued.Code, queued.Body)
	}
	launcherRecord, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-plan-launcher:work-staging", []string{handler.ScopeFleetLifecyclePlanLaunch}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	launcherToken, err := registerCredential(launcherRecord)
	if err != nil {
		t.Fatal(err)
	}
	if denied := call(http.MethodPost, launchPath+"/claim", "", token(handler.ScopeAdmin), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("admin launch claim: %d", denied.Code)
	}
	if queue := call(http.MethodGet, "/api/v1/fleet/lifecycle/plan-launches", "", launcherToken, nil); queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), other.ID) {
		t.Fatalf("launch queue: %d %s", queue.Code, queue.Body)
	}
	if claimed := call(http.MethodPost, launchPath+"/claim", "", launcherToken, nil); claimed.Code != http.StatusCreated || !strings.Contains(claimed.Body.String(), `"dispatch_unconfirmed"`) {
		t.Fatalf("launch claim: %d %s", claimed.Code, claimed.Body)
	}
	if again := call(http.MethodPost, launchPath+"/claim", "", launcherToken, nil); again.Code != http.StatusConflict {
		t.Fatalf("launch claim replay: %d", again.Code)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+other.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"planLaunch"`) || !strings.Contains(view.Body.String(), `"dispatch_unconfirmed"`) {
		t.Fatalf("launch readback: %d %s", view.Code, view.Body)
	}
	otherPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/external-removal-plan"
	if wrongAction := call(http.MethodPost, otherPath, "", verifierToken, map[string]interface{}{"expectedRevision": 1, "plan": plan, "review": review}); wrongAction.Code != http.StatusConflict {
		t.Fatalf("external plan accepted for refresh: %d %s", wrongAction.Code, wrongAction.Body)
	}
	lifecycleVerifierRecord, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-plan-verifier:work-staging", []string{handler.ScopeFleetLifecyclePlanVerify}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lifecycleVerifier, err := registerCredential(lifecycleVerifierRecord)
	if err != nil {
		t.Fatal(err)
	}
	generalPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/verified-plan"
	generalReview := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: digest, Action: operator.Refresh, PlanRunID: 123, VerificationAttemptID: uuid.NewString(), Outcome: "no_changes",
		Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
	generalRaw, err := json.Marshal(map[string]interface{}{"version": 4, "lineage": plan.State.Lineage, "serial": plan.State.Serial, "resources": []interface{}{}, "outputs": map[string]interface{}{}})
	if err != nil {
		t.Fatal(err)
	}
	generalSnapshot := sha256.Sum256(generalRaw)
	generalPlan := plan
	fixtureManifest := strings.Repeat("c", 64)
	if python, scripts := os.Getenv("NORN_TEST_STAGE_CONTROLLER_PYTHON"), os.Getenv("NORN_TEST_STAGE_CONTROLLER_SCRIPTS"); python != "" && scripts != "" {
		probe := `import sys; sys.path.insert(0,sys.argv[1]); from test_external_removal_saved_apply import ExternalApplyTests; f=ExternalApplyTests(); f.setUp(); print(f.manifest); f.doCleanups()`
		output, e := exec.Command(python, "-c", probe, scripts).CombinedOutput()
		if e != nil {
			t.Fatalf("fixture source manifest: %v %s", e, output)
		}
		fixtureManifest = strings.TrimSpace(string(output))
		if len(fixtureManifest) != 64 {
			t.Fatal("fixture source manifest differs")
		}
	}
	generalPlan.SourceManifestSHA256 = fixtureManifest
	generalPlanBinary := []byte("qualified-lifecycle-saved-plan")
	generalPlanSHA := sha256.Sum256(generalPlanBinary)
	generalPlan.Digest = hex.EncodeToString(generalPlanSHA[:])
	generalPlan.State.SnapshotSHA256 = hex.EncodeToString(generalSnapshot[:])
	generalBody := map[string]interface{}{"expectedRevision": 1, "plan": generalPlan, "review": generalReview}
	selectionPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/plan-selection"
	if denied := call(http.MethodPost, selectionPath, "", token(handler.ScopeAPIRead), map[string]interface{}{"planRunId": 123}); denied.Code != http.StatusForbidden {
		t.Fatalf("selection read-only principal: %d", denied.Code)
	}
	if selected := call(http.MethodPost, selectionPath, "", token(handler.ScopePlatformOperate), map[string]interface{}{"planRunId": 123}); selected.Code != http.StatusCreated {
		t.Fatalf("plan selection: %d %s", selected.Code, selected.Body)
	}
	if replay := call(http.MethodPost, selectionPath, "", token(handler.ScopePlatformOperate), map[string]interface{}{"planRunId": 123}); replay.Code != http.StatusOK {
		t.Fatalf("plan selection replay: %d %s", replay.Code, replay.Body)
	}
	if conflict := call(http.MethodPost, selectionPath, "", token(handler.ScopePlatformOperate), map[string]interface{}{"planRunId": 124}); conflict.Code != http.StatusConflict {
		t.Fatalf("plan selection conflict: %d %s", conflict.Code, conflict.Body)
	}
	verificationPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/plan-verification"
	if created := call(http.MethodPost, verificationPath, "", token(handler.ScopePlatformOperate), nil); created.Code != http.StatusCreated {
		t.Fatalf("verification request: %d %s", created.Code, created.Body)
	}
	if replay := call(http.MethodPost, verificationPath, "", token(handler.ScopePlatformOperate), nil); replay.Code != http.StatusOK {
		t.Fatalf("verification replay: %d %s", replay.Code, replay.Body)
	}
	if denied := call(http.MethodGet, "/api/v1/fleet/lifecycle/plan-verifications", "", token(handler.ScopeAdmin), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("admin queue: %d", denied.Code)
	}
	if queue := call(http.MethodGet, "/api/v1/fleet/lifecycle/plan-verifications", "", lifecycleVerifier, nil); queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), other.ID) {
		t.Fatalf("verification queue: %d %s", queue.Code, queue.Body)
	}
	if unclaimed := call(http.MethodPost, generalPath, "", lifecycleVerifier, generalBody); unclaimed.Code != http.StatusConflict {
		t.Fatalf("unclaimed publication: %d %s", unclaimed.Code, unclaimed.Body)
	}
	claim := call(http.MethodPost, verificationPath+"/claim", "", lifecycleVerifier, nil)
	var claimView etcdstore.LifecyclePlanVerificationView
	if claim.Code != http.StatusCreated || json.Unmarshal(claim.Body.Bytes(), &claimView) != nil || claimView.Claim == nil {
		t.Fatalf("verification claim: %d %s", claim.Code, claim.Body)
	}
	generalReview.VerificationAttemptID = claimView.Claim.AttemptID
	qualifiedReviewBody := map[string]interface{}{"schemaVersion": "norn.fleet-lifecycle-plan-review/v1", "action": "refresh", "planRunId": 123,
		"verificationAttemptId": claimView.Claim.AttemptID, "outcome": "no_changes", "resources": []interface{}{}, "outputs": []interface{}{}, "databaseAddresses": []interface{}{}}
	qualifiedReviewJSON, err := json.Marshal(qualifiedReviewBody)
	if err != nil {
		t.Fatal(err)
	}
	qualifiedReviewSHA := sha256.Sum256(qualifiedReviewJSON)
	qualifiedDatabaseJSON, err := json.Marshal(map[string]interface{}{"schemaVersion": "norn.fleet-lifecycle-database-scope/v1", "resources": []interface{}{}})
	if err != nil {
		t.Fatal(err)
	}
	qualifiedDatabaseSHA := sha256.Sum256(qualifiedDatabaseJSON)
	generalReview.ReviewSHA256 = hex.EncodeToString(qualifiedReviewSHA[:])
	generalPlan.ResourceReviewSHA256 = generalReview.ReviewSHA256
	generalPlan.DatabaseScopeSHA256 = hex.EncodeToString(qualifiedDatabaseSHA[:])
	generalBody["plan"] = generalPlan
	generalBody["review"] = generalReview
	otherVerifierRecord, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-plan-verifier:work-staging", []string{handler.ScopeFleetLifecyclePlanVerify}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	otherVerifier, err := registerCredential(otherVerifierRecord)
	if err != nil {
		t.Fatal(err)
	}
	if wrongOwner := call(http.MethodPost, generalPath, "", otherVerifier, generalBody); wrongOwner.Code != http.StatusConflict {
		t.Fatalf("different verifier accepted: %d %s", wrongOwner.Code, wrongOwner.Body)
	}
	if replay := call(http.MethodPost, verificationPath+"/claim", "", lifecycleVerifier, nil); replay.Code != http.StatusConflict {
		t.Fatalf("claim replay: %d %s", replay.Code, replay.Body)
	}
	if denied := call(http.MethodPost, generalPath, "", token(handler.ScopeAdmin), generalBody); denied.Code != http.StatusForbidden {
		t.Fatalf("admin general plan: %d", denied.Code)
	}
	if denied := call(http.MethodPost, generalPath, "", verifierToken, generalBody); denied.Code != http.StatusForbidden {
		t.Fatalf("external-removal verifier general plan: %d", denied.Code)
	}
	if created := call(http.MethodPost, generalPath, "", lifecycleVerifier, generalBody); created.Code != http.StatusCreated || !strings.Contains(created.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("general plan: %d %s", created.Code, created.Body)
	}
	if generalView := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+other.ID, "", token(handler.ScopeAPIRead), nil); generalView.Code != http.StatusOK || !strings.Contains(generalView.Body.String(), `"lifecyclePlanReview"`) || !strings.Contains(generalView.Body.String(), `"no_changes"`) {
		t.Fatalf("general plan view: %d %s", generalView.Code, generalView.Body)
	}
	challengePath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/approval-challenge"
	if denied := call(http.MethodPost, challengePath, "", token(handler.ScopeAPIRead), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("read-only approval challenge: %d", denied.Code)
	}
	if created := call(http.MethodPost, challengePath, "", token(handler.ScopePlatformOperate), nil); created.Code != http.StatusCreated || !strings.Contains(created.Body.String(), `"approved":false`) || !strings.Contains(created.Body.String(), `"requiresFreshStateVerification":true`) {
		t.Fatalf("approval challenge: %d %s", created.Code, created.Body)
	}
	if replay := call(http.MethodPost, challengePath, "", token(handler.ScopePlatformOperate), nil); replay.Code != http.StatusOK {
		t.Fatalf("approval challenge replay: %d %s", replay.Code, replay.Body)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+other.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"approvalChallenge"`) {
		t.Fatalf("approval challenge view: %d %s", view.Code, view.Body)
	}
	approvalSelectionPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/approval-review-selection"
	if denied := call(http.MethodPost, approvalSelectionPath, "", token(handler.ScopeAPIRead), map[string]interface{}{"reviewRunId": 200, "replacesReviewRunId": 0}); denied.Code != http.StatusForbidden {
		t.Fatalf("read-only review selection: %d", denied.Code)
	}
	if selected := call(http.MethodPost, approvalSelectionPath, "", token(handler.ScopePlatformOperate), map[string]interface{}{"reviewRunId": 200, "replacesReviewRunId": 0}); selected.Code != http.StatusCreated {
		t.Fatalf("approval review selection: %d %s", selected.Code, selected.Body)
	}
	if replay := call(http.MethodPost, approvalSelectionPath, "", token(handler.ScopePlatformOperate), map[string]interface{}{"reviewRunId": 200, "replacesReviewRunId": 0}); replay.Code != http.StatusOK {
		t.Fatalf("approval review selection replay: %d %s", replay.Code, replay.Body)
	}
	if denied := call(http.MethodPost, planPath, "", token(handler.ScopeAdmin), planBody); denied.Code != http.StatusForbidden {
		t.Fatalf("ordinary admin plan publication: %d", denied.Code)
	}
	wrongPlan := plan
	wrongPlan.Account = "wrong"
	if wrong := call(http.MethodPost, planPath, "", verifierToken, map[string]interface{}{"expectedRevision": 1, "plan": wrongPlan, "review": review}); wrong.Code != http.StatusConflict {
		t.Fatalf("wrong account plan: %d %s", wrong.Code, wrong.Body)
	}
	secretReview := review
	secretReview.Outputs = []operator.ReviewOutput{{Name: "password", Sensitive: true, BeforeJSON: `"secret"`}}
	if exposed := call(http.MethodPost, planPath, "", verifierToken, map[string]interface{}{"expectedRevision": 1, "plan": plan, "review": secretReview}); exposed.Code != http.StatusBadRequest {
		t.Fatalf("sensitive value review accepted: %d %s", exposed.Code, exposed.Body)
	}
	if posted := call(http.MethodPost, planPath, "", verifierToken, planBody); posted.Code != http.StatusCreated || !strings.Contains(posted.Body.String(), `"independentApprovalRequired":true`) || !strings.Contains(posted.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("plan publication: %d %s", posted.Code, posted.Body)
	}
	t.Run("python_worker_pinned_tls_and_loopback_broker", func(t *testing.T) {
		python, scripts := os.Getenv("NORN_TEST_STAGE_CONTROLLER_PYTHON"), os.Getenv("NORN_TEST_STAGE_CONTROLLER_SCRIPTS")
		if python == "" || scripts == "" {
			t.Skip("stage-controller Python and scripts paths not configured")
		}
		created := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "worker-qualification", token(handler.ScopePlatformOperate), recoveryBody)
		var workerOp struct {
			ID string `json:"id"`
		}
		if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &workerOp) != nil {
			t.Fatalf("worker operation: %d %s", created.Code, created.Body)
		}
		workerStage := "/api/v1/fleet/lifecycle/operations/" + workerOp.ID + "/external-removal-stages/plan"
		if queued := call(http.MethodPost, workerStage, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated {
			t.Fatalf("worker queue: %d %s", queued.Code, queued.Body)
		}
		var denialPosts, containedPosts atomic.Int32
		var droppedClaim atomic.Value
		var droppedDiagnosticPosts atomic.Int32
		var droppedRetirementPosts atomic.Int32
		droppedClaim.Store("")
		tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == droppedClaim.Load().(string) {
				if strings.Contains(r.URL.Path, "/lifecycle/contained/") {
					containedPosts.Add(1)
				} else if strings.HasSuffix(r.URL.Path, "/approval-denial") {
					denialPosts.Add(1)
				}
				if strings.HasSuffix(r.URL.Path, "/execution-request/retire-claim") {
					droppedRetirementPosts.Add(1)
				}
				if strings.HasSuffix(r.URL.Path, "/plan-verification/diagnostic") {
					droppedDiagnosticPosts.Add(1)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, r)
				if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
					http.Error(w, "claim fixture failed", http.StatusServiceUnavailable)
					return
				}
				if hijacker, ok := w.(http.Hijacker); ok {
					connection, _, err := hijacker.Hijack()
					if err == nil {
						_ = connection.Close()
						return
					}
				}
				http.Error(w, "claim fixture could not drop connection", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}))
		defer tlsServer.Close()
		var posts atomic.Int32
		broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/plan-readiness") && r.Header.Get("Authorization") == "Bearer prepare-secret" {
				operationID := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v3/external-removal/operations/"), "/plan-readiness")
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{"schemaVersion": "norn.external-removal-plan-readiness/v1", "operationId": operationID, "available": true, "authorizesApply": false})
				return
			}
			if r.Method != http.MethodPost || r.URL.Path != "/v3/external-removal/operations/"+workerOp.ID+"/plan" || r.Header.Get("Authorization") != "Bearer prepare-secret" || r.ContentLength != 0 {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			posts.Add(1)
			observedProgress := false
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+workerOp.ID, "", token(handler.ScopeAPIRead), nil)
				if view.Code == http.StatusOK && strings.Contains(view.Body.String(), `"progressRecent":true`) && strings.Contains(view.Body.String(), `"status":"dispatch_unconfirmed"`) {
					observedProgress = true
					break
				}
			}
			if !observedProgress {
				http.Error(w, "controller progress missing", http.StatusServiceUnavailable)
				return
			}
			posted := call(http.MethodPost, "/api/v1/fleet/lifecycle/operations/"+workerOp.ID+"/external-removal-plan", "", verifierToken, planBody)
			if posted.Code != http.StatusCreated {
				http.Error(w, "fixture publication failed", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"schemaVersion": "norn.external-removal-preparation-result/v1", "operationId": workerOp.ID, "stage": "plan_recorded", "authorizesApply": false})
		}))
		defer broker.Close()
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		write := func(name string, raw []byte) string {
			path := filepath.Join(root, name)
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsServer.Certificate().Raw})
		caSHA := sha256.Sum256(ca)
		// The general review publisher consumes synthetic protected GitHub and
		// backend inputs while publishing through the real TLS and etcd route.
		lifecycleTarget := call(http.MethodPost, "/api/v1/fleet/targets", "lifecycle-qualified-target", token(handler.ScopePlatformOperate), map[string]interface{}{
			"provider": "digitalocean", "providerAccount": "17f40050233d1cd4962b44050e82a0dd01f8dff7", "stateBackend": "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate", "aliases": []string{"cluster:local-lifecycle-qualification"}})
		var lifecycleRef struct {
			Ref    string `json:"ref"`
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
		}
		if lifecycleTarget.Code != http.StatusCreated || json.Unmarshal(lifecycleTarget.Body.Bytes(), &lifecycleRef) != nil || lifecycleRef.ID == "" || lifecycleRef.Kind != "fleet.target.register" || lifecycleRef.Status != "succeeded" {
			t.Fatalf("lifecycle target: %d %s", lifecycleTarget.Code, lifecycleTarget.Body)
		}
		registered := call(http.MethodGet, "/api/v1/fleet/targets/"+lifecycleRef.Ref, "", token(handler.ScopeAPIRead), nil)
		var targetRead struct {
			TargetID        string   `json:"targetId"`
			Provider        string   `json:"provider"`
			ProviderAccount string   `json:"providerAccount"`
			StateBackend    string   `json:"stateBackend"`
			Aliases         []string `json:"aliases"`
		}
		if registered.Code != http.StatusOK || json.Unmarshal(registered.Body.Bytes(), &targetRead) != nil || targetRead.TargetID != lifecycleRef.Ref || targetRead.Provider != "digitalocean" || targetRead.ProviderAccount != "17f40050233d1cd4962b44050e82a0dd01f8dff7" || targetRead.StateBackend != "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate" || len(targetRead.Aliases) != 1 || targetRead.Aliases[0] != "cluster:local-lifecycle-qualification" {
			t.Fatalf("lifecycle target readback: %d %s", registered.Code, registered.Body)
		}
		for _, scenario := range []string{"accepted", "lost-claim", "lost-report", "lost-handoff"} {
			t.Run("plan_launch_"+scenario, func(t *testing.T) {
				created := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "launch-qualification-"+scenario, token(handler.ScopePlatformOperate), map[string]interface{}{"targetId": lifecycleRef.Ref, "action": "refresh", "sourceCommit": strings.Repeat("a", 40)})
				var launchOp struct {
					ID string `json:"id"`
				}
				if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &launchOp) != nil {
					t.Fatalf("launch operation: %d %s", created.Code, created.Body)
				}
				path := "/api/v1/fleet/lifecycle/operations/" + launchOp.ID + "/plan-launch"
				if queued := call(http.MethodPost, path, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated {
					t.Fatalf("launch queue: %d %s", queued.Code, queued.Body)
				}
				if scenario == "lost-claim" {
					droppedClaim.Store(path + "/claim")
				} else if scenario == "lost-report" {
					droppedClaim.Store(path + "/report")
				} else if scenario == "lost-handoff" {
					droppedClaim.Store("/api/v1/fleet/lifecycle/operations/" + launchOp.ID + "/reported-plan-selection")
				}
				defer droppedClaim.Store("")
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				cmd := exec.CommandContext(ctx, python, filepath.Join(scripts, "test_lifecycle_plan_launch_authority_qualification.py"), tlsServer.URL,
					write("launch-ca-"+scenario, ca), hex.EncodeToString(caSHA[:]), write("launch-read-"+scenario, []byte(token(handler.ScopeAPIRead))),
					write("launch-credential-"+scenario, []byte(launcherToken)), write("launch-verifier-"+scenario, []byte(lifecycleVerifier)), write("launch-github-"+scenario, []byte("synthetic-github-token")), root, launchOp.ID, scenario)
				output, err := cmd.CombinedOutput()
				cancel()
				if err != nil {
					t.Fatalf("launch qualification: %v %s", err, output)
				}
				if scenario != "lost-claim" {
					// Keep this synthetic request out of the separate verifier
					// worker fixture that follows; the claim is inert.
					claimed := call(http.MethodPost, "/api/v1/fleet/lifecycle/operations/"+launchOp.ID+"/plan-verification/claim", "", lifecycleVerifier, nil)
					if claimed.Code != http.StatusCreated {
						t.Fatalf("isolate correlated verification: %d %s", claimed.Code, claimed.Body)
					}
				}
			})
		}
		lifecycleCreated := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "lifecycle-qualified-operation", token(handler.ScopePlatformOperate), map[string]interface{}{
			"targetId": lifecycleRef.Ref, "action": "install", "sourceCommit": strings.Repeat("a", 40)})
		var lifecycleOp struct {
			ID string `json:"id"`
		}
		if lifecycleCreated.Code != http.StatusCreated || json.Unmarshal(lifecycleCreated.Body.Bytes(), &lifecycleOp) != nil {
			t.Fatalf("lifecycle operation: %d %s", lifecycleCreated.Code, lifecycleCreated.Body)
		}
		selected := call(http.MethodPost, "/api/v1/fleet/lifecycle/operations/"+lifecycleOp.ID+"/plan-selection", "", token(handler.ScopePlatformOperate), map[string]interface{}{"planRunId": 100})
		if selected.Code != http.StatusCreated {
			t.Fatalf("lifecycle selection: %d %s", selected.Code, selected.Body)
		}
		requested := call(http.MethodPost, "/api/v1/fleet/lifecycle/operations/"+lifecycleOp.ID+"/plan-verification", "", token(handler.ScopePlatformOperate), nil)
		if requested.Code != http.StatusCreated {
			t.Fatalf("lifecycle verification: %d %s", requested.Code, requested.Body)
		}
		firstClaim := call(http.MethodPost, "/api/v1/fleet/lifecycle/operations/"+lifecycleOp.ID+"/plan-verification/claim", "", lifecycleVerifier, nil)
		var claim struct {
			Claim struct {
				AttemptID string `json:"attemptId"`
			} `json:"claim"`
		}
		if firstClaim.Code != http.StatusCreated || json.Unmarshal(firstClaim.Body.Bytes(), &claim) != nil || uuid.Validate(claim.Claim.AttemptID) != nil {
			t.Fatalf("initial verification claim: %d %s", firstClaim.Code, firstClaim.Body)
		}
		retryPath := "/api/v1/fleet/lifecycle/operations/" + lifecycleOp.ID + "/plan-verification/retry"
		retryBody := map[string]interface{}{"attemptId": claim.Claim.AttemptID}
		retried := call(http.MethodPost, retryPath, "", token(handler.ScopePlatformOperate), retryBody)
		if retried.Code != http.StatusCreated || !strings.Contains(retried.Body.String(), `"status":"retry_queued"`) {
			t.Fatalf("verification retry: %d %s", retried.Code, retried.Body)
		}
		if replay := call(http.MethodPost, retryPath, "", token(handler.ScopePlatformOperate), retryBody); replay.Code != http.StatusOK {
			t.Fatalf("retry replay: %d %s", replay.Code, replay.Body)
		}
		caFile := write("lifecycle-ca.pem", ca)
		readTokenFile := write("lifecycle-read-token", []byte(token(handler.ScopeAPIRead)))
		lifecycleTokenFile := write("lifecycle-verify-token", []byte(lifecycleVerifier))
		lifecycleMarkerRoot := filepath.Join(root, "lifecycle-markers")
		if err := os.Mkdir(lifecycleMarkerRoot, 0700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		cmd := exec.CommandContext(ctx, python, filepath.Join(scripts, "test_lifecycle_authority_qualification.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, lifecycleTokenFile, lifecycleMarkerRoot, lifecycleOp.ID, claim.Claim.AttemptID)
		output, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("lifecycle review qualification: %v %s", err, output)
		}
		if stale := call(http.MethodPost, retryPath, "", token(handler.ScopePlatformOperate), retryBody); stale.Code != http.StatusConflict {
			t.Fatalf("stale retry after review: %d %s", stale.Code, stale.Body)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+lifecycleOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"afterUnknown":true`) || !strings.Contains(view.Body.String(), `"outcome":"unknown"`) {
			t.Fatalf("lifecycle review readback: %d %s", view.Code, view.Body)
		}
		diagnosticCreated := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "lifecycle-check-diagnostic", token(handler.ScopePlatformOperate), map[string]interface{}{"targetId": lifecycleRef.Ref, "action": "install", "sourceCommit": strings.Repeat("a", 40)})
		var diagnosticOp struct {
			ID string `json:"id"`
		}
		if diagnosticCreated.Code != http.StatusCreated || json.Unmarshal(diagnosticCreated.Body.Bytes(), &diagnosticOp) != nil {
			t.Fatalf("diagnostic operation: %d %s", diagnosticCreated.Code, diagnosticCreated.Body)
		}
		diagnosticBase := "/api/v1/fleet/lifecycle/operations/" + diagnosticOp.ID
		if r := call(http.MethodPost, diagnosticBase+"/plan-selection", "", token(handler.ScopePlatformOperate), map[string]interface{}{"planRunId": 100}); r.Code != http.StatusCreated {
			t.Fatalf("diagnostic selection: %d %s", r.Code, r.Body)
		}
		if r := call(http.MethodPost, diagnosticBase+"/plan-verification", "", token(handler.ScopePlatformOperate), nil); r.Code != http.StatusCreated {
			t.Fatalf("diagnostic request: %d %s", r.Code, r.Body)
		}
		initial := call(http.MethodPost, diagnosticBase+"/plan-verification/claim", "", lifecycleVerifier, nil)
		var initialClaim struct {
			Claim struct {
				AttemptID string `json:"attemptId"`
			} `json:"claim"`
		}
		if initial.Code != http.StatusCreated || json.Unmarshal(initial.Body.Bytes(), &initialClaim) != nil {
			t.Fatalf("diagnostic claim: %d %s", initial.Code, initial.Body)
		}
		if r := call(http.MethodPost, diagnosticBase+"/plan-verification/retry", "", token(handler.ScopePlatformOperate), map[string]string{"attemptId": initialClaim.Claim.AttemptID}); r.Code != http.StatusCreated {
			t.Fatalf("diagnostic retry: %d %s", r.Code, r.Body)
		}
		diagnosticRoot := filepath.Join(root, "diagnostic-markers")
		if err := os.Mkdir(diagnosticRoot, 0700); err != nil {
			t.Fatal(err)
		}
		diagCtx, diagCancel := context.WithTimeout(context.Background(), 30*time.Second)
		diagCmd := exec.CommandContext(diagCtx, python, filepath.Join(scripts, "test_lifecycle_authority_qualification.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, lifecycleTokenFile, diagnosticRoot, diagnosticOp.ID, initialClaim.Claim.AttemptID, "failed-checks")
		diagOutput, diagErr := diagCmd.CombinedOutput()
		diagCancel()
		if diagErr != nil {
			t.Fatalf("plan diagnostic qualification: %v %s", diagErr, diagOutput)
		}
		if view := call(http.MethodGet, diagnosticBase, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"code":"plan_checks_unqualified"`) || !strings.Contains(view.Body.String(), "failed, unresolved or unsupported plan checks") || strings.Contains(view.Body.String(), `"lifecyclePlanReview"`) {
			t.Fatalf("plan diagnostic readback: %d %s", view.Code, view.Body)
		}
		t.Run("state_review_diagnostic", func(t *testing.T) {
			for _, fixture := range []string{"state-review", "resource-drift", "input-change"} {
				t.Run(fixture, func(t *testing.T) {
					created := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "lifecycle-"+fixture+"-diagnostic", token(handler.ScopePlatformOperate), map[string]interface{}{"targetId": lifecycleRef.Ref, "action": "install", "sourceCommit": strings.Repeat("a", 40)})
					var operation struct {
						ID string `json:"id"`
					}
					if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &operation) != nil {
						t.Fatalf("state review operation: %d %s", created.Code, created.Body)
					}
					base := "/api/v1/fleet/lifecycle/operations/" + operation.ID
					if r := call(http.MethodPost, base+"/plan-selection", "", token(handler.ScopePlatformOperate), map[string]interface{}{"planRunId": 100}); r.Code != http.StatusCreated {
						t.Fatalf("state review selection: %d %s", r.Code, r.Body)
					}
					if r := call(http.MethodPost, base+"/plan-verification", "", token(handler.ScopePlatformOperate), nil); r.Code != http.StatusCreated {
						t.Fatalf("state review request: %d %s", r.Code, r.Body)
					}
					initial := call(http.MethodPost, base+"/plan-verification/claim", "", lifecycleVerifier, nil)
					var first struct {
						Claim struct {
							AttemptID string `json:"attemptId"`
						} `json:"claim"`
					}
					if initial.Code != http.StatusCreated || json.Unmarshal(initial.Body.Bytes(), &first) != nil || uuid.Validate(first.Claim.AttemptID) != nil {
						t.Fatalf("state review claim: %d %s", initial.Code, initial.Body)
					}
					if r := call(http.MethodPost, base+"/plan-verification/retry", "", token(handler.ScopePlatformOperate), map[string]string{"attemptId": first.Claim.AttemptID}); r.Code != http.StatusCreated {
						t.Fatalf("state review retry: %d %s", r.Code, r.Body)
					}
					markerRoot := filepath.Join(root, fixture+"-markers")
					if err := os.Mkdir(markerRoot, 0700); err != nil {
						t.Fatal(err)
					}
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					if fixture == "input-change" {
						droppedDiagnosticPosts.Store(0)
						droppedClaim.Store(base + "/plan-verification/diagnostic")
						defer droppedClaim.Store("")
					}
					cmd := exec.CommandContext(ctx, python, filepath.Join(scripts, "test_lifecycle_authority_qualification.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, lifecycleTokenFile, markerRoot, operation.ID, first.Claim.AttemptID, fixture)
					if output, err := cmd.CombinedOutput(); err != nil {
						t.Fatalf("state review qualification: %v %s", err, output)
					}
					if fixture == "input-change" && droppedDiagnosticPosts.Load() != 1 {
						t.Fatalf("diagnostic POSTs: %d", droppedDiagnosticPosts.Load())
					}
					code, phrase := "plan_state_review_required", "state change requiring separate review"
					if fixture == "input-change" {
						code, phrase = "plan_inputs_changed", "input changed during plan verification"
					}
					if view := call(http.MethodGet, base, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"code":"`+code+`"`) || !strings.Contains(view.Body.String(), phrase) || strings.Contains(view.Body.String(), `"lifecyclePlanReview"`) {
						t.Fatalf("state review readback: %d %s", view.Code, view.Body)
					}
				})
			}
		})
		approvalReviewer, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-approval-review-verifier:work-staging", []string{handler.ScopeFleetLifecycleApprovalReviewVerify}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		approvalToken, err := registerCredential(approvalReviewer)
		if err != nil {
			t.Fatal(err)
		}
		t.Run("contained_approval_scope", func(t *testing.T) {
			record, err := handler.NewManagedAccessTokenRecord("fleet-contained-review-verifier:qualification", []string{handler.ScopeFleetContainedReviewVerify}, time.Hour, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			dedicated, err := registerCredential(record)
			if err != nil {
				t.Fatal(err)
			}
			const prefix = "/api/v1/fleet/lifecycle/contained"
			const queue = prefix + "/approval-review-queue"
			for _, wrong := range []string{approvalToken, token(handler.ScopePlatformOperate), lifecycleVerifier} {
				if got := call(http.MethodGet, queue, "", wrong, nil); got.Code == http.StatusOK {
					t.Fatal("wrong reviewer listed contained queue")
				}
			}
			if got := call(http.MethodGet, "/api/v1/fleet/lifecycle/approval-review-queue", "", dedicated, nil); got.Code == http.StatusOK {
				t.Fatal("dedicated credential entered provider queue")
			}
			if got := call(http.MethodGet, prefix+"/operations/"+other.ID+"/approval-review", "", dedicated, nil); got.Code != http.StatusForbidden {
				t.Fatalf("provider scope %d", got.Code)
			}
			for _, decision := range []string{"approve", "deny"} {
				t.Run(decision, func(t *testing.T) {
					const source = "9b10f7a9eeee9c404ee3855b8937912045431194"
					target, err := operations.RegisterFleetTarget(t.Context(), fleetlifecycle.TargetIdentity{Provider: "none", ProviderAccount: "isolated-loopback", StateBackend: "contained://qualification/" + uuid.NewString()}, []string{"cluster:contained-review-" + decision}, uuid.NewString())
					if err != nil {
						t.Fatal(err)
					}
					created := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "scope-qualification-"+decision, token(handler.ScopePlatformOperate), map[string]string{"targetId": target.TargetID, "action": "install", "sourceCommit": source})
					var op struct{ ID string }
					if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &op) != nil || op.ID == "" {
						t.Fatalf("contained operation: %d %s", created.Code, created.Body)
					}
					ctx := t.Context()
					if _, _, err = operations.SelectLifecyclePlanRun(ctx, op.ID, 123, "operator"); err != nil {
						t.Fatal(err)
					}
					if _, _, err = operations.RequestLifecyclePlanVerification(ctx, op.ID, "operator"); err != nil {
						t.Fatal(err)
					}
					claim, err := operations.ClaimLifecyclePlanVerification(ctx, op.ID, "verifier")
					if err != nil {
						t.Fatal(err)
					}
					attempt := claim.Claim.AttemptID
					body, _ := json.Marshal(map[string]any{"schemaVersion": "norn.fleet-lifecycle-plan-review/v1", "action": "install", "planRunId": 123, "verificationAttemptId": attempt, "outcome": "changes", "resources": []string{}, "databaseAddresses": []string{}, "outputs": []map[string]any{{"name": "proof", "sensitive": false, "beforeJson": "null", "afterJson": `"isolated"`}}})
					hash := sha256.Sum256(body)
					plan := operator.Plan{Digest: strings.Repeat("a", 64), Account: target.ProviderAccount, SourceCommit: source, State: operator.StateVersion{Absent: true}, ResourceReviewSHA256: hex.EncodeToString(hash[:]), DatabaseScopeSHA256: "cfec9505e45d088b8b8f14db3d3bd709e99965c6e5fa494edd2c8a646e70bc3c", SourceManifestSHA256: "fbbdb40f39a8d260a03b1c9a69332c3b03955d7c55e10006bb069f902427cb83"}
					var review operator.LifecyclePlanReview
					if err = json.Unmarshal(body, &review); err != nil {
						t.Fatal(err)
					}
					review.ReviewSHA256 = plan.ResourceReviewSHA256
					if _, err = operations.RecordVerifiedLifecyclePlan(ctx, op.ID, 1, plan, review); err != nil {
						t.Fatal(err)
					}
					ch, _, err := operations.RequestLifecycleApprovalChallenge(ctx, op.ID, "operator")
					if err != nil {
						t.Fatal(err)
					}
					base := prefix + "/operations/" + op.ID
					selection := map[string]any{"reviewRunId": 456, "replacesReviewRunId": 0}
					genericSelection := "/api/v1/fleet/lifecycle/operations/" + op.ID + "/approval-review-selection"
					if got := call(http.MethodPost, genericSelection, "", token(handler.ScopePlatformOperate), selection); got.Code != http.StatusForbidden {
						t.Fatalf("generic selection crossed isolated boundary: %d", got.Code)
					}
					if got := call(http.MethodPost, base+"/approval-review-selection", "", dedicated, selection); got.Code == http.StatusCreated {
						t.Fatal("verifier selected its own decision")
					}
					if got := call(http.MethodPost, base+"/approval-review-selection", "", token(handler.ScopePlatformOperate), selection); got.Code != http.StatusCreated {
						t.Fatalf("selection %d %s", got.Code, got.Body)
					}
					history := base + "/start-history"
					if got := call(http.MethodGet, history, "", dedicated, nil); got.Code != http.StatusForbidden {
						t.Fatalf("verifier read start history: %d", got.Code)
					}
					if got := call(http.MethodGet, history, "", token(handler.ScopeAPIRead), nil); got.Code != http.StatusNotFound || !strings.Contains(got.Body.String(), "contained_history_not_found") {
						t.Fatalf("unstarted history: %d %s", got.Code, got.Body)
					}
					if got := call(http.MethodGet, queue, "", dedicated, nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), op.ID) || strings.Contains(got.Body.String(), other.ID) {
						t.Fatalf("queue %d %s", got.Code, got.Body)
					}
					for _, path := range []string{"/approval-review", "/approval-denial"} {
						for _, method := range []string{http.MethodGet, http.MethodPost} {
							reply := call(method, "/api/v1/fleet/lifecycle/operations/"+op.ID+path, "", approvalToken, nil)
							if reply.Code != http.StatusForbidden || !strings.Contains(reply.Body.String(), "lifecycle_review_target_forbidden") {
								t.Fatalf("generic reviewer %s %s: %d %s", method, path, reply.Code, reply.Body)
							}
						}
					}
					fixtureKey := write("contained-verifier-"+decision, []byte(dedicated))
					cmd := exec.CommandContext(ctx, python, filepath.Join(scripts, "test_contained_api_readback.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, op.ID, fixtureKey, decision)
					var evidence map[string]any
					out, err := cmd.CombinedOutput()
					if err != nil || json.Unmarshal(out, &evidence) != nil || evidence["challengeSha256"] != ch.BindingSHA256 || evidence["reviewerId"] != float64(3674118) {
						t.Fatalf("contained paired review: %v %s", err, out)
					}
					path := base + "/approval-review"
					if decision == "deny" {
						path = base + "/approval-denial"
					}
					if got := call(http.MethodPost, path, "", dedicated, evidence); got.Code != http.StatusConflict {
						t.Fatalf("publisher alone submitted decision: %d", got.Code)
					}
					sign := func() string {
						raw, _ := json.Marshal(evidence)
						if decision == "approve" {
							var typed etcdstore.LifecycleApprovalReviewEvidence
							if err := json.Unmarshal(raw, &typed); err != nil {
								t.Fatal(err)
							}
							typed.ObservedAt = typed.ObservedAt.UTC()
							raw, _ = json.Marshal(typed)
						} else {
							var typed etcdstore.LifecycleApprovalDenialEvidence
							if err := json.Unmarshal(raw, &typed); err != nil {
								t.Fatal(err)
							}
							typed.ObservedAt = typed.ObservedAt.UTC()
							raw, _ = json.Marshal(typed)
						}
						signature := ed25519.Sign(collector, containedreview.Message(op.ID, decision, 455, 456, raw))
						return "v1.455." + cfg.FleetContainedReviewPublicKey + "." + hex.EncodeToString(signature)
					}
					submit := func(proof string) *httptest.ResponseRecorder {
						raw, _ := json.Marshal(evidence)
						req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
						req.Header.Set("Authorization", "Bearer "+dedicated)
						req.Header.Set("X-Norn-Contained-Review", proof)
						result := httptest.NewRecorder()
						router.ServeHTTP(result, req)
						return result
					}
					proof := sign()
					evidence["reviewerId"] = 343804920
					if got := submit(sign()); got.Code == http.StatusCreated {
						t.Fatal("signed bot self-approval accepted")
					}
					evidence["reviewerId"] = 3674118
					original := evidence["transcriptSha256"]
					evidence["transcriptSha256"] = strings.Repeat("f", 64)
					if got := submit(proof); got.Code != http.StatusConflict {
						t.Fatalf("altered evidence: %d", got.Code)
					}
					evidence["transcriptSha256"] = original
					servicePython := os.Getenv("NORN_TEST_CONTAINED_PYTHON")
					if servicePython == "" {
						servicePython = python
					}
					seedFile := write("test-collector-"+decision, collector.Seed())
					defer os.Remove(seedFile)
					before := containedPosts.Load()
					droppedClaim.Store(path)
					serviceCmd := exec.CommandContext(ctx, servicePython, filepath.Join(scripts, "test_contained_api_service.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, op.ID, fixtureKey, decision, seedFile, cfg.FleetContainedReviewPublicKey, source)
					body, serviceErr := serviceCmd.CombinedOutput()
					droppedClaim.Store("")
					if serviceErr != nil || containedPosts.Load() != before+1 {
						t.Fatalf("contained readback after lost reply (%d posts): %v %s", containedPosts.Load()-before, serviceErr, body)
					}
					var receipt struct {
						OperationID          string `json:"operationId"`
						ContainedAttestation string `json:"containedAttestation"`
						AuthorizesApply      bool   `json:"authorizesApply"`
					}
					if json.Unmarshal(body, &receipt) != nil || receipt.OperationID != op.ID || receipt.ContainedAttestation == "" || receipt.AuthorizesApply {
						t.Fatal("wrong paired receipt")
					}
					if got := submit(proof); got.Code != http.StatusConflict {
						t.Fatalf("duplicate decision %d", got.Code)
					}
					if decision == "approve" {
						path += "/456"
					}
					if got := call(http.MethodGet, path, "", dedicated, nil); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), receipt.ContainedAttestation) {
						t.Fatalf("decision readback %d", got.Code)
					}
					t.Log("one publication after independent collection, lost response, two exact readbacks")
					if got := call(http.MethodGet, queue, "", dedicated, nil); got.Code != http.StatusOK || strings.Contains(got.Body.String(), op.ID) {
						t.Fatalf("resolved item remained queued: %d %s", got.Code, got.Body)
					}
					if _, err := operations.ReadReviewedLifecycleReservation(ctx, op.ID); err == nil {
						t.Fatal("review created a reservation")
					}
				})
			}
		})
		approvalReviewPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/approval-review"
		if denied := call(http.MethodPost, approvalReviewPath, "", lifecycleVerifier, map[string]interface{}{}); denied.Code != http.StatusForbidden {
			t.Fatalf("plan verifier could publish approval review: %d", denied.Code)
		}
		approvalTokenFile := write("lifecycle-approval-review-token", []byte(approvalToken))
		droppedClaim.Store(approvalReviewPath)
		approvalCtx, approvalCancel := context.WithTimeout(context.Background(), 30*time.Second)
		approvalCmd := exec.CommandContext(approvalCtx, python, filepath.Join(scripts, "test_lifecycle_approval_authority_qualification.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, approvalTokenFile, root, other.ID)
		approvalOutput, approvalErr := approvalCmd.CombinedOutput()
		approvalCancel()
		droppedClaim.Store("")
		if approvalErr != nil {
			t.Fatalf("lifecycle approval review qualification: %v %s", approvalErr, approvalOutput)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+other.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"approvalReview"`) || !strings.Contains(view.Body.String(), `"reviewRunId":200`) || !strings.Contains(view.Body.String(), `"requiresFreshStateVerification":true`) {
			t.Fatalf("approval review view: %d %s", view.Code, view.Body)
		}
		executionRecord, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-execution-verifier:work-staging", []string{handler.ScopeFleetLifecycleExecutionVerify}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		executionToken, err := registerCredential(executionRecord)
		if err != nil {
			t.Fatal(err)
		}
		pollPath := "/api/v1/fleet/lifecycle/execution-controller/poll"
		if missing := call(http.MethodGet, pollPath, "", token(handler.ScopeAPIRead), nil); missing.Code != http.StatusOK || !strings.Contains(missing.Body.String(), `"recency":"never_recorded"`) || !strings.Contains(missing.Body.String(), `"report":null`) {
			t.Fatalf("missing controller poll: %d %s", missing.Code, missing.Body)
		}
		if denied := call(http.MethodPost, pollPath, "", token(handler.ScopeAdmin), map[string]string{"status": "poll_completed"}); denied.Code != http.StatusForbidden {
			t.Fatalf("ordinary admin reported controller poll: %d", denied.Code)
		}
		if bad := call(http.MethodPost, pollPath, "", executionToken, map[string]string{"status": "ready"}); bad.Code != http.StatusBadRequest {
			t.Fatalf("controller asserted readiness: %d", bad.Code)
		}
		if posted := call(http.MethodPost, pollPath, "", executionToken, map[string]string{"status": "poll_failed"}); posted.Code != http.StatusCreated {
			t.Fatalf("controller poll: %d %s", posted.Code, posted.Body)
		}
		if read := call(http.MethodGet, pollPath, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"status":"poll_failed"`) || !strings.Contains(read.Body.String(), `"readiness":"not_checked"`) || !strings.Contains(read.Body.String(), `"recency":"recent"`) {
			t.Fatalf("controller poll readback: %d %s", read.Code, read.Body)
		}
		expiredExecutionRecord, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-execution-verifier:work-staging", []string{handler.ScopeFleetLifecycleExecutionVerify}, time.Hour, time.Now().Add(-2*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		expiredExecutionToken, err := registerCredential(expiredExecutionRecord)
		if err != nil {
			t.Fatal(err)
		}
		lifecycleTerminalRecord, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-terminal-verifier:work-staging", []string{handler.ScopeFleetLifecycleTerminalVerify}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		terminalToken, err := registerCredential(lifecycleTerminalRecord)
		if err != nil {
			t.Fatal(err)
		}
		reservationPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/reviewed-reservation"
		executionRequestPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/execution-request"
		if queued := call(http.MethodPost, executionRequestPath, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated || !strings.Contains(queued.Body.String(), `"status":"queued"`) || !strings.Contains(queued.Body.String(), `"authorizesApply":false`) {
			t.Fatalf("execution request: %d %s", queued.Code, queued.Body)
		}
		preflightPath := executionRequestPath + "/preflight"
		if denied := call(http.MethodPost, preflightPath, "", token(handler.ScopePlatformOperate), map[string]interface{}{"code": "state_unconfirmed"}); denied.Code != http.StatusForbidden {
			t.Fatalf("operator reported preflight: %d %s", denied.Code, denied.Body)
		}
		if invalid := call(http.MethodPost, preflightPath, "", executionToken, map[string]interface{}{"code": "raw-secret"}); invalid.Code != http.StatusBadRequest {
			t.Fatalf("unbounded preflight: %d %s", invalid.Code, invalid.Body)
		}
		if observed := call(http.MethodPost, preflightPath, "", executionToken, map[string]interface{}{"code": "state_unconfirmed"}); observed.Code != http.StatusCreated || !strings.Contains(observed.Body.String(), `"authorizesApply":false`) {
			t.Fatalf("preflight: %d %s", observed.Code, observed.Body)
		}
		if viewed := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+other.ID, "", token(handler.ScopeAPIRead), nil); viewed.Code != http.StatusOK || !strings.Contains(viewed.Body.String(), `"executionPreflight"`) || !strings.Contains(viewed.Body.String(), `"state_unconfirmed"`) {
			t.Fatalf("preflight read: %d %s", viewed.Code, viewed.Body)
		}
		if early := call(http.MethodPost, reservationPath, "", executionToken, map[string]interface{}{}); early.Code != http.StatusConflict {
			t.Fatalf("reservation before claim: %d %s", early.Code, early.Body)
		}
		if denied := call(http.MethodGet, "/api/v1/fleet/lifecycle/execution-requests", "", token(handler.ScopeAdmin), nil); denied.Code != http.StatusForbidden {
			t.Fatalf("admin execution queue: %d", denied.Code)
		}
		if queue := call(http.MethodGet, "/api/v1/fleet/lifecycle/execution-requests", "", executionToken, nil); queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), other.ID) {
			t.Fatalf("execution queue: %d %s", queue.Code, queue.Body)
		}
		if claimed := call(http.MethodPost, executionRequestPath+"/claim", "", executionToken, nil); claimed.Code != http.StatusCreated || !strings.Contains(claimed.Body.String(), `"dispatch_unconfirmed"`) {
			t.Fatalf("execution claim: %d %s", claimed.Code, claimed.Body)
		}
		if late := call(http.MethodPost, executionRequestPath+"/withdraw", "", token(handler.ScopePlatformOperate), nil); late.Code != http.StatusConflict {
			t.Fatalf("claimed request withdrawn: %d %s", late.Code, late.Body)
		}
		if late := call(http.MethodPost, preflightPath, "", executionToken, map[string]interface{}{"code": "broker_unavailable"}); late.Code != http.StatusConflict {
			t.Fatalf("post-claim preflight: %d %s", late.Code, late.Body)
		}
		if replay := call(http.MethodPost, executionRequestPath+"/claim", "", executionToken, nil); replay.Code != http.StatusConflict {
			t.Fatalf("execution claim replay: %d", replay.Code)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+other.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"executionRequest"`) || !strings.Contains(view.Body.String(), `"dispatch_unconfirmed"`) {
			t.Fatalf("execution request view: %d %s", view.Code, view.Body)
		}
		if denied := call(http.MethodPost, reservationPath, "", token(handler.ScopePlatformOperate), map[string]interface{}{}); denied.Code != http.StatusForbidden {
			t.Fatalf("operator acquired reviewed reservation: %d", denied.Code)
		}
		acquired := call(http.MethodPost, reservationPath, "", executionToken, map[string]interface{}{})
		var reservation etcdstore.ReviewedLifecycleReservation
		if acquired.Code != http.StatusCreated || json.Unmarshal(acquired.Body.Bytes(), &reservation) != nil || reservation.AuthorizesApply {
			t.Fatalf("reviewed reservation: %d %s", acquired.Code, acquired.Body)
		}
		if replay := call(http.MethodPost, reservationPath, "", executionToken, map[string]interface{}{}); replay.Code != http.StatusConflict {
			t.Fatalf("reviewed reservation replay: %d %s", replay.Code, replay.Body)
		}
		if denied := call(http.MethodGet, reservationPath, "", token(handler.ScopePlatformOperate), nil); denied.Code != http.StatusForbidden {
			t.Fatalf("reservation without read scope: %d", denied.Code)
		}
		if read := call(http.MethodGet, reservationPath, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"authorizesApply":false`) {
			t.Fatalf("reservation read: %d %s", read.Code, read.Body)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+other.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"reservationObservation":{"status":"held"`) {
			t.Fatalf("reviewed reservation operation view: %d %s", view.Code, view.Body)
		}
		continuityCtx, continuityCancel := context.WithTimeout(context.Background(), 30*time.Second)
		continuityCmd := exec.CommandContext(continuityCtx, python, filepath.Join(scripts, "test_lifecycle_continuity_authority_qualification.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, other.ID, write("lifecycle-state.json", generalRaw))
		continuityOutput, continuityErr := continuityCmd.CombinedOutput()
		continuityCancel()
		if continuityErr != nil {
			t.Fatalf("lifecycle continuity qualification: %v %s", continuityErr, continuityOutput)
		}
		writerKey := []byte("fixture-writer-key-id")
		writerKeySHA := sha256.Sum256(writerKey)
		binding := etcdstore.ReviewedLifecycleExecutionBinding{SchemaVersion: "norn.lifecycle-admission/v1", OperationID: other.ID, TargetID: generalTarget.TargetID,
			Account: "acct", Backend: "norn-work-fleet-state/staging/nyc3/terraform.tfstate", Action: operator.Refresh, SourceCommit: generalPlan.SourceCommit,
			PlanDigest: generalPlan.Digest, ChallengeSHA256: reservation.ChallengeSHA256, ReviewRunID: reservation.ReviewRunID, FenceGeneration: reservation.FenceGeneration,
			AuthorityEpoch: reservation.AuthorityEpoch, HostID: "qualification-runner", InvocationID: "123/1", WriterKeySHA256: hex.EncodeToString(writerKeySHA[:]), State: generalPlan.State}
		startPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/reviewed-execution-start"
		if denied := call(http.MethodPost, startPath, "", token(handler.ScopePlatformOperate), map[string]interface{}{}); denied.Code != http.StatusForbidden {
			t.Fatalf("operator issued execution start: %d", denied.Code)
		}
		lifecycleTerminalPath := "/api/v1/fleet/lifecycle/operations/" + other.ID + "/reviewed-scoped-terminal"
		terminalQueuePath := "/api/v1/fleet/lifecycle/terminal-queue"
		if denied := call(http.MethodGet, terminalQueuePath, "", token(handler.ScopeAPIRead), nil); denied.Code != http.StatusForbidden {
			t.Fatalf("ordinary read token accessed terminal queue: %d", denied.Code)
		}
		if queue := call(http.MethodGet, terminalQueuePath, "", terminalToken, nil); queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), `"schemaVersion":"norn.fleet-lifecycle-terminal-queue/v1"`) {
			t.Fatalf("terminal verifier queue: %d %s", queue.Code, queue.Body)
		}
		if denied := call(http.MethodPost, lifecycleTerminalPath, "", executionToken, map[string]interface{}{}); denied.Code != http.StatusForbidden {
			t.Fatalf("execution verifier published terminal: %d", denied.Code)
		}
		bindingJSON, err := json.Marshal(binding)
		if err != nil {
			t.Fatal(err)
		}
		executorCtx, executorCancel := context.WithTimeout(context.Background(), 30*time.Second)
		executorCmd := exec.CommandContext(executorCtx, python, filepath.Join(scripts, "test_lifecycle_executor_authority_qualification.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, other.ID,
			write("lifecycle-executor-state.json", generalRaw), write("lifecycle-executor-plan", generalPlanBinary), write("lifecycle-executor-binding.json", bindingJSON), write("lifecycle-execution-token", []byte(executionToken)), write("lifecycle-terminal-token", []byte(terminalToken)), root)
		executorOutput, executorErr := executorCmd.CombinedOutput()
		executorCancel()
		if executorErr != nil {
			t.Fatalf("lifecycle executor qualification: %v %s", executorErr, executorOutput)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+other.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"scope_verified"`) || !strings.Contains(view.Body.String(), `"code":"scope_verified"`) || !strings.Contains(view.Body.String(), `"scopedTerminalObservation"`) || !strings.Contains(view.Body.String(), `"workloadReadiness":"not_checked"`) || !strings.Contains(view.Body.String(), `"admissionObservation"`) || !strings.Contains(view.Body.String(), `"backendFenceHeldAtObservation":true`) {
			t.Fatalf("lifecycle started view: %d %s", view.Code, view.Body)
		}
		if replay := call(http.MethodPost, startPath, "", executionToken, map[string]interface{}{"binding": binding, "preflightSha256": strings.Repeat("f", 64), "expiresAt": time.Now().UTC().Add(30 * time.Second)}); replay.Code != http.StatusConflict {
			t.Fatalf("lifecycle start replay: %d %s", replay.Code, replay.Body)
		}
		for _, tc := range []struct {
			action           operator.Action
			lost             bool
			lostRequestStage string
			automatic        bool
			withdraw         bool
		}{{operator.Install, false, "", false, false}, {operator.Change, false, "", false, false}, {operator.Refresh, false, "", false, false}, {operator.Teardown, false, "", false, false}, {operator.Install, true, "", false, false},
			{operator.Install, false, "denied", false, false},
			{operator.Change, false, "claim", false, false}, {operator.Change, false, "protected-vpc", false, false}, {operator.Change, false, "unknown-vpc", false, false}, {operator.Change, false, "reservation", false, false}, {operator.Change, false, "admission", false, false}, {operator.Change, false, "expired-credential", false, false}, {operator.Change, false, "stale-review", false, false},
			{operator.Install, false, "", true, false}, {operator.Change, false, "", true, false}, {operator.Refresh, false, "", true, false}, {operator.Teardown, false, "", true, false},
			{operator.Install, false, "marker", true, false}, {operator.Install, false, "dispatch", true, false}, {operator.Install, false, "return", true, false}, {operator.Install, false, "start", true, false},
			{operator.Change, false, "marker", true, false}, {operator.Change, false, "dispatch", true, false}, {operator.Change, false, "return", true, false}, {operator.Change, false, "start", true, false},
			{operator.Refresh, false, "marker", true, false}, {operator.Refresh, false, "dispatch", true, false}, {operator.Refresh, false, "return", true, false}, {operator.Refresh, false, "start", true, false},
			{operator.Teardown, false, "marker", true, false}, {operator.Teardown, false, "dispatch", true, false}, {operator.Teardown, false, "return", true, false}, {operator.Teardown, false, "start", true, false}, {operator.Refresh, false, "", false, true}} {
			action := tc.action
			suffix := string(action)
			if tc.automatic {
				suffix += "-automatic"
			}
			if tc.withdraw {
				suffix += "-withdrawn"
			}
			if tc.lost {
				suffix += "-lost-start"
			}
			if tc.lostRequestStage != "" {
				suffix += "-lost-" + tc.lostRequestStage
			}
			t.Run("synthetic_"+suffix+"_authority_executor", func(t *testing.T) {
				account := "acct-" + suffix
				target, err := operations.RegisterFleetTarget(context.Background(), fleetlifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: account, StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"cluster:qualification-" + suffix}, uuid.NewString())
				if err != nil {
					t.Fatal(err)
				}
				requestBody := map[string]interface{}{"targetId": target.TargetID, "action": string(action), "sourceCommit": strings.Repeat("a", 40)}
				created := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "qualification-"+suffix, token(handler.ScopePlatformOperate), requestBody)
				var op struct {
					ID string `json:"id"`
				}
				if created.Code != http.StatusCreated || json.Unmarshal(created.Body.Bytes(), &op) != nil {
					t.Fatalf("create: %d %s", created.Code, created.Body)
				}
				base := "/api/v1/fleet/lifecycle/operations/" + op.ID
				if r := call(http.MethodPost, base+"/plan-selection", "", token(handler.ScopePlatformOperate), map[string]interface{}{"planRunId": 123}); r.Code != http.StatusCreated {
					t.Fatalf("select: %d %s", r.Code, r.Body)
				}
				if r := call(http.MethodPost, base+"/plan-verification", "", token(handler.ScopePlatformOperate), nil); r.Code != http.StatusCreated {
					t.Fatalf("verify request: %d %s", r.Code, r.Body)
				}
				claimed := call(http.MethodPost, base+"/plan-verification/claim", "", lifecycleVerifier, nil)
				var claim etcdstore.LifecyclePlanVerificationView
				if claimed.Code != http.StatusCreated || json.Unmarshal(claimed.Body.Bytes(), &claim) != nil || claim.Claim == nil {
					t.Fatalf("claim: %d %s", claimed.Code, claimed.Body)
				}
				lineage := uuid.NewString()
				resource := func(name, id, size string) map[string]interface{} {
					vpc, tag := "staging-vpc", "staging"
					if name == "management" {
						vpc, tag = "management-vpc", "management"
					}
					return map[string]interface{}{"mode": "managed", "type": "digitalocean_droplet", "name": name, "provider": "provider[\"registry.opentofu.org/digitalocean/digitalocean\"]", "instances": []interface{}{map[string]interface{}{"schema_version": 0, "attributes": map[string]interface{}{"id": id, "size": size, "vpc_uuid": vpc, "tags": []string{tag}}}}}
				}
				before := map[string]interface{}{"id": "123", "size": "small", "vpc_uuid": "staging-vpc", "tags": []string{"staging"}}
				after := map[string]interface{}{"id": "123", "size": "large", "vpc_uuid": "staging-vpc", "tags": []string{"staging"}}
				preResources := []interface{}{resource("test", "123", "small"), resource("management", "management", "large")}
				postResources := []interface{}{resource("test", "123", "large"), resource("management", "management", "large")}
				clusterID, projectID := "", ""
				if action == operator.Refresh && !tc.automatic {
					clusterID, projectID = uuid.NewString(), uuid.NewString()
					stateGroup := func(kind, name string, attrs map[string]interface{}) map[string]interface{} {
						return map[string]interface{}{"mode": "managed", "type": kind, "name": name, "provider": "provider[\"registry.opentofu.org/digitalocean/digitalocean\"]", "instances": []interface{}{map[string]interface{}{"schema_version": 0, "attributes": attrs}}}
					}
					preResources = append(preResources,
						stateGroup("digitalocean_database_cluster", "db", map[string]interface{}{"id": clusterID}),
						stateGroup("digitalocean_database_db", "app", map[string]interface{}{"id": clusterID + "/database/app", "cluster_id": clusterID, "name": "app"}),
						stateGroup("digitalocean_database_firewall", "fw", map[string]interface{}{"id": clusterID + "-fixture", "cluster_id": clusterID, "rule": []interface{}{map[string]interface{}{"type": "tag", "value": "fleet-app"}}}),
						stateGroup("digitalocean_project", "project", map[string]interface{}{"id": projectID}),
						stateGroup("digitalocean_project_resources", "members", map[string]interface{}{"id": projectID, "project": projectID, "resources": []interface{}{"do:droplet:123"}}))
				}
				if tc.lostRequestStage == "protected-vpc" || tc.lostRequestStage == "unknown-vpc" {
					before = map[string]interface{}{"id": "lb-123", "vpc_uuid": "staging-vpc", "droplet_ids": []interface{}{}, "droplet_tag": nil}
					after = map[string]interface{}{"id": "lb-123", "vpc_uuid": "management-vpc", "droplet_ids": []interface{}{}, "droplet_tag": nil}
					lbState := func(attrs map[string]interface{}) map[string]interface{} {
						return map[string]interface{}{"mode": "managed", "type": "digitalocean_loadbalancer", "name": "test", "provider": "provider[\"registry.opentofu.org/digitalocean/digitalocean\"]", "instances": []interface{}{map[string]interface{}{"schema_version": 0, "attributes": attrs}}}
					}
					preResources = append(preResources, lbState(before))
					postResources = append(postResources, lbState(after))
				}
				preDoc := map[string]interface{}{"version": 4, "lineage": lineage, "serial": 3, "resources": preResources, "outputs": map[string]interface{}{}}
				postDoc := map[string]interface{}{"version": 4, "lineage": lineage, "serial": 4, "resources": postResources, "outputs": map[string]interface{}{}}
				change := map[string]interface{}{"actions": []string{"update"}, "before": before, "after": after}
				if tc.lostRequestStage == "unknown-vpc" {
					change["after_unknown"] = map[string]interface{}{"vpc_uuid": true}
				}
				reviewResource := map[string]interface{}{"address": "digitalocean_droplet.test", "type": "digitalocean_droplet", "change": "update", "beforeId": "123", "afterId": "123"}
				if tc.lostRequestStage == "protected-vpc" || tc.lostRequestStage == "unknown-vpc" {
					reviewResource = map[string]interface{}{"address": "digitalocean_loadbalancer.test", "type": "digitalocean_loadbalancer", "change": "update", "beforeId": "lb-123", "afterId": "lb-123"}
				}
				providerStatus := "present"
				if action == operator.Refresh {
					postDoc = preDoc
				}
				if action == operator.Install {
					preDoc = nil
					postDoc["serial"] = 1
					postDoc["resources"] = []interface{}{resource("test", "123", "large")}
					change = map[string]interface{}{"actions": []string{"create"}, "before": nil, "after": after}
					reviewResource = map[string]interface{}{"address": "digitalocean_droplet.test", "type": "digitalocean_droplet", "change": "create", "afterId": "123"}
				} else if action == operator.Teardown {
					postDoc["resources"] = []interface{}{resource("management", "management", "large")}
					change = map[string]interface{}{"actions": []string{"delete"}, "before": before, "after": nil}
					reviewResource = map[string]interface{}{"address": "digitalocean_droplet.test", "type": "digitalocean_droplet", "change": "delete", "beforeId": "123"}
					providerStatus = "absent"
				}
				var application struct {
					Outputs map[string]any
					Pin     string
				}
				probe := filepath.Join(scripts, "test_lifecycle_application_authority_qualification.py")
				negativeProbe := suffix == "install-automatic"
				if (suffix == "install" || suffix == "change" || negativeProbe) && os.Getenv("NORN_TEST_LIFECYCLE_APPLICATION") == "1" {
					setup, err := exec.CommandContext(t.Context(), python, probe, "fixture").CombinedOutput()
					if err != nil || json.Unmarshal(setup, &application) != nil || application.Pin == "" || application.Outputs == nil {
						t.Fatalf("application fixture: %v %s", err, setup)
					}
					postDoc["outputs"] = application.Outputs
					if preDoc != nil {
						preDoc["outputs"] = application.Outputs
					}
				}
				preRaw := []byte("{}")
				state := operator.StateVersion{Absent: true}
				if preDoc != nil {
					preRaw, err = json.Marshal(preDoc)
					if err != nil {
						t.Fatal(err)
					}
					sum := sha256.Sum256(preRaw)
					state = operator.StateVersion{Lineage: lineage, Serial: 3, BackendVersion: "v1", SnapshotSHA256: hex.EncodeToString(sum[:])}
				}
				postRaw, err := json.Marshal(postDoc)
				if err != nil {
					t.Fatal(err)
				}
				binary := []byte("synthetic-plan-" + string(action))
				binarySHA := sha256.Sum256(binary)
				reviewMap := map[string]interface{}{"schemaVersion": "norn.fleet-lifecycle-plan-review/v1", "action": string(action), "planRunId": 123, "verificationAttemptId": claim.Claim.AttemptID, "outcome": "changes", "resources": []interface{}{reviewResource}, "outputs": []interface{}{}, "databaseAddresses": []interface{}{}}
				if action == operator.Refresh {
					reviewMap["outcome"] = "no_changes"
					reviewMap["resources"] = []interface{}{}
				} else if tc.lostRequestStage != "protected-vpc" && tc.lostRequestStage != "unknown-vpc" {
					beforeSize, afterSize := `"small"`, `"large"`
					if action == operator.Install {
						beforeSize = "null"
					}
					if action == operator.Teardown {
						afterSize = "null"
					}
					reviewResource["topologyDetails"] = []interface{}{map[string]interface{}{"field": "size", "beforeJson": beforeSize, "afterJson": afterSize}}
				}
				outputChanges := map[string]any{}
				if application.Pin != "" && action == operator.Install {
					nodes := application.Outputs["nodes"].(map[string]any)["value"]
					encodedNodes, err := json.Marshal(nodes)
					if err != nil {
						t.Fatal(err)
					}
					reviewMap["outputs"] = []any{map[string]any{"name": "nodes", "sensitive": false, "beforeJson": "null", "afterJson": string(encodedNodes)}}
					outputChanges["nodes"] = map[string]any{"actions": []string{"create"}, "before": nil, "after": nodes}
				}
				reviewJSON, err := json.Marshal(reviewMap)
				if err != nil {
					t.Fatal(err)
				}
				reviewSHA := sha256.Sum256(reviewJSON)
				reviewMap["reviewSha256"] = hex.EncodeToString(reviewSHA[:])
				actionPlan := operator.Plan{Digest: hex.EncodeToString(binarySHA[:]), Account: account, SourceCommit: strings.Repeat("a", 40), State: state, ResourceReviewSHA256: hex.EncodeToString(reviewSHA[:]), DatabaseScopeSHA256: hex.EncodeToString(qualifiedDatabaseSHA[:]), SourceManifestSHA256: fixtureManifest}
				if r := call(http.MethodPost, base+"/verified-plan", "", lifecycleVerifier, map[string]interface{}{"expectedRevision": 1, "plan": actionPlan, "review": reviewMap}); r.Code != http.StatusCreated {
					t.Fatalf("plan: %d %s", r.Code, r.Body)
				}
				challengeResponse := call(http.MethodPost, base+"/approval-challenge", "", token(handler.ScopePlatformOperate), nil)
				var challenge etcdstore.LifecycleApprovalChallenge
				if challengeResponse.Code != http.StatusCreated || json.Unmarshal(challengeResponse.Body.Bytes(), &challenge) != nil {
					t.Fatalf("challenge: %d %s", challengeResponse.Code, challengeResponse.Body)
				}
				if r := call(http.MethodPost, base+"/approval-review-selection", "", token(handler.ScopePlatformOperate), map[string]interface{}{"reviewRunId": 200, "replacesReviewRunId": 0}); r.Code != http.StatusCreated {
					t.Fatalf("review select: %d %s", r.Code, r.Body)
				}
				evidence := etcdstore.LifecycleApprovalReviewEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 200, RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9, WorkflowSHA256: "95971883e5e1904ae6ed00077b279d4e8c08a881a0fbfb785f9242fe45748ad7", TranscriptSHA256: strings.Repeat("d", 64), SourceCommit: actionPlan.SourceCommit, ObservedAt: time.Now().UTC()}
				if tc.lostRequestStage == "denied" {
					deny := etcdstore.LifecycleApprovalDenialEvidence{
						Decision: "deny", ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 200, RequestRunID: 199,
						RepositoryID: 1344250967, EnvironmentID: 24542354162, ReviewerID: 3674118, WorkflowSHA256: evidence.WorkflowSHA256,
						TranscriptSHA256: evidence.TranscriptSHA256, SourceCommit: evidence.SourceCommit, ObservedAt: time.Now().UTC(),
					}
					path := base + "/approval-denial"
					if reply := call(http.MethodPost, path, "", token(handler.ScopePlatformOperate), deny); reply.Code != http.StatusForbidden {
						t.Fatalf("operator wrote denial: %d", reply.Code)
					}
					if reply := call(http.MethodPost, base+"/approval-review", "", approvalToken, deny); reply.Code != http.StatusBadRequest {
						t.Fatalf("denial reached approval path: %d", reply.Code)
					}
					if reply := call(http.MethodPost, path, "", approvalToken, evidence); reply.Code != http.StatusBadRequest {
						t.Fatalf("approval reached denial path: %d", reply.Code)
					}
					invalid := deny
					invalid.RequestRunID = deny.ReviewRunID
					if reply := call(http.MethodPost, path, "", approvalToken, invalid); reply.Code != http.StatusBadRequest {
						t.Fatalf("self-paired decision: %d", reply.Code)
					}
					droppedClaim.Store(path)
					ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
					output, err := exec.CommandContext(ctx, python, filepath.Join(scripts, "test_lifecycle_denial_authority_qualification.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, approvalTokenFile, root, op.ID, account).CombinedOutput()
					cancel()
					droppedClaim.Store("")
					var published, readBack etcdstore.LifecycleApprovalDenialObservation
					if err != nil || denialPosts.Load() != 1 || json.Unmarshal(output, &published) != nil {
						t.Fatalf("lost denial response recovery (%d posts): %v %s", denialPosts.Load(), err, output)
					}
					read := call(http.MethodGet, path, "", approvalToken, nil)
					if read.Code != http.StatusOK || json.Unmarshal(read.Body.Bytes(), &readBack) != nil || published != readBack {
						t.Fatal("denial readback differs")
					}
					deny.ObservedAt = published.Evidence.ObservedAt
					deny.TranscriptSHA256 = published.Evidence.TranscriptSHA256
					for _, step := range []struct {
						path, auth string
						input      any
					}{
						{base + "/approval-review", approvalToken, evidence},
						{base + "/approval-review-selection", token(handler.ScopePlatformOperate), map[string]any{"reviewRunId": 201, "replacesReviewRunId": 200}},
						{base + "/execution-request", token(handler.ScopePlatformOperate), nil},
					} {
						reply := call(http.MethodPost, step.path, "", step.auth, step.input)
						if reply.Code != http.StatusConflict {
							t.Fatalf("expected conflict for %s after denial: %d %s", step.path, reply.Code, reply.Body)
						}
					}
					denied := call(http.MethodGet, base, "", token(handler.ScopeAPIRead), nil)
					var current struct {
						Denial    *etcdstore.LifecycleApprovalDenialObservation `json:"approvalDenial"`
						Approval  json.RawMessage                               `json:"approvalReview"`
						Execution json.RawMessage                               `json:"executionRequest"`
						Progress  struct{ Code string }                         `json:"progress"`
					}
					if denied.Code != http.StatusOK || json.Unmarshal(denied.Body.Bytes(), &current) != nil ||
						current.Denial == nil || current.Denial.Evidence != deny || current.Denial.AuthorizesApply || current.Denial.ReleasesFence ||
						current.Approval != nil || current.Execution != nil || current.Progress.Code != "approval_denied" {
						t.Fatalf("unexpected denial projection: %d %s", denied.Code, denied.Body)
					}
					if binary := os.Getenv("NORN_TEST_CLI_BIN"); binary != "" {
						t.Run("cli_reads_denial", func(t *testing.T) {
							host := httptest.NewServer(router)
							defer host.Close()
							command := exec.CommandContext(t.Context(), binary, "--api", host.URL, "fleet", "lifecycle", op.ID)
							command.Env = []string{"HOME=" + t.TempDir(), "NORN_TOKEN=" + token(handler.ScopeAPIRead)}
							text, err := command.CombinedOutput()
							if err != nil || !bytes.Contains(text, []byte("Approval denied")) || bytes.Contains(text, []byte("workflow_dispatch")) {
								t.Fatalf("CLI denial readback: %v %s", err, text)
							}
						})
					}
					return
				}
				if r := call(http.MethodPost, base+"/approval-review", "", approvalToken, evidence); r.Code != http.StatusCreated {
					t.Fatalf("review observation: %d %s", r.Code, r.Body)
				}
				if r := call(http.MethodPost, base+"/execution-request", "", token(handler.ScopePlatformOperate), nil); r.Code != http.StatusCreated {
					t.Fatalf("execution request: %d %s", r.Code, r.Body)
				}
				// Each synthetic scenario shares this disposable authority. Retire
				// its unclaimed request so later scenarios do not consume it with a
				// different synthetic account or preclaim fixture.
				t.Cleanup(func() {
					view := call(http.MethodGet, base, "", token(handler.ScopeAPIRead), nil)
					var current struct {
						ExecutionRequest *struct {
							Status string `json:"status"`
						} `json:"executionRequest"`
					}
					if view.Code != http.StatusOK || json.Unmarshal(view.Body.Bytes(), &current) != nil {
						t.Errorf("read cleanup view: %d %s", view.Code, view.Body)
						return
					}
					if current.ExecutionRequest != nil && current.ExecutionRequest.Status == "queued" {
						withdrawn := call(http.MethodPost, base+"/execution-request/withdraw", "", token(handler.ScopePlatformOperate), nil)
						if withdrawn.Code != http.StatusCreated {
							t.Errorf("withdraw fixture request: %d %s", withdrawn.Code, withdrawn.Body)
						}
					}
				})
				if tc.withdraw {
					path := base + "/execution-request/withdraw"
					if r := call(http.MethodPost, path, "", token(handler.ScopePlatformOperate), nil); r.Code != http.StatusCreated || !strings.Contains(r.Body.String(), `"status":"withdrawn"`) {
						t.Fatalf("withdraw: %d %s", r.Code, r.Body)
					}
					if r := call(http.MethodPost, path, "", token(handler.ScopePlatformOperate), nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"status":"withdrawn"`) {
						t.Fatalf("withdraw replay: %d %s", r.Code, r.Body)
					}
					if r := call(http.MethodPost, base+"/execution-request/claim", "", executionToken, nil); r.Code != http.StatusConflict {
						t.Fatalf("withdrawn request claimed: %d %s", r.Code, r.Body)
					}
					if r := call(http.MethodGet, base, "", token(handler.ScopeAPIRead), nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"status":"withdrawn"`) {
						t.Fatalf("withdrawn operation read: %d %s", r.Code, r.Body)
					}
					return
				}
				if tc.lostRequestStage == "stale-review" {
					if r := call(http.MethodPost, base+"/approval-review-selection", "", token(handler.ScopePlatformOperate), map[string]interface{}{"reviewRunId": 201, "replacesReviewRunId": 200}); r.Code != http.StatusCreated {
						t.Fatalf("supersede review: %d %s", r.Code, r.Body)
					}
				}
				// The controller acquires the real fence; the fixture fills its two
				// authority-assigned fields from verified readback before comparing.
				actionBinding := etcdstore.ReviewedLifecycleExecutionBinding{SchemaVersion: "norn.lifecycle-admission/v1", OperationID: op.ID, TargetID: target.TargetID, Account: account, Backend: "norn-work-fleet-state/staging/nyc3/terraform.tfstate", Action: action, SourceCommit: actionPlan.SourceCommit, PlanDigest: actionPlan.Digest, ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 200, HostID: "qualification-runner", InvocationID: "123/1", WriterKeySHA256: hex.EncodeToString(writerKeySHA[:]), State: state}
				bindRaw, err := json.Marshal(actionBinding)
				if err != nil {
					t.Fatal(err)
				}
				document := map[string]interface{}{"format_version": "1.2", "terraform_version": "1.10.6", "errored": false, "complete": true, "resource_changes": []interface{}{map[string]interface{}{"address": "digitalocean_droplet.test", "type": "digitalocean_droplet", "mode": "managed", "change": change}}, "output_changes": outputChanges}
				if tc.lostRequestStage == "protected-vpc" || tc.lostRequestStage == "unknown-vpc" {
					document["resource_changes"] = []interface{}{map[string]interface{}{"address": "digitalocean_loadbalancer.test", "type": "digitalocean_loadbalancer", "mode": "managed", "change": change}}
				}
				scope := []interface{}{map[string]interface{}{"address": "digitalocean_droplet.test", "type": "digitalocean_droplet", "id": "123", "status": providerStatus}}
				if action != operator.Install {
					scope = append([]interface{}{map[string]interface{}{"address": "digitalocean_droplet.management", "type": "digitalocean_droplet", "id": "management", "status": "present"}}, scope...)
				}
				postVersion := "v2"
				if action == operator.Refresh {
					document["resource_changes"] = []interface{}{}
					scope = []interface{}{map[string]interface{}{"address": "digitalocean_droplet.management", "type": "digitalocean_droplet", "id": "management", "status": "present"}, map[string]interface{}{"address": "digitalocean_droplet.test", "type": "digitalocean_droplet", "id": "123", "status": "present"}}
					if clusterID != "" {
						scope = append([]interface{}{
							map[string]interface{}{"address": "digitalocean_database_cluster.db", "type": "digitalocean_database_cluster", "id": clusterID, "status": "present"},
							map[string]interface{}{"address": "digitalocean_database_db.app", "type": "digitalocean_database_db", "id": clusterID + "/database/app", "status": "present"},
							map[string]interface{}{"address": "digitalocean_database_firewall.fw", "type": "digitalocean_database_firewall", "id": clusterID + "-fixture", "status": "present"},
						}, scope...)
						scope = append(scope,
							map[string]interface{}{"address": "digitalocean_project.project", "type": "digitalocean_project", "id": projectID, "status": "present"},
							map[string]interface{}{"address": "digitalocean_project_resources.members", "type": "digitalocean_project_resources", "id": projectID, "status": "present"})
					}
					postVersion = "v1"
				}
				scenario, err := json.Marshal(map[string]interface{}{"document": document, "postState": string(postRaw), "postVersion": postVersion, "providerScope": scope, "loseStart": tc.lost, "useRequestController": true, "lostRequestStage": tc.lostRequestStage, "exercisePreflight": action == operator.Refresh, "automaticDispatch": tc.automatic, "expiredTokenFile": write(suffix+"-expired-execution-token", []byte(expiredExecutionToken)), "exerciseLifecycleInspection": suffix == "change", "inspectionOperatorTokenFile": write(suffix+"-inspection-operator-token", []byte(token(handler.ScopePlatformOperate))), "inspectionTokenFile": write(suffix+"-inspection-token", []byte(lifecycleInspectorToken))})
				if err != nil {
					t.Fatal(err)
				}
				// Bound the whole subprocess including disposable database initialization
				// and workload restarts. Protocol timeouts remain unchanged.
				ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, python, filepath.Join(scripts, "test_lifecycle_executor_authority_qualification.py"), tlsServer.URL, caFile, hex.EncodeToString(caSHA[:]), readTokenFile, op.ID,
					write(suffix+"-state.json", preRaw), write(suffix+"-plan", binary), write(suffix+"-binding.json", bindRaw), write(suffix+"-execution-token", []byte(executionToken)), write(suffix+"-terminal-token", []byte(terminalToken)), t.TempDir(), write(suffix+"-scenario.json", scenario))
				output, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("executor: %v %s", err, output)
				}
				r := call(http.MethodGet, base, "", token(handler.ScopeAPIRead), nil)
				stoppedBeforeEffect := tc.lostRequestStage == "claim" || tc.lostRequestStage == "admission" || tc.lostRequestStage == "marker" || tc.lostRequestStage == "stale-review" || tc.lostRequestStage == "protected-vpc" || tc.lostRequestStage == "unknown-vpc"
				if tc.lostRequestStage == "protected-vpc" || tc.lostRequestStage == "unknown-vpc" {
					detail := "load_balancer_vpc_protected"
					if tc.lostRequestStage == "unknown-vpc" {
						detail = "load_balancer_vpc_unknown"
					}
					if !strings.Contains(r.Body.String(), `"status":"queued"`) || !strings.Contains(r.Body.String(), `"code":"protected_scope_unconfirmed"`) || !strings.Contains(r.Body.String(), `"detail":"`+detail+`"`) {
						t.Fatalf("protected VPC diagnostic: %d %s", r.Code, r.Body)
					}
				}
				lostStart := tc.lost || tc.lostRequestStage == "start"
				if r.Code != http.StatusOK || (stoppedBeforeEffect && (strings.Contains(r.Body.String(), `"effectStart"`) || strings.Contains(r.Body.String(), `"scopedTerminalObservation"`))) ||
					(!stoppedBeforeEffect && lostStart && (!strings.Contains(r.Body.String(), `"status":"outcome_unknown"`) || !strings.Contains(r.Body.String(), `"code":"effect_outcome_unconfirmed"`) || strings.Contains(r.Body.String(), `"scopedTerminalObservation"`))) ||
					(!stoppedBeforeEffect && !lostStart && (!strings.Contains(r.Body.String(), `"status":"scope_verified"`) || !strings.Contains(r.Body.String(), `"code":"scope_verified"`) || !strings.Contains(r.Body.String(), `"workloadReadiness":"not_checked"`))) {
					t.Fatalf("terminal or uncertain view: %d %s", r.Code, r.Body)
				}
				if application.Pin != "" {
					name := "workload_mtls_lost_response_and_reopen"
					mode := "valid"
					if negativeProbe {
						name = "workload_untrusted_client_no_retry"
						mode = "untrusted"
					}
					t.Run(name, func(t *testing.T) {
						pinned := *cfg
						pinned.FleetLifecycleWorkloadTargetID = target.TargetID
						pinned.FleetLifecycleWorkloadContractSHA256 = application.Pin
						signed, verifierID := issueObservationCredential(t, identities, observationIssue{endpoints, prefix, secret, handler.ScopeFleetLifecycleWorkloadVerify})
						reader, readerID := issueObservationCredential(t, identities, observationIssue{endpoints, prefix, secret, handler.ScopeAPIRead})
						if readerID == verifierID {
							t.Fatal("workload identities must be distinct")
						}
						routes := chi.NewRouter()
						registerEtcdFleetTargetRoutes(routes, &pinned, identities, operations, nil)
						checkObservationCredentials(t, client, prefix, &pinned, routes, base, reader, signed, readerID, verifierID)
						var posts, reads atomic.Int32
						server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
							if req.URL.Path == base+"/workload-observation" {
								if req.Method == http.MethodPost {
									posts.Add(1)
									response := httptest.NewRecorder()
									routes.ServeHTTP(response, req)
									if response.Code != http.StatusCreated {
										t.Errorf("publication status %d: %s", response.Code, response.Body)
									}
									w.WriteHeader(http.StatusServiceUnavailable)
									return
								}
								reads.Add(1)
							}
							routes.ServeHTTP(w, req)
						}))
						defer server.Close()
						cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
						pin := sha256.Sum256(cert)
						identity, err := json.Marshal(map[string]string{"targetId": target.TargetID, "provider": target.Provider, "providerAccount": target.ProviderAccount, "stateBackend": target.StateBackend})
						if err != nil {
							t.Fatal(err)
						}
						contextProbe, stopProbe := context.WithTimeout(t.Context(), 45*time.Second)
						defer stopProbe()
						out, err := exec.CommandContext(contextProbe, python, probe, server.URL, write("probe-ca.pem", cert), hex.EncodeToString(pin[:]), write("probe-reader-"+suffix, []byte(reader)),
							write("probe-verifier-"+suffix, []byte(signed)), op.ID, write("probe-target", identity), write("probe-post-state", postRaw), postVersion, t.TempDir(), mode).CombinedOutput()
						if err != nil {
							t.Fatalf("application challenge failed: %v (%d diagnostic bytes suppressed)", err, len(out))
						}
						if negativeProbe {
							view := call(http.MethodGet, base, "", reader, nil)
							if posts.Load() != 0 || reads.Load() != 0 || view.Code != http.StatusOK ||
								bytes.Contains(view.Body.Bytes(), []byte(`"workloadObservation"`)) ||
								!bytes.Contains(view.Body.Bytes(), []byte(`"workloadReadiness":"not_checked"`)) {
								t.Fatal("untrusted application client advanced the operation")
							}
							return
						}
						if posts.Load() != 1 || reads.Load() != 2 {
							t.Fatalf("unexpected requests: posts %d reads %d", posts.Load(), reads.Load())
						}
						reopened, err := etcdstore.NewV3OperationStore(client, prefix, storeAuthority, signer)
						if err != nil {
							t.Fatal(err)
						}
						fresh := chi.NewRouter()
						registerEtcdFleetTargetRoutes(fresh, &pinned, etcdstore.NewAuthStore(client, prefix), reopened, nil)
						get := func(path, bearer string) *httptest.ResponseRecorder {
							req := httptest.NewRequest(http.MethodGet, path, nil)
							req.Header.Set("Authorization", "Bearer "+bearer)
							response := httptest.NewRecorder()
							fresh.ServeHTTP(response, req)
							return response
						}
						if denied := get(base+"/workload-observation", terminalToken); denied.Code != http.StatusForbidden {
							t.Fatalf("terminal verifier read observation: %d", denied.Code)
						}
						after := get(base, reader)
						var projection struct {
							Terminal    json.RawMessage                         `json:"scopedTerminalObservation"`
							Observation *etcdstore.LifecycleWorkloadObservation `json:"workloadObservation"`
						}
						before := projection
						if json.Unmarshal(r.Body.Bytes(), &before) != nil || before.Observation != nil || len(before.Terminal) == 0 ||
							after.Code != http.StatusOK || json.Unmarshal(after.Body.Bytes(), &projection) != nil ||
							!bytes.Equal(before.Terminal, projection.Terminal) || projection.Observation == nil {
							t.Fatal("retained operation or terminal changed")
						}
						o := projection.Observation
						if !o.ApplicationRequestVerified || o.CurrentReadinessEstablished || o.ReleasesFence || o.AuthorizesApply || o.OperationID != op.ID || o.ContractSHA256 != application.Pin {
							t.Fatal("observation binding or authority changed")
						}
						checkHistoricalClients(t, fresh, reader, *o)
						if binary := os.Getenv("NORN_TEST_CLI_BIN"); binary != "" {
							t.Run("cli_reopens_observation", func(t *testing.T) {
								host := httptest.NewServer(fresh)
								defer host.Close()
								command := exec.CommandContext(t.Context(), binary, "--api", host.URL, "fleet", "lifecycle", op.ID)
								command.Env = []string{"HOME=" + t.TempDir(), "NORN_TOKEN=" + reader}
								text, err := command.CombinedOutput()
								if err != nil || !bytes.Contains(text, []byte(o.ResponseSHA256)) || !bytes.Contains(text, []byte("Current application health and readiness are unknown")) {
									t.Fatalf("CLI did not show historical response: %v %s", err, text)
								}
							})
						}
					})
				}
				if action == operator.Change && tc.automatic && tc.lostRequestStage == "start" && os.Getenv("NORN_TEST_SHARED_INTERRUPTION") == "1" {
					t.Run("shared_interruption", func(t *testing.T) {
						runEtcdFleetSharedTerminalReadback(t, router, op.ID, target.TargetID, token(handler.ScopeAPIRead), true)
					})
				}
				if action == operator.Refresh && tc.automatic && tc.lostRequestStage == "" {
					t.Run("shared_terminal_readback", func(t *testing.T) {
						if os.Getenv("NORN_TEST_SHARED_TERMINAL") != "1" {
							t.Skip("set NORN_TEST_SHARED_TERMINAL=1 to run the joined terminal readback")
						}
						runEtcdFleetSharedTerminalReadback(t, router, op.ID, target.TargetID, token(handler.ScopeAPIRead), false)
					})
				}
				if tc.lostRequestStage == "claim" {
					var current struct {
						ExecutionRequest struct {
							Status string `json:"status"`
							Claim  struct {
								AttemptID string `json:"attemptId"`
							} `json:"claim"`
						} `json:"executionRequest"`
					}
					if err := json.Unmarshal(r.Body.Bytes(), &current); err != nil || current.ExecutionRequest.Status != "dispatch_unconfirmed" || uuid.Validate(current.ExecutionRequest.Claim.AttemptID) != nil {
						t.Fatalf("lost claim not reopened: %v %s", err, r.Body)
					}
					retirementPath := base + "/execution-request/retire-claim"
					attempt := current.ExecutionRequest.Claim.AttemptID
					if denied := call(http.MethodPost, retirementPath, "", token(handler.ScopeAPIRead), map[string]string{"attemptId": attempt}); denied.Code != http.StatusForbidden {
						t.Fatalf("read-only retirement: %d %s", denied.Code, denied.Body)
					}
					if wrong := call(http.MethodPost, retirementPath, "", token(handler.ScopePlatformOperate), map[string]string{"attemptId": uuid.NewString()}); wrong.Code != http.StatusConflict {
						t.Fatalf("wrong claim retired: %d %s", wrong.Code, wrong.Body)
					}
					// Commit one retirement, drop its response, and reopen the exact
					// signed claim. The optional web case uses the actual component.
					if node := os.Getenv("NORN_TEST_WEB_NODE"); node != "" {
						var posts atomic.Int32
						webServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							if r.Method == http.MethodPost && r.URL.Path == retirementPath {
								posts.Add(1)
								recorder := httptest.NewRecorder()
								router.ServeHTTP(recorder, r)
								if recorder.Code != http.StatusCreated {
									http.Error(w, "retirement fixture failed", http.StatusBadRequest)
									return
								}
								http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
								return
							}
							router.ServeHTTP(w, r)
						}))
						defer webServer.Close()
						web := exec.Command(node, "node_modules/vitest/vitest.mjs", "run", "src/components/FleetClaimRetirementIntegration.test.tsx")
						web.Dir = filepath.Join("..", "ui")
						for _, item := range os.Environ() {
							if !strings.HasPrefix(item, "NORN_TEST_WEB_RETIRE_") {
								web.Env = append(web.Env, item)
							}
						}
						web.Env = append(web.Env, "NORN_TEST_WEB_RETIRE_ORIGIN="+webServer.URL, "NORN_TEST_WEB_RETIRE_TOKEN="+token(handler.ScopeAPIRead, handler.ScopePlatformOperate), "NORN_TEST_WEB_RETIRE_OPERATION="+op.ID, "NORN_TEST_WEB_RETIRE_ATTEMPT="+attempt)
						if output, err := web.CombinedOutput(); err != nil || posts.Load() != 1 {
							t.Fatalf("web retirement readback: %v, posts=%d, output=%s", err, posts.Load(), output)
						}
					} else {
						body, _ := json.Marshal(map[string]string{"attemptId": attempt})
						request, err := http.NewRequest(http.MethodPost, tlsServer.URL+retirementPath, bytes.NewReader(body))
						if err != nil {
							t.Fatal(err)
						}
						request.Header.Set("Authorization", "Bearer "+token(handler.ScopePlatformOperate))
						request.Header.Set("Content-Type", "application/json")
						droppedClaim.Store(retirementPath)
						response, err := tlsServer.Client().Do(request)
						droppedClaim.Store("")
						if err == nil {
							response.Body.Close()
							t.Fatal("retirement response was not dropped")
						}
						if droppedRetirementPosts.Load() != 1 {
							t.Fatalf("retirement POSTs: %d", droppedRetirementPosts.Load())
						}
					}
					reopened := call(http.MethodGet, base, "", token(handler.ScopeAPIRead), nil)
					if reopened.Code != http.StatusOK || !strings.Contains(reopened.Body.String(), `"status":"withdrawn"`) || !strings.Contains(reopened.Body.String(), `"retiredClaim"`) || !strings.Contains(reopened.Body.String(), attempt) || strings.Contains(reopened.Body.String(), `"effectStart"`) || strings.Contains(reopened.Body.String(), `"reservationObservation"`) {
						t.Fatalf("retirement readback differs: %d %s", reopened.Code, reopened.Body)
					}
					if binary := os.Getenv("NORN_TEST_CLI_BIN"); binary != "" {
						var cliPosts atomic.Int32
						cliServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							if r.Method == http.MethodPost && r.URL.Path == retirementPath {
								cliPosts.Add(1)
							}
							router.ServeHTTP(w, r)
						}))
						defer cliServer.Close()
						cli := exec.Command(binary, "--api", cliServer.URL, "fleet", "retire-execution-claim", op.ID, attempt)
						for _, item := range os.Environ() {
							if !strings.HasPrefix(item, "NORN_TOKEN=") && !strings.HasPrefix(item, "NORN_API_TOKEN=") && !strings.HasPrefix(item, "NORN_URL=") {
								cli.Env = append(cli.Env, item)
							}
						}
						cli.Env = append(cli.Env, "NORN_TOKEN="+token(handler.ScopeAPIRead, handler.ScopePlatformOperate))
						output, err := cli.CombinedOutput()
						if err != nil || !strings.Contains(string(output), "was already retired") || cliPosts.Load() != 0 {
							t.Fatalf("CLI lost-response readback: %v, posts=%d, output=%s", err, cliPosts.Load(), output)
						}
					}
					if project := os.Getenv("NORN_TEST_NATIVE_PROJECT"); project != "" {
						var nativeReads, nativePosts atomic.Int32
						nativeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
							if r.URL.Path == base && r.Method == http.MethodGet {
								nativeReads.Add(1)
							}
							if r.Method == http.MethodPost {
								nativePosts.Add(1)
							}
							router.ServeHTTP(w, r)
						}))
						defer nativeServer.Close()
						derived := os.Getenv("NORN_TEST_NATIVE_DERIVED")
						if derived == "" {
							derived = filepath.Join(t.TempDir(), "native-derived")
						}
						nativeCtx, nativeCancel := context.WithTimeout(context.Background(), 120*time.Second)
						defer nativeCancel()
						native := exec.CommandContext(nativeCtx, "xcodebuild", "-project", filepath.Join(project, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64", "-derivedDataPath", derived, "-only-testing:NornUITests/NornClientTests/testLoopbackRetiredClaimReadback", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
						for _, item := range os.Environ() {
							if !strings.HasPrefix(item, "NORN_TEST_NATIVE_RETIRE_") && !strings.HasPrefix(item, "TEST_RUNNER_NORN_TEST_NATIVE_RETIRE_") {
								native.Env = append(native.Env, item)
							}
						}
						for name, value := range map[string]string{"ORIGIN": nativeServer.URL, "TOKEN": token(handler.ScopeAPIRead), "OPERATION": op.ID, "ATTEMPT": attempt} {
							native.Env = append(native.Env, "NORN_TEST_NATIVE_RETIRE_"+name+"="+value, "TEST_RUNNER_NORN_TEST_NATIVE_RETIRE_"+name+"="+value)
						}
						output, err := native.CombinedOutput()
						if err != nil || nativeReads.Load() == 0 || nativePosts.Load() != 0 {
							t.Fatalf("native retirement readback: %v, reads=%d, posts=%d, output=%s", err, nativeReads.Load(), nativePosts.Load(), output)
						}
					}
					if replay := call(http.MethodPost, retirementPath, "", token(handler.ScopePlatformOperate), map[string]string{"attemptId": attempt}); replay.Code != http.StatusOK {
						t.Fatalf("retirement replay: %d %s", replay.Code, replay.Body)
					}
					if reserved := call(http.MethodPost, base+"/reviewed-reservation", "", executionToken, map[string]interface{}{}); reserved.Code != http.StatusConflict {
						t.Fatalf("retired claim acquired reservation: %d %s", reserved.Code, reserved.Body)
					}
				}
			})
		}
		configValue := map[string]interface{}{"schemaVersion": "norn.external-removal-stage-controller-config/v1", "nornOrigin": tlsServer.URL,
			"nornCAFile": write("ca.pem", ca), "nornCASHA256": hex.EncodeToString(caSHA[:]), "nornVerifierTokenFile": write("norn-token", []byte(verifierToken)),
			"brokerOrigin": broker.URL, "brokerPrepareTokenFile": write("prepare-token", []byte("prepare-secret")),
			"brokerAdmissionTokenFile": write("admit-token", []byte("admit-secret")), "markerRoot": root}
		configRaw, err := json.Marshal(configValue)
		if err != nil {
			t.Fatal(err)
		}
		configPath := write("controller.json", configRaw)
		run := func() map[string]interface{} {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, python, "-c", `import json,sys; from pathlib import Path; sys.path.insert(0,sys.argv[1]); from external_removal_stage_controller import build; print(json.dumps(build(Path(sys.argv[2]),enabled=True)()))`, scripts, configPath)
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("stage worker: %v %s", err, output)
			}
			var result map[string]interface{}
			if err = json.Unmarshal(output, &result); err != nil {
				t.Fatalf("worker response: %s %v", output, err)
			}
			return result
		}
		first := run()
		if first["claimed"] != float64(1) || first["brokerReturned"] != float64(1) || first["authorizesApply"] != false {
			t.Fatalf("worker poll: %+v", first)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+workerOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"evidence_recorded"`) {
			t.Fatalf("worker evidence: %d %s", view.Code, view.Body)
		}
		second := run()
		if second["claimed"] != float64(0) || posts.Load() != 1 {
			t.Fatalf("worker replay: %+v posts=%d", second, posts.Load())
		}
		lostCreated := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "worker-lost-claim", token(handler.ScopePlatformOperate), recoveryBody)
		var lostOp struct {
			ID string `json:"id"`
		}
		if lostCreated.Code != http.StatusCreated || json.Unmarshal(lostCreated.Body.Bytes(), &lostOp) != nil {
			t.Fatalf("lost-claim operation: %d %s", lostCreated.Code, lostCreated.Body)
		}
		lostStage := "/api/v1/fleet/lifecycle/operations/" + lostOp.ID + "/external-removal-stages/plan"
		if queued := call(http.MethodPost, lostStage, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated {
			t.Fatalf("lost-claim queue: %d %s", queued.Code, queued.Body)
		}
		droppedClaim.Store(lostStage + "/claim")
		lost := run()
		if lost["claimUnconfirmed"] != float64(1) || lost["claimed"] != float64(0) || posts.Load() != 1 {
			t.Fatalf("lost claim: %+v posts=%d", lost, posts.Load())
		}
		droppedClaim.Store("")
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+lostOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"dispatch_unconfirmed"`) {
			t.Fatalf("lost claim view: %d %s", view.Code, view.Body)
		}
		restarted := run()
		if restarted["claimed"] != float64(0) || posts.Load() != 1 {
			t.Fatalf("lost claim restart: %+v posts=%d", restarted, posts.Load())
		}
		// Exercise the real verifier HTTP handler, plan producer and saved-plan
		// validator against synthetic provider and backend fixtures. Norn and
		// its pinned TLS transport remain real; no external provider is used.
		fixtureTarget := call(http.MethodPost, "/api/v1/fleet/targets", "fixture-target", token(handler.ScopePlatformOperate), map[string]interface{}{
			"provider": "digitalocean", "providerAccount": "account", "stateBackend": "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate", "aliases": []string{"cluster:local-stage-qualification"}})
		var fixtureRef struct {
			Ref string `json:"ref"`
		}
		if fixtureTarget.Code != http.StatusCreated || json.Unmarshal(fixtureTarget.Body.Bytes(), &fixtureRef) != nil {
			t.Fatalf("fixture target: %d %s", fixtureTarget.Code, fixtureTarget.Body)
		}
		fixtureCreated := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "fixture-operation", token(handler.ScopePlatformOperate), map[string]interface{}{
			"targetId": fixtureRef.Ref, "action": "reconcile_external_removal", "sourceCommit": strings.Repeat("a", 40)})
		var fixtureOp struct {
			ID string `json:"id"`
		}
		if fixtureCreated.Code != http.StatusCreated || json.Unmarshal(fixtureCreated.Body.Bytes(), &fixtureOp) != nil {
			t.Fatalf("fixture operation: %d %s", fixtureCreated.Code, fixtureCreated.Body)
		}
		fixtureStage := "/api/v1/fleet/lifecycle/operations/" + fixtureOp.ID + "/external-removal-stages/plan"
		inputStage := "/api/v1/fleet/lifecycle/operations/" + fixtureOp.ID + "/external-removal-stages/refresh-inputs"
		if queued := call(http.MethodPost, inputStage, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated {
			t.Fatalf("fixture input queue: %d %s", queued.Code, queued.Body)
		}
		readyPath := filepath.Join(root, "fixture-ready")
		readPath := write("read-token", []byte(token(handler.ScopeAPIRead)))
		terminalRecord, err := handler.NewManagedAccessTokenRecord("fleet-external-removal-terminal-verifier:work-staging", []string{handler.ScopeFleetExternalRemovalTerminalVerify}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		terminalCredential, err := registerCredential(terminalRecord)
		if err != nil {
			t.Fatal(err)
		}
		terminalPath := write("terminal-token", []byte(terminalCredential))
		inspectorRecord, err := handler.NewManagedAccessTokenRecord("fleet-external-removal-inspector:work-staging", []string{handler.ScopeFleetExternalRemovalInspect}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		inspectorCredential, err := registerCredential(inspectorRecord)
		if err != nil {
			t.Fatal(err)
		}
		inspectorPath := write("inspector-token", []byte(inspectorCredential))
		fixtureScript := `import sys; sys.path.insert(0,sys.argv[1]); from test_external_removal_plan_production import serve_local_norn_qualification; serve_local_norn_qualification(operation_id=sys.argv[2],norn_origin=sys.argv[3],ca_file=sys.argv[4],ca_sha=sys.argv[5],read_token=sys.argv[6],verifier_token=sys.argv[7],terminal_token=sys.argv[8],inspector_token=sys.argv[9],ready_file=sys.argv[10],inspector_id=sys.argv[11])`
		fixtureCmd := exec.Command(python, "-c", fixtureScript, scripts, fixtureOp.ID, tlsServer.URL, configValue["nornCAFile"].(string), configValue["nornCASHA256"].(string), readPath, configValue["nornVerifierTokenFile"].(string), terminalPath, inspectorPath, readyPath, inspectorRecord.JTI)
		var fixtureOutput bytes.Buffer
		fixtureCmd.Stdout = &fixtureOutput
		fixtureCmd.Stderr = &fixtureOutput
		if err = fixtureCmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = fixtureCmd.Process.Signal(syscall.SIGTERM); _ = fixtureCmd.Wait() }()
		var fixtureOrigin []byte
		fixtureTimeout := 10 * time.Second
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_REAL_TOFU_AUTHORITY") == "1" {
			fixtureTimeout = 60 * time.Second
		}
		for deadline := time.Now().Add(fixtureTimeout); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			fixtureOrigin, err = os.ReadFile(readyPath)
			if err == nil {
				break
			}
		}
		if len(fixtureOrigin) == 0 {
			t.Fatalf("local verifier did not become ready: %s", fixtureOutput.String())
		}
		configValue["brokerOrigin"] = string(fixtureOrigin)
		configValue["brokerPrepareTokenFile"] = write("fixture-broker-token", []byte("fixture-broker"))
		configRaw, err = json.Marshal(configValue)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(configPath, configRaw, 0600); err != nil {
			t.Fatal(err)
		}
		inputs := run()
		if inputs["claimed"] != float64(1) || inputs["brokerReturned"] != float64(1) || inputs["refreshInputsReported"] != float64(1) {
			t.Fatalf("refresh input stage: %+v", inputs)
		}
		inputView := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
		if inputView.Code != http.StatusOK || !strings.Contains(inputView.Body.String(), `"code":"refresh_inputs_reported"`) {
			t.Fatalf("refresh input report: %d %s", inputView.Code, inputView.Body)
		}
		if queued := call(http.MethodPost, fixtureStage, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated {
			t.Fatalf("fixture plan queue: %d %s", queued.Code, queued.Body)
		}
		qualified := run()
		if qualified["claimed"] != float64(1) || qualified["brokerReturned"] != float64(1) {
			t.Fatalf("validated fixture stage: %+v", qualified)
		}
		fixtureView := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
		if fixtureView.Code != http.StatusOK || !strings.Contains(fixtureView.Body.String(), `"status":"evidence_recorded"`) || !strings.Contains(fixtureView.Body.String(), "610327215") {
			t.Fatalf("validated fixture plan: %d %s", fixtureView.Code, fixtureView.Body)
		}
		for _, stage := range []string{"reserve", "approval-request"} {
			path := "/api/v1/fleet/lifecycle/operations/" + fixtureOp.ID + "/external-removal-stages/" + stage
			if queued := call(http.MethodPost, path, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated {
				t.Fatalf("%s queue: %d %s", stage, queued.Code, queued.Body)
			}
			result := run()
			if result["claimed"] != float64(1) || result["brokerReturned"] != float64(1) {
				t.Fatalf("%s verifier stage: %+v", stage, result)
			}
			fixtureView = call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
			var projected struct {
				StageRequests []struct {
					Request struct {
						Stage string `json:"stage"`
					} `json:"request"`
					Status string `json:"status"`
				} `json:"stageRequests"`
			}
			if fixtureView.Code != http.StatusOK || json.Unmarshal(fixtureView.Body.Bytes(), &projected) != nil {
				t.Fatalf("%s view: %d %s", stage, fixtureView.Code, fixtureView.Body)
			}
			found := false
			for _, item := range projected.StageRequests {
				if item.Request.Stage == stage && item.Status == "evidence_recorded" {
					found = true
				}
			}
			if !found {
				t.Fatalf("%s evidence missing: %s", stage, fixtureView.Body)
			}
		}
		if !strings.Contains(fixtureView.Body.String(), `"approvalRequest"`) || !strings.Contains(fixtureView.Body.String(), `"reservationObservation":{"status":"held"`) {
			t.Fatalf("fixture approval preparation: %s", fixtureView.Body)
		}
		configValue["brokerAdmissionTokenFile"] = write("fixture-admission-token", []byte("fixture-admit"))
		configRaw, err = json.Marshal(configValue)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(configPath, configRaw, 0600); err != nil {
			t.Fatal(err)
		}
		admitStage := "/api/v1/fleet/lifecycle/operations/" + fixtureOp.ID + "/external-removal-stages/admit"
		if queued := call(http.MethodPost, admitStage, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated {
			t.Fatalf("fixture admission queue: %d %s", queued.Code, queued.Body)
		}
		deferred := run()
		if deferred["admissionDeferred"] != float64(1) || deferred["waitRecorded"] != float64(1) || deferred["claimed"] != float64(0) {
			t.Fatalf("fixture admission wait: %+v", deferred)
		}
		fixtureView = call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
		if fixtureView.Code != http.StatusOK || !strings.Contains(fixtureView.Body.String(), `"code":"implementation_unavailable"`) || !strings.Contains(fixtureView.Body.String(), `"waitObservation"`) {
			t.Fatalf("fixture admission wait observation: %d %s", fixtureView.Code, fixtureView.Body)
		}
		admitted := run()
		if admitted["claimed"] != float64(1) || admitted["brokerReturned"] != float64(1) {
			t.Fatalf("fixture admission stage: %+v", admitted)
		}
		fixtureView = call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
		if fixtureView.Code != http.StatusOK || !strings.Contains(fixtureView.Body.String(), `"admissionObservation"`) || !strings.Contains(fixtureView.Body.String(), `"backendFenceHeldAtObservation":true`) {
			t.Fatalf("fixture admission observation: %d %s", fixtureView.Code, fixtureView.Body)
		}
		fixtureAction := func(action string) map[string]interface{} {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			req, reqErr := http.NewRequestWithContext(ctx, http.MethodPost, string(fixtureOrigin)+"/fixture-synthetic-"+action, strings.NewReader(""))
			if reqErr != nil {
				t.Fatal(reqErr)
			}
			req.Header.Set("Authorization", "Bearer fixture-execute")
			resp, reqErr := http.DefaultClient.Do(req)
			if reqErr != nil {
				t.Fatalf("synthetic execution request: %v", reqErr)
			}
			defer resp.Body.Close()
			var result map[string]interface{}
			decodeErr := json.NewDecoder(resp.Body).Decode(&result)
			if resp.StatusCode != http.StatusOK || decodeErr != nil {
				t.Fatalf("synthetic %s status: %d result=%+v error=%v", action, resp.StatusCode, result, decodeErr)
			}
			return result
		}
		interruptionPath := "/api/v1/fleet/lifecycle/operations/" + fixtureOp.ID + "/external-removal-interruption-inspection"
		interruptionAttempt := uuid.NewString()
		if queued := call(http.MethodPost, interruptionPath, interruptionAttempt, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": ""}); queued.Code != http.StatusCreated {
			t.Fatalf("interruption request: %d %s", queued.Code, queued.Body)
		}
		if denied := call(http.MethodGet, "/api/v1/fleet/external-removal/interruption-inspection-queue", "", token(handler.ScopeAdmin), nil); denied.Code != http.StatusForbidden {
			t.Fatalf("interruption queue denied: %d", denied.Code)
		}
		if result := fixtureAction("interruption"); result["observationRecorded"] != float64(1) || result["authorizesRelease"] != false {
			t.Fatalf("interruption observation: %+v", result)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"interruptionObservation"`) || !strings.Contains(view.Body.String(), `"nextAction":"inspect_unconfirmed_start"`) || !strings.Contains(view.Body.String(), `"authorizesRetry":false`) {
			t.Fatalf("interruption view: %d %s", view.Code, view.Body)
		}
		if mode := os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_CHANGED_STATE"); mode == "1" || mode == "version" {
			t.Run("changed_state_without_start", func(t *testing.T) {
				changed := fixtureAction("change-observed-state")
				if changed["stateFixtureChanged"] != true || changed["journalNotStarted"] != true || changed["backendFenceHeld"] != true || changed["authorizesApply"] != false {
					t.Fatalf("fixture state change differs: %+v", changed)
				}
				replacement := uuid.NewString()
				if queued := call(http.MethodPost, interruptionPath, replacement, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": interruptionAttempt}); queued.Code != http.StatusCreated {
					t.Fatalf("interruption replacement: %d %s", queued.Code, queued.Body)
				}
				if result := fixtureAction("interruption"); result["observationRecorded"] != float64(1) || result["authorizesRelease"] != false {
					t.Fatalf("changed state inspection: %+v", result)
				}
				view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
				relation := "different_state"
				if mode == "version" {
					relation = "same_bytes_different_version"
				}
				if view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"authorityStartObserved":false`) || !strings.Contains(view.Body.String(), `"journalStartObserved":false`) || !strings.Contains(view.Body.String(), `"stateRelation":"`+relation+`"`) || !strings.Contains(view.Body.String(), `"nextAction":"investigate_current_state"`) || !strings.Contains(view.Body.String(), `"code":"inspection_attention"`) || !strings.Contains(view.Body.String(), `"targetFenceHeld":true`) || !strings.Contains(view.Body.String(), `"backendFenceHeld":true`) || !strings.Contains(view.Body.String(), `"authorizesRetry":false`) {
					t.Fatalf("changed state or fence view: %d %s", view.Code, view.Body)
				}
			})
			return
		}
		executionPath := "/api/v1/fleet/lifecycle/operations/" + fixtureOp.ID + "/external-removal-execution-request"
		dispatchPath := "/api/v1/fleet/lifecycle/operations/" + fixtureOp.ID + "/external-removal-execution-dispatch"
		if denied := call(http.MethodPost, executionPath, "", token(handler.ScopeAPIRead), nil); denied.Code != http.StatusForbidden {
			t.Fatalf("execution operator scope: %d", denied.Code)
		}
		if requested := call(http.MethodPost, executionPath, "", token(handler.ScopePlatformOperate), nil); requested.Code != http.StatusCreated || !strings.Contains(requested.Body.String(), `"authorizesApply":false`) {
			t.Fatalf("execution request: %d %s", requested.Code, requested.Body)
		}
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_WITHDRAWAL") == "1" {
			if captured := fixtureAction("capture-execution-queue"); captured["captured"] != true || captured["authorizesApply"] != false {
				t.Fatalf("capture queued request: %+v", captured)
			}
			path := executionPath + "/withdraw"
			if r := call(http.MethodPost, path, "", token(handler.ScopePlatformOperate), nil); r.Code != http.StatusCreated || !strings.Contains(r.Body.String(), `"releasesFence":false`) {
				t.Fatalf("withdrawal: %d %s", r.Code, r.Body)
			}
			if r := call(http.MethodPost, path, "", token(handler.ScopePlatformOperate), nil); r.Code != http.StatusOK {
				t.Fatalf("withdrawal replay: %d %s", r.Code, r.Body)
			}
			if r := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"externalRemovalExecutionWithdrawal"`) || !strings.Contains(r.Body.String(), `"admissionObservation"`) {
				t.Fatalf("withdrawal view: %d %s", r.Code, r.Body)
			}
			if r := call(http.MethodGet, "/api/v1/fleet/external-removal/execution-queue", "", verifierToken, nil); r.Code != http.StatusOK || strings.Contains(r.Body.String(), fixtureOp.ID) {
				t.Fatalf("withdrawn queue: %d %s", r.Code, r.Body)
			}
			if r := call(http.MethodPost, dispatchPath, "", verifierToken, nil); r.Code != http.StatusConflict {
				t.Fatalf("withdrawn dispatch: %d %s", r.Code, r.Body)
			}
			if stale := fixtureAction("stale-controller"); stale["notReady"] != float64(1) || stale["preflightUnconfirmed"] != float64(1) || stale["effectReturned"] != float64(0) || stale["authorizesApply"] != false || stale["journalNotStarted"] != true || stale["backendFenceHeld"] != true || stale["noEffect"] != true {
				t.Fatalf("stale queue after withdrawal: %+v", stale)
			}
			recheckAttempt := uuid.NewString()
			if r := call(http.MethodPost, interruptionPath, recheckAttempt, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": interruptionAttempt}); r.Code != http.StatusCreated {
				t.Fatalf("post-withdrawal inspection: %d %s", r.Code, r.Body)
			}
			if result := fixtureAction("interruption"); result["observationRecorded"] != float64(1) {
				t.Fatalf("post-withdrawal inspection result: %+v", result)
			}
			if r := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"backendFenceHeld":true`) || !strings.Contains(r.Body.String(), `"targetFenceHeld":true`) || !strings.Contains(r.Body.String(), `"authorizesRetry":false`) {
				t.Fatalf("post-withdrawal fences: %d %s", r.Code, r.Body)
			}
			return
		}
		if denied := call(http.MethodPost, dispatchPath, "", token(handler.ScopePlatformOperate), nil); denied.Code != http.StatusForbidden {
			t.Fatalf("execution verifier scope: %d", denied.Code)
		}
		if denied := call(http.MethodPost, executionPath+"/preflight", "", token(handler.ScopeAdmin), map[string]string{"code": "containment_unavailable"}); denied.Code != http.StatusForbidden {
			t.Fatalf("execution preflight verifier scope: %d", denied.Code)
		}
		if queue := call(http.MethodGet, "/api/v1/fleet/external-removal/execution-queue", "", verifierToken, nil); queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), fixtureOp.ID) {
			t.Fatalf("execution queue: %d %s", queue.Code, queue.Body)
		}
		if waiting := fixtureAction("controller-unavailable"); waiting["preflightRecorded"] != float64(1) || waiting["effectReturned"] != float64(0) {
			t.Fatalf("synthetic containment wait: %+v", waiting)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"externalRemovalExecutionPreflight"`) || !strings.Contains(view.Body.String(), `"code":"containment_unavailable"`) {
			t.Fatalf("execution wait observation: %d %s", view.Code, view.Body)
		}
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_LOST_DISPATCH") == "1" {
			t.Run("external_removal_lost_dispatch", func(t *testing.T) {
				lost := fixtureAction("controller-lost-dispatch")
				if lost["dispatchUnconfirmed"] != float64(1) || lost["effectReturned"] != float64(0) || lost["journalNotStarted"] != true || lost["backendFenceHeld"] != true || lost["noEffect"] != true || lost["authorizesApply"] != false {
					t.Fatalf("lost dispatch response: %+v", lost)
				}
				if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"externalRemovalExecutionDispatch"`) || !strings.Contains(view.Body.String(), `"deliveryConfirmed":false`) {
					t.Fatalf("lost dispatch authority evidence: %d %s", view.Code, view.Body)
				}
				if queue := call(http.MethodGet, "/api/v1/fleet/external-removal/execution-queue", "", verifierToken, nil); queue.Code != http.StatusOK || strings.Contains(queue.Body.String(), fixtureOp.ID) {
					t.Fatalf("lost dispatch remained queued: %d %s", queue.Code, queue.Body)
				}
				if again := fixtureAction("controller"); again["dispatchUnconfirmed"] != float64(0) || again["effectReturned"] != float64(0) || again["executorUnconfirmed"] != float64(0) {
					t.Fatalf("lost dispatch was retried: %+v", again)
				}
			})
			return
		}
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_LOST_EXECUTOR") == "1" {
			t.Run("external_removal_lost_executor_response", func(t *testing.T) {
				lost := fixtureAction("controller-lost-executor")
				if lost["executorUnconfirmed"] != float64(1) || lost["effectReturned"] != float64(0) || lost["journalStarted"] != true || lost["journalCompleted"] != false || lost["backendFenceHeld"] != true || lost["effectCount"] != float64(1) || lost["authorizesApply"] != false {
					t.Fatalf("lost executor response: %+v", lost)
				}
				if again := fixtureAction("controller"); again["executorUnconfirmed"] != float64(0) || again["effectReturned"] != float64(0) {
					t.Fatalf("controller retried uncertain effect: %+v", again)
				}
				if replay := fixtureAction("execute"); replay["status"] != "replay_blocked" || replay["effects"] != float64(1) {
					t.Fatalf("executor repeated uncertain effect: %+v", replay)
				}
				replacement := uuid.NewString()
				if queued := call(http.MethodPost, interruptionPath, replacement, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": interruptionAttempt}); queued.Code != http.StatusCreated {
					t.Fatalf("interruption replacement: %d %s", queued.Code, queued.Body)
				}
				if observation := fixtureAction("interruption"); observation["observationRecorded"] != float64(1) {
					t.Fatalf("interruption observation: %+v", observation)
				}
				if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"authorityStartObserved":true`) || !strings.Contains(view.Body.String(), `"journalStartObserved":true`) || !strings.Contains(view.Body.String(), `"nextAction":"inspect_interrupted_effect"`) || !strings.Contains(view.Body.String(), `"backendFenceHeld":true`) || !strings.Contains(view.Body.String(), `"targetFenceHeld":true`) || !strings.Contains(view.Body.String(), `"authorizesRetry":false`) {
					t.Fatalf("uncertain effect evidence: %d %s", view.Code, view.Body)
				}
			})
			return
		}
		effect := fixtureAction("controller")
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_REAL_TOFU_AUTHORITY") == "1" && os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_REAL_TOFU_FAULT") == "lost-apply-response" {
			t.Run("real_local_external_removal_lost_apply_response", func(t *testing.T) {
				if effect["effectReturned"] != float64(0) || effect["executorUnconfirmed"] != float64(1) || effect["authorizesApply"] != false {
					t.Fatalf("lost apply response did not remain uncertain: %+v", effect)
				}
				if evidence := fixtureAction("verify-local-effect"); evidence["stateChanged"] != true || evidence["journalStarted"] != true || evidence["backendFenceHeld"] != true || evidence["applyMarkerRetained"] != true {
					t.Fatalf("local effect or journal evidence differs: %+v", evidence)
				}
				if again := fixtureAction("controller"); again["effectReturned"] != float64(0) || again["executorUnconfirmed"] != float64(0) {
					t.Fatalf("controller resent uncertain effect: %+v", again)
				}
				if replay := fixtureAction("execute"); replay["status"] != "replay_blocked" || replay["effects"] != float64(1) {
					t.Fatalf("executor repeated an uncertain effect: %+v", replay)
				}
				replacement := uuid.NewString()
				if queued := call(http.MethodPost, interruptionPath, replacement, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": interruptionAttempt}); queued.Code != http.StatusCreated {
					t.Fatalf("interruption replacement: %d %s", queued.Code, queued.Body)
				}
				if result := fixtureAction("interruption"); result["observationRecorded"] != float64(1) {
					t.Fatalf("interruption observation: %+v", result)
				}
				view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
				if view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"outcome_unknown"`) || !strings.Contains(view.Body.String(), `"authorityStartObserved":true`) || !strings.Contains(view.Body.String(), `"journalStartObserved":true`) || !strings.Contains(view.Body.String(), `"stateRelation":"different_state"`) || !strings.Contains(view.Body.String(), `"nextAction":"inspect_interrupted_effect"`) || !strings.Contains(view.Body.String(), `"backendFenceHeld":true`) || !strings.Contains(view.Body.String(), `"targetFenceHeld":true`) || !strings.Contains(view.Body.String(), `"authorizesRetry":false`) {
					t.Fatalf("uncertain effect or held fence view: %d %s", view.Code, view.Body)
				}
			})
			return
		}
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_REAL_TOFU_AUTHORITY") == "1" && os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_REAL_TOFU_FAULT") == "lost-start" {
			t.Run("real_local_external_removal_lost_start", func(t *testing.T) {
				if effect["effectReturned"] != float64(0) || effect["executorUnconfirmed"] != float64(1) || effect["authorizesApply"] != false {
					t.Fatalf("lost start did not stop execution: %+v", effect)
				}
				if evidence := fixtureAction("verify-no-effect"); evidence["stateUnchanged"] != true || evidence["journalNotStarted"] != true || evidence["backendFenceHeld"] != true || evidence["applyMarkerAbsent"] != true {
					t.Fatalf("local state or journal changed: %+v", evidence)
				}
				if again := fixtureAction("controller"); again["effectReturned"] != float64(0) || again["executorUnconfirmed"] != float64(0) {
					t.Fatalf("controller resent uncertain start: %+v", again)
				}
				replacement := uuid.NewString()
				if queued := call(http.MethodPost, interruptionPath, replacement, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": interruptionAttempt}); queued.Code != http.StatusCreated {
					t.Fatalf("interruption replacement: %d %s", queued.Code, queued.Body)
				}
				if result := fixtureAction("interruption"); result["observationRecorded"] != float64(1) {
					t.Fatalf("interruption observation: %+v", result)
				}
				view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
				if view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"outcome_unknown"`) || !strings.Contains(view.Body.String(), `"authorityStartObserved":true`) || !strings.Contains(view.Body.String(), `"journalStartObserved":false`) || !strings.Contains(view.Body.String(), `"backendFenceHeld":true`) || !strings.Contains(view.Body.String(), `"targetFenceHeld":true`) || !strings.Contains(view.Body.String(), `"authorizesRetry":false`) {
					t.Fatalf("uncertain start or held fence view: %d %s", view.Code, view.Body)
				}
			})
			return
		}
		if effect["effectReturned"] != float64(1) || effect["authorizesApply"] != false {
			t.Fatalf("synthetic controller execution: %+v", effect)
		}
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_REAL_TOFU_AUTHORITY") == "1" {
			t.Run("real_local_external_removal_effect", func(t *testing.T) {
				view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
				if effect["effectReturned"] != float64(1) || view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"outcome_unknown"`) {
					t.Fatalf("local effect and authority start differ: %+v %d %s", effect, view.Code, view.Body)
				}
			})
		}
		if again := fixtureAction("controller"); again["effectReturned"] != float64(0) || again["dispatchUnconfirmed"] != float64(0) || again["executorUnconfirmed"] != float64(0) {
			t.Fatalf("controller resent dispatched operation: %+v", again)
		}
		if dispatched := call(http.MethodGet, dispatchPath, "", token(handler.ScopeAPIRead), nil); dispatched.Code != http.StatusOK || !strings.Contains(dispatched.Body.String(), `"deliveryConfirmed":false`) {
			t.Fatalf("execution dispatch: %d %s", dispatched.Code, dispatched.Body)
		}
		if replay := call(http.MethodPost, dispatchPath, "", verifierToken, nil); replay.Code != http.StatusConflict {
			t.Fatalf("dispatch replay: %d %s", replay.Code, replay.Body)
		}
		fixtureView = call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
		if fixtureView.Code != http.StatusOK || !strings.Contains(fixtureView.Body.String(), `"status":"outcome_unknown"`) || !strings.Contains(fixtureView.Body.String(), `"code":"effect_outcome_unconfirmed"`) || !strings.Contains(fixtureView.Body.String(), `"approvalObservation"`) {
			t.Fatalf("synthetic start observation: %d %s", fixtureView.Code, fixtureView.Body)
		}
		replacementAttempt := uuid.NewString()
		if queued := call(http.MethodPost, interruptionPath, replacementAttempt, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": interruptionAttempt}); queued.Code != http.StatusCreated {
			t.Fatalf("interruption replacement: %d %s", queued.Code, queued.Body)
		}
		if result := fixtureAction("interruption"); result["observationRecorded"] != float64(1) {
			t.Fatalf("interruption after start: %+v", result)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"nextAction":"inspect_interrupted_effect"`) || !strings.Contains(view.Body.String(), `"journalStartObserved":true`) {
			t.Fatalf("interruption started view: %d %s", view.Code, view.Body)
		}
		blocked := fixtureAction("execute")
		if blocked["status"] != "replay_blocked" || blocked["effects"] != float64(1) {
			t.Fatalf("synthetic replay: %+v", blocked)
		}
		complete := fixtureAction("complete")
		if complete["status"] != "terminal_observed_backend_fence_held" || complete["nornFenceReleasePerformed"] != false || complete["protectedDestroyPerformed"] != false {
			t.Fatalf("synthetic terminal: %+v", complete)
		}
		t.Run("locked_terminal_authority_read", func(t *testing.T) {
			if complete["lockedAuthorityReadObserved"] != true {
				t.Fatalf("locked authority read was not observed: %+v", complete)
			}
		})
		t.Run("handoff_lost_commit_readback", func(t *testing.T) {
			if complete["handoffLostCommitReadbackObserved"] != true {
				t.Fatalf("handoff commit readback was not observed: %+v", complete)
			}
		})
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_REAL_TOFU_AUTHORITY") == "1" && (complete["negativeSurvivorRejected"] != true || complete["negativeCheckRejected"] != true || complete["missingContractRejected"] != true || complete["contractDisclosureRetained"] != true) {
			t.Fatalf("changed survivor, failed check or missing contract was not rejected before terminal completion: %+v", complete)
		}
		fixtureView = call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
		var observed struct {
			EffectStart             struct{ Status string }
			TerminalObservation     struct{ RecordedAt time.Time }
			BackendObservation      struct{ BackendFenceHeldAtObservation bool }
			InterruptionObservation struct {
				RecordedAt time.Time
				Evidence   struct {
					ObservedAt                time.Time
					AuthorityTerminalObserved *bool
				}
			}
			Progress struct {
				Code, Message                  string
				AuthorizesApply, ReleasesFence bool
			}
		}
		if fixtureView.Code != http.StatusOK || json.Unmarshal(fixtureView.Body.Bytes(), &observed) != nil ||
			observed.EffectStart.Status != "poststate_verified" || observed.TerminalObservation.RecordedAt.IsZero() ||
			!observed.BackendObservation.BackendFenceHeldAtObservation || observed.Progress.AuthorizesApply || observed.Progress.ReleasesFence {
			t.Fatalf("missing verified terminal evidence or unexpected authority: %d", fixtureView.Code)
		}
		// The fixture inspects before completing. A receipt within the five-second
		// clock skew must not hide the inspector's earlier warning.
		inspection := observed.InterruptionObservation
		cutoff := observed.TerminalObservation.RecordedAt.Add(-5 * time.Second)
		if inspection.RecordedAt.IsZero() || inspection.Evidence.ObservedAt.IsZero() ||
			inspection.Evidence.AuthorityTerminalObserved == nil || *inspection.Evidence.AuthorityTerminalObserved {
			t.Fatal("missing pre-completion inspection")
		}
		if inspection.RecordedAt.Before(cutoff) && inspection.Evidence.ObservedAt.Before(cutoff) {
			if observed.Progress.Code != "poststate_verified" {
				t.Fatal("older inspection displaced terminal progress")
			}
		} else if observed.Progress.Code != "inspection_attention" || !strings.Contains(observed.Progress.Message, "no terminal receipt") {
			t.Fatal("ambiguous ordering hid the pre-completion inspection")
		}
		if os.Getenv("NORN_TEST_EXTERNAL_REMOVAL_REAL_TOFU_AUTHORITY") == "1" && (!strings.Contains(fixtureView.Body.String(), `"contractReport":{"status":"reported_passed"`) || !strings.Contains(fixtureView.Body.String(), `"instanceCount":1`)) {
			t.Fatalf("signed contract report missing: %d %s", fixtureView.Code, fixtureView.Body)
		}
		if again := fixtureAction("complete"); again["status"] != "terminal_observed_backend_fence_held" || again["handoffLostCommitReadbackObserved"] != true {
			t.Fatalf("synthetic terminal recovery: %+v", again)
		}
		inspectionAttempt := uuid.NewString()
		inspectionPath := "/api/v1/fleet/lifecycle/operations/" + fixtureOp.ID + "/external-removal-inspection"
		if queued := call(http.MethodPost, inspectionPath, inspectionAttempt, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": ""}); queued.Code != http.StatusCreated {
			t.Fatalf("inspection request: %d %s", queued.Code, queued.Body)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"inspection"`) || !strings.Contains(view.Body.String(), `"status":"queued"`) {
			t.Fatalf("inspection queue view: %d %s", view.Code, view.Body)
		}
		preflight := fixtureAction("preflight")
		if preflight["authorizesRelease"] != false || preflight["claimed"] != float64(1) || preflight["observationRecorded"] != float64(1) || preflight["handoffObservationReadback"] != true {
			t.Fatalf("synthetic release preflight: %+v", preflight)
		}
		t.Run("handoff_observation_lost_reply_readback", func(t *testing.T) {
			if preflight["handoffObservationReadback"] != true {
				t.Fatalf("handoff observation not reopened: %+v", preflight)
			}
		})
		fixtureView = call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+fixtureOp.ID, "", token(handler.ScopeAPIRead), nil)
		if fixtureView.Code != http.StatusOK || !strings.Contains(fixtureView.Body.String(), `"releasePreflightObservation"`) || !strings.Contains(fixtureView.Body.String(), `"visibleWritableKeyCount":0`) || !strings.Contains(fixtureView.Body.String(), `"authorizesRelease":false`) || !strings.Contains(fixtureView.Body.String(), `"status":"observed"`) {
			t.Fatalf("synthetic preflight view: %d %s", fixtureView.Code, fixtureView.Body)
		}
		var handoffView struct {
			HandoffObservation *struct {
				InspectionAttemptID           string `json:"inspectionAttemptId"`
				HandoffAttemptID              string `json:"handoffAttemptId"`
				WriterGeneration              int64  `json:"writerGeneration"`
				BackendFenceHeldAtObservation bool   `json:"backendFenceHeldAtObservation"`
				AuthorizesRelease             bool   `json:"authorizesRelease"`
				AuthorizesApply               bool   `json:"authorizesApply"`
			} `json:"handoffObservation"`
		}
		if err := json.Unmarshal(fixtureView.Body.Bytes(), &handoffView); err != nil || handoffView.HandoffObservation == nil ||
			handoffView.HandoffObservation.InspectionAttemptID != inspectionAttempt || uuid.Validate(handoffView.HandoffObservation.HandoffAttemptID) != nil ||
			handoffView.HandoffObservation.WriterGeneration != 1 || !handoffView.HandoffObservation.BackendFenceHeldAtObservation ||
			handoffView.HandoffObservation.AuthorizesRelease || handoffView.HandoffObservation.AuthorizesApply {
			t.Fatalf("synthetic handoff operation view: %+v %v", handoffView, err)
		}
		credentialCreated := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "fixture-expired-credential", token(handler.ScopePlatformOperate), recoveryBody)
		var credentialOp struct {
			ID string `json:"id"`
		}
		if credentialCreated.Code != http.StatusCreated || json.Unmarshal(credentialCreated.Body.Bytes(), &credentialOp) != nil {
			t.Fatalf("credential operation: %d %s", credentialCreated.Code, credentialCreated.Body)
		}
		credentialStage := "/api/v1/fleet/lifecycle/operations/" + credentialOp.ID + "/external-removal-stages/plan"
		if queued := call(http.MethodPost, credentialStage, "", token(handler.ScopePlatformOperate), nil); queued.Code != http.StatusCreated {
			t.Fatalf("credential stage: %d %s", queued.Code, queued.Body)
		}
		configValue["brokerPrepareTokenFile"] = write("invalid-broker-token", []byte("expired-or-revoked"))
		configRaw, err = json.Marshal(configValue)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(configPath, configRaw, 0600); err != nil {
			t.Fatal(err)
		}
		rejected := run()
		if rejected["claimed"] != float64(0) || rejected["planDeferred"] != float64(1) || rejected["waitRecorded"] != float64(1) {
			t.Fatalf("rejected broker credential: %+v", rejected)
		}
		if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+credentialOp.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"queued"`) || !strings.Contains(view.Body.String(), `"code":"broker_auth_rejected"`) {
			t.Fatalf("credential rejection view: %d %s", view.Code, view.Body)
		}
		configValue["brokerPrepareTokenFile"] = write("restored-broker-token", []byte("fixture-broker"))
		configRaw, err = json.Marshal(configValue)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(configPath, configRaw, 0600); err != nil {
			t.Fatal(err)
		}
		if afterCredentialRepair := run(); afterCredentialRepair["claimed"] != float64(0) {
			t.Fatalf("credential repair unexpectedly claimed without inputs: %+v", afterCredentialRepair)
		}
		if idle := run(); idle["claimed"] != float64(0) {
			t.Fatalf("fixture stage replay: %+v", idle)
		}
	})
	if reviewView := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); reviewView.Code != http.StatusOK || !strings.Contains(reviewView.Body.String(), `"planReview"`) || !strings.Contains(reviewView.Body.String(), `"name":"password","sensitive":true`) || !strings.Contains(reviewView.Body.String(), `"status":"evidence_recorded"`) {
		t.Fatalf("public plan review: %d %s", reviewView.Code, reviewView.Body)
	}
	if replay := call(http.MethodPost, planPath, "", verifierToken, planBody); replay.Code != http.StatusConflict {
		t.Fatalf("plan replay: %d", replay.Code)
	}
	if readback := call(http.MethodGet, planPath, "", verifierToken, nil); readback.Code != http.StatusOK || !strings.Contains(readback.Body.String(), `"phase":"planned"`) || !strings.Contains(readback.Body.String(), `"address":"digitalocean_droplet.example"`) {
		t.Fatalf("plan readback: %d %s", readback.Code, readback.Body)
	}
	reservationWritePath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-reservation"
	if denied := call(http.MethodPost, reservationWritePath, "", token(handler.ScopeAdmin), map[string]interface{}{}); denied.Code != http.StatusForbidden {
		t.Fatalf("admin reservation: %d", denied.Code)
	}
	if invalid := call(http.MethodPost, reservationWritePath, "", verifierToken, map[string]interface{}{"force": true}); invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid reservation: %d", invalid.Code)
	}
	reservationResponse := call(http.MethodPost, reservationWritePath, "", verifierToken, map[string]interface{}{})
	var reservationEnvelope struct {
		Reservation     etcdstore.LifecycleReservation `json:"reservation"`
		AuthorizesApply bool                           `json:"authorizesApply"`
	}
	if reservationResponse.Code != http.StatusCreated || json.Unmarshal(reservationResponse.Body.Bytes(), &reservationEnvelope) != nil || reservationEnvelope.AuthorizesApply {
		t.Fatalf("reservation: %d %s", reservationResponse.Code, reservationResponse.Body)
	}
	reservation := reservationEnvelope.Reservation
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"reservationObservation":{"status":"held"`) {
		t.Fatalf("reservation lifecycle view: %d %s", view.Code, view.Body)
	}
	if replay := call(http.MethodPost, reservationWritePath, "", verifierToken, map[string]interface{}{}); replay.Code != http.StatusConflict {
		t.Fatalf("reservation replay: %d", replay.Code)
	}
	if readback := call(http.MethodGet, reservationWritePath, "", verifierToken, nil); readback.Code != http.StatusOK || !strings.Contains(readback.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("reservation readback: %d %s", readback.Code, readback.Body)
	}
	reservationPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/reservation"
	if denied := call(http.MethodGet, reservationPath, "", token(handler.ScopeFleetOperate), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("reservation scope: %d", denied.Code)
	}
	read := call(http.MethodGet, reservationPath, "", token(handler.ScopeAPIRead), nil)
	var observed etcdstore.LifecycleReservation
	if read.Code != http.StatusOK || json.Unmarshal(read.Body.Bytes(), &observed) != nil || observed != reservation {
		t.Fatalf("reservation read: %d %s", read.Code, read.Body)
	}
	approvalPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-approval"
	requestPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-approval-request"
	requestBinding := etcdstore.ExternalRemovalReviewBinding{SchemaVersion: "norn.external-removal-admission/v1", OperationID: recovery.ID,
		AccountID: reservation.Account, Backend: strings.TrimPrefix(reservation.StateBackend, "s3://"), StateBackendURI: reservation.StateBackend,
		SourceCommit: reservation.SourceCommit, InvocationID: "fixture-invocation", HostID: "fixture-host", TargetID: reservation.TargetID,
		TargetFenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch, StateLineage: plan.State.Lineage,
		StateSerial: plan.State.Serial, StateVersion: 4, BackendVersionID: plan.State.BackendVersion, StateSHA256: plan.State.SnapshotSHA256,
		PlanBinarySHA256: plan.Digest, PlanJSONSHA256: strings.Repeat("2", 64), ReviewSHA256: plan.ResourceReviewSHA256,
		SourceOverlaySHA256: strings.Repeat("3", 64), ProviderScopeSHA256: strings.Repeat("4", 64), ProviderEvidenceSHA256: strings.Repeat("5", 64), SpacesWriterKeySHA256: strings.Repeat("6", 64), SourceManifestSHA256: strings.Repeat("7", 64)}
	if denied := call(http.MethodPost, requestPath, "", token(handler.ScopeAdmin), requestBinding); denied.Code != http.StatusForbidden {
		t.Fatalf("admin request: %d", denied.Code)
	}
	requestResponse := call(http.MethodPost, requestPath, "", verifierToken, requestBinding)
	var approvalRequest etcdstore.ExternalRemovalApprovalRequest
	if requestResponse.Code != http.StatusCreated || json.Unmarshal(requestResponse.Body.Bytes(), &approvalRequest) != nil || approvalRequest.AuthorizesApply {
		t.Fatalf("approval request: %d %s", requestResponse.Code, requestResponse.Body)
	}
	if requestView := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); requestView.Code != http.StatusOK || !strings.Contains(requestView.Body.String(), approvalRequest.ApprovalBindingSHA256) {
		t.Fatalf("approval request view: %d %s", requestView.Code, requestView.Body)
	}
	rawBinding, _ := json.Marshal(requestBinding)
	var bindingMap map[string]interface{}
	_ = json.Unmarshal(rawBinding, &bindingMap)
	bindingMap["approvalSHA256"] = strings.Repeat("e", 64)
	fullRaw, _ := json.Marshal(bindingMap)
	fullHash := sha256.Sum256(fullRaw)
	bindingSHA := hex.EncodeToString(fullHash[:])
	approvalBody := etcdstore.ExternalRemovalApprovalEvidence{Plan: plan, BindingSHA256: bindingSHA,
		ApprovalBindingSHA256: approvalRequest.ApprovalBindingSHA256, OwnerApprovalSHA256: strings.Repeat("e", 64),
		GitHubReviewSHA256: strings.Repeat("f", 64), GitHubRunID: 123, PreflightSHA256: strings.Repeat("d", 64),
		ExpiresAt: time.Now().UTC().Add(45 * time.Second)}
	if missing := call(http.MethodPost, approvalPath, "", verifierToken, approvalBody); missing.Code != http.StatusConflict {
		t.Fatalf("approval without admission: %d %s", missing.Code, missing.Body)
	}
	admissionPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-admission"
	now := time.Now().UTC().Truncate(time.Microsecond)
	admissionBody := etcdstore.ExternalRemovalAdmissionEvidence{BindingSHA256: bindingSHA, OwnerApprovalSHA256: approvalBody.OwnerApprovalSHA256,
		PreAdmissionEvidenceSHA256: strings.Repeat("6", 64), WriterGeneration: 1, WriterHolder: uuid.NewString(), JournalAdmittedAt: now.Add(-time.Second),
		JournalExpiresAt: now.Add(4 * time.Minute), ObservedAt: now, BackendFenceHeld: true}
	if denied := call(http.MethodPost, admissionPath, "", token(handler.ScopeAdmin), admissionBody); denied.Code != http.StatusForbidden {
		t.Fatalf("admin admission observation: %d", denied.Code)
	}
	if admitted := call(http.MethodPost, admissionPath, "", verifierToken, admissionBody); admitted.Code != http.StatusCreated {
		t.Fatalf("admission observation: %d %s", admitted.Code, admitted.Body)
	}
	if admissionView := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); admissionView.Code != http.StatusOK || !strings.Contains(admissionView.Body.String(), `"admissionObservation"`) || !strings.Contains(admissionView.Body.String(), `"backendFenceHeldAtObservation":true`) {
		t.Fatalf("admission lifecycle view: %d %s", admissionView.Code, admissionView.Body)
	}
	if denied := call(http.MethodPost, approvalPath, "", token(handler.ScopeAdmin), approvalBody); denied.Code != http.StatusForbidden {
		t.Fatalf("admin approval observation: %d", denied.Code)
	}
	if approved := call(http.MethodPost, approvalPath, "", verifierToken, approvalBody); approved.Code != http.StatusCreated || !strings.Contains(approved.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("approval observation: %d %s", approved.Code, approved.Body)
	}
	if approvalView := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); approvalView.Code != http.StatusOK || !strings.Contains(approvalView.Body.String(), `"approvalObservation"`) || !strings.Contains(approvalView.Body.String(), "https://github.com/antiartificial/norn-fleet/actions/runs/123") {
		t.Fatalf("approval lifecycle view: %d %s", approvalView.Code, approvalView.Body)
	}
	startPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-start"
	startBody := map[string]interface{}{"bindingSha256": bindingSHA, "preflightSha256": strings.Repeat("d", 64), "expiresAt": time.Now().UTC().Add(30 * time.Second).Format(time.RFC3339)}
	if denied := call(http.MethodPost, startPath, "", token(handler.ScopeAdmin), startBody); denied.Code != http.StatusForbidden {
		t.Fatalf("ordinary admin start: %d", denied.Code)
	}
	started := call(http.MethodPost, startPath, "", verifierToken, startBody)
	var start etcdstore.LifecycleEffectStart
	if started.Code != http.StatusCreated || json.Unmarshal(started.Body.Bytes(), &start) != nil || start.OperationID != recovery.ID || start.FenceGeneration != reservation.FenceGeneration {
		t.Fatalf("start: %d %s", started.Code, started.Body)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"outcome_unknown"`) || !strings.Contains(view.Body.String(), `"phase":"planned"`) {
		t.Fatalf("lifecycle start view: %d %s", view.Code, view.Body)
	}
	if replay := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "recovery", token(handler.ScopePlatformOperate), recoveryBody); replay.Code != http.StatusOK || !strings.Contains(replay.Body.String(), `"status":"outcome_unknown"`) {
		t.Fatalf("lifecycle replay start view: %d %s", replay.Code, replay.Body)
	}
	if replay := call(http.MethodPost, startPath, "", verifierToken, startBody); replay.Code != http.StatusConflict {
		t.Fatalf("start replay: %d %s", replay.Code, replay.Body)
	}
	if readback := call(http.MethodGet, startPath, "", verifierToken, nil); readback.Code != http.StatusOK || !strings.Contains(readback.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("start readback: %d %s", readback.Code, readback.Body)
	}
	interruptionAttempt := uuid.NewString()
	interruptionPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-interruption-inspection"
	if queued := call(http.MethodPost, interruptionPath, interruptionAttempt, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": ""}); queued.Code != http.StatusCreated {
		t.Fatalf("pre-terminal interruption request: %d %s", queued.Code, queued.Body)
	}
	// Exercise the old timestamp cutoff using real authority-recorded times.
	// The queued request remains claimable after the later terminal receipt.
	time.Sleep(6 * time.Second)
	terminalRecord, err := handler.NewManagedAccessTokenRecord("fleet-external-removal-terminal-verifier:work-staging", []string{handler.ScopeFleetExternalRemovalTerminalVerify}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	terminalToken, err := registerCredential(terminalRecord)
	if err != nil {
		t.Fatal(err)
	}
	terminalPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-terminal"
	markerFixtureRoot := ""
	markerPython, markerScripts, markerTofu := os.Getenv("NORN_TEST_STAGE_CONTROLLER_PYTHON"), os.Getenv("NORN_TEST_STAGE_CONTROLLER_SCRIPTS"), os.Getenv("NORN_TEST_MARKER_TOFU")
	markerPostStateSHA := strings.Repeat("e", 64)
	if markerTofu != "" {
		if markerPython == "" || markerScripts == "" || !filepath.IsAbs(markerTofu) {
			t.Fatal("marker qualification requires exact Python, scripts and OpenTofu paths")
		}
		markerFixtureRoot, err = filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		setup := exec.Command(markerPython, "testdata/qualify_marker_authority_planner.py", "setup", markerFixtureRoot, markerTofu, plan.State.Lineage)
		setup.Env = append(os.Environ(), "PYTHONPATH="+markerScripts)
		output, err := setup.CombinedOutput()
		if err != nil {
			t.Fatalf("marker fixture setup: %v %s", err, output)
		}
		markerPostStateSHA = strings.TrimSpace(string(output))
		if len(markerPostStateSHA) != 64 {
			t.Fatalf("invalid marker fixture state digest %q", markerPostStateSHA)
		}
	}
	terminalBody := etcdstore.ExternalRemovalTerminalEvidence{BindingSHA256: bindingSHA, PostLineage: plan.State.Lineage,
		PostSerial: 2, PostVersion: 4, PostBackendVersionID: "v2", PostStateSHA256: markerPostStateSHA,
		FirstProviderZeroSHA256: strings.Repeat("f", 64), SecondProviderZeroSHA256: strings.Repeat("1", 64), TerminalEvidenceSHA256: strings.Repeat("2", 64)}
	if denied := call(http.MethodPost, terminalPath, "", verifierToken, terminalBody); denied.Code != http.StatusForbidden {
		t.Fatalf("start verifier could issue terminal: %d", denied.Code)
	}
	if denied := call(http.MethodPost, startPath, "", terminalToken, startBody); denied.Code != http.StatusForbidden {
		t.Fatalf("terminal verifier could start: %d", denied.Code)
	}
	terminal := call(http.MethodPost, terminalPath, "", terminalToken, terminalBody)
	if terminal.Code != http.StatusCreated || !strings.Contains(terminal.Body.String(), `"protectedDestroyPerformed":false`) {
		t.Fatalf("terminal: %d %s", terminal.Code, terminal.Body)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"poststate_verified"`) || !strings.Contains(view.Body.String(), `"receiptReleasesFence":false`) {
		t.Fatalf("terminal lifecycle view: %d %s", view.Code, view.Body)
	} else {
		var result struct {
			TerminalObservation struct {
				PostVersion              int    `json:"postVersion"`
				FirstProviderZeroSHA256  string `json:"firstProviderZeroSha256"`
				SecondProviderZeroSHA256 string `json:"secondProviderZeroSha256"`
			} `json:"terminalObservation"`
		}
		if err := json.Unmarshal(view.Body.Bytes(), &result); err != nil ||
			result.TerminalObservation.PostVersion != terminalBody.PostVersion ||
			result.TerminalObservation.FirstProviderZeroSHA256 != terminalBody.FirstProviderZeroSHA256 ||
			result.TerminalObservation.SecondProviderZeroSHA256 != terminalBody.SecondProviderZeroSHA256 {
			t.Fatalf("terminal signed evidence projection differs: %v %+v", err, result.TerminalObservation)
		}
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"code":"inspection_attention"`) || !strings.Contains(view.Body.String(), "inspection is queued") {
		t.Fatalf("pre-terminal queued inspection hidden: %d %s", view.Code, view.Body)
	}
	interruptionInspector, err := handler.NewManagedAccessTokenRecord("fleet-external-removal-inspector:work-staging", []string{handler.ScopeFleetExternalRemovalInspect}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	interruptionToken, err := registerCredential(interruptionInspector)
	if err != nil {
		t.Fatal(err)
	}
	if claimed := call(http.MethodPost, interruptionPath+"/"+interruptionAttempt+"/claim", "", interruptionToken, nil); claimed.Code != http.StatusCreated {
		t.Fatalf("post-terminal interruption claim: %d %s", claimed.Code, claimed.Body)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"code":"inspection_attention"`) || !strings.Contains(view.Body.String(), "result is unconfirmed") {
		t.Fatalf("claimed interruption hidden: %d %s", view.Code, view.Body)
	}
	if replay := call(http.MethodPost, "/api/v1/fleet/lifecycle/requests", "recovery", token(handler.ScopePlatformOperate), recoveryBody); replay.Code != http.StatusOK || !strings.Contains(replay.Body.String(), `"code":"inspection_attention"`) || !strings.Contains(replay.Body.String(), "result is unconfirmed") {
		t.Fatalf("request replay hid claimed interruption: %d %s", replay.Code, replay.Body)
	}
	t.Run("cli_replay_shows_claimed_interruption", func(t *testing.T) {
		binary := os.Getenv("NORN_TEST_CLI_BIN")
		if binary == "" {
			t.Skip("set NORN_TEST_CLI_BIN to the locally built CLI")
		}
		server := httptest.NewServer(router)
		defer server.Close()
		cmd := exec.Command(binary, "--api", server.URL, "fleet", "request", operation.Ref,
			"--action", "reconcile_external_removal", "--source-commit", strings.Repeat("a", 40), "--idempotency-key", "recovery")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TOKEN=") && !strings.HasPrefix(item, "NORN_API_TOKEN=") && !strings.HasPrefix(item, "NORN_URL=") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		cmd.Env = append(cmd.Env, "NORN_TOKEN="+token(handler.ScopePlatformOperate))
		output, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(output), "result is unconfirmed") || !strings.Contains(string(output), recovery.ID) {
			t.Fatalf("CLI replay did not show claimed inspection: %v %s", err, output)
		}
	})
	if duplicate := call(http.MethodPost, terminalPath, "", terminalToken, terminalBody); duplicate.Code != http.StatusConflict {
		t.Fatalf("terminal replay: %d", duplicate.Code)
	}
	if readback := call(http.MethodGet, terminalPath, "", terminalToken, nil); readback.Code != http.StatusOK || !strings.Contains(readback.Body.String(), `"releasesFence":false`) {
		t.Fatalf("terminal readback: %d %s", readback.Code, readback.Body)
	}
	backendPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-backend"
	backendBody := etcdstore.ExternalRemovalBackendEvidence{BindingSHA256: terminalBody.BindingSHA256,
		TerminalEvidenceSHA256: terminalBody.TerminalEvidenceSHA256, WriterGeneration: 1,
		WriterHolder: admissionBody.WriterHolder, JournalCompletedAt: time.Now().UTC(), BackendFenceHeld: true}
	markerPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-marker-requests"
	markerID := uuid.NewString()
	if missing := call(http.MethodGet, markerPath+"/"+markerID, "", token(handler.ScopeAPIRead), nil); missing.Code != http.StatusNotFound {
		t.Fatalf("marker request before creation: %d %s", missing.Code, missing.Body)
	}
	if early := call(http.MethodPost, markerPath, markerID, token(handler.ScopePlatformOperate), nil); early.Code != http.StatusConflict {
		t.Fatalf("marker request without backend evidence: %d %s", early.Code, early.Body)
	}
	if denied := call(http.MethodPost, backendPath, "", verifierToken, backendBody); denied.Code != http.StatusForbidden {
		t.Fatalf("preflight verifier could report backend: %d", denied.Code)
	}
	if posted := call(http.MethodPost, backendPath, "", terminalToken, backendBody); posted.Code != http.StatusCreated || !strings.Contains(posted.Body.String(), `"releasesFence":false`) {
		t.Fatalf("backend observation: %d %s", posted.Code, posted.Body)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"backendFenceHeldAtObservation":true`) || !strings.Contains(view.Body.String(), `"writerGeneration":1`) {
		t.Fatalf("backend lifecycle view: %d %s", view.Code, view.Body)
	}
	if replay := call(http.MethodPost, backendPath, "", terminalToken, backendBody); replay.Code != http.StatusConflict {
		t.Fatalf("backend replay: %d %s", replay.Code, replay.Body)
	}
	if observed := call(http.MethodGet, backendPath, "", terminalToken, nil); observed.Code != http.StatusOK || !strings.Contains(observed.Body.String(), `"authorizesApply":false`) {
		t.Fatalf("backend readback: %d %s", observed.Code, observed.Body)
	}
	if denied := call(http.MethodPost, markerPath, markerID, token(handler.ScopeAPIRead), nil); denied.Code != http.StatusForbidden {
		t.Fatalf("read-only marker request: %d %s", denied.Code, denied.Body)
	}
	if created := call(http.MethodPost, markerPath, markerID, token(handler.ScopePlatformOperate), nil); created.Code != http.StatusCreated || !strings.Contains(created.Body.String(), markerID) || !strings.Contains(created.Body.String(), `"authorizesApply":false`) || !strings.Contains(created.Body.String(), `"releasesFence":false`) {
		t.Fatalf("marker request: %d %s", created.Code, created.Body)
	}
	if replay := call(http.MethodPost, markerPath, markerID, token(handler.ScopePlatformOperate), nil); replay.Code != http.StatusOK {
		t.Fatalf("marker request replay: %d %s", replay.Code, replay.Body)
	}
	if readback := call(http.MethodGet, markerPath+"/"+markerID, "", token(handler.ScopeAPIRead), nil); readback.Code != http.StatusOK || !strings.Contains(readback.Body.String(), markerID) || !strings.Contains(readback.Body.String(), `"releasesFence":false`) {
		t.Fatalf("marker request readback: %d %s", readback.Code, readback.Body)
	}
	markerReviewPath := markerPath + "/" + markerID + "/review"
	markerChallengePath := markerPath + "/" + markerID + "/approval-challenge"
	if early := call(http.MethodPost, markerChallengePath, "", token(handler.ScopePlatformOperate), nil); early.Code != http.StatusConflict {
		t.Fatalf("challenge without review: %d %s", early.Code, early.Body)
	}
	checkMarkerChallenge := func() {
		t.Helper()
		if missing := call(http.MethodGet, markerChallengePath, "", token(handler.ScopeAPIRead), nil); missing.Code != http.StatusNotFound {
			t.Fatalf("missing marker challenge: %d %s", missing.Code, missing.Body)
		}
		if denied := call(http.MethodPost, markerChallengePath, "", token(handler.ScopeAPIRead), nil); denied.Code != http.StatusForbidden {
			t.Fatalf("reader marker challenge: %d %s", denied.Code, denied.Body)
		}
		if invalid := call(http.MethodPost, markerChallengePath, "", token(handler.ScopePlatformOperate), map[string]string{}); invalid.Code != http.StatusBadRequest {
			t.Fatalf("challenge accepted body: %d %s", invalid.Code, invalid.Body)
		}
		if created := call(http.MethodPost, markerChallengePath, "", token(handler.ScopePlatformOperate), nil); created.Code != http.StatusCreated || !strings.Contains(created.Body.String(), `"approved":false`) || !strings.Contains(created.Body.String(), `"requiresFreshStateVerification":true`) || !strings.Contains(created.Body.String(), `"requiresFreshContainmentVerification":true`) || !strings.Contains(created.Body.String(), `"releasesFence":false`) {
			t.Fatalf("marker challenge: %d %s", created.Code, created.Body)
		}
		if replay := call(http.MethodPost, markerChallengePath, "", token(handler.ScopePlatformOperate), nil); replay.Code != http.StatusOK {
			t.Fatalf("marker challenge replay: %d %s", replay.Code, replay.Body)
		}
		if readback := call(http.MethodGet, markerChallengePath, "", token(handler.ScopeAPIRead), nil); readback.Code != http.StatusOK || !strings.Contains(readback.Body.String(), `"bindingSha256"`) || !strings.Contains(readback.Body.String(), `"authorizesApply":false`) {
			t.Fatalf("marker challenge readback: %d %s", readback.Code, readback.Body)
		}
		selectionPath := markerPath + "/" + markerID + "/review-selection"
		observationPath := markerPath + "/" + markerID + "/review-observation"
		selected := call(http.MethodPost, selectionPath, "", token(handler.ScopePlatformOperate), map[string]uint64{"reviewRunId": 123, "replacesReviewRunId": 0})
		if selected.Code != http.StatusCreated || !strings.Contains(selected.Body.String(), `"authorizesApply":false`) {
			t.Fatalf("marker selection: %d %s", selected.Code, selected.Body)
		}
		var selection etcdstore.ExternalRemovalMarkerReviewSelection
		if err := json.Unmarshal(selected.Body.Bytes(), &selection); err != nil {
			t.Fatal(err)
		}
		var challenge etcdstore.ExternalRemovalMarkerChallenge
		challengeRead := call(http.MethodGet, markerChallengePath, "", token(handler.ScopeAPIRead), nil)
		if err := json.Unmarshal(challengeRead.Body.Bytes(), &challenge); err != nil {
			t.Fatal(err)
		}
		reviewer, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-approval-review-verifier:work-staging", []string{handler.ScopeFleetLifecycleApprovalReviewVerify}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		reviewerToken, err := registerCredential(reviewer)
		if err != nil {
			t.Fatal(err)
		}
		queuePath := "/api/v1/fleet/external-removal/marker-approval-review-queue"
		if denied := call(http.MethodGet, queuePath, "", token(handler.ScopeAPIRead), nil); denied.Code != http.StatusForbidden {
			t.Fatalf("reader marker queue: %d", denied.Code)
		}
		if queue := call(http.MethodGet, queuePath, "", reviewerToken, nil); queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), markerID) || !strings.Contains(queue.Body.String(), `"authorizesApply":false`) {
			t.Fatalf("marker queue: %d %s", queue.Code, queue.Body)
		}
		evidence := etcdstore.ExternalRemovalMarkerApprovalEvidence{ChallengeSHA256: selection.ChallengeSHA256, ReviewRunID: 123, RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9,
			WorkflowSHA256: "8aa9139dca1be24cf1b4993478675594b10d015cf2977fbb450f285b63600978", WorkflowCommit: strings.Repeat("a", 40), TranscriptSHA256: strings.Repeat("b", 64),
			SourceCommit: challenge.Binding.Review.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
		if denied := call(http.MethodPost, observationPath, "", token(handler.ScopePlatformOperate), evidence); denied.Code != http.StatusForbidden {
			t.Fatalf("operator observation: %d", denied.Code)
		}
		if posted := call(http.MethodPost, observationPath, "", reviewerToken, evidence); posted.Code != http.StatusCreated || !strings.Contains(posted.Body.String(), `"requiresFreshContainmentVerification":true`) || !strings.Contains(posted.Body.String(), `"authorizesApply":false`) {
			t.Fatalf("marker observation: %d %s", posted.Code, posted.Body)
		}
		if queue := call(http.MethodGet, queuePath, "", reviewerToken, nil); queue.Code != http.StatusOK || !strings.Contains(queue.Body.String(), `"items":[]`) {
			t.Fatalf("observed marker remained queued: %d %s", queue.Code, queue.Body)
		}
		if read := call(http.MethodGet, observationPath+"/123", "", reviewerToken, nil); read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"releasesFence":false`) {
			t.Fatalf("marker observation readback: %d %s", read.Code, read.Body)
		}
		if read := call(http.MethodGet, selectionPath, "", token(handler.ScopeAPIRead), nil); read.Code != http.StatusOK {
			t.Fatalf("marker selection readback: %d %s", read.Code, read.Body)
		}
	}
	markerReviewBody := map[string]interface{}{"planSha256": strings.Repeat("1", 64), "planJsonSha256": strings.Repeat("2", 64),
		"markerIdSha256": strings.Repeat("3", 64),
		"outputs":        []map[string]interface{}{{"name": "endpoint", "sensitive": false}, {"name": "secret", "sensitive": true}}}
	if denied := call(http.MethodPost, markerReviewPath, "", token(handler.ScopePlatformOperate), markerReviewBody); denied.Code != http.StatusForbidden {
		t.Fatalf("operator marker review publication: %d %s", denied.Code, denied.Body)
	}
	if markerFixtureRoot == "" {
		if recorded := call(http.MethodPost, markerReviewPath, "", verifierToken, markerReviewBody); recorded.Code != http.StatusCreated || !strings.Contains(recorded.Body.String(), `"authorizesApply":false`) || !strings.Contains(recorded.Body.String(), `"releasesFence":false`) {
			t.Fatalf("marker review publication: %d %s", recorded.Code, recorded.Body)
		}
		if replay := call(http.MethodPost, markerReviewPath, "", verifierToken, markerReviewBody); replay.Code != http.StatusOK {
			t.Fatalf("marker review replay: %d %s", replay.Code, replay.Body)
		}
		if readback := call(http.MethodGet, markerReviewPath, "", token(handler.ScopeAPIRead), nil); readback.Code != http.StatusOK || !strings.Contains(readback.Body.String(), `"name":"secret"`) || !strings.Contains(readback.Body.String(), `"sensitive":true`) {
			t.Fatalf("marker review readback: %d %s", readback.Code, readback.Body)
		}
		checkMarkerChallenge()
	}
	t.Run("marker_authority_to_local_planner", func(t *testing.T) {
		if markerFixtureRoot == "" {
			t.Skip("set NORN_TEST_MARKER_TOFU to the pinned local OpenTofu binary")
		}
		var reviewPosts, approvalPosts atomic.Int32
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && (r.URL.Path == markerReviewPath || r.URL.Path == markerPath+"/"+markerID+"/review-observation") {
				if r.URL.Path == markerReviewPath {
					reviewPosts.Add(1)
				} else {
					approvalPosts.Add(1)
				}
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, r)
				if rec.Code != http.StatusCreated {
					http.Error(w, "review fixture rejected", http.StatusServiceUnavailable)
					return
				}
				if hijacker, ok := w.(http.Hijacker); ok {
					if connection, _, err := hijacker.Hijack(); err == nil {
						_ = connection.Close()
						return
					}
				}
				http.Error(w, "could not drop review response", http.StatusServiceUnavailable)
				return
			}
			router.ServeHTTP(w, r)
		}))
		defer server.Close()
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
		caSHA := sha256.Sum256(ca)
		caPath := filepath.Join(markerFixtureRoot, "authority-ca.pem")
		tokenPath := filepath.Join(markerFixtureRoot, "authority-token")
		verifierPath := filepath.Join(markerFixtureRoot, "verifier-token")
		if err := os.WriteFile(caPath, ca, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tokenPath, []byte(token(handler.ScopeAPIRead)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(verifierPath, []byte(verifierToken), 0600); err != nil {
			t.Fatal(err)
		}
		check := exec.Command(markerPython, "testdata/qualify_marker_authority_planner.py", "check", markerFixtureRoot, markerTofu,
			server.URL, caPath, hex.EncodeToString(caSHA[:]), tokenPath, verifierPath, recovery.ID, markerID)
		check.Env = append(os.Environ(), "PYTHONPATH="+markerScripts)
		if output, err := check.CombinedOutput(); err != nil {
			t.Fatalf("marker authority-to-planner qualification: %v %s", err, output)
		}
		if reviewPosts.Load() != 1 {
			t.Fatalf("uncertain review publication was resent: %d", reviewPosts.Load())
		}
		checkMarkerChallenge()
		selectionPath := markerPath + "/" + markerID + "/review-selection"
		if selected := call(http.MethodPost, selectionPath, "", token(handler.ScopePlatformOperate), map[string]uint64{"reviewRunId": 124, "replacesReviewRunId": 123}); selected.Code != http.StatusCreated {
			t.Fatalf("replace review selection: %d %s", selected.Code, selected.Body)
		}
		reviewer, err := handler.NewManagedAccessTokenRecord("fleet-lifecycle-approval-review-verifier:work-staging", []string{handler.ScopeFleetLifecycleApprovalReviewVerify}, time.Hour, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		reviewerToken, err := registerCredential(reviewer)
		if err != nil {
			t.Fatal(err)
		}
		reviewerPath := filepath.Join(markerFixtureRoot, "approval-verifier-token")
		if err := os.WriteFile(reviewerPath, []byte(reviewerToken), 0600); err != nil {
			t.Fatal(err)
		}
		githubCheck := exec.Command(markerPython, "testdata/qualify_marker_github_review.py", server.URL, caPath, hex.EncodeToString(caSHA[:]), tokenPath, recovery.ID, markerID, reviewerPath, markerFixtureRoot)
		githubCheck.Env = append(os.Environ(), "PYTHONPATH="+markerScripts)
		if output, err := githubCheck.CombinedOutput(); err != nil {
			t.Fatalf("marker GitHub review qualification: %v %s", err, output)
		}
		if approvalPosts.Load() != 1 {
			t.Fatalf("uncertain approval observation was resent: %d", approvalPosts.Load())
		}
		t.Run("cli_reopens_signed_candidate", func(t *testing.T) {
			binary := os.Getenv("NORN_TEST_CLI_BIN")
			if binary == "" {
				t.Skip("set NORN_TEST_CLI_BIN to the locally built CLI")
			}
			loopback := httptest.NewServer(router)
			defer loopback.Close()
			run := func(credential string, arguments ...string) ([]byte, error) {
				args := append([]string{"--api", loopback.URL, "fleet"}, arguments...)
				command := exec.Command(binary, args...)
				for _, item := range os.Environ() {
					if !strings.HasPrefix(item, "NORN_TOKEN=") && !strings.HasPrefix(item, "NORN_API_TOKEN=") && !strings.HasPrefix(item, "NORN_URL=") {
						command.Env = append(command.Env, item)
					}
				}
				command.Env = append(command.Env, "NORN_TOKEN="+credential)
				return command.CombinedOutput()
			}
			if output, err := run(token(handler.ScopePlatformOperate), "marker-request", recovery.ID, markerID); err != nil || !strings.Contains(string(output), "Planning has not been started") {
				t.Fatalf("CLI candidate replay: %v %s", err, output)
			}
			if output, err := run(token(handler.ScopeAPIRead), "marker-candidate", recovery.ID, markerID); err != nil || !strings.Contains(string(output), "Historical verifier report") || !strings.Contains(string(output), "no apply or fence release is authorized") {
				t.Fatalf("CLI candidate review: %v %s", err, output)
			}
		})
		t.Run("macos_reopens_signed_candidate", func(t *testing.T) {
			project := os.Getenv("NORN_TEST_NATIVE_PROJECT")
			if project == "" {
				t.Skip("set NORN_TEST_NATIVE_PROJECT to the local NornUI worktree")
			}
			if !filepath.IsAbs(project) {
				t.Fatal("native project path must be absolute")
			}
			var posts, selectionPosts atomic.Int32
			loopback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == markerPath && posts.Add(1) == 1 {
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, r)
					if rec.Code != http.StatusOK {
						http.Error(w, "fixture replay rejected", http.StatusBadGateway)
						return
					}
					http.Error(w, "synthetic response unavailable after replay", http.StatusServiceUnavailable)
					return
				}
				if r.Method == http.MethodPost && r.URL.Path == markerPath+"/"+markerID+"/review-selection" {
					switch selectionPosts.Add(1) {
					case 1:
						rec := httptest.NewRecorder()
						router.ServeHTTP(rec, r)
						if rec.Code != http.StatusCreated {
							http.Error(w, "fixture selection rejected", http.StatusBadGateway)
							return
						}
						http.Error(w, "synthetic response unavailable after selection", http.StatusServiceUnavailable)
						return
					case 2:
						http.Error(w, "synthetic request unavailable before selection", http.StatusServiceUnavailable)
						return
					}
				}
				router.ServeHTTP(w, r)
			}))
			defer loopback.Close()
			derived := os.Getenv("NORN_TEST_NATIVE_DERIVED")
			if derived == "" {
				derived = filepath.Join(t.TempDir(), "derived")
			}
			if !filepath.IsAbs(derived) {
				t.Fatal("native derived data path must be absolute")
			}
			cmd := exec.Command("xcodebuild", "-project", filepath.Join(project, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64", "-derivedDataPath", derived, "-only-testing:NornUITests/NornClientTests/testLoopbackMarkerCandidateReadback", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
			for _, item := range os.Environ() {
				if !strings.HasPrefix(item, "NORN_TEST_NATIVE_MARKER_") && !strings.HasPrefix(item, "TEST_RUNNER_NORN_TEST_NATIVE_MARKER_") {
					cmd.Env = append(cmd.Env, item)
				}
			}
			values := map[string]string{"ORIGIN": loopback.URL, "PRIMARY": token(handler.ScopePlatformOperate), "OTHER": token(handler.ScopePlatformOperate, handler.ScopeAPIRead), "READER": token(handler.ScopeAPIRead), "OPERATION": recovery.ID, "CANDIDATE": markerID}
			for name, value := range values {
				cmd.Env = append(cmd.Env, "NORN_TEST_NATIVE_MARKER_"+name+"="+value, "TEST_RUNNER_NORN_TEST_NATIVE_MARKER_"+name+"="+value)
			}
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("native marker rehearsal: %v\n%s", err, output)
			}
			if posts.Load() != 3 {
				t.Fatalf("unexpected native marker submission count: %d", posts.Load())
			}
			if selectionPosts.Load() != 3 {
				t.Fatalf("unexpected native selection delivery count: %d", selectionPosts.Load())
			}
		})
	})
	inspectorRecord, err := handler.NewManagedAccessTokenRecord("fleet-external-removal-inspector:work-staging", []string{handler.ScopeFleetExternalRemovalInspect}, time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inspectorToken, err := registerCredential(inspectorRecord)
	if err != nil {
		t.Fatal(err)
	}
	preflightPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-release-preflight"
	preflightBody := etcdstore.ExternalRemovalReleasePreflightEvidence{AttemptID: uuid.NewString(), BindingSHA256: bindingSHA,
		TerminalEvidenceSHA256: terminalBody.TerminalEvidenceSHA256, PreflightSHA256: strings.Repeat("9", 64), WriterKeySHA256: requestBinding.SpacesWriterKeySHA256,
		WriterGeneration: 1, WriterHolder: admissionBody.WriterHolder, ObservedAt: time.Now().UTC().Truncate(time.Microsecond),
		ExecutorIsolated: true, WriterKeyAbsent: true, NativeLockAbsent: true, BackendFenceHeld: true, TargetFenceHeld: true}
	requestInspectionPath := "/api/v1/fleet/lifecycle/operations/" + recovery.ID + "/external-removal-inspection"
	if queued := call(http.MethodPost, requestInspectionPath, preflightBody.AttemptID, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": ""}); queued.Code != http.StatusCreated {
		t.Fatalf("inspection request: %d %s", queued.Code, queued.Body)
	}
	if replay := call(http.MethodPost, requestInspectionPath, preflightBody.AttemptID, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": ""}); replay.Code != http.StatusOK {
		t.Fatalf("inspection replay: %d %s", replay.Code, replay.Body)
	}
	if claimed := call(http.MethodPost, requestInspectionPath+"/"+preflightBody.AttemptID+"/claim", "", inspectorToken, nil); claimed.Code != http.StatusCreated {
		t.Fatalf("inspection claim: %d %s", claimed.Code, claimed.Body)
	}
	preflightBody.ObservedAt = time.Now().UTC().Truncate(time.Microsecond)
	if denied := call(http.MethodPost, preflightPath, "", terminalToken, preflightBody); denied.Code != http.StatusForbidden {
		t.Fatalf("terminal verifier could report preflight: %d", denied.Code)
	}
	if denied := call(http.MethodPost, backendPath, "", inspectorToken, backendBody); denied.Code != http.StatusForbidden {
		t.Fatalf("inspector could report backend: %d", denied.Code)
	}
	if posted := call(http.MethodPost, preflightPath, "", inspectorToken, preflightBody); posted.Code != http.StatusCreated || !strings.Contains(posted.Body.String(), `"authorizesRelease":false`) {
		t.Fatalf("preflight observation: %d %s", posted.Code, posted.Body)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"releasePreflightObservation"`) || !strings.Contains(view.Body.String(), `"credentialsRevoked":false`) {
		t.Fatalf("preflight view: %d %s", view.Code, view.Body)
	}
	if replay := call(http.MethodPost, preflightPath, "", inspectorToken, preflightBody); replay.Code != http.StatusConflict {
		t.Fatalf("preflight replay: %d %s", replay.Code, replay.Body)
	}
	if observed := call(http.MethodGet, preflightPath, "", inspectorToken, nil); observed.Code != http.StatusOK || !strings.Contains(observed.Body.String(), preflightBody.AttemptID) {
		t.Fatalf("preflight readback: %d %s", observed.Code, observed.Body)
	}
	failedAttempt := uuid.NewString()
	if queued := call(http.MethodPost, requestInspectionPath, failedAttempt, token(handler.ScopePlatformOperate), map[string]string{"replacesAttemptId": preflightBody.AttemptID}); queued.Code != http.StatusCreated {
		t.Fatalf("inspection replacement: %d %s", queued.Code, queued.Body)
	}
	if claimed := call(http.MethodPost, requestInspectionPath+"/"+failedAttempt+"/claim", "", inspectorToken, nil); claimed.Code != http.StatusCreated {
		t.Fatalf("replacement claim: %d %s", claimed.Code, claimed.Body)
	}
	if recorded := call(http.MethodPost, requestInspectionPath+"/"+failedAttempt+"/failure", "", inspectorToken, map[string]string{"code": "inspection_failed"}); recorded.Code != http.StatusCreated {
		t.Fatalf("inspection failure: %d %s", recorded.Code, recorded.Body)
	}
	if view := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); view.Code != http.StatusOK || !strings.Contains(view.Body.String(), `"status":"inspection_failed"`) || !strings.Contains(view.Body.String(), `"releasePreflightObservation"`) {
		t.Fatalf("inspection failure view: %d %s", view.Code, view.Body)
	}
	if held := call(http.MethodGet, targetPath+"/fence", "", token(handler.ScopeAPIRead), nil); held.Code != http.StatusOK || !strings.Contains(held.Body.String(), `"held":true`) {
		t.Fatalf("terminal released fence: %d %s", held.Code, held.Body)
	}
	if _, err = operations.AdvanceFleetAuthorityEpoch(context.Background(), reservation.AuthorityEpoch, "route test"); err != nil {
		t.Fatal(err)
	}
	if stale := call(http.MethodGet, reservationPath, "", token(handler.ScopeAPIRead), nil); stale.Code != http.StatusConflict {
		t.Fatalf("stale reservation: %d %s", stale.Code, stale.Body)
	}
	if uncertain := call(http.MethodGet, "/api/v1/fleet/lifecycle/operations/"+recovery.ID, "", token(handler.ScopeAPIRead), nil); uncertain.Code != http.StatusOK || !strings.Contains(uncertain.Body.String(), `"reservationObservation":{"status":"unconfirmed"`) {
		t.Fatalf("uncertain reservation view: %d %s", uncertain.Code, uncertain.Body)
	}
}

// TestFleetTargetAuthorityOnlyRoutesAndCapabilities pins Q6 placement on the
// PG Fleet authority-only router (the routes are mounted and reach their
// handlers) and the additive capability on both backends.
func TestFleetTargetAuthorityOnlyRoutesAndCapabilities(t *testing.T) {
	valid := fleetAuthorityOnlyTestConfig(t)
	router := fleetAuthorityOnlyRouter(valid, nil)
	for _, route := range [][2]string{
		{http.MethodPost, "/api/v1/fleet/targets"}, {http.MethodPost, "/api/v1/fleet/targets/abandon-plan"},
		{http.MethodGet, "/api/v1/fleet/targets/tgt_bad"}, {http.MethodGet, "/api/v1/fleet/targets/tgt_bad/fence"},
		{http.MethodPost, "/api/v1/fleet/targets/tgt_bad/fence/release"},
	} {
		req := httptest.NewRequest(route[0], route[1], strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+valid.APIToken)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
			t.Fatalf("%s %s is not registered on the authority-only router: %d", route[0], route[1], rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil))
	var capabilities struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &capabilities); err != nil {
		t.Fatal(err)
	}
	if !containsCapability(capabilities.Features, "fleet-target-fence-v1") || capabilities.Endpoints["fleetTargets"] != "/api/v1/fleet/targets" {
		t.Fatalf("authority-only capabilities: %#v", capabilities)
	}
	etcd := etcdFleetCapabilities(&config.Config{}, false)
	features, _ := etcd["features"].([]string)
	endpoints, _ := etcd["endpoints"].(map[string]string)
	if !containsCapability(features, "fleet-target-fence-v1") || endpoints["fleetTargets"] != "/api/v1/fleet/targets" || !containsCapability(features, "fleet-target-directory-v1") || endpoints["fleetTargetDirectory"] != "/api/v1/fleet/targets" {
		t.Fatalf("etcd capabilities: %#v", etcd)
	}
}

func TestLifecycleTopologyDraftRequiresExplicitGates(t *testing.T) {
	path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/topology-drafts/" + uuid.NewString()
	requestPath := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/topology-draft-requests/" + uuid.NewString()
	for _, tc := range []struct {
		plan, draft bool
		repo        string
		want        bool
	}{
		{false, false, "antiartificial/norn-fleet", false}, {true, false, "antiartificial/norn-fleet", false},
		{false, true, "antiartificial/norn-fleet", false}, {true, true, "other/repo", false}, {true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := config.Config{FleetLifecyclePlanVerifierEnabled: tc.plan, FleetLifecycleTopologyDraftEnabled: tc.draft, FleetGitHubRepository: tc.repo}
		router := chi.NewRouter()
		registerEtcdFleetTargetRoutes(router, &cfg, nil, nil, nil)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			for _, route := range []string{path, requestPath, requestPath + "/diagnostic"} {
				if got := router.Match(chi.NewRouteContext(), method, route); got != tc.want {
					t.Fatalf("config %+v method %s route %s got %v", tc, method, route, got)
				}
			}
		}
		caps := etcdFleetCapabilities(&cfg, false)
		feature := containsCapability(caps["features"].([]string), "fleet-lifecycle-topology-draft-v1")
		endpoint := caps["endpoints"].(map[string]string)["fleetLifecycleTopologyDraft"]
		if feature != tc.want || (endpoint != "") != tc.want {
			t.Fatalf("config %+v feature=%v endpoint=%q", tc, feature, endpoint)
		}
		directoryFeature := containsCapability(caps["features"].([]string), "fleet-lifecycle-topology-draft-directory-v1")
		directoryEndpoint := caps["endpoints"].(map[string]string)["fleetLifecycleTopologyDraftDirectory"]
		directoryPath := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/topology-draft-requests"
		if directoryFeature != tc.want || (directoryEndpoint != "") != tc.want || router.Match(chi.NewRouteContext(), http.MethodGet, directoryPath) != tc.want {
			t.Fatalf("config %+v directory feature=%v endpoint=%q", tc, directoryFeature, directoryEndpoint)
		}
		requestFeature := containsCapability(caps["features"].([]string), "fleet-lifecycle-topology-draft-request-v1")
		if got := router.Match(chi.NewRouteContext(), http.MethodGet, "/api/v1/fleet/lifecycle/topology-draft-requests"); got != tc.want {
			t.Fatalf("config %+v queue route got %v", tc, got)
		}
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if got := router.Match(chi.NewRouteContext(), method, "/api/v1/fleet/lifecycle/topology-draft-controller/poll"); got != tc.want {
				t.Fatalf("poll route config %+v method=%s got=%v", tc, method, got)
			}
		}
		requestEndpoint := caps["endpoints"].(map[string]string)["fleetLifecycleTopologyDraftRequest"]
		diagnosticFeature := containsCapability(caps["features"].([]string), "fleet-lifecycle-topology-draft-diagnostic-v1")
		diagnosticEndpoint := caps["endpoints"].(map[string]string)["fleetLifecycleTopologyDraftDiagnostic"]
		if diagnosticFeature != tc.want || (diagnosticEndpoint != "") != tc.want {
			t.Fatalf("config %+v diagnostic feature=%v endpoint=%q", tc, diagnosticFeature, diagnosticEndpoint)
		}
		if requestFeature != tc.want || (requestEndpoint != "") != tc.want {
			t.Fatalf("config %+v request feature=%v endpoint=%q", tc, requestFeature, requestEndpoint)
		}
		queueFeature := containsCapability(caps["features"].([]string), "fleet-lifecycle-topology-draft-queue-v1")
		queueEndpoint := caps["endpoints"].(map[string]string)["fleetLifecycleTopologyDraftQueue"]
		if queueFeature != tc.want || (queueEndpoint != "") != tc.want {
			t.Fatalf("config %+v queue feature=%v endpoint=%q", tc, queueFeature, queueEndpoint)
		}
		pollFeature := containsCapability(caps["features"].([]string), "fleet-lifecycle-topology-draft-poll-v1")
		pollEndpoint := caps["endpoints"].(map[string]string)["fleetLifecycleTopologyDraftPoll"]
		if pollFeature != tc.want || (pollEndpoint != "") != tc.want {
			t.Fatalf("config %+v poll feature=%v endpoint=%q", tc, pollFeature, pollEndpoint)
		}
	}
}

func TestLifecycleDraftRevisionRequiresEveryGate(t *testing.T) {
	path := "/api/v1/fleet/lifecycle/operations/" + uuid.NewString() + "/topology-drafts/" + uuid.NewString() + "/successors/" + uuid.NewString() + "/revision-report"
	for _, tc := range []struct {
		plan, draft, revision bool
		repo                  string
		want                  bool
	}{
		{false, true, true, "antiartificial/norn-fleet", false}, {true, false, true, "antiartificial/norn-fleet", false},
		{true, true, false, "antiartificial/norn-fleet", false}, {true, true, true, "other/repo", false},
		{true, true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := config.Config{FleetLifecyclePlanVerifierEnabled: tc.plan, FleetLifecycleTopologyDraftEnabled: tc.draft, FleetLifecycleDraftRevisionEnabled: tc.revision, FleetGitHubRepository: tc.repo}
		router := chi.NewRouter()
		registerEtcdFleetTargetRoutes(router, &cfg, nil, nil, nil)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if got := router.Match(chi.NewRouteContext(), method, path); got != tc.want {
				t.Fatalf("config %+v method %s: %v", tc, method, got)
			}
			requestPath := strings.TrimSuffix(path, "/revision-report") + "/revision-request"
			if got := router.Match(chi.NewRouteContext(), method, requestPath); got != tc.want {
				t.Fatalf("config %+v request %s: %v", tc, method, got)
			}
		}
		if got := router.Match(chi.NewRouteContext(), http.MethodGet, "/api/v1/fleet/lifecycle/draft-revision-requests"); got != tc.want {
			t.Fatalf("config %+v queue: %v", tc, got)
		}
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			if got := router.Match(chi.NewRouteContext(), method, "/api/v1/fleet/lifecycle/draft-revision-controller/poll"); got != tc.want {
				t.Fatalf("config %+v poll %s: %v", tc, method, got)
			}
		}
		caps := etcdFleetCapabilities(&cfg, false)
		if feature := containsCapability(caps["features"].([]string), "fleet-lifecycle-draft-revision-v1"); feature != tc.want {
			t.Fatalf("config %+v capability %v", tc, feature)
		}
		if endpoint := caps["endpoints"].(map[string]string)["fleetLifecycleDraftRevision"]; (endpoint != "") != tc.want {
			t.Fatalf("config %+v endpoint %q", tc, endpoint)
		}
		for _, feature := range []string{"fleet-lifecycle-draft-revision-request-v1", "fleet-lifecycle-draft-revision-queue-v1", "fleet-lifecycle-draft-revision-poll-v1"} {
			if containsCapability(caps["features"].([]string), feature) != tc.want {
				t.Fatalf("config %+v capability %s", tc, feature)
			}
		}
	}
}

func TestContainedReviewRoutesDefaultOff(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		enabled, plan, challenge bool
		repo                     string
		want                     bool
	}{
		{"disabled", false, true, true, "antiartificial/norn-fleet", false},
		{"missing_plan", true, false, true, "antiartificial/norn-fleet", false},
		{"missing_challenge", true, true, false, "antiartificial/norn-fleet", false},
		{"wrong_repository", true, true, true, "other/repo", false},
		{"ordinary_repository_cannot_activate_local_routes", true, true, true, "antiartificial/norn-fleet", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := chi.NewRouter()
			registerEtcdFleetTargetRoutes(r, &config.Config{Profile: "development", FleetContainedReviewPublicKey: strings.Repeat("a", 64), FleetContainedReviewVerifierEnabled: tc.enabled, FleetLifecyclePlanVerifierEnabled: tc.plan, FleetLifecycleApprovalChallengeEnabled: tc.challenge, FleetGitHubRepository: tc.repo}, nil, nil, nil)
			for _, path := range []string{"approval-review-queue", "operations/" + uuid.NewString() + "/approval-review", "operations/" + uuid.NewString() + "/approval-denial"} {
				if r.Match(chi.NewRouteContext(), "GET", "/api/v1/fleet/lifecycle/contained/"+path) != tc.want {
					t.Fatal(path)
				}
			}
			if r.Match(chi.NewRouteContext(), "GET", "/api/v1/fleet/lifecycle/approval-review-queue") {
				t.Fatal("provider verifier enabled")
			}
		})
	}
}

func TestContainedReviewRoutesRequireLocalPin(t *testing.T) {
	for _, tc := range []struct{ profile, pin string }{{"production", strings.Repeat("a", 64)}, {"staging", strings.Repeat("a", 64)}, {"development", ""}, {"development", strings.Repeat("0", 64)}} {
		r := chi.NewRouter()
		registerEtcdFleetTargetRoutes(r, &config.Config{Profile: tc.profile, FleetContainedReviewPublicKey: tc.pin, FleetContainedReviewVerifierEnabled: true, FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleApprovalChallengeEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, nil, nil, nil)
		if r.Match(chi.NewRouteContext(), "GET", "/api/v1/fleet/lifecycle/contained/approval-review-queue") {
			t.Fatal("contained review registered with invalid profile or pin")
		}
	}
}
