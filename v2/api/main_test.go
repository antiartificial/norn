package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"norn/v2/api/auth"
	"norn/v2/api/config"
	"norn/v2/api/handler"
	"norn/v2/api/model"
	"norn/v2/api/startup"
	"norn/v2/api/store"
)

func TestFileServerServesRootAndIndexFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>Norn</html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	r := chi.NewRouter()
	fileServer(r, dir)

	for _, path := range []string{"/", "/nested/route"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200; body=%s", path, rec.Code, rec.Body.String())
		}
		if rec.Body.String() != "<html>Norn</html>" {
			t.Fatalf("%s body = %q, want index", path, rec.Body.String())
		}
	}
}

func TestLegacyBaselineActivationRequiresExactEmbeddedCandidateSHA(t *testing.T) {
	exact := strings.Repeat("a", 40)
	for name, input := range map[string]struct {
		expected string
		embedded string
		wantErr  bool
	}{
		"exact signed candidate": {expected: exact, embedded: exact},
		"missing embedded SHA":   {expected: exact, embedded: "", wantErr: true},
		"different binary":       {expected: exact, embedded: strings.Repeat("b", 40), wantErr: true},
		"uppercase input":        {expected: strings.Repeat("A", 40), embedded: exact, wantErr: true},
		"short input":            {expected: "abc", embedded: exact, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			err := validateLegacyBaselineActivationBinary(input.expected, input.embedded)
			if (err != nil) != input.wantErr {
				t.Fatalf("validateLegacyBaselineActivationBinary(%q, %q) error = %v, wantErr %t", input.expected, input.embedded, err, input.wantErr)
			}
		})
	}
}

func TestFileServerCannotEscapeUIRoot(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("index"), 0o644); err != nil {
		t.Fatal(err)
	}
	secretName := "outside-" + filepath.Base(dir)
	secretPath := filepath.Join(filepath.Dir(dir), secretName)
	if err := os.WriteFile(secretPath, []byte("must-not-be-served"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(secretPath) })

	r := chi.NewRouter()
	fileServer(r, dir)
	req := httptest.NewRequest(http.MethodGet, "/../"+secretName, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if strings.Contains(rec.Body.String(), "must-not-be-served") {
		t.Fatal("file server exposed a path outside the configured UI root")
	}
}

func TestBearerAuthAllowsServiceManifestDiscovery(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	authenticated := bearerAuth("control-plane-token", nil, false)(next)

	tests := []struct {
		name       string
		path       string
		token      string
		wantStatus int
	}{
		{name: "manifest is public", path: "/api/services/manifest", wantStatus: http.StatusNoContent},
		{name: "control endpoint remains protected", path: "/api/apps", wantStatus: http.StatusUnauthorized},
		{name: "control endpoint accepts token", path: "/api/apps", token: "control-plane-token", wantStatus: http.StatusNoContent},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req.RemoteAddr = "100.64.0.2:1234"
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			rec := httptest.NewRecorder()
			authenticated.ServeHTTP(rec, req)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body=%s", rec.Code, tt.wantStatus, rec.Body.String())
			}
		})
	}
}

func TestControlPlaneTokenCarriesAdminPrincipal(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := handler.AccessPrincipalFromRequest(r)
		if !ok || !principal.Allows(handler.ScopeAdmin) || principal.Subject != "control-plane" {
			http.Error(w, "missing admin principal", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/devices", nil)
	req.RemoteAddr = "100.64.0.2:1234"
	req.Header.Set("Authorization", "Bearer control-plane-token")
	rec := httptest.NewRecorder()
	bearerAuth("control-plane-token", nil, false)(next).ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestLoopbackFallbackCannotApproveDevices(t *testing.T) {
	h := handler.New(nil, nil, nil, nil, &config.Config{APIToken: strings.Repeat("x", 32)}, nil, nil, nil, nil, nil, nil)
	protected := bearerAuth(strings.Repeat("x", 32), h, false)(http.HandlerFunc(h.ApproveDeviceEnrollment))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enrollments/approve", strings.NewReader(`{"userCode":"ABCD-EFGH"}`))
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()
	protected.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("loopback admin status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestBearerAuthOnlyTrustsDirectLoopback(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	authenticated := bearerAuth("control-plane-token", nil, false)(next)

	for _, tt := range []struct {
		name       string
		remoteAddr string
		cfIP       string
		want       int
	}{
		{name: "direct loopback", remoteAddr: "127.0.0.1:1234", want: http.StatusNoContent},
		{name: "local proxy requires auth", remoteAddr: "127.0.0.1:1234", cfIP: "203.0.113.20", want: http.StatusUnauthorized},
		{name: "remote cannot spoof loopback", remoteAddr: "100.64.0.20:1234", cfIP: "127.0.0.1", want: http.StatusUnauthorized},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/apps", nil)
			req.RemoteAddr = tt.remoteAddr
			if tt.cfIP != "" {
				req.Header.Set("CF-Connecting-IP", tt.cfIP)
			}
			rec := httptest.NewRecorder()
			authenticated.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
		})
	}
}

func TestBearerAuthCanRequireExplicitCredentialsOnLoopback(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	authenticated := bearerAuth("control-plane-token", nil, true)(next)
	req := httptest.NewRequest(http.MethodGet, "/api/apps", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	rec := httptest.NewRecorder()

	authenticated.ServeHTTP(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
}

func TestExplicitAuthProtectsInventoryAndMetrics(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	authenticated := bearerAuth("control-plane-token", nil, true)(next)

	for _, path := range []string{"/api/services/manifest", "/metrics", "/api/metrics"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		rec := httptest.NewRecorder()
		authenticated.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d, want %d", path, rec.Code, http.StatusUnauthorized)
		}

		req = httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Authorization", "Bearer control-plane-token")
		rec = httptest.NewRecorder()
		authenticated.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("authenticated %s status = %d, want %d", path, rec.Code, http.StatusNoContent)
		}
	}
}

func TestStrictAuthAcceptsValidatedCloudflarePrincipal(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := handler.AccessPrincipalFromRequest(r)
		if !ok || principal.Subject != "operator@example.test" || !principal.Allows(handler.ScopeAdmin) {
			http.Error(w, "missing Cloudflare principal", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/apps", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req = auth.WithCFAccessClaims(req, &auth.CFAccessClaims{Email: "operator@example.test"})
	rec := httptest.NewRecorder()

	bearerAuth("control-plane-token", nil, true)(next).ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestClientIPOnlyTrustsForwardingFromLoopback(t *testing.T) {
	proxied := httptest.NewRequest(http.MethodGet, "/", nil)
	proxied.RemoteAddr = "127.0.0.1:1234"
	proxied.Header.Set("CF-Connecting-IP", "203.0.113.20")
	if got := clientIPFromRequest(proxied); got != "203.0.113.20" {
		t.Fatalf("proxied client IP = %q", got)
	}

	remote := httptest.NewRequest(http.MethodGet, "/", nil)
	remote.RemoteAddr = "100.64.0.20:1234"
	remote.Header.Set("CF-Connecting-IP", "127.0.0.1")
	if got := clientIPFromRequest(remote); got != "100.64.0.20" {
		t.Fatalf("remote client IP = %q", got)
	}
}

func TestControlSecurityConfiguration(t *testing.T) {
	for _, tt := range []struct {
		name    string
		config  *config.Config
		wantErr bool
	}{
		{name: "local development", config: &config.Config{BindAddr: "127.0.0.1"}},
		{name: "local development does not require managed workflow pinning", config: &config.Config{BindAddr: "127.0.0.1", GitHubActionsAllowedWorkflowRefs: []string{"owner/repo/.github/workflows/release.yml@refs/heads/main"}}},
		{name: "remote without auth", config: &config.Config{BindAddr: "0.0.0.0"}, wantErr: true},
		{name: "weak token", config: &config.Config{BindAddr: "127.0.0.1", APIToken: "short"}, wantErr: true},
		{name: "remote strong token", config: &config.Config{BindAddr: "0.0.0.0", APIToken: strings.Repeat("x", 32)}},
		{name: "partial Cloudflare Access", config: &config.Config{BindAddr: "127.0.0.1", CFAccessTeamDomain: "team.example.test"}, wantErr: true},
		{name: "strict auth without provider", config: &config.Config{BindAddr: "127.0.0.1", RequireExplicitAuth: true}, wantErr: true},
		{name: "strict auth with Cloudflare Access", config: &config.Config{BindAddr: "127.0.0.1", RequireExplicitAuth: true, CFAccessTeamDomain: "team.example.test", CFAccessAUD: "audience"}},
		{name: "unknown profile", config: &config.Config{Profile: "mystery", BindAddr: "127.0.0.1"}, wantErr: true},
		{name: "production lane requires production profile", config: &config.Config{Environment: "production", BindAddr: "127.0.0.1"}, wantErr: true},
		{name: "fleet GitHub bridge requires explicit environment", config: &config.Config{BindAddr: "127.0.0.1", FleetGitHubRepository: "acme/fleet"}, wantErr: true},
		{name: "fleet GitHub bridge cannot cross control plane lane", config: &config.Config{Environment: "staging", BindAddr: "127.0.0.1", FleetGitHubRepository: "acme/fleet", FleetGitHubEnvironment: "production"}, wantErr: true},
		{name: "production requires explicit auth", config: &config.Config{Profile: "production", BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), StrictSecrets: true, NomadAddr: "https://nomad:4646", ConsulAddr: "https://consul:8501", DatabaseURL: "postgres://db/norn?sslmode=verify-full", RegistryURL: "registry.example.test/norn"}, wantErr: true},
		{name: "production rejects Nomad skip verify", config: &config.Config{Profile: "production", BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), RequireExplicitAuth: true, StrictSecrets: true, NomadAddr: "https://nomad:4646", NomadTLSSkipVerify: true, ConsulAddr: "https://consul:8501", DatabaseURL: "postgres://db/norn?sslmode=verify-full", RegistryURL: "registry.example.test/norn", LegacyTokenSigningUntil: time.Now().Add(-time.Hour)}, wantErr: true},
		{name: "production rejects Consul skip verify", config: &config.Config{Profile: "production", BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), RequireExplicitAuth: true, StrictSecrets: true, NomadAddr: "https://nomad:4646", ConsulAddr: "https://consul:8501", ConsulTLSSkipVerify: true, DatabaseURL: "postgres://db/norn?sslmode=verify-full", RegistryURL: "registry.example.test/norn", LegacyTokenSigningUntil: time.Now().Add(-time.Hour)}, wantErr: true},
		{name: "production rejects unverified database TLS", config: &config.Config{Profile: "production", BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), RequireExplicitAuth: true, StrictSecrets: true, NomadAddr: "https://nomad:4646", ConsulAddr: "https://consul:8501", DatabaseURL: "postgres://db/norn?sslmode=require", RegistryURL: "registry.example.test/norn", LegacyTokenSigningUntil: time.Now().Add(-time.Hour)}, wantErr: true},
		{name: "production rejects weak previous audit key", config: &config.Config{Profile: "production", BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), AuditSigningKey: strings.Repeat("a", 32), AuditPreviousSigningKeys: []string{"short"}, RequireExplicitAuth: true, StrictSecrets: true, NomadAddr: "https://nomad:4646", ConsulAddr: "https://consul:8501", DatabaseURL: "postgres://db/norn?sslmode=verify-full", RegistryURL: "registry.example.test/norn", LegacyTokenSigningUntil: time.Now().Add(-time.Hour)}, wantErr: true},
		{name: "production rejects short audit retention", config: &config.Config{Profile: "production", BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), AuditSigningKey: strings.Repeat("a", 32), AuditRetentionDays: 30, RequireExplicitAuth: true, StrictSecrets: true, NomadAddr: "https://nomad:4646", ConsulAddr: "https://consul:8501", DatabaseURL: "postgres://db/norn?sslmode=verify-full", RegistryURL: "registry.example.test/norn", LegacyTokenSigningUntil: time.Now().Add(-time.Hour)}, wantErr: true},
		{name: "production hardened", config: &config.Config{Profile: "production", Environment: "staging", EnvironmentExplicit: true, BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), AuditSigningKey: strings.Repeat("a", 32), AuditRetentionDays: 365, RequireExplicitAuth: true, StrictSecrets: true, NomadAddr: "https://nomad:4646", ConsulAddr: "https://consul:8501", DatabaseURL: "postgres://db/norn?sslmode=verify-full", RegistryURL: "registry.example.test/norn", ArtifactSigningPublicKey: "/etc/norn/cosign.pub", ArtifactDenySeverities: []string{"HIGH", "CRITICAL"}, CosignPath: "/usr/bin/cosign", TrivyPath: "/usr/bin/trivy", LegacyTokenSigningUntil: time.Now().Add(-time.Hour), QualificationSigningKey: base64.RawStdEncoding.EncodeToString([]byte(strings.Repeat("q", 32))), GitHubActionsOIDCAudience: "norn", GitHubActionsReleaseBindings: []string{"demo=acme/demo@1@2"}, GitHubActionsAllowedWorkflowRefs: []string{"acme/release/.github/workflows/release.yml@" + strings.Repeat("a", 40)}, GitHubActionsAllowedRefs: []string{"refs/heads/main"}, GitHubActionsAllowedEvents: []string{"push"}, GitHubActionsAllowedEnvironments: []string{"staging"}, GitHubActionsDefaultBranch: "main", GitHubActionsOIDCJWKSURL: "https://token.actions.githubusercontent.com/.well-known/jwks", GitHubActionsAllowedRepositories: []string{"acme/demo@1@2"}, GitHubActionsAllowedApps: []string{"demo"}, ReleaseAdmissionMode: "keyless", ReleaseAttestationIssuer: "https://token.actions.githubusercontent.com", ReleaseAttestationRepositories: []string{"acme/demo"}, ReleaseAttestationWorkflowRefs: []string{"acme/release/.github/workflows/release.yml@" + strings.Repeat("a", 40)}, ReleaseRequireSBOM: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateControlSecurity(tt.config); (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func fleetAuthorityOnlyTestConfig(t *testing.T) *config.Config {
	t.Helper()
	configPath := filepath.Join(t.TempDir(), "cluster.yaml")
	const fleetDocument = `apiVersion: norn.dev/fleet/v1
kind: Cluster
metadata:
  repository: acme/norn-fleet
  environment: staging
  workflowURL: https://github.com/acme/norn-fleet/actions/workflows/apply.yml
cluster:
  name: staging-nyc3
  provider: digitalocean
  region: nyc3
nodePools:
  control:
    size: s-4vcpu-8gb
    min: 3
    desired: 3
    max: 5
    labels: { workload: control-plane }
    replacement:
      strategy: blueGreen
      requireCapacityHeadroom: true
      requireReadiness: true
      drainTimeout: 15m
`
	if err := os.WriteFile(configPath, []byte(fleetDocument), 0o600); err != nil {
		t.Fatal(err)
	}
	return &config.Config{
		Profile: "development", Environment: "staging", EnvironmentExplicit: true, FleetAuthorityOnly: true, AppCatalogReadOnly: true,
		BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), RequireExplicitAuth: true,
		DatabaseURL:     "postgres://fleet-db/norn?sslmode=verify-full&pool_max_conns=4",
		AuditSigningKey: strings.Repeat("a", 32), AuditRetentionDays: 90,
		AllowedOrigins:   "https://norn-staging.betabung.com",
		FleetConfig:      configPath,
		FleetGitHubAppID: "123", FleetGitHubInstallationID: 456, FleetGitHubPrivateKeyFile: "/etc/norn/fleet.pem",
		FleetGitHubRepository: "acme/norn-fleet", FleetGitHubEnvironment: "staging", FleetGitHubConfigPath: "environments/staging/nyc3/cluster.yaml", FleetGitHubDefaultBranch: "main", FleetGitHubApplyWorkflow: "apply.yml", FleetGitHubAPIBaseURL: "https://api.github.com",
		GitHubActionsOIDCAudience: "norn-fleet-staging", GitHubActionsOIDCJWKSURL: "https://token.actions.githubusercontent.com/.well-known/jwks",
		GitHubActionsFleetAllowedRepository:   "acme/norn-fleet@101@202",
		GitHubActionsAllowedRefs:              []string{"refs/heads/main"},
		GitHubActionsAllowedEvents:            []string{"push", "workflow_dispatch"},
		GitHubActionsFleetAllowedWorkflowRefs: []string{"acme/norn-fleet/.github/workflows/apply.yml@" + strings.Repeat("a", 40), "acme/norn-fleet/.github/workflows/recover.yml@" + strings.Repeat("b", 40)},
		GitHubActionsFleetAllowedEnvironments: []string{"staging"}, GitHubActionsFleetAllowedIntents: []string{"apply", "recover"},
	}
}

func configureExternalFleetVerifierForTest(t *testing.T, cfg *config.Config) {
	t.Helper()
	dir := t.TempDir()
	writeOwnerOnly := func(name, value string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ghPath := filepath.Join(dir, "gh")
	if err := os.WriteFile(ghPath, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.ExternalFleetAdmissionApp = "hello-norn-mysql"
	cfg.ExternalFleetAdmissionNamespace = "norn-pilot"
	cfg.ExternalFleetAdmissionMigrationJobID = "hello-norn-mysql-migrate"
	cfg.ExternalFleetAdmissionMigrationHCLSHA256 = strings.Repeat("a", 64)
	cfg.ExternalFleetAdmissionRuntimeJobID = "hello-norn-mysql"
	cfg.ExternalFleetAdmissionRuntimeHCLSHA256 = strings.Repeat("b", 64)
	cfg.ExternalFleetAdmissionBootstrapSignerRef = fleetAuthorityExternalBootstrapWorkflow + "@" + strings.Repeat("c", 40)
	cfg.ExternalFleetVerifierURL = "https://evidence.example.test"
	cfg.ExternalFleetVerifierTokenFile = writeOwnerOnly("evidence.token", "read-token")
	cfg.ExternalFleetEvidenceRegistrationTokenFile = writeOwnerOnly("registration.token", "registration-token")
	cfg.ExternalFleetGitHubVerifierAppID = "123"
	cfg.ExternalFleetGitHubVerifierInstallationID = 456
	cfg.ExternalFleetGitHubVerifierPrivateKeyFile = writeOwnerOnly("github-app.pem", "test-private-key")
	cfg.ExternalFleetGitHubVerifierRepositoryIDs = []string{"42", "43"}
	cfg.ExternalFleetGitHubCLIPath = ghPath
	cfg.ExternalFleetPublicBaseURL = "https://pilot.example.test"
	cfg.ExternalFleetEvidenceAllowedCIDRs = []string{"100.64.0.0/24"}
	writeFleetAuthorityExternalCatalogForTest(t, cfg, fleetAuthorityExternalCatalogSpecForTest())
}

func fleetAuthorityExternalCatalogSpecForTest() string {
	return "name: " + fleetAuthorityExternalApp + "\n" +
		"deploy: false\n" +
		"repo:\n  url: https://github.com/" + fleetAuthorityExternalSourceRepository + ".git\n" +
		"build:\n  image: " + fleetAuthorityExternalArtifactRepository + "@sha256:" + strings.Repeat("a", 64) + "\n" +
		"regions:\n  nyc3:\n    nomadRegion: global\n    datacenters: [nyc3]\n"
}

func writeFleetAuthorityExternalCatalogForTest(t *testing.T, cfg *config.Config, spec string) string {
	t.Helper()
	appsDir := t.TempDir()
	appDir := filepath.Join(appsDir, fleetAuthorityExternalApp)
	if err := os.Mkdir(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(appDir, "infraspec.yaml")
	if err := os.WriteFile(path, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.AppsDir = appsDir
	return path
}

func TestFleetAuthorityOnlySecurityConfigurationAndRouterAllowlist(t *testing.T) {
	valid := fleetAuthorityOnlyTestConfig(t)
	if err := validateControlSecurity(valid); err != nil {
		t.Fatalf("valid Fleet authority-only config rejected: %v", err)
	}
	workStaging := *valid
	workStaging.GitHubActionsFleetAllowedEnvironments = []string{"work-staging"}
	workStaging.GitHubActionsAllowedEvents = []string{"push", "workflow_dispatch", "workflow_run"}
	if err := validateControlSecurity(&workStaging); err != nil {
		t.Fatalf("dedicated work-staging automatic recovery configuration rejected: %v", err)
	}
	for name, mutate := range map[string]func(*config.Config){
		"staging-only environment": func(c *config.Config) { c.GitHubActionsFleetAllowedEnvironments = []string{"staging"} },
		"no pinned recover workflow": func(c *config.Config) {
			c.GitHubActionsFleetAllowedWorkflowRefs = []string{"acme/norn-fleet/.github/workflows/apply.yml@" + strings.Repeat("a", 40)}
		},
		"branch ref instead of immutable recover": func(c *config.Config) {
			c.GitHubActionsFleetAllowedWorkflowRefs = []string{"acme/norn-fleet/.github/workflows/recover.yml@refs/heads/main"}
		},
	} {
		t.Run("workflow_run "+name, func(t *testing.T) {
			candidate := workStaging
			mutate(&candidate)
			if err := validateControlSecurity(&candidate); err == nil {
				t.Fatal("unusable automatic recovery configuration accepted")
			}
		})
	}
	for _, tt := range []struct {
		name   string
		mutate func(*config.Config)
	}{
		{"requires staging development lane", func(c *config.Config) { c.Profile = "production" }},
		{"requires immutable app catalog declaration", func(c *config.Config) { c.AppCatalogReadOnly = false }},
		{"requires verified database", func(c *config.Config) { c.DatabaseURL = "postgres://fleet-db/norn?sslmode=require" }},
		{"requires runner recovery intent", func(c *config.Config) { c.GitHubActionsFleetAllowedIntents = []string{"apply"} }},
		{"requires only staging Fleet environment", func(c *config.Config) { c.GitHubActionsFleetAllowedEnvironments = []string{"staging", "production"} }},
		{"rejects multiple staging GitHub environments", func(c *config.Config) { c.GitHubActionsFleetAllowedEnvironments = []string{"staging", "work-staging"} }},
		{"requires only protected main ref", func(c *config.Config) { c.GitHubActionsAllowedRefs = []string{"refs/heads/main", "refs/heads/release"} }},
		{"rejects extra GitHub event", func(c *config.Config) {
			c.GitHubActionsAllowedEvents = []string{"push", "workflow_dispatch", "workflow_run", "pull_request"}
		}},
		{"requires exact Fleet repository tuple", func(c *config.Config) { c.GitHubActionsFleetAllowedRepository = "acme/other-fleet@101@202" }},
		{"requires fixed GitHub App API", func(c *config.Config) { c.FleetGitHubAPIBaseURL = "https://github.example.test" }},
		{"requires fixed GitHub Actions JWKS", func(c *config.Config) { c.GitHubActionsOIDCJWKSURL = "https://github.example.test/jwks" }},
		{"requires Fleet workflow paths", func(c *config.Config) {
			c.GitHubActionsFleetAllowedWorkflowRefs = []string{"acme/other-fleet/.github/workflows/apply.yml@" + strings.Repeat("a", 40)}
		}},
		{"rejects release authority", func(c *config.Config) { c.GitHubActionsReleaseBindings = []string{"app=acme/app@1@2"} }},
		{"rejects private release trust", func(c *config.Config) { c.ReleaseAttestationTrustMode = "norn-signed-private" }},
		{"rejects incomplete external verifier", func(c *config.Config) { c.ExternalFleetVerifierURL = "https://evidence.example.test" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			candidate := *valid
			tt.mutate(&candidate)
			if err := validateControlSecurity(&candidate); err == nil {
				t.Fatal("unsafe Fleet authority-only config was accepted")
			}
		})
	}

	router := fleetAuthorityOnlyRouter(valid, nil)
	for _, path := range []string{"/api/v1/apps", "/api/v1/releases", "/api/v1/platform/upgrades", "/api/services/manifest", "/api/v1/openapi.yaml", "/ws", "/"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+valid.APIToken)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s status=%d, want 404", path, rec.Code)
		}
	}
	approved := httptest.NewRequest(http.MethodGet,
		"/api/v1/fleet/plans/00000000-0000-0000-0000-000000000001/attempts/00000000-0000-0000-0000-000000000002/approved-terminal", nil)
	approved.Header.Set("Authorization", "Bearer "+valid.APIToken)
	approvedResponse := httptest.NewRecorder()
	router.ServeHTTP(approvedResponse, approved)
	if approvedResponse.Code == http.StatusNotFound {
		t.Fatal("approved whole-fleet terminal route is not registered in the authority-only router")
	}
	for _, path := range []string{"/api/health", "/api/version", "/api/v1/capabilities"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d, want 200: %s", path, rec.Code, rec.Body.String())
		}
	}
	capabilitiesRequest := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	capabilitiesResponse := httptest.NewRecorder()
	router.ServeHTTP(capabilitiesResponse, capabilitiesRequest)
	var capabilities struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
		Auth struct {
			EnrollmentScopes []string `json:"enrollmentScopes"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(capabilitiesResponse.Body.Bytes(), &capabilities); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(capabilities.Auth.EnrollmentScopes, handler.ScopePlatformOperate) {
		t.Fatalf("operator enrollment scope not advertised: %#v", capabilities.Auth.EnrollmentScopes)
	}
	if containsCapability(capabilities.Features, "openapi-3.1") || capabilities.Endpoints["openapi"] != "" {
		t.Fatalf("Fleet authority advertised unavailable OpenAPI: %#v", capabilities)
	}
	if containsCapability(capabilities.Features, "external-fleet-deployment-admission-v4") || capabilities.Endpoints["externalFleetAdmissionBegin"] != "" {
		t.Fatalf("Fleet authority advertised external admission without a verifier: %#v", capabilities)
	}
	if !containsCapability(capabilities.Features, "fleet-github-reconcile-v1") || capabilities.Endpoints["fleetGitHubReconcile"] != "/api/v1/fleet/plans/{planID}/github/reconcile" {
		t.Fatalf("Fleet GitHub reconciliation is not advertised: %#v", capabilities)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/fleet/plans", nil)
	req.Header.Set("Authorization", "Bearer "+valid.APIToken)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotFound {
		t.Fatalf("Fleet route is not registered")
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/fleet/plans/plan-1/github/reconcile", strings.NewReader(`{"kind":"apply-dispatch"}`))
	req.Header.Set("Authorization", "Bearer "+valid.APIToken)
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotFound {
		t.Fatalf("Fleet GitHub reconciliation route is not registered")
	}
	req = httptest.NewRequest(http.MethodGet, "/api/v1/audit/mutations", nil)
	req.Header.Set("Authorization", "Bearer "+valid.APIToken)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotFound {
		t.Fatal("mutation audit read route is not registered")
	}
}

func TestFleetAuthorityOnlyExternalAdmissionUsesInitializedVerifier(t *testing.T) {
	cfg := fleetAuthorityOnlyTestConfig(t)
	configureExternalFleetVerifierForTest(t, cfg)
	if err := validateControlSecurity(cfg); err != nil {
		t.Fatalf("complete external Fleet authority config rejected: %v", err)
	}
	h, err := newFleetAuthorityOnlyHandler(cfg, nil)
	if err != nil {
		t.Fatalf("external verifier was not initialized before authority router construction: %v", err)
	}
	router := fleetAuthorityOnlyRouterWithHandler(cfg, h)

	for _, tt := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/apps/hello-norn-mysql/external-deployments/begin"},
		{http.MethodPost, "/api/v1/apps/hello-norn-mysql/external-deployments/resume"},
		{http.MethodPost, "/api/v1/apps/hello-norn-mysql/external-deployments/admit"},
		{http.MethodPost, "/api/v1/apps/hello-norn-mysql/external-deployments/cleanup"},
		{http.MethodPost, "/api/v1/apps/hello-norn-mysql/external-deployments/reconcile"},
		{http.MethodGet, "/api/v1/apps/hello-norn-mysql/external-deployments/context/00000000-0000-0000-0000-000000000000"},
	} {
		req := httptest.NewRequest(tt.method, tt.path, nil)
		req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code == http.StatusNotFound {
			t.Fatalf("%s %s was not registered in the authority-only router", tt.method, tt.path)
		}
	}
	for _, path := range []string{"/api/v1/apps", "/api/v1/releases", "/api/v1/platform/upgrades", "/api/v1/host/status"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+cfg.APIToken)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("ordinary authority-only exclusion %s status=%d, want 404", path, rec.Code)
		}
	}
	capabilitiesRequest := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	capabilitiesResponse := httptest.NewRecorder()
	router.ServeHTTP(capabilitiesResponse, capabilitiesRequest)
	var capabilities struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(capabilitiesResponse.Body.Bytes(), &capabilities); err != nil {
		t.Fatal(err)
	}
	if !containsCapability(capabilities.Features, "external-fleet-deployment-admission-v4") || capabilities.Endpoints["externalFleetAdmissionBegin"] != "/api/v1/apps/{id}/external-deployments/begin" || capabilities.Endpoints["externalFleetAdmissionContext"] != "/api/v1/apps/{id}/external-deployments/context/{admissionId}" {
		t.Fatalf("authority-only external admission capability missing: %#v", capabilities)
	}
}

func TestFleetAuthorityManagedTokenIssuanceRequiresAdmin(t *testing.T) {
	cfg := fleetAuthorityOnlyTestConfig(t)
	router := fleetAuthorityOnlyRouter(cfg, nil)
	request := httptest.NewRequest(http.MethodPost, "/api/access/tokens", strings.NewReader(`{"ttl":"1h","note":"fleet-protected-terminal-verifier:work-staging","scopes":["fleet:protected-terminal-verify"]}`))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("uncredentialed token issuance status = %d, want 401", response.Code)
	}
	request.Header.Set("Authorization", "Bearer "+cfg.APIToken)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("admin token issuance without registry status = %d, want 503", response.Code)
	}
}

func TestFleetAuthorityOnlyExternalAdmissionRejectsEveryPartialSetting(t *testing.T) {
	valid := fleetAuthorityOnlyTestConfig(t)
	configureExternalFleetVerifierForTest(t, valid)
	if err := validateControlSecurity(valid); err != nil {
		t.Fatalf("complete external Fleet authority config rejected: %v", err)
	}
	for _, tt := range []struct {
		name   string
		delete func(*config.Config)
	}{
		{"admission app", func(c *config.Config) { c.ExternalFleetAdmissionApp = "" }},
		{"admission namespace", func(c *config.Config) { c.ExternalFleetAdmissionNamespace = "" }},
		{"migration job ID", func(c *config.Config) { c.ExternalFleetAdmissionMigrationJobID = "" }},
		{"migration HCL digest", func(c *config.Config) { c.ExternalFleetAdmissionMigrationHCLSHA256 = "" }},
		{"runtime job ID", func(c *config.Config) { c.ExternalFleetAdmissionRuntimeJobID = "" }},
		{"runtime HCL digest", func(c *config.Config) { c.ExternalFleetAdmissionRuntimeHCLSHA256 = "" }},
		{"bootstrap signer", func(c *config.Config) { c.ExternalFleetAdmissionBootstrapSignerRef = "" }},
		{"verifier URL", func(c *config.Config) { c.ExternalFleetVerifierURL = "" }},
		{"verifier read token", func(c *config.Config) { c.ExternalFleetVerifierTokenFile = "" }},
		{"verifier registration token", func(c *config.Config) { c.ExternalFleetEvidenceRegistrationTokenFile = "" }},
		{"verifier GitHub App ID", func(c *config.Config) { c.ExternalFleetGitHubVerifierAppID = "" }},
		{"verifier GitHub installation ID", func(c *config.Config) { c.ExternalFleetGitHubVerifierInstallationID = 0 }},
		{"verifier GitHub private key", func(c *config.Config) { c.ExternalFleetGitHubVerifierPrivateKeyFile = "" }},
		{"verifier GitHub repository IDs", func(c *config.Config) { c.ExternalFleetGitHubVerifierRepositoryIDs = nil }},
		{"verifier GitHub CLI", func(c *config.Config) { c.ExternalFleetGitHubCLIPath = "" }},
		{"public base URL", func(c *config.Config) { c.ExternalFleetPublicBaseURL = "" }},
		{"evidence CIDRs", func(c *config.Config) { c.ExternalFleetEvidenceAllowedCIDRs = nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			candidate := *valid
			tt.delete(&candidate)
			if err := validateControlSecurity(&candidate); err == nil {
				t.Fatal("partial external admission configuration passed validation")
			}
			if _, err := newFleetAuthorityOnlyHandler(&candidate, nil); err == nil {
				t.Fatal("partial external admission configuration reached authority startup")
			}
		})
	}
}

func TestFleetAuthorityOnlyExternalAdmissionRequiresExactCatalogBinding(t *testing.T) {
	for _, tt := range []struct {
		name    string
		mutate  func(t *testing.T, cfg *config.Config)
		wantErr bool
	}{
		{name: "exact catalog"},
		{name: "configured app mismatch", wantErr: true, mutate: func(_ *testing.T, cfg *config.Config) { cfg.ExternalFleetAdmissionApp = "other-app" }},
		{name: "bootstrap signer repository mismatch", wantErr: true, mutate: func(_ *testing.T, cfg *config.Config) {
			cfg.ExternalFleetAdmissionBootstrapSignerRef = "acme/hello-norn-mysql/.github/workflows/hello-norn-mysql-bootstrap-image.yml@" + strings.Repeat("c", 40)
		}},
		{name: "missing catalog", wantErr: true, mutate: func(_ *testing.T, cfg *config.Config) { cfg.AppsDir = filepath.Join(cfg.AppsDir, "missing") }},
		{name: "deploy enabled", wantErr: true, mutate: func(t *testing.T, cfg *config.Config) {
			rewriteFleetAuthorityExternalCatalogForTest(t, cfg, strings.Replace(fleetAuthorityExternalCatalogSpecForTest(), "deploy: false", "deploy: true", 1))
		}},
		{name: "noncanonical source", wantErr: true, mutate: func(t *testing.T, cfg *config.Config) {
			rewriteFleetAuthorityExternalCatalogForTest(t, cfg, strings.Replace(fleetAuthorityExternalCatalogSpecForTest(), "https://github.com/"+fleetAuthorityExternalSourceRepository+".git", "https://example.invalid/"+fleetAuthorityExternalSourceRepository+".git", 1))
		}},
		{name: "wrong source", wantErr: true, mutate: func(t *testing.T, cfg *config.Config) {
			rewriteFleetAuthorityExternalCatalogForTest(t, cfg, strings.Replace(fleetAuthorityExternalCatalogSpecForTest(), fleetAuthorityExternalSourceRepository, "antiartificial/other", 1))
		}},
		{name: "tagged image", wantErr: true, mutate: func(t *testing.T, cfg *config.Config) {
			rewriteFleetAuthorityExternalCatalogForTest(t, cfg, strings.Replace(fleetAuthorityExternalCatalogSpecForTest(), "@sha256:"+strings.Repeat("a", 64), ":latest", 1))
		}},
		{name: "wrong digest repository", wantErr: true, mutate: func(t *testing.T, cfg *config.Config) {
			rewriteFleetAuthorityExternalCatalogForTest(t, cfg, strings.Replace(fleetAuthorityExternalCatalogSpecForTest(), fleetAuthorityExternalArtifactRepository, "ghcr.io/antiartificial/other", 1))
		}},
		{name: "duplicate app", wantErr: true, mutate: func(t *testing.T, cfg *config.Config) {
			duplicate := filepath.Join(cfg.AppsDir, "duplicate")
			if err := os.Mkdir(duplicate, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(duplicate, "infraspec.yaml"), []byte(fleetAuthorityExternalCatalogSpecForTest()), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := fleetAuthorityOnlyTestConfig(t)
			configureExternalFleetVerifierForTest(t, cfg)
			if tt.mutate != nil {
				tt.mutate(t, cfg)
			}
			err := validateControlSecurity(cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validation error = %v, wantErr %v", err, tt.wantErr)
			}
			_, startupErr := newFleetAuthorityOnlyHandler(cfg, nil)
			if (startupErr != nil) != tt.wantErr {
				t.Fatalf("startup error = %v, wantErr %v", startupErr, tt.wantErr)
			}
		})
	}
}

func rewriteFleetAuthorityExternalCatalogForTest(t *testing.T, cfg *config.Config, spec string) {
	t.Helper()
	path := filepath.Join(cfg.AppsDir, fleetAuthorityExternalApp, "infraspec.yaml")
	if err := os.WriteFile(path, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNornSignedPrivateSignerAuthorityIsStagingOnly(t *testing.T) {
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyFile, registryFile := filepath.Join(dir, "release.key"), filepath.Join(dir, "registry.json")
	if err := os.WriteFile(keyFile, []byte(base64.RawStdEncoding.EncodeToString(private)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registryFile, []byte(`{"auths":{"ghcr.io":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	base := func(environment string) *config.Config {
		return &config.Config{
			Environment: environment, EnvironmentExplicit: true, BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32),
			ReleaseAdmissionMode: "attested", ReleaseAttestationTrustMode: "norn-signed-private", ReleaseAttestationIssuer: "https://token.actions.githubusercontent.com",
			ReleaseAttestationRepositories: []string{"personal-owner/private-app"}, ReleaseAttestationWorkflowRefs: []string{"personal-owner/norn/.github/workflows/norn-app-release.yml@" + strings.Repeat("a", 40)}, ReleaseRequireSBOM: true,
			ReleaseRegistryNodePullReady: true, ReleaseAttestationRegistryAuthFile: registryFile, ReleasePrivateTrustedSigningKeys: []string{base64.RawStdEncoding.EncodeToString(public)},
			GitHubActionsOIDCAudience: "norn-" + environment, GitHubActionsOIDCJWKSURL: "https://token.actions.githubusercontent.com/.well-known/jwks", GitHubActionsReleaseBindings: []string{"private-app=personal-owner/private-app@101@202"}, GitHubActionsAllowedRepositories: []string{"personal-owner/private-app@101@202"}, GitHubActionsAllowedWorkflowRefs: []string{"personal-owner/norn/.github/workflows/norn-app-release.yml@" + strings.Repeat("a", 40)}, GitHubActionsAllowedRefs: []string{"refs/heads/main"}, GitHubActionsAllowedEvents: []string{"push"}, GitHubActionsAllowedApps: []string{"private-app"}, GitHubActionsAllowedEnvironments: []string{environment}, GitHubActionsDefaultBranch: "main",
		}
	}
	staging := base("staging")
	staging.ReleasePrivateSigningBackend, staging.ReleasePrivateSigningKeyFile = "local", keyFile
	staging.QualificationSigningKey = base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{'q'}, ed25519.SeedSize))
	if err := validateControlSecurity(staging); err != nil {
		t.Fatalf("valid staging private signer rejected: %v", err)
	}
	stagingWithPublicRotationKeys := *staging
	stagingWithPublicRotationKeys.TrustedQualificationSigningKeys = []string{releaseTestPublicKeyForMain('q')}
	if err := validateControlSecurity(&stagingWithPublicRotationKeys); err != nil {
		t.Fatalf("staging public qualification rotation keys rejected: %v", err)
	}
	stagingWithMutableWorkflow := *staging
	stagingWithMutableWorkflow.GitHubActionsAllowedWorkflowRefs = []string{"personal-owner/norn/.github/workflows/norn-app-release.yml@refs/heads/main"}
	if err := validateControlSecurity(&stagingWithMutableWorkflow); err == nil || !strings.Contains(err.Error(), "full lowercase commit SHA") {
		t.Fatalf("mutable release workflow startup error = %v", err)
	}

	production := base("production")
	production.Profile = "production"
	production.ReleasePrivateSigningBackend, production.ReleasePrivateSigningKeyFile = "local", keyFile
	if err := validateControlSecurity(production); err == nil || !strings.Contains(err.Error(), "must not be configured with signing authority") {
		t.Fatalf("production signing authority error = %v", err)
	}
	production.ReleasePrivateSigningBackend, production.ReleasePrivateSigningKeyFile = "", ""
	production.QualificationSigningKey = base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{'q'}, ed25519.SeedSize))
	production.TrustedQualificationSigningKeys = []string{releaseTestPublicKeyForMain('q')}
	if err := validateControlSecurity(production); err == nil || !strings.Contains(err.Error(), "production must not be configured with the staging qualification signing key") {
		t.Fatalf("production qualification signing authority error = %v", err)
	}

	staging.ReleasePrivateTrustedSigningKeys = []string{base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{'z'}, ed25519.PublicKeySize))}
	if err := validateControlSecurity(staging); err == nil || !strings.Contains(err.Error(), "signer key must be present") {
		t.Fatalf("untrusted staging signer error = %v", err)
	}
}

func TestImmutableGitHubWorkflowRef(t *testing.T) {
	for _, value := range []string{
		"acme/norn/.github/workflows/release.yml@" + strings.Repeat("a", 40),
		"acme/norn/.github/workflows/release.yaml@0123456789abcdef0123456789abcdef01234567",
	} {
		if !immutableGitHubWorkflowRef(value) {
			t.Fatalf("immutable workflow ref rejected: %q", value)
		}
	}
	for _, value := range []string{
		"acme/norn/.github/workflows/release.yml@refs/heads/main",
		"acme/norn/.github/workflows/*.yml@" + strings.Repeat("a", 40),
		"acme/norn/.github/workflows/release.yml@" + strings.Repeat("A", 40),
		"acme/norn/release.yml@" + strings.Repeat("a", 40),
		"acme/norn/.github/workflows/release.yml@short",
	} {
		if immutableGitHubWorkflowRef(value) {
			t.Fatalf("mutable or malformed workflow ref accepted: %q", value)
		}
	}
}

func releaseTestPublicKeyForMain(value byte) string {
	return base64.RawStdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{value}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
}

func TestProductionProfileRequiresExplicitSafeReleaseLane(t *testing.T) {
	for _, tt := range []struct {
		name        string
		environment string
		explicit    bool
		wantErr     bool
	}{
		{name: "omitted", wantErr: true},
		{name: "development", environment: "development", explicit: true, wantErr: true},
		{name: "staging", environment: "staging", explicit: true},
		{name: "production", environment: "production", explicit: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{Profile: "production", Environment: tt.environment, EnvironmentExplicit: tt.explicit}
			_, _, err := validateProfileEnvironment(cfg)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateProfileEnvironment() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
	if _, _, err := validateProfileEnvironment(&config.Config{Profile: "development", Environment: "production", EnvironmentExplicit: true}); err == nil {
		t.Fatal("production environment was allowed under the development profile")
	}
}

func TestValidateAllowedOrigins(t *testing.T) {
	for _, origin := range []string{"*", "https://user:pass@example.test", "https://example.test/path", "javascript:alert(1)"} {
		if err := validateAllowedOrigins(origin, false); err == nil {
			t.Fatalf("expected %q to be rejected", origin)
		}
	}
	if err := validateAllowedOrigins("https://control.example.test,http://localhost:5173", true); err != nil {
		t.Fatalf("expected secure and loopback origins to validate: %v", err)
	}
	if err := validateAllowedOrigins("http://control.example.test", true); err == nil {
		t.Fatal("expected insecure production origin to be rejected")
	}
}

func TestSecureControlEndpointsRequireNetworkTargets(t *testing.T) {
	for _, endpoint := range []string{"https://nomad.example.test:4646", "https://[2001:db8::1]:4646"} {
		if !secureEndpoint(endpoint) {
			t.Fatalf("expected %q to be accepted", endpoint)
		}
	}
	for _, endpoint := range []string{"https:///missing-host", "https://user:pass@nomad.example.test", "http://nomad.example.test"} {
		if secureEndpoint(endpoint) {
			t.Fatalf("expected %q to be rejected", endpoint)
		}
	}
	if !secureDatabaseDSN("postgres://db.example.test/norn?sslmode=verify-full") {
		t.Fatal("expected verified PostgreSQL DSN to be accepted")
	}
	for _, dsn := range []string{"file:///tmp/norn?sslmode=verify-full", "postgres:///norn?sslmode=verify-full", "postgres://db.example.test/norn?sslmode=require"} {
		if secureDatabaseDSN(dsn) {
			t.Fatalf("expected %q to be rejected", dsn)
		}
	}
}

func TestExplicitAuthConfiguration(t *testing.T) {
	t.Setenv("NORN_REQUIRE_EXPLICIT_AUTH", "true")
	if !config.Load().RequireExplicitAuth {
		t.Fatal("NORN_REQUIRE_EXPLICIT_AUTH=true was not honored")
	}
}

func TestProductionProfileForcesStrictSecrets(t *testing.T) {
	t.Setenv("NORN_PROFILE", "production")
	cfg := config.Load()
	if !cfg.Production() || !cfg.StrictSecrets {
		t.Fatalf("production config = %+v, want production with strict secrets", cfg)
	}
}

func TestBearerAuthProtectsWebSocketsAndEnforcesScopes(t *testing.T) {
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodGet, "/ws", nil)); got != handler.ScopeEventsRead {
		t.Fatalf("/ws scope = %q", got)
	}
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodGet, "/api/apps/demo/exec", nil)); got != handler.ScopeAppsExec {
		t.Fatalf("exec scope = %q", got)
	}
	if publicControlPath("/ws") {
		t.Fatal("/ws must not be public when API token auth is enabled")
	}
	if publicControlPath("/api/apps/demo/exec") {
		t.Fatal("exec must not be public when API token auth is enabled")
	}
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo/exec-sessions", nil)); got != handler.ScopeAppsExec {
		t.Fatalf("exec session scope = %q", got)
	}
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodPost, "/api/v1/auth/step-up/challenges", nil)); got != handler.ScopeAppsExec {
		t.Fatalf("step-up scope = %q", got)
	}
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodGet, "/api/v1/host/metrics", nil)); got != handler.ScopeAPIRead {
		t.Fatalf("host metrics scope = %q", got)
	}
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodGet, "/api/v1/production/readiness", nil)); got != handler.ScopeAPIRead {
		t.Fatalf("production readiness scope = %q", got)
	}
}

func TestExplicitAuthWithCloudflareOnlyRejectsMissingCredentials(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	authenticated := bearerAuth("", nil, true)(next)

	for _, authorization := range []string{"", "Bearer "} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/production/readiness", nil)
		req.Header.Set("Authorization", authorization)
		rec := httptest.NewRecorder()
		authenticated.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("authorization %q status = %d, want 401", authorization, rec.Code)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/production/readiness", nil)
	req = auth.WithCFAccessClaims(req, &auth.CFAccessClaims{Email: "operator@example.test"})
	rec := httptest.NewRecorder()
	authenticated.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("Cloudflare principal status = %d, want 204", rec.Code)
	}
}

func TestCapabilitiesRejectsInvalidSuppliedCredential(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		principal, ok := handler.AccessPrincipalFromRequest(r)
		if !ok || !principal.Allows(handler.ScopeAdmin) {
			t.Fatal("valid control credential did not attach its principal")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	authenticated := bearerAuth("control-plane-token", nil, true)(next)

	invalid := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	invalid.Header.Set("Authorization", "Bearer wrong-token")
	invalidResponse := httptest.NewRecorder()
	authenticated.ServeHTTP(invalidResponse, invalid)
	if invalidResponse.Code != http.StatusUnauthorized {
		t.Fatalf("invalid capabilities credential status = %d, want 401", invalidResponse.Code)
	}

	valid := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	valid.Header.Set("Authorization", "Bearer control-plane-token")
	validResponse := httptest.NewRecorder()
	authenticated.ServeHTTP(validResponse, valid)
	if validResponse.Code != http.StatusNoContent {
		t.Fatalf("valid capabilities credential status = %d, want 204", validResponse.Code)
	}
}

func TestControlCapabilitiesAdvertisesHostMetrics(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	req = handler.WithAccessPrincipal(req, &handler.AccessPrincipal{Subject: "fleet-runner", Scopes: []string{handler.ScopeAPIRead, handler.ScopeFleetOperate}})
	writeControlCapabilities(rec, req)
	var capability struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
		Auth      struct {
			Principal struct {
				Authenticated bool     `json:"authenticated"`
				Scopes        []string `json:"scopes"`
			} `json:"principal"`
		} `json:"auth"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &capability); err != nil {
		t.Fatal(err)
	}
	if capability.Endpoints["hostMetricsHistory"] != "/api/v1/host/metrics/history" {
		t.Fatalf("missing historical metrics endpoint")
	}
	if capability.Endpoints["hostMetrics"] != "/api/v1/host/metrics" {
		t.Fatalf("hostMetrics endpoint = %q", capability.Endpoints["hostMetrics"])
	}
	if capability.Endpoints["hostRuntime"] != "/api/v1/host/runtime" {
		t.Fatalf("hostRuntime endpoint = %q", capability.Endpoints["hostRuntime"])
	}
	if capability.Endpoints["productionReadiness"] != "/api/v1/production/readiness" {
		t.Fatalf("productionReadiness endpoint = %q", capability.Endpoints["productionReadiness"])
	}
	if capability.Endpoints["fleetNodePools"] != "/api/v1/fleet/node-pools" || capability.Endpoints["fleetValidation"] != "/api/v1/fleet/validate" {
		t.Fatalf("fleet endpoints = %v", capability.Endpoints)
	}
	if capability.Endpoints["fleetGitHub"] != "/api/v1/fleet/github" || capability.Endpoints["fleetGitHubDispatch"] == "" {
		t.Fatalf("fleet GitHub endpoints = %v", capability.Endpoints)
	}
	if capability.Endpoints["fleetRunnerAttempts"] == "" || capability.Endpoints["deployments"] == "" || capability.Endpoints["deploymentSteps"] == "" || capability.Endpoints["serviceManifest"] == "" {
		t.Fatalf("new versioned endpoints missing = %v", capability.Endpoints)
	}
	if !capability.Auth.Principal.Authenticated || len(capability.Auth.Principal.Scopes) != 2 || capability.Auth.Principal.Scopes[1] != handler.ScopeFleetOperate {
		t.Fatalf("principal scopes = %+v", capability.Auth.Principal)
	}
	if capability.Endpoints["mutationAudit"] != "/api/v1/audit/mutations" || capability.Endpoints["recoveryDrills"] != "/api/v1/production/drills" {
		t.Fatalf("production evidence endpoints = %v", capability.Endpoints)
	}
	if capability.Endpoints["appSnapshots"] == "" || capability.Endpoints["appMigrations"] == "" || capability.Endpoints["appRollbacks"] == "" {
		t.Fatalf("durable app recovery endpoints = %v", capability.Endpoints)
	}
	found := false
	productionFound := false
	auditFound := false
	drillsFound := false
	appRecoveryFound := false
	runnerFound := false
	deploymentsFound := false
	placementFound := false
	for _, feature := range capability.Features {
		if feature == "host-metrics" {
			found = true
		}
		if feature == "production-readiness" {
			productionFound = true
		}
		if feature == "durable-mutation-audit" {
			auditFound = true
		}
		if feature == "recovery-drill-receipts" {
			drillsFound = true
		}
		if feature == "durable-app-recovery-v1" {
			appRecoveryFound = true
		}
		if feature == "fleet-runner-attempts-v1" {
			runnerFound = true
		}
		if feature == "versioned-deployment-history-v1" {
			deploymentsFound = true
		}
		if feature == "service-instance-placement-v2" {
			placementFound = true
		}
	}
	if !found {
		t.Fatalf("host-metrics feature missing: %v", capability.Features)
	}
	if !productionFound {
		t.Fatalf("production-readiness feature missing: %v", capability.Features)
	}
	if !auditFound || !drillsFound {
		t.Fatalf("production evidence features missing: %v", capability.Features)
	}
	if !appRecoveryFound {
		t.Fatalf("durable app recovery feature missing: %v", capability.Features)
	}
	if !runnerFound || !deploymentsFound || !placementFound {
		t.Fatalf("durable fleet/deployment/placement features missing: %v", capability.Features)
	}
}

func TestReleaseCapabilitiesRequireConfiguredReleasePolicy(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	withoutPolicy := httptest.NewRecorder()
	writeControlCapabilitiesForConfig(&config.Config{Environment: "production"}, withoutPolicy, request)
	var unavailable struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(withoutPolicy.Body.Bytes(), &unavailable); err != nil {
		t.Fatal(err)
	}
	if containsCapability(unavailable.Features, "release-promotions-v1") || unavailable.Endpoints["releasePromotions"] != "" {
		t.Fatalf("unconfigured release policy was advertised: %#v", unavailable)
	}

	withPolicy := httptest.NewRecorder()
	writeControlCapabilitiesForConfig(&config.Config{
		Environment: "production", ReleaseAdmissionMode: "keyless", QualificationSigningKey: "not-used-in-production", TrustedQualificationSigningKeys: []string{"trusted"},
		GitHubActionsOIDCAudience: "norn-production", GitHubActionsReleaseBindings: []string{"demo=acme/demo@101@202"}, GitHubActionsAllowedWorkflowRefs: []string{"acme/demo/.github/workflows/release.yml@sha"}, GitHubActionsAllowedRefs: []string{"refs/tags/v*"}, GitHubActionsAllowedEvents: []string{"push"}, GitHubActionsAllowedEnvironments: []string{"production"}, GitHubActionsDefaultBranch: "main",
	}, withPolicy, request)
	var available struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(withPolicy.Body.Bytes(), &available); err != nil {
		t.Fatal(err)
	}
	if !containsCapability(available.Features, "release-promotions-v1") || available.Endpoints["releasePromotions"] != "/api/v1/apps/{id}/promotions" {
		t.Fatalf("configured release policy was not advertised: %#v", available)
	}
}

func TestExternalFleetAdmissionIsNotAdvertisedWithoutALiveVerifier(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	recorder := httptest.NewRecorder()
	writeControlCapabilitiesForConfig(&config.Config{
		Environment: "staging", ExternalFleetAdmissionApp: "hello-norn-mysql", ExternalFleetAdmissionNamespace: "norn-pilot",
		ExternalFleetAdmissionMigrationJobID: "hello-norn-mysql-migrate", ExternalFleetAdmissionMigrationHCLSHA256: strings.Repeat("a", 64),
		ExternalFleetAdmissionRuntimeJobID: "hello-norn-mysql", ExternalFleetAdmissionRuntimeHCLSHA256: strings.Repeat("b", 64),
		ExternalFleetAdmissionBootstrapSignerRef: "acme/hello-norn-mysql/.github/workflows/hello-norn-mysql-bootstrap-image.yml@" + strings.Repeat("c", 40),
	}, recorder, request)
	var capability struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &capability); err != nil {
		t.Fatal(err)
	}
	if containsCapability(capability.Features, "external-fleet-deployment-admission-v4") || capability.Endpoints["externalFleetAdmissionBegin"] != "" {
		t.Fatalf("configuration without a live verifier was advertised as a capability: %#v", capability)
	}
}

func TestExternalFleetAdmissionCapabilityRequiresCompleteVerifierConfiguration(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	recorder := httptest.NewRecorder()
	writeControlCapabilitiesForConfig(&config.Config{
		Environment: "staging", ExternalFleetAdmissionApp: "hello-norn-mysql", ExternalFleetAdmissionNamespace: "norn-pilot",
		ExternalFleetAdmissionMigrationJobID: "hello-norn-mysql-migrate", ExternalFleetAdmissionMigrationHCLSHA256: strings.Repeat("a", 64),
		ExternalFleetAdmissionRuntimeJobID: "hello-norn-mysql", ExternalFleetAdmissionRuntimeHCLSHA256: strings.Repeat("b", 64),
		ExternalFleetAdmissionBootstrapSignerRef: "acme/hello-norn-mysql/.github/workflows/hello-norn-mysql-bootstrap-image.yml@" + strings.Repeat("c", 40),
		ExternalFleetVerifierURL:                 "https://evidence.example.test", ExternalFleetVerifierTokenFile: "/secure/evidence.token", ExternalFleetEvidenceRegistrationTokenFile: "/secure/evidence-registration.token", ExternalFleetGitHubVerifierAppID: "123", ExternalFleetGitHubVerifierInstallationID: 456, ExternalFleetGitHubVerifierPrivateKeyFile: "/secure/github-app.pem", ExternalFleetGitHubVerifierRepositoryIDs: []string{"42"}, ExternalFleetGitHubCLIPath: "/usr/local/bin/gh", ExternalFleetPublicBaseURL: "https://pilot.example.test", ExternalFleetEvidenceAllowedCIDRs: []string{"100.64.0.0/10"},
	}, recorder, request)
	var capability struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &capability); err != nil {
		t.Fatal(err)
	}
	if !containsCapability(capability.Features, "external-fleet-deployment-admission-v4") || capability.Endpoints["externalFleetAdmissionBegin"] != "/api/v1/apps/{id}/external-deployments/begin" || capability.Endpoints["externalFleetAdmissionResume"] != "/api/v1/apps/{id}/external-deployments/resume" || capability.Endpoints["externalFleetAdmissionAdmit"] != "/api/v1/apps/{id}/external-deployments/admit" || capability.Endpoints["externalFleetAdmissionCleanup"] != "/api/v1/apps/{id}/external-deployments/cleanup" || capability.Endpoints["externalFleetAdmissionContext"] != "/api/v1/apps/{id}/external-deployments/context/{admissionId}" || capability.Endpoints["externalFleetAdmissionReconcile"] != "/api/v1/apps/{id}/external-deployments/reconcile" {
		t.Fatalf("complete external verifier was not advertised: %#v", capability)
	}
}

func TestExternalBootstrapSignerCannotWidenPipelineTrustWithoutExactBridge(t *testing.T) {
	config := &config.Config{
		Environment: "staging", ExternalFleetAdmissionApp: "hello-norn-mysql", ExternalFleetAdmissionNamespace: "norn-pilot",
		ExternalFleetAdmissionMigrationJobID: "hello-norn-mysql-migrate", ExternalFleetAdmissionMigrationHCLSHA256: strings.Repeat("a", 64),
		ExternalFleetAdmissionRuntimeJobID: "hello-norn-mysql", ExternalFleetAdmissionRuntimeHCLSHA256: strings.Repeat("b", 64),
		ExternalFleetAdmissionBootstrapSignerRef: "acme/hello-norn-mysql/.github/workflows/hello-norn-mysql-bootstrap-image.yml@" + strings.Repeat("c", 40),
	}
	if got := externalFleetBootstrapSignerForPipeline(config); got != config.ExternalFleetAdmissionBootstrapSignerRef {
		t.Fatalf("complete exact bridge bootstrap signer = %q", got)
	}
	config.ExternalFleetAdmissionBootstrapSignerRef = "acme/hello-norn-mysql/.github/workflows/release.yml@" + strings.Repeat("c", 40)
	if got := externalFleetBootstrapSignerForPipeline(config); got != "" {
		t.Fatalf("non-bootstrap workflow widened pipeline trust: %q", got)
	}
	config.ExternalFleetAdmissionBootstrapSignerRef = "acme/hello-norn-mysql/.github/workflows/hello-norn-mysql-bootstrap-image.yml@" + strings.Repeat("c", 40)
	config.ReleaseAttestationWorkflowRefs = []string{config.ExternalFleetAdmissionBootstrapSignerRef}
	if got := externalFleetBootstrapSignerForPipeline(config); got != "" {
		t.Fatalf("normal signer allowlist overlap widened bootstrap trust: %q", got)
	}
	config.ReleaseAttestationWorkflowRefs = nil
	config.ExternalFleetAdmissionRuntimeHCLSHA256 = ""
	if got := externalFleetBootstrapSignerForPipeline(config); got != "" {
		t.Fatalf("incomplete bridge widened pipeline trust: %q", got)
	}
}

func TestCatalogReadOnlyCapabilitiesHideCatalogMutations(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil)
	rec := httptest.NewRecorder()
	writeControlCapabilitiesForConfig(&config.Config{AppCatalogReadOnly: true}, rec, request)
	var capability struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &capability); err != nil {
		t.Fatal(err)
	}
	if containsCapability(capability.Features, "app-creation") || capability.Endpoints["appCreation"] != "" || capability.Endpoints["appDeployment"] != "" {
		t.Fatalf("catalog mutations advertised in readonly mode: %#v", capability)
	}
	if !containsCapability(capability.Features, "app-catalog-read-only-v1") {
		t.Fatalf("catalog readonly capability missing: %#v", capability.Features)
	}
}

func TestFleetAuthorityCapabilitiesAndRouterExposeGitHubReconcile(t *testing.T) {
	cfg := &config.Config{Profile: "production", Environment: "staging", FleetAuthorityOnly: true}
	recorder := httptest.NewRecorder()
	writeControlCapabilitiesForConfig(cfg, recorder, httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("capabilities status = %d", recorder.Code)
	}
	var capabilities struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &capabilities); err != nil {
		t.Fatal(err)
	}
	if capabilities.Endpoints["fleetGitHubReconcile"] != "/api/v1/fleet/plans/{planID}/github/reconcile" {
		t.Fatalf("reconcile endpoint not advertised: %#v", capabilities.Endpoints)
	}
	found := false
	for _, feature := range capabilities.Features {
		if feature == "fleet-github-reconcile-v1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reconcile feature not advertised: %#v", capabilities.Features)
	}
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodPost, "/api/v1/fleet/plans/plan-1/github/reconcile", nil)); got != handler.ScopeFleetOperate {
		t.Fatalf("reconcile control scope = %q, want %q", got, handler.ScopeFleetOperate)
	}
}

func containsCapability(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func TestOnlyEnrollmentStartAndExchangeArePublic(t *testing.T) {
	tests := []struct {
		method string
		path   string
		want   bool
	}{
		{http.MethodPost, "/api/v1/enrollments", true},
		{http.MethodGet, "/api/v1/enrollments", false},
		{http.MethodPost, "/api/v1/enrollments/approve", false},
		{http.MethodPost, "/api/v1/enrollments/2c91f/exchange", true},
		{http.MethodGet, "/api/v1/enrollments/2c91f/exchange", false},
	}
	for _, tt := range tests {
		req := httptest.NewRequest(tt.method, tt.path, nil)
		if got := publicEnrollmentRequest(req); got != tt.want {
			t.Errorf("%s %s public = %v, want %v", tt.method, tt.path, got, tt.want)
		}
	}
}

func TestGitHubActionsExchangePublicExceptionIsExact(t *testing.T) {
	for _, tt := range []struct {
		method, path string
		want         bool
	}{
		{http.MethodPost, "/api/v1/auth/github-actions/exchange", true},
		{http.MethodGet, "/api/v1/auth/github-actions/exchange", false},
		{http.MethodPost, "/api/v1/auth/github-actions/exchange/other", false},
	} {
		if got := publicGitHubActionsExchangeRequest(httptest.NewRequest(tt.method, tt.path, nil)); got != tt.want {
			t.Errorf("%s %s = %v, want %v", tt.method, tt.path, got, tt.want)
		}
	}
}

func TestReleaseMutationsDeferScopeToBoundHandler(t *testing.T) {
	release := httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo/releases/deployments", nil)
	if got := controlScopeForRequest(release); got != "" {
		t.Fatalf("release route global scope = %q, want handler-owned scope", got)
	}
	generic := httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo/scale", nil)
	if got := controlScopeForRequest(generic); got != handler.ScopeAPIWrite {
		t.Fatalf("generic mutation scope = %q, want api:write", got)
	}
}

func TestExactOperationReadDefersScopeToBoundHandler(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		request := httptest.NewRequest(method, "/api/v1/operations/operation-id", nil)
		if got := controlScopeForRequest(request); got != "" {
			t.Fatalf("%s exact operation global scope=%q, want handler-owned scope", method, got)
		}
	}
	for _, path := range []string{"/api/v1/operations", "/api/v1/operations/active", "/api/v1/operations/operation-id/extra", "/api/v1/operations/operation-id/cancel"} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		if got := controlScopeForRequest(request); got != handler.ScopeAPIRead {
			t.Fatalf("non-exact operation path %q scope=%q, want api:read", path, got)
		}
	}
}

func TestBearerAuthEnforcesIssuedTokenScopes(t *testing.T) {
	cfg := &config.Config{APIToken: "control-plane-token", LegacyTokenSigningUntil: time.Now().Add(time.Hour)}
	h := handler.New(nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil, nil)
	token := legacyScopedToken(t, cfg.APIToken, []string{handler.ScopeAPIRead, handler.ScopeEventsRead})
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	authenticated := bearerAuth(cfg.APIToken, h, false)(next)

	for _, tt := range []struct {
		path string
		want int
	}{
		{path: "/api/apps", want: http.StatusNoContent},
		{path: "/ws", want: http.StatusNoContent},
		{path: "/api/apps/demo/exec", want: http.StatusForbidden},
		{path: "/api/v1/platform/upgrades", want: http.StatusForbidden},
	} {
		req := httptest.NewRequest(http.MethodGet, tt.path, nil)
		req.RemoteAddr = "100.64.0.2:1234"
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		authenticated.ServeHTTP(rec, req)
		if rec.Code != tt.want {
			t.Errorf("%s status = %d, want %d; body=%s", tt.path, rec.Code, tt.want, rec.Body.String())
		}
	}
}

func legacyScopedToken(t *testing.T, secret string, scopes []string) string {
	t.Helper()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, err := json.Marshal(map[string]interface{}{
		"sub": "read client", "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
		"jti": "legacy-scoped-test", "scp": scopes,
	})
	if err != nil {
		t.Fatal(err)
	}
	unsigned := header + "." + base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(unsigned))
	return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type privateInvocationStartupStore struct {
	store.OperationStore
	keyIDs []string
}

func (s privateInvocationStartupStore) AcceptPrivateInvocation(context.Context, store.OperationAcceptance, store.PrivateInvocationInput, *store.PrivateInvocationKeyRing) (store.AcceptedOperation, error) {
	panic("unexpected private invocation acceptance during startup preflight")
}

func (s privateInvocationStartupStore) OpenPrivateInvocation(context.Context, model.Operation, *store.PrivateInvocationKeyRing) (store.PrivateInvocationInput, error) {
	panic("unexpected private invocation open during startup preflight")
}

func (s privateInvocationStartupStore) RequiredPrivateInvocationKeys(context.Context) ([]string, error) {
	return s.keyIDs, nil
}

func testEd25519Private(ch byte) string {
	return base64.RawStdEncoding.EncodeToString(bytes.Repeat([]byte{ch}, ed25519.SeedSize))
}

func testEd25519Public(ch byte) string {
	return base64.RawStdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{ch}, ed25519.SeedSize)).Public().(ed25519.PublicKey))
}

func TestFunctionV3PreviewRequiresPrivatePostgresCapability(t *testing.T) {
	if err := validateControlSecurityForBackend(&config.Config{FunctionV3PreviewEnabled: true}, startup.ControlBackendConfig{Backend: startup.BackendPostgres}); err == nil || !strings.Contains(err.Error(), "NORN_FUNCTION_V3_PREVIEW_ENABLED") {
		t.Fatalf("missing private capability err=%v", err)
	}
	if err := validateControlSecurityForBackend(&config.Config{FunctionV3PreviewEnabled: true, PrivateInvocationEnabled: true}, startup.ControlBackendConfig{Backend: startup.BackendEtcd}); err == nil || !strings.Contains(err.Error(), "NORN_FUNCTION_V3_PREVIEW_ENABLED") {
		t.Fatalf("unsupported backend err=%v", err)
	}
	if admission, claimed, err := configureFunctionV3(&config.Config{}, nil, nil, nil, nil, nil); err != nil || admission != nil || claimed != nil {
		t.Fatalf("disabled function preview admission=%v worker=%v err=%v", admission, claimed, err)
	}
	if _, _, err := configureFunctionV3(&config.Config{Profile: "production", FunctionV3PreviewEnabled: true, PrivateInvocationEnabled: true}, nil, nil, nil, nil, nil); err == nil || !strings.Contains(err.Error(), "requires private acceptance") || strings.Contains(err.Error(), "non-production") {
		t.Fatalf("production function-v3 capability err=%v", err)
	}
}

func TestFunctionInvocationRouteFailsClosedWithoutSignedRuntime(t *testing.T) {
	invoked := false
	configured := functionInvocationRoute(func(w http.ResponseWriter, _ *http.Request) {
		invoked = true
		w.WriteHeader(http.StatusAccepted)
	})
	configuredRec := httptest.NewRecorder()
	configured(configuredRec, httptest.NewRequest(http.MethodPost, "/api/apps/demo/invoke", strings.NewReader(`{"process":"resize"}`)))
	if !invoked || configuredRec.Code != http.StatusAccepted {
		t.Fatalf("configured function route invoked=%v status=%d", invoked, configuredRec.Code)
	}

	// The disabled route deliberately has no Handler or Nomad client input.
	// A request therefore cannot reach the legacy HTTP submission path.
	disabledRec := httptest.NewRecorder()
	functionInvocationRoute(nil)(disabledRec, httptest.NewRequest(http.MethodPost, "/api/apps/demo/invoke", strings.NewReader(`{"process":"resize"}`)))
	if disabledRec.Code != http.StatusServiceUnavailable || !strings.Contains(disabledRec.Body.String(), "function_invocation_unavailable") {
		t.Fatalf("disabled function route status=%d body=%s", disabledRec.Code, disabledRec.Body.String())
	}
}

func TestInvalidOperationReplayTTLStopsStartupValidation(t *testing.T) {
	for _, value := range []string{"malformed", "-1h"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("NORN_OPERATION_REPLAY_TTL", value)
			err := validateControlSecurity(config.Load())
			if err == nil || !strings.Contains(err.Error(), "NORN_OPERATION_REPLAY_TTL") {
				t.Fatalf("startup validation error = %v, want explicit replay TTL rejection", err)
			}
		})
	}
}

func TestPrivateInvocationStartupPreflightIsCapabilityGated(t *testing.T) {
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x41}, 32))
	keys := `{"current":"` + key + `","retired":"` + base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32)) + `"}`
	storeWithRetiredKey := privateInvocationStartupStore{keyIDs: []string{"retired", "current"}}

	disabled := &config.Config{PrivateInvocationKeys: "not-json"}
	if err := preflightConfiguredPrivateInvocationKeys(context.Background(), disabled, storeWithRetiredKey); err != nil {
		t.Fatalf("disabled private invocation capability preflight = %v", err)
	}

	enabled := &config.Config{PrivateInvocationEnabled: true, PrivateInvocationCurrentKeyID: "current", PrivateInvocationKeys: keys}
	if err := preflightConfiguredPrivateInvocationKeys(context.Background(), enabled, storeWithRetiredKey); err != nil {
		t.Fatalf("enabled private invocation preflight = %v", err)
	}
	if err := preflightConfiguredPrivateInvocationKeys(context.Background(), enabled, privateInvocationStartupStore{keyIDs: []string{"missing-retired"}}); err == nil || !strings.Contains(err.Error(), `"missing-retired"`) {
		t.Fatalf("missing retained key preflight = %v", err)
	}
}

func TestPrivateInvocationRuntimeConfigurationStopsStartupValidation(t *testing.T) {
	const canary = "private-invocation-runtime-canary"
	cfg := &config.Config{PrivateInvocationEnabled: true, PrivateInvocationCurrentKeyID: "current", PrivateInvocationKeys: `{"current":"` + canary + `"}`}
	err := validateControlSecurity(cfg)
	if err == nil || strings.Contains(err.Error(), canary) {
		t.Fatalf("startup validation error = %v", err)
	}
}

func TestEtcdProductionSecurityDoesNotRequirePostgreSQLDSN(t *testing.T) {
	cfg := &config.Config{Profile: "production", Environment: "production", EnvironmentExplicit: true, BindAddr: "127.0.0.1", APIToken: strings.Repeat("x", 32), AuditSigningKey: strings.Repeat("a", 32), AuditRetentionDays: 365, RequireExplicitAuth: true, StrictSecrets: true, NomadAddr: "https://nomad:4646", ConsulAddr: "https://consul:8501", DatabaseURL: "postgres://poisoned.invalid:1/never-open", RegistryURL: "registry.example.test/norn", ArtifactDenySeverities: []string{"HIGH"}, CosignPath: "/usr/bin/cosign", TrivyPath: "/usr/bin/trivy", LegacyTokenSigningUntil: time.Now().Add(-time.Hour), TrustedQualificationSigningKeys: []string{testEd25519Public('q')}, ReleaseAdmissionMode: "keyless", ReleaseAttestationIssuer: "https://token.actions.githubusercontent.com", ReleaseAttestationRepositories: []string{"owner/repo"}, ReleaseAttestationWorkflowRefs: []string{"owner/repo/.github/workflows/release.yml@" + strings.Repeat("a", 40)}, ReleaseRequireSBOM: true, GitHubActionsOIDCAudience: "norn", GitHubActionsReleaseBindings: []string{"demo=owner/repo@1@2"}, GitHubActionsOIDCJWKSURL: "https://token.actions.githubusercontent.com/.well-known/jwks", GitHubActionsAllowedRepositories: []string{"owner/repo@1@2"}, GitHubActionsAllowedWorkflowRefs: []string{"owner/repo/.github/workflows/release.yml@" + strings.Repeat("a", 40)}, GitHubActionsAllowedRefs: []string{"refs/tags/v*"}, GitHubActionsAllowedEvents: []string{"push"}, GitHubActionsAllowedApps: []string{"demo"}, GitHubActionsAllowedEnvironments: []string{"production"}, GitHubActionsDefaultBranch: "main"}
	etcdBackend := startup.ControlBackendConfig{Backend: startup.BackendEtcd, EtcdEndpoints: []string{"https://etcd.example.test:2379"}, EtcdCAFile: "/no/such/ca.pem", EtcdCertFile: "/no/such/cert.pem", EtcdKeyFile: "/no/such/key.pem", EtcdUsername: "norn", EtcdPassword: "secret"}
	if err := validateControlSecurityForBackend(cfg, etcdBackend); err == nil || !strings.Contains(err.Error(), startup.EtcdCAFileEnv) || strings.Contains(err.Error(), "PostgreSQL") {
		t.Fatalf("production etcd validation should reach its transport check before PostgreSQL: %v", err)
	}
	if err := validateControlSecurityForBackend(cfg, startup.ControlBackendConfig{Backend: startup.BackendPostgres}); err == nil || !strings.Contains(err.Error(), "PostgreSQL") {
		t.Fatalf("postgres security error = %v, want PostgreSQL DSN rejection", err)
	}
}

func TestQualificationKeysStaySeparateFromRetainedAuditKeys(t *testing.T) {
	formerAuditKey := strings.Repeat("p", 32)
	cfg := &config.Config{AuditSigningKey: strings.Repeat("a", 32), AuditPreviousSigningKeys: []string{formerAuditKey}}
	if !qualificationKeyOverlapsAuditKeys(cfg, formerAuditKey) {
		t.Fatal("retained previous audit key was accepted as qualification key material")
	}
	if qualificationKeyOverlapsAuditKeys(cfg, strings.Repeat("q", 32)) {
		t.Fatal("purpose-separated qualification key was rejected")
	}
}

func TestWorkPilotAuthorityBinding(t *testing.T) {
	c := fleetAuthorityOnlyTestConfig(t)
	c.GitHubActionsFleetAllowedEnvironments = []string{"work-pilot"}
	c.GitHubActionsAllowedEvents = []string{"push", "workflow_dispatch", "workflow_run"}
	c.FleetGitHubPilotRunID = "pilot123456"
	if validateControlSecurity(c) == nil {
		t.Fatal("accepted staging config")
	}
	c.FleetGitHubConfigPath = "environments/disposable/fleet/nyc3/cluster.yaml"
	if err := validateControlSecurity(c); err != nil {
		t.Fatal(err)
	}
	c.FleetGitHubPilotRunID = ""
	if validateControlSecurity(c) == nil {
		t.Fatal("accepted missing run")
	}
}
