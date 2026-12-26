package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/config"
)

func TestExternalRemovalVerifierRouteIsDefaultOffAndRepositoryBound(t *testing.T) {
	paths := []string{"/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-start", "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-plan", "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-approval", "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-approval-request", "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-admission", "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-reservation"}
	for _, tc := range []struct {
		cfg     *config.Config
		mounted bool
	}{
		{nil, false}, {&config.Config{}, false},
		{&config.Config{FleetExternalRemovalVerifierEnabled: true, FleetGitHubRepository: "other/fleet"}, false},
		{&config.Config{FleetExternalRemovalVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		r := chi.NewRouter()
		registerEtcdExternalRemovalVerifierRoutes(r, tc.cfg, nil, nil)
		for _, path := range paths {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}")))
			if (w.Code != http.StatusNotFound) != tc.mounted {
				t.Fatalf("path=%s mounted=%t status=%d", path, tc.mounted, w.Code)
			}
		}
	}
}

func TestExternalRemovalTerminalRouteIsDefaultOffAndRepositoryBound(t *testing.T) {
	paths := []string{"/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-terminal", "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-backend"}
	for _, tc := range []struct {
		cfg     *config.Config
		mounted bool
	}{
		{nil, false}, {&config.Config{}, false},
		{&config.Config{FleetExternalRemovalTerminalVerifierEnabled: true, FleetGitHubRepository: "other/fleet"}, false},
		{&config.Config{FleetExternalRemovalTerminalVerifierEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		r := chi.NewRouter()
		registerEtcdExternalRemovalTerminalRoutes(r, tc.cfg, nil, nil)
		for _, path := range paths {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}")))
			if (w.Code != http.StatusNotFound) != tc.mounted {
				t.Fatalf("path=%s mounted=%t status=%d", path, tc.mounted, w.Code)
			}
		}
	}
}

func TestExternalRemovalStageControllerRequiresBothExplicitGates(t *testing.T) {
	for _, tc := range []struct {
		verifier, controller bool
		repository           string
		mounted              bool
	}{
		{false, false, "antiartificial/norn-fleet", false}, {true, false, "antiartificial/norn-fleet", false},
		{false, true, "antiartificial/norn-fleet", false}, {true, true, "other/fleet", false}, {true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := &config.Config{FleetExternalRemovalVerifierEnabled: tc.verifier, FleetExternalRemovalStageControllerEnabled: tc.controller, FleetGitHubRepository: tc.repository}
		r := chi.NewRouter()
		registerEtcdExternalRemovalVerifierRoutes(r, cfg, nil, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/fleet/external-removal/stage-queue", nil))
		if (w.Code != http.StatusNotFound) != tc.mounted {
			t.Fatalf("gates %+v: status %d", tc, w.Code)
		}
	}
}

func TestExternalRemovalExecutionRequiresBothExplicitGates(t *testing.T) {
	for _, tc := range []struct {
		verifier, execution bool
		repository          string
		mounted             bool
	}{
		{false, false, "antiartificial/norn-fleet", false}, {true, false, "antiartificial/norn-fleet", false},
		{false, true, "antiartificial/norn-fleet", false}, {true, true, "other/fleet", false}, {true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := &config.Config{FleetExternalRemovalVerifierEnabled: tc.verifier, FleetExternalRemovalExecutionEnabled: tc.execution, FleetGitHubRepository: tc.repository}
		r := chi.NewRouter()
		registerEtcdExternalRemovalExecutionRoutes(r, cfg, nil, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/fleet/external-removal/execution-queue", nil))
		if (w.Code != http.StatusNotFound) != tc.mounted {
			t.Fatalf("queue gates %+v: status %d", tc, w.Code)
		}
		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-execution-request/preflight", strings.NewReader(`{"code":"containment_unavailable"}`)))
		if (w.Code != http.StatusNotFound) != tc.mounted {
			t.Fatalf("preflight gates %+v: status %d", tc, w.Code)
		}
		for _, suffix := range []string{"external-removal-execution-request", "external-removal-execution-dispatch"} {
			for _, method := range []string{http.MethodGet, http.MethodPost} {
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(method, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/"+suffix, nil))
				if (w.Code != http.StatusNotFound) != tc.mounted {
					t.Fatalf("gates %+v %s %s: status %d", tc, method, suffix, w.Code)
				}
			}
		}
	}
}

func TestExternalRemovalWithdrawalRequiresItsOwnGate(t *testing.T) {
	for _, tc := range []struct{ withdrawal, verifier, execution, mounted bool }{{false, true, true, false}, {true, false, true, false}, {true, true, false, false}, {true, true, true, true}} {
		cfg := &config.Config{FleetExternalRemovalExecutionWithdrawalEnabled: tc.withdrawal, FleetExternalRemovalVerifierEnabled: tc.verifier, FleetExternalRemovalExecutionEnabled: tc.execution, FleetGitHubRepository: "antiartificial/norn-fleet"}
		r := chi.NewRouter()
		registerEtcdExternalRemovalExecutionRoutes(r, cfg, nil, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-execution-request/withdraw", nil))
		if (w.Code != http.StatusNotFound) != tc.mounted {
			t.Fatalf("gates %+v: %d", tc, w.Code)
		}
	}
}

func TestExternalRemovalInspectionRoutesAreDefaultOffAndRepositoryBound(t *testing.T) {
	paths := [][2]string{
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-inspection"},
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-inspection/00000000-0000-4000-8000-000000000002/claim"},
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-inspection/00000000-0000-4000-8000-000000000002/failure"},
		{http.MethodGet, "/api/v1/fleet/external-removal/inspection-queue"},
	}
	for _, tc := range []struct {
		cfg     *config.Config
		mounted bool
	}{
		{nil, false}, {&config.Config{}, false},
		{&config.Config{FleetExternalRemovalInspectorEnabled: true, FleetGitHubRepository: "other/fleet"}, false},
		{&config.Config{FleetExternalRemovalInspectorEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}, true},
	} {
		r := chi.NewRouter()
		registerEtcdExternalRemovalInspectorRoutes(r, tc.cfg, nil, nil)
		for _, route := range paths {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(route[0], route[1], nil))
			if (w.Code != http.StatusNotFound) != tc.mounted {
				t.Fatalf("path=%s mounted=%t status=%d", route[1], tc.mounted, w.Code)
			}
		}
	}
}

func TestLifecycleApprovalChallengeRequiresBothExplicitGates(t *testing.T) {
	path := "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/approval-challenge"
	for _, tc := range []struct {
		plan, challenge bool
		repo            string
		mounted         bool
	}{
		{false, false, "antiartificial/norn-fleet", false}, {true, false, "antiartificial/norn-fleet", false},
		{false, true, "antiartificial/norn-fleet", false}, {true, true, "other/fleet", false}, {true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := &config.Config{FleetLifecyclePlanVerifierEnabled: tc.plan, FleetLifecycleApprovalChallengeEnabled: tc.challenge, FleetGitHubRepository: tc.repo}
		r := chi.NewRouter()
		registerEtcdFleetTargetRoutes(r, cfg, nil, nil, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		if (w.Code != http.StatusNotFound) != tc.mounted {
			t.Fatalf("gates %+v: status %d", tc, w.Code)
		}
		capabilities := etcdFleetCapabilities(cfg, false)
		features := capabilities["features"].([]string)
		endpoint := capabilities["endpoints"].(map[string]string)["fleetLifecycleApprovalChallenge"]
		if containsCapability(features, "fleet-lifecycle-approval-challenge-v1") != tc.mounted || (endpoint != "") != tc.mounted {
			t.Fatalf("capability mismatch %+v", tc)
		}
	}
}

func TestLifecycleApprovalReviewRequiresAllExplicitGates(t *testing.T) {
	paths := [][2]string{
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/approval-review-selection"},
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/approval-review"},
		{http.MethodGet, "/api/v1/fleet/lifecycle/approval-review-queue"},
	}
	for _, tc := range []struct {
		plan, challenge, verifier bool
		repo                      string
		mounted                   bool
	}{
		{false, false, false, "antiartificial/norn-fleet", false}, {true, true, false, "antiartificial/norn-fleet", false},
		{true, false, true, "antiartificial/norn-fleet", false}, {false, true, true, "antiartificial/norn-fleet", false},
		{true, true, true, "other/fleet", false}, {true, true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := &config.Config{FleetLifecyclePlanVerifierEnabled: tc.plan, FleetLifecycleApprovalChallengeEnabled: tc.challenge, FleetLifecycleApprovalReviewVerifierEnabled: tc.verifier, FleetGitHubRepository: tc.repo}
		r := chi.NewRouter()
		registerEtcdFleetTargetRoutes(r, cfg, nil, nil, nil)
		for _, route := range paths {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(route[0], route[1], nil))
			if (w.Code != http.StatusNotFound) != tc.mounted {
				t.Fatalf("%+v path=%s status=%d", tc, route[1], w.Code)
			}
		}
		capabilities := etcdFleetCapabilities(cfg, false)
		features := capabilities["features"].([]string)
		endpoint := capabilities["endpoints"].(map[string]string)["fleetLifecycleApprovalReviewSelection"]
		if containsCapability(features, "fleet-lifecycle-approval-review-v1") != tc.mounted || (endpoint != "") != tc.mounted {
			t.Fatalf("capability mismatch %+v", tc)
		}
	}
}

func TestInterruptionInspectionRoutesRequireExplicitGatesAndRepository(t *testing.T) {
	paths := [][2]string{
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-interruption-inspection"},
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-interruption-inspection/00000000-0000-4000-8000-000000000002/claim"},
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-interruption-observation"},
		{http.MethodGet, "/api/v1/fleet/external-removal/interruption-inspection-queue"},
	}
	for _, tc := range []struct {
		verifier, inspector bool
		repo                string
		mounted             bool
	}{
		{false, false, "antiartificial/norn-fleet", false}, {true, false, "antiartificial/norn-fleet", false},
		{false, true, "antiartificial/norn-fleet", false}, {true, true, "other/fleet", false}, {true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := &config.Config{FleetExternalRemovalVerifierEnabled: tc.verifier, FleetExternalRemovalInterruptionInspectorEnabled: tc.inspector, FleetGitHubRepository: tc.repo}
		r := chi.NewRouter()
		registerEtcdExternalRemovalInterruptionInspectorRoutes(r, cfg, nil, nil)
		for _, route := range paths {
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(route[0], route[1], nil))
			if (w.Code != http.StatusNotFound) != tc.mounted {
				t.Fatalf("path=%s config=%+v status=%d", route[1], tc, w.Code)
			}
		}
	}
}

func TestExternalRemovalMarkerApprovalObservationRequiresAllGates(t *testing.T) {
	paths := [][2]string{
		{http.MethodGet, "/api/v1/fleet/external-removal/marker-approval-review-queue"},
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-marker-requests/00000000-0000-4000-8000-000000000002/review-selection"},
		{http.MethodGet, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-marker-requests/00000000-0000-4000-8000-000000000002/review-selection"},
		{http.MethodPost, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-marker-requests/00000000-0000-4000-8000-000000000002/review-observation"},
		{http.MethodGet, "/api/v1/fleet/lifecycle/operations/00000000-0000-4000-8000-000000000001/external-removal-marker-requests/00000000-0000-4000-8000-000000000002/review-observation/123"},
	}
	for _, tc := range []struct {
		marker, verifier, terminal, review bool
		repo                               string
		mounted                            bool
	}{
		{false, true, true, true, "antiartificial/norn-fleet", false}, {true, false, true, true, "antiartificial/norn-fleet", false},
		{true, true, false, true, "antiartificial/norn-fleet", false}, {true, true, true, false, "antiartificial/norn-fleet", false},
		{true, true, true, true, "other/fleet", false}, {true, true, true, true, "antiartificial/norn-fleet", true},
	} {
		cfg := &config.Config{FleetExternalRemovalMarkerRequestEnabled: tc.marker, FleetExternalRemovalVerifierEnabled: tc.verifier, FleetExternalRemovalTerminalVerifierEnabled: tc.terminal, FleetLifecycleApprovalReviewVerifierEnabled: tc.review, FleetGitHubRepository: tc.repo}
		router := chi.NewRouter()
		registerEtcdExternalRemovalMarkerRoutes(router, cfg, nil, nil)
		for _, route := range paths {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(route[0], route[1], nil))
			if (rec.Code != http.StatusNotFound) != tc.mounted {
				t.Fatalf("gates %+v route %v status %d", tc, route, rec.Code)
			}
		}
		capabilities := etcdFleetCapabilities(cfg, false)
		features := capabilities["features"].([]string)
		endpoint := capabilities["endpoints"].(map[string]string)["fleetExternalRemovalMarkerReviewSelection"]
		if containsCapability(features, "fleet-external-removal-marker-approval-observation-v1") != tc.mounted || (endpoint != "") != tc.mounted {
			t.Fatalf("capability mismatch %+v", tc)
		}
	}
}
