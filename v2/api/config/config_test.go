package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOperationReplayTTLIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_OPERATION_REPLAY_TTL", "")
	if got := Load().OperationReplayTTL; got != 0 {
		t.Fatalf("default operation replay TTL = %s", got)
	}
	t.Setenv("NORN_OPERATION_REPLAY_TTL", "720h")
	if got := Load().OperationReplayTTL; got != 30*24*time.Hour {
		t.Fatalf("operation replay TTL = %s", got)
	}
	for _, value := range []string{"malformed", "-1h"} {
		t.Setenv("NORN_OPERATION_REPLAY_TTL", value)
		if got := Load().OperationReplayTTL; got >= 0 {
			t.Fatalf("invalid operation replay TTL %q did not fail closed: %s", value, got)
		}
	}
	t.Setenv("NORN_OPERATION_REPLAY_TTL", "0")
	if got := Load().OperationReplayTTL; got != 0 {
		t.Fatalf("explicit zero operation replay TTL = %s", got)
	}
}

func TestReleaseAttestationLimitDistinguishesUnsetFromExplicitZero(t *testing.T) {
	const key = "NORN_EVIDENCE_RESERVE_MAX_RELEASE_ATTESTATION_BYTES"
	previous, wasSet := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if wasSet {
			_ = os.Setenv(key, previous)
		} else {
			_ = os.Unsetenv(key)
		}
	})
	if cfg := Load(); cfg.EvidenceReserveAttestSet || cfg.EvidenceReserveAttestBytes != 0 {
		t.Fatalf("unset attestation limit = set %v bytes %d", cfg.EvidenceReserveAttestSet, cfg.EvidenceReserveAttestBytes)
	}
	t.Setenv(key, "0")
	if cfg := Load(); !cfg.EvidenceReserveAttestSet || cfg.EvidenceReserveAttestBytes != 0 {
		t.Fatalf("explicit zero attestation limit = set %v bytes %d", cfg.EvidenceReserveAttestSet, cfg.EvidenceReserveAttestBytes)
	}
}

func TestPrivateInvocationKeyRingRuntimeConfig(t *testing.T) {
	t.Setenv("NORN_PRIVATE_INVOCATION_ENABLED", "true")
	t.Setenv("NORN_FUNCTION_V3_PREVIEW_ENABLED", "true")
	t.Setenv("NORN_PRIVATE_INVOCATION_CURRENT_KEY_ID", "invocation-2026-09")
	t.Setenv("NORN_PRIVATE_INVOCATION_KEYS", `{"invocation-2026-09":"base64-key-material"}`)
	cfg := Load()
	if !cfg.PrivateInvocationEnabled || !cfg.FunctionV3PreviewEnabled || cfg.PrivateInvocationCurrentKeyID != "invocation-2026-09" || cfg.PrivateInvocationKeys == "" {
		t.Fatal("private invocation runtime configuration was not loaded")
	}
}

func TestWorkloadReleaseInputKeyRingRuntimeConfig(t *testing.T) {
	t.Setenv("NORN_WORKLOAD_RELEASE_INPUTS_ENABLED", "true")
	t.Setenv("NORN_WORKLOAD_RELEASE_INPUT_CURRENT_KEY_ID", "release-2026-11")
	t.Setenv("NORN_WORKLOAD_RELEASE_INPUT_KEYS", `{"release-2026-11":"base64-key-material"}`)
	cfg := Load()
	if !cfg.WorkloadReleaseInputsEnabled || cfg.WorkloadReleaseInputCurrentKeyID != "release-2026-11" || cfg.WorkloadReleaseInputKeys == "" {
		t.Fatal("workload release input key-ring configuration was not loaded")
	}
}

func TestLegacyTokenSigningDeadline(t *testing.T) {
	t.Setenv("NORN_LEGACY_TOKEN_SIGNING_UNTIL", "2026-08-10T12:00:00Z")
	if got := Load().LegacyTokenSigningUntil; !got.Equal(time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("LegacyTokenSigningUntil = %s", got)
	}
	t.Setenv("NORN_LEGACY_TOKEN_SIGNING_UNTIL", "not-a-time")
	if got := Load().LegacyTokenSigningUntil; !got.IsZero() {
		t.Fatalf("invalid deadline should fail closed, got %s", got)
	}
}

func TestEnvironmentTracksWhetherTheReleaseLaneWasExplicitlyConfigured(t *testing.T) {
	previous, wasSet := os.LookupEnv("NORN_ENVIRONMENT")
	if err := os.Unsetenv("NORN_ENVIRONMENT"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if wasSet {
			_ = os.Setenv("NORN_ENVIRONMENT", previous)
		} else {
			_ = os.Unsetenv("NORN_ENVIRONMENT")
		}
	})
	if cfg := Load(); cfg.EnvironmentExplicit || cfg.Environment != "development" {
		t.Fatalf("omitted environment = %#v", cfg)
	}
	t.Setenv("NORN_ENVIRONMENT", "staging")
	if cfg := Load(); !cfg.EnvironmentExplicit || cfg.Environment != "staging" {
		t.Fatalf("explicit staging environment = %#v", cfg)
	}
}

func TestAppCatalogReadOnlyConfig(t *testing.T) {
	t.Setenv("NORN_APP_CATALOG_READ_ONLY", "true")
	if !Load().IsAppCatalogReadOnly() {
		t.Fatal("NORN_APP_CATALOG_READ_ONLY=true was not loaded")
	}
}

func TestFleetEtcdExecutorIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_ETCD_EXECUTOR_ENABLED", "")
	if cfg := Load(); cfg.FleetEtcdExecutorEnabled {
		t.Fatal("etcd Fleet executor enabled by default")
	}
	t.Setenv("NORN_FLEET_ETCD_EXECUTOR_ENABLED", "true")
	if cfg := Load(); !cfg.FleetEtcdExecutorEnabled {
		t.Fatal("explicit etcd Fleet executor flag was not enabled")
	}
}

func TestHashiCorpTLSVerificationEnvironment(t *testing.T) {
	t.Setenv("NOMAD_SKIP_VERIFY", "true")
	t.Setenv("CONSUL_HTTP_SSL_VERIFY", "false")
	cfg := Load()
	if !cfg.NomadTLSSkipVerify || !cfg.ConsulTLSSkipVerify {
		t.Fatalf("TLS verification flags = nomad:%v consul:%v, want both insecure", cfg.NomadTLSSkipVerify, cfg.ConsulTLSSkipVerify)
	}
}

func TestAuditVerificationKeyRotationConfig(t *testing.T) {
	t.Setenv("NORN_AUDIT_SIGNING_KEY", strings.Repeat("n", 32))
	t.Setenv("NORN_AUDIT_PREVIOUS_SIGNING_KEYS", strings.Repeat("a", 32)+", "+strings.Repeat("b", 32))
	t.Setenv("NORN_AUDIT_RETENTION_DAYS", "")
	cfg := Load()
	if len(cfg.AuditPreviousSigningKeys) != 2 || cfg.AuditPreviousSigningKeys[1] != strings.Repeat("b", 32) || cfg.AuditRetentionDays != 365 {
		t.Fatalf("previous audit keys were not parsed: %d", len(cfg.AuditPreviousSigningKeys))
	}
}

func TestFleetGitHubAppConfig(t *testing.T) {
	t.Setenv("NORN_FLEET_GITHUB_APP_ID", "Iv1.client")
	t.Setenv("NORN_FLEET_GITHUB_INSTALLATION_ID", "12345")
	t.Setenv("NORN_FLEET_GITHUB_PRIVATE_KEY_FILE", "/etc/norn/fleet.pem")
	t.Setenv("NORN_FLEET_GITHUB_REPOSITORY", "acme/norn-fleet")
	t.Setenv("NORN_FLEET_GITHUB_ENVIRONMENT", "staging")
	t.Setenv("NORN_FLEET_GITHUB_CONFIG_PATH", "environments/production/nyc3/cluster.yaml")
	t.Setenv("NORN_FLEET_GITHUB_PILOT_RUN_ID", "pilot20260907")
	cfg := Load()
	if cfg.FleetGitHubAppID != "Iv1.client" || cfg.FleetGitHubInstallationID != 12345 || cfg.FleetGitHubEnvironment != "staging" || cfg.FleetGitHubPilotRunID != "pilot20260907" || cfg.FleetGitHubApplyWorkflow != "apply.yml" {
		t.Fatalf("fleet GitHub config = %#v", cfg)
	}
	t.Setenv("NORN_FLEET_GITHUB_INSTALLATION_ID", "invalid")
	if got := Load().FleetGitHubInstallationID; got != 0 {
		t.Fatalf("invalid installation ID should fail closed, got %d", got)
	}
}

func TestFleetOfflineReservationIsExplicitAndDisabledByDefault(t *testing.T) {
	for _, key := range []string{"NORN_FLEET_OFFLINE_RESERVATION_ENABLED", "NORN_FLEET_OFFLINE_OWNER_KEY_ID", "NORN_FLEET_OFFLINE_OWNER_PUBLIC_KEY_FILE", "NORN_FLEET_OFFLINE_EVIDENCE_VERIFIER_URL", "NORN_FLEET_OFFLINE_EVIDENCE_TOKEN_FILE"} {
		t.Setenv(key, "")
	}
	if cfg := Load(); cfg.FleetOfflineReservationEnabled {
		t.Fatal("offline reservation enabled by default")
	}
	t.Setenv("NORN_FLEET_OFFLINE_RESERVATION_ENABLED", "true")
	t.Setenv("NORN_FLEET_OFFLINE_OWNER_KEY_ID", "owner-2026")
	t.Setenv("NORN_FLEET_OFFLINE_OWNER_PUBLIC_KEY_FILE", "/etc/norn/offline-owner.pub")
	t.Setenv("NORN_FLEET_OFFLINE_EVIDENCE_VERIFIER_URL", "https://evidence.internal/")
	t.Setenv("NORN_FLEET_OFFLINE_EVIDENCE_TOKEN_FILE", "/run/secrets/offline-evidence-token")
	cfg := Load()
	if !cfg.FleetOfflineReservationEnabled || cfg.FleetOfflineOwnerKeyID != "owner-2026" || cfg.FleetOfflineEvidenceVerifierURL != "https://evidence.internal" || cfg.FleetOfflineEvidenceTokenFile == "" {
		t.Fatalf("offline reservation config = %#v", cfg)
	}
}

func TestFleetOfflineEffectV2IsExplicitAndDisabledByDefault(t *testing.T) {
	for _, key := range []string{"NORN_FLEET_OFFLINE_EFFECT_V2_ENABLED", "NORN_FLEET_OFFLINE_EFFECT_V2_VERIFIER_URL", "NORN_FLEET_OFFLINE_EFFECT_V2_TOKEN_FILE"} {
		t.Setenv(key, "")
	}
	if cfg := Load(); cfg.FleetOfflineEffectV2Enabled {
		t.Fatal("offline effect v2 enabled by default")
	}
	t.Setenv("NORN_FLEET_OFFLINE_EFFECT_V2_ENABLED", "true")
	t.Setenv("NORN_FLEET_OFFLINE_EFFECT_V2_VERIFIER_URL", "https://effect-evidence.internal/")
	t.Setenv("NORN_FLEET_OFFLINE_EFFECT_V2_TOKEN_FILE", "/run/secrets/offline-effect-v2-token")
	cfg := Load()
	if !cfg.FleetOfflineEffectV2Enabled || cfg.FleetOfflineEffectV2VerifierURL != "https://effect-evidence.internal" || cfg.FleetOfflineEffectV2TokenFile == "" {
		t.Fatalf("offline effect v2 config = %#v", cfg)
	}
}

func TestFleetAppDeleteCoPermitIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_APP_DELETE_CO_PERMIT_ENABLED", "")
	if Load().FleetAppDeleteCoPermitEnabled {
		t.Fatal("app delete co-permit enabled by default")
	}
	t.Setenv("NORN_FLEET_APP_DELETE_CO_PERMIT_ENABLED", "true")
	if !Load().FleetAppDeleteCoPermitEnabled {
		t.Fatal("explicit app delete co-permit gate was ignored")
	}
}

func TestFleetSavedPlanEffectIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_SAVED_PLAN_EFFECT_ENABLED", "")
	if Load().FleetSavedPlanEffectEnabled {
		t.Fatal("saved plan effect enabled by default")
	}
	t.Setenv("NORN_FLEET_SAVED_PLAN_EFFECT_ENABLED", "true")
	if !Load().FleetSavedPlanEffectEnabled {
		t.Fatal("explicit saved plan effect gate was ignored")
	}
}

func TestFleetCreateRoutesAreExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_CREATE_ENABLED", "")
	if Load().FleetCreateEnabled {
		t.Fatal("fresh Fleet create routes enabled by default")
	}
	t.Setenv("NORN_FLEET_CREATE_ENABLED", "true")
	if !Load().FleetCreateEnabled {
		t.Fatal("explicit fresh Fleet create gate was ignored")
	}
}

func TestFleetOfflineVerifierReadIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_OFFLINE_VERIFIER_READ_ENABLED", "")
	if cfg := Load(); cfg.FleetOfflineVerifierReadEnabled {
		t.Fatal("offline verifier read enabled by default")
	}
	t.Setenv("NORN_FLEET_OFFLINE_VERIFIER_READ_ENABLED", "true")
	if cfg := Load(); !cfg.FleetOfflineVerifierReadEnabled {
		t.Fatal("explicit offline verifier read was not enabled")
	}
}

func TestFleetProtectedTerminalVerifierReadIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_PROTECTED_TERMINAL_VERIFIER_READ_ENABLED", "")
	if cfg := Load(); cfg.FleetProtectedTerminalVerifierReadEnabled {
		t.Fatal("protected terminal verifier read enabled by default")
	}
	t.Setenv("NORN_FLEET_PROTECTED_TERMINAL_VERIFIER_READ_ENABLED", "true")
	if cfg := Load(); !cfg.FleetProtectedTerminalVerifierReadEnabled {
		t.Fatal("explicit protected terminal verifier read was ignored")
	}
}

func TestFleetExternalRemovalVerifierIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_VERIFIER_ENABLED", "")
	if cfg := Load(); cfg.FleetExternalRemovalVerifierEnabled {
		t.Fatal("external removal verifier enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_VERIFIER_ENABLED", "true")
	if cfg := Load(); !cfg.FleetExternalRemovalVerifierEnabled {
		t.Fatal("external removal verifier gate ignored")
	}
}

func TestFleetExternalRemovalStageControllerIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_STAGE_CONTROLLER_ENABLED", "")
	if cfg := Load(); cfg.FleetExternalRemovalStageControllerEnabled {
		t.Fatal("stage controller enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_STAGE_CONTROLLER_ENABLED", "true")
	if cfg := Load(); !cfg.FleetExternalRemovalStageControllerEnabled {
		t.Fatal("stage controller gate ignored")
	}
}

func TestFleetLifecyclePlanVerifierIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_PLAN_VERIFIER_ENABLED", "")
	if cfg := Load(); cfg.FleetLifecyclePlanVerifierEnabled {
		t.Fatal("lifecycle plan verifier enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_PLAN_VERIFIER_ENABLED", "true")
	if cfg := Load(); !cfg.FleetLifecyclePlanVerifierEnabled {
		t.Fatal("lifecycle plan verifier gate ignored")
	}
}

func TestFleetLifecycleTopologyDraftIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_TOPOLOGY_DRAFT_ENABLED", "")
	if Load().FleetLifecycleTopologyDraftEnabled {
		t.Fatal("lifecycle topology draft enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_TOPOLOGY_DRAFT_ENABLED", "true")
	if !Load().FleetLifecycleTopologyDraftEnabled {
		t.Fatal("lifecycle topology draft gate ignored")
	}
}

func TestFleetLifecycleDraftRevisionIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_DRAFT_REVISION_ENABLED", "")
	if Load().FleetLifecycleDraftRevisionEnabled {
		t.Fatal("draft revision enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_DRAFT_REVISION_ENABLED", "true")
	if !Load().FleetLifecycleDraftRevisionEnabled {
		t.Fatal("draft revision gate ignored")
	}
}

func TestFleetLifecyclePlanLauncherIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_PLAN_LAUNCHER_ENABLED", "")
	if Load().FleetLifecyclePlanLauncherEnabled {
		t.Fatal("lifecycle plan launcher enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_PLAN_LAUNCHER_ENABLED", "true")
	if !Load().FleetLifecyclePlanLauncherEnabled {
		t.Fatal("lifecycle plan launcher gate ignored")
	}
}

func TestFleetTargetRegistrationActorIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_TARGET_REGISTRATION_ACTOR_ENABLED", "")
	if Load().FleetTargetRegistrationActorEnabled {
		t.Fatal("target registration actor enabled by default")
	}
	t.Setenv("NORN_FLEET_TARGET_REGISTRATION_ACTOR_ENABLED", "true")
	if !Load().FleetTargetRegistrationActorEnabled {
		t.Fatal("target registration actor gate ignored")
	}
}

func TestFleetLifecycleRequestActorIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_REQUEST_ACTOR_ENABLED", "")
	if Load().FleetLifecycleRequestActorEnabled {
		t.Fatal("lifecycle request actor enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_REQUEST_ACTOR_ENABLED", "true")
	if !Load().FleetLifecycleRequestActorEnabled {
		t.Fatal("lifecycle request actor gate ignored")
	}
}

func TestFleetLifecycleExecutionRequestIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_EXECUTION_REQUEST_ENABLED", "")
	if Load().FleetLifecycleExecutionRequestEnabled {
		t.Fatal("execution requests enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_EXECUTION_REQUEST_ENABLED", "true")
	if !Load().FleetLifecycleExecutionRequestEnabled {
		t.Fatal("execution request gate ignored")
	}
}

func TestFleetLifecycleExecutionWithdrawalIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_EXECUTION_WITHDRAWAL_ENABLED", "")
	if Load().FleetLifecycleExecutionWithdrawalEnabled {
		t.Fatal("execution withdrawal enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_EXECUTION_WITHDRAWAL_ENABLED", "true")
	if !Load().FleetLifecycleExecutionWithdrawalEnabled {
		t.Fatal("execution withdrawal gate ignored")
	}
}

func TestExternalRemovalExecutionWithdrawalIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_EXECUTION_WITHDRAWAL_ENABLED", "")
	if Load().FleetExternalRemovalExecutionWithdrawalEnabled {
		t.Fatal("external withdrawal enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_EXECUTION_WITHDRAWAL_ENABLED", "true")
	if !Load().FleetExternalRemovalExecutionWithdrawalEnabled {
		t.Fatal("external withdrawal gate ignored")
	}
}

func TestFleetExternalRemovalTerminalVerifierIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_TERMINAL_VERIFIER_ENABLED", "")
	if cfg := Load(); cfg.FleetExternalRemovalTerminalVerifierEnabled {
		t.Fatal("terminal verifier enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_TERMINAL_VERIFIER_ENABLED", "true")
	if cfg := Load(); !cfg.FleetExternalRemovalTerminalVerifierEnabled {
		t.Fatal("terminal verifier gate ignored")
	}
}

func TestGitHubActionsReleaseBindingsConfig(t *testing.T) {
	t.Setenv("NORN_GITHUB_ACTIONS_RELEASE_BINDINGS", "orders-api=acme/orders-api@123@456, billing-api=acme/billing-api@789@456")
	t.Setenv("NORN_GITHUB_ACTIONS_ALLOWED_REPOSITORIES", "acme/orders-api@123@456")
	t.Setenv("NORN_GITHUB_ACTIONS_ALLOWED_APPS", "orders-api")
	cfg := Load()
	if got, want := strings.Join(cfg.GitHubActionsReleaseBindings, ","), "orders-api=acme/orders-api@123@456,billing-api=acme/billing-api@789@456"; got != want {
		t.Fatalf("release bindings = %q, want %q", got, want)
	}
	if len(cfg.GitHubActionsAllowedRepositories) != 1 || len(cfg.GitHubActionsAllowedApps) != 1 {
		t.Fatalf("legacy settings must remain separately parsed for compatibility: %#v", cfg)
	}
}

func TestBeaconConfig(t *testing.T) {
	t.Setenv("NORN_BEACON_ENVIRONMENT", "mini")
	t.Setenv("NORN_BEACON_SINK_URL", "https://vigil.example.test/events")
	t.Setenv("NORN_BEACON_SINK_KEY_ID", "norn-mini")
	t.Setenv("NORN_BEACON_SINK_SECRET", "secret")

	cfg := Load()

	if cfg.BeaconEnvironment != "mini" {
		t.Fatalf("BeaconEnvironment = %q, want mini", cfg.BeaconEnvironment)
	}
	if cfg.BeaconSinkURL != "https://vigil.example.test/events" {
		t.Fatalf("BeaconSinkURL = %q", cfg.BeaconSinkURL)
	}
	if cfg.BeaconSinkKeyID != "norn-mini" {
		t.Fatalf("BeaconSinkKeyID = %q", cfg.BeaconSinkKeyID)
	}
	if cfg.BeaconSinkSecret != "secret" {
		t.Fatalf("BeaconSinkSecret = %q", cfg.BeaconSinkSecret)
	}
}

func TestNetworkMode(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "default", in: "", want: "local"},
		{name: "local", in: "local", want: "local"},
		{name: "tailnet", in: "tailnet", want: "tailnet"},
		{name: "tailscale alias", in: "tailscale", want: "tailnet"},
		{name: "public", in: "public", want: "public"},
		{name: "unknown", in: "other", want: "local"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := networkMode(tt.in); got != tt.want {
				t.Fatalf("networkMode(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestWorkloadConnectorIsExplicit(t *testing.T) {
	for input, want := range map[string]string{
		"": "nomad-consul", "nomad": "nomad-consul", "apple": "apple-container",
		"container": "apple-container", "unexpected": "unexpected",
	} {
		if got := workloadConnector(input); got != want {
			t.Fatalf("workloadConnector(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestDefaultUIDirUsesCurrentReleaseUI(t *testing.T) {
	home := t.TempDir()
	uiDir := filepath.Join(home, "norn", "current", "ui")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("NORN_UI_DIR", "")

	cfg := Load()

	if cfg.UIDir != uiDir {
		t.Fatalf("UIDir = %q, want %q", cfg.UIDir, uiDir)
	}
}

func TestExistingExplicitUIDirOverridesCurrentReleaseUI(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "norn", "current", "ui"), 0o755); err != nil {
		t.Fatal(err)
	}
	explicit := filepath.Join(t.TempDir(), "dist")
	if err := os.MkdirAll(explicit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(explicit, "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("NORN_UI_DIR", explicit)

	cfg := Load()

	if cfg.UIDir != explicit {
		t.Fatalf("UIDir = %q, want explicit %q", cfg.UIDir, explicit)
	}
}

func TestMissingExplicitUIDirFallsBackToCurrentReleaseUI(t *testing.T) {
	home := t.TempDir()
	uiDir := filepath.Join(home, "norn", "current", "ui")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("NORN_UI_DIR", filepath.Join(t.TempDir(), "missing"))

	cfg := Load()

	if cfg.UIDir != uiDir {
		t.Fatalf("UIDir = %q, want fallback %q", cfg.UIDir, uiDir)
	}
}

func TestExplicitUIDirWithoutIndexFallsBackToCurrentReleaseUI(t *testing.T) {
	home := t.TempDir()
	uiDir := filepath.Join(home, "norn", "current", "ui")
	if err := os.MkdirAll(uiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(uiDir, "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	explicit := filepath.Join(t.TempDir(), "dist")
	if err := os.MkdirAll(explicit, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("NORN_UI_DIR", explicit)

	cfg := Load()

	if cfg.UIDir != uiDir {
		t.Fatalf("UIDir = %q, want fallback %q", cfg.UIDir, uiDir)
	}
}

func TestRedpandaConfig(t *testing.T) {
	t.Setenv("NORN_REDPANDA_BROKERS", "127.0.0.1:9092, redpanda.service.consul:9092")
	t.Setenv("NORN_RPK_PATH", "/opt/redpanda/bin/rpk")

	cfg := Load()

	if got, want := strings.Join(cfg.RedpandaBrokers, ","), "127.0.0.1:9092,redpanda.service.consul:9092"; got != want {
		t.Fatalf("RedpandaBrokers = %q, want %q", got, want)
	}
	if cfg.RedpandaRPKPath != "/opt/redpanda/bin/rpk" {
		t.Fatalf("RedpandaRPKPath = %q", cfg.RedpandaRPKPath)
	}
}

func TestCloudflaredRuntimeConfig(t *testing.T) {
	t.Setenv("NORN_CLOUDFLARED_BIN", "/custom/cloudflared")
	t.Setenv("NORN_CLOUDFLARED_LAUNCH_LABEL", "com.example.cloudflared")

	cfg := Load()

	if cfg.CloudflaredBinary != "/custom/cloudflared" {
		t.Fatalf("CloudflaredBinary = %q", cfg.CloudflaredBinary)
	}
	if cfg.CloudflaredLaunchLabel != "com.example.cloudflared" {
		t.Fatalf("CloudflaredLaunchLabel = %q", cfg.CloudflaredLaunchLabel)
	}
}

func TestFleetExternalRemovalInspectorIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_INSPECTOR_ENABLED", "")
	if Load().FleetExternalRemovalInspectorEnabled {
		t.Fatal("inspector enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_INSPECTOR_ENABLED", "true")
	if !Load().FleetExternalRemovalInspectorEnabled {
		t.Fatal("inspector gate ignored")
	}
}

func TestFleetExternalRemovalHandoffObservationIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_HANDOFF_OBSERVATION_ENABLED", "")
	if Load().FleetExternalRemovalHandoffObservationEnabled {
		t.Fatal("handoff observation enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_HANDOFF_OBSERVATION_ENABLED", "true")
	if !Load().FleetExternalRemovalHandoffObservationEnabled {
		t.Fatal("handoff observation gate ignored")
	}
}

func TestLifecycleInterruptionInspectorIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_INTERRUPTION_INSPECTOR_ENABLED", "")
	if Load().FleetLifecycleInterruptionInspectorEnabled {
		t.Fatal("inspector enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_INTERRUPTION_INSPECTOR_ENABLED", "true")
	if !Load().FleetLifecycleInterruptionInspectorEnabled {
		t.Fatal("inspector gate ignored")
	}
}

func TestFleetLifecycleApprovalChallengeIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_APPROVAL_CHALLENGE_ENABLED", "")
	if Load().FleetLifecycleApprovalChallengeEnabled {
		t.Fatal("approval challenge enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_APPROVAL_CHALLENGE_ENABLED", "true")
	if !Load().FleetLifecycleApprovalChallengeEnabled {
		t.Fatal("approval challenge gate ignored")
	}
}

func TestFleetLifecycleApprovalReviewVerifierIsDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_APPROVAL_REVIEW_VERIFIER_ENABLED", "")
	if Load().FleetLifecycleApprovalReviewVerifierEnabled {
		t.Fatal("approval review verifier enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_APPROVAL_REVIEW_VERIFIER_ENABLED", "true")
	if !Load().FleetLifecycleApprovalReviewVerifierEnabled {
		t.Fatal("approval review verifier gate ignored")
	}
}

func TestFleetLifecycleExecutionVerifierIsDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_EXECUTION_VERIFIER_ENABLED", "")
	if Load().FleetLifecycleExecutionVerifierEnabled {
		t.Fatal("execution verifier enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_EXECUTION_VERIFIER_ENABLED", "true")
	if !Load().FleetLifecycleExecutionVerifierEnabled {
		t.Fatal("execution verifier gate ignored")
	}
}

func TestFleetLifecycleTerminalVerifierIsDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_TERMINAL_VERIFIER_ENABLED", "")
	if Load().FleetLifecycleTerminalVerifierEnabled {
		t.Fatal("terminal verifier enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_TERMINAL_VERIFIER_ENABLED", "true")
	if !Load().FleetLifecycleTerminalVerifierEnabled {
		t.Fatal("terminal verifier gate ignored")
	}
}

func TestExternalRemovalInterruptionInspectorDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_INTERRUPTION_INSPECTOR_ENABLED", "")
	if Load().FleetExternalRemovalInterruptionInspectorEnabled {
		t.Fatal("interruption inspector enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_INTERRUPTION_INSPECTOR_ENABLED", "true")
	if !Load().FleetExternalRemovalInterruptionInspectorEnabled {
		t.Fatal("interruption inspector gate ignored")
	}
}

func TestFleetExternalRemovalRefreshInputIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_REFRESH_INPUT_ENABLED", "")
	if Load().FleetExternalRemovalRefreshInputEnabled {
		t.Fatal("refresh inputs enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_REFRESH_INPUT_ENABLED", "true")
	if !Load().FleetExternalRemovalRefreshInputEnabled {
		t.Fatal("refresh input flag ignored")
	}
}

func TestFleetExternalRemovalCatalogIntentIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_CATALOG_INTENT_ENABLED", "")
	if Load().FleetExternalRemovalCatalogIntentEnabled {
		t.Fatal("catalog intent enabled by default")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_CATALOG_INTENT_ENABLED", "true")
	if !Load().FleetExternalRemovalCatalogIntentEnabled {
		t.Fatal("catalog intent flag not enabled")
	}
}

func TestFleetLifecycleClaimRetirementIsExplicitAndDisabledByDefault(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_EXECUTION_CLAIM_RETIREMENT_ENABLED", "")
	if Load().FleetLifecycleExecutionClaimRetirementEnabled {
		t.Fatal("claim retirement enabled by default")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_EXECUTION_CLAIM_RETIREMENT_ENABLED", "true")
	if !Load().FleetLifecycleExecutionClaimRetirementEnabled {
		t.Fatal("claim retirement opt-in ignored")
	}
}

func TestFleetLifecycleProtectionDetailsDefaultOff(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_PROTECTION_DETAILS_ENABLED", "")
	if Load().FleetLifecycleProtectionDetailsEnabled {
		t.Fatal("protection details default on")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_PROTECTION_DETAILS_ENABLED", "true")
	if !Load().FleetLifecycleProtectionDetailsEnabled {
		t.Fatal("protection details did not enable")
	}
}

func TestFleetLifecycleStateReviewDiagnosticDefaultOff(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_STATE_REVIEW_DIAGNOSTIC_ENABLED", "")
	if Load().FleetLifecycleStateReviewDiagnosticEnabled {
		t.Fatal("state review diagnostic default on")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_STATE_REVIEW_DIAGNOSTIC_ENABLED", "true")
	if !Load().FleetLifecycleStateReviewDiagnosticEnabled {
		t.Fatal("state review diagnostic did not enable")
	}
}

func TestFleetLifecyclePlanInputDiagnosticDefaultOff(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_PLAN_INPUT_DIAGNOSTIC_ENABLED", "")
	if Load().FleetLifecyclePlanInputDiagnosticEnabled {
		t.Fatal("plan input diagnostic default on")
	}
	t.Setenv("NORN_FLEET_LIFECYCLE_PLAN_INPUT_DIAGNOSTIC_ENABLED", "true")
	if !Load().FleetLifecyclePlanInputDiagnosticEnabled {
		t.Fatal("plan input diagnostic did not enable")
	}
}

func TestFleetExternalRemovalMarkerRequestDefaultOff(t *testing.T) {
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_MARKER_REQUEST_ENABLED", "")
	if Load().FleetExternalRemovalMarkerRequestEnabled {
		t.Fatal("marker requests must default off")
	}
	t.Setenv("NORN_FLEET_EXTERNAL_REMOVAL_MARKER_REQUEST_ENABLED", "true")
	if !Load().FleetExternalRemovalMarkerRequestEnabled {
		t.Fatal("explicit marker request gate was ignored")
	}
}
