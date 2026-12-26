package config

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// #nosec G101 -- this is a compatibility expiry timestamp, not a credential.
const defaultLegacyTokenSigningUntil = "2026-08-15T00:00:00Z"

type Config struct {
	Profile string
	// FleetAuthorityOnly runs a management control plane that exposes only
	// Fleet, auth, health, and durable-operation surfaces. It deliberately has
	// no workload connector, release pipeline, scheduler watchers, or workers.
	FleetAuthorityOnly bool
	// FleetEtcdExecutorEnabled activates the controller-run Fleet executor lane
	// on the etcd runtime. It defaults off and startup requires the GitHub App
	// and Fleet reconciler before any executor route is mounted or advertised.
	FleetEtcdExecutorEnabled bool
	// FleetAppDeleteCoPermitEnabled mounts the one-use Norn co-permit route.
	// It grants no provider authority and is disabled unless explicitly enabled.
	FleetAppDeleteCoPermitEnabled bool
	// FleetSavedPlanEffectEnabled mounts the default-off, attempt-bound
	// saved-OpenTofu-plan contraction adapter. It is not the raw DELETE lane.
	FleetSavedPlanEffectEnabled bool
	// FleetExternalRemovalVerifierEnabled exposes only the dedicated verifier's
	// default-off start marker route; it does not enable provider effects.
	FleetExternalRemovalVerifierEnabled              bool
	FleetExternalRemovalExecutionEnabled             bool
	FleetExternalRemovalExecutionWithdrawalEnabled   bool
	FleetExternalRemovalStageControllerEnabled       bool
	FleetExternalRemovalRefreshInputEnabled          bool
	FleetLifecyclePlanVerifierEnabled                bool
	FleetLifecycleTopologyDraftEnabled               bool
	FleetLifecycleDraftRevisionEnabled               bool
	FleetLifecycleStateReviewDiagnosticEnabled       bool
	FleetLifecyclePlanInputDiagnosticEnabled         bool
	FleetLifecyclePlanLauncherEnabled                bool
	FleetLifecycleApprovalChallengeEnabled           bool
	FleetLifecycleApprovalReviewVerifierEnabled      bool
	FleetContainedReviewVerifierEnabled              bool
	FleetContainedReviewPublicKey                    string
	FleetLifecycleExecutionVerifierEnabled           bool
	FleetLifecycleExecutionRequestEnabled            bool
	FleetLifecycleProtectionDetailsEnabled           bool
	FleetLifecycleRequestActorEnabled                bool
	FleetTargetRegistrationActorEnabled              bool
	FleetLifecycleExecutionClaimRetirementEnabled    bool
	FleetLifecycleExecutionWithdrawalEnabled         bool
	FleetLifecycleTerminalVerifierEnabled            bool
	FleetExternalRemovalTerminalVerifierEnabled      bool
	FleetExternalRemovalInspectorEnabled             bool
	FleetExternalRemovalCatalogIntentEnabled         bool
	FleetExternalRemovalHandoffObservationEnabled    bool
	FleetExternalRemovalMarkerRequestEnabled         bool
	FleetExternalRemovalInterruptionInspectorEnabled bool
	FleetLifecycleInterruptionInspectorEnabled       bool
	// FleetLifecycleWorkload* pins the one lifecycle target and application
	// contract eligible for historical workload observation. The verifier route
	// remains absent unless both values are already in their exact canonical
	// form and every scoped-terminal gate is also enabled.
	FleetLifecycleWorkloadTargetID       string
	FleetLifecycleWorkloadContractSHA256 string
	// FleetCreateEnabled exposes default-off pre-registration Fleet intent,
	// dispatch, attempt, admission, recovery, grant, receipt, and target-handoff
	// routes. It does not enable a provider executor or provider effects.
	FleetCreateEnabled bool
	// FleetSavedPlanProjection* is a separate service-owned Ed25519 signing key
	// for the non-authorizing Fleet inbox projection. It must never reuse the
	// audit HMAC or an Actions/provider credential; the configured service UID
	// must own the key and the running Norn process.
	FleetSavedPlanProjectionPrivateKeyFile  string
	FleetSavedPlanProjectionPublicKeySHA256 string
	FleetSavedPlanProjectionSignerUID       int
	// FleetPlatformReleaseIntentEnabled exposes durable, effect-free platform
	// release intent records. The platform release executor has a separate gate.
	FleetPlatformReleaseIntentEnabled bool
	// Recovery is an independently gated effect authorization path.
	FleetPlatformRecoveryEnabled bool
	// Separate pinned keys preserve operator intent approval and management
	// effect completion as independent signed authorities at genesis import.
	FleetPlatformGenesisIntentPublicKeyFile     string
	FleetPlatformGenesisCompletionPublicKeyFile string
	// Recovery requires a separate root-owned supervisor signer. Without both
	// pin and ID the recovery routes are absent.
	FleetPlatformRecoverySupervisorPublicKeyFile string
	FleetPlatformRecoverySupervisorID            string
	// Environment is the release lane, deliberately separate from Profile.
	Environment string
	// EnvironmentExplicit distinguishes an omitted variable (which defaults to
	// development) from an intentional release-lane configuration.
	EnvironmentExplicit     bool
	Port                    string
	BindAddr                string
	PairingLoopbackListener bool
	DatabaseURL             string
	UIDir                   string
	AppsDir                 string
	// AppCatalogReadOnly prevents API mutations of the checked-out app catalog.
	// It is explicit because a root-owned catalog must not rely on permission
	// errors to define the control-plane contract.
	AppCatalogReadOnly bool
	FleetConfig        string // checked-out norn-fleet Cluster document; read-only to Norn
	// FleetGitHubApp configures an installation-scoped GitHub App used only to
	// open reviewed fleet pull requests and dispatch the protected apply
	// workflow. Provider and Terraform state credentials remain in GitHub.
	FleetGitHubAppID          string
	FleetGitHubInstallationID int64
	FleetGitHubPrivateKeyFile string
	FleetGitHubRepository     string
	// FleetGitHubEnvironment is the only GitHub Environment this control plane
	// may dispatch. It is never inferred from a workflow default.
	FleetGitHubEnvironment   string
	FleetGitHubDefaultBranch string
	FleetGitHubConfigPath    string
	FleetGitHubPilotRunID    string
	FleetGitHubPlanWorkflow  string
	FleetGitHubApplyWorkflow string
	// FleetGitHubRecoverWorkflow names the recovery workflow ObserveRecoverRun
	// verifies release and Q11 stop-check evidence against (WP5/WP8a). It must
	// differ from FleetGitHubApplyWorkflow; githubapp.New defaults it to
	// "recover.yml" when empty.
	FleetGitHubRecoverWorkflow string
	// FleetLegacyRecoveryHeadBinding is an operator-audited, incident-specific
	// binding for a recovery attempt created before its workflow head was
	// recorded separately from the reviewed plan commit. Empty by default.
	FleetLegacyRecoveryHeadBinding string
	// FleetOfflineReservation* enables the owner-approved offline reservation
	// admission surface. It is disabled by default and requires both a pinned
	// Ed25519 owner key and a separately credentialed evidence verifier.
	FleetOfflineReservationEnabled  bool
	FleetOfflineOwnerKeyID          string
	FleetOfflineOwnerPublicKeyFile  string
	FleetOfflineEvidenceVerifierURL string
	FleetOfflineEvidenceTokenFile   string
	// FleetOfflineEffectV2* enables the server-owned evidence adapter for the
	// app-03 work-staging offline effect lifecycle. It is a separate activation
	// gate and credential from reservation admission so enabling reservations
	// cannot accidentally enable provider deletion.
	FleetOfflineEffectV2Enabled     bool
	FleetOfflineVerifierReadEnabled bool
	// FleetProtectedTerminalVerifierReadEnabled exposes a read-only, narrowly
	// scoped terminal-receipt projection for an independent verifier. It is
	// disabled unless explicitly enabled.
	FleetProtectedTerminalVerifierReadEnabled bool
	FleetOfflineEffectV2VerifierURL           string
	FleetOfflineEffectV2TokenFile             string
	FleetGitHubAPIBaseURL                     string
	GitToken                                  string
	GitSSHKey                                 string
	APIToken                                  string
	// RequireExplicitAuth disables compatibility access based only on a direct
	// loopback peer or a temporary IP grant.
	RequireExplicitAuth      bool
	StrictSecrets            bool
	AuditSigningKey          string
	AuditPreviousSigningKeys []string
	AuditRetentionDays       int
	// ControlAuthority optionally pins this process to the durable database authority UUID.
	ControlAuthority string
	// Zero OperationReplayTTL retains indefinite request-identity replay.
	OperationReplayTTL time.Duration
	// Private invocation is opt-in and uses a key ring separate from audit keys.
	PrivateInvocationEnabled         bool
	FunctionV3PreviewEnabled         bool
	PrivateInvocationCurrentKeyID    string
	PrivateInvocationKeys            string
	WorkloadReleaseInputsEnabled     bool
	WorkloadReleaseInputCurrentKeyID string
	WorkloadReleaseInputKeys         string
	QualificationSigningKey          string
	TrustedQualificationSigningKeys  []string
	GitHubActionsOIDCAudience        string
	GitHubActionsOIDCJWKSURL         string
	// GitHubActionsAllowedRepositories is retained only to parse legacy
	// configuration. It is not authorization for any release lane; use
	// GitHubActionsReleaseBindings instead.
	GitHubActionsAllowedRepositories []string
	// GitHubActionsReleaseBindings maps exactly one Norn app to one immutable
	// GitHub repository identity: app=owner/repo@repositoryID@ownerID.
	// Separate app/repository lists are not authorization for release lanes.
	GitHubActionsReleaseBindings     []string
	GitHubActionsAllowedWorkflowRefs []string
	GitHubActionsAllowedRefs         []string
	GitHubActionsAllowedEvents       []string
	// GitHubActionsAllowedApps is retained only to parse legacy configuration.
	// It is not authorization for any release lane; use
	// GitHubActionsReleaseBindings instead.
	GitHubActionsAllowedApps            []string
	GitHubActionsAllowedEnvironments    []string
	GitHubActionsDefaultBranch          string
	GitHubActionsTokenTTL               time.Duration
	AllowDevelopmentGitHubActionsOIDC   bool
	GitHubActionsFleetAllowedRepository string
	// Direct workflow_ref claims carry their branch ref, so entries use
	// owner/repo/.github/workflows/file.yml@<full workflow_sha>. Authorization
	// matches the claimed path and immutable workflow_sha independently.
	GitHubActionsFleetAllowedWorkflowRefs []string
	GitHubActionsFleetAllowedEnvironments []string
	GitHubActionsFleetAllowedIntents      []string
	// ExternalFleetAdmission* is an intentionally narrow staging escape hatch
	// for a reviewed Fleet-owned Nomad job. It is not a second generic deploy
	// API: every value is server configuration and the endpoint is unavailable
	// until every app, migration/runtime, and signer binding is present.
	ExternalFleetAdmissionApp                string
	ExternalFleetAdmissionNamespace          string
	ExternalFleetAdmissionRuntimeJobID       string
	ExternalFleetAdmissionRuntimeHCLSHA256   string
	ExternalFleetAdmissionMigrationJobID     string
	ExternalFleetAdmissionMigrationHCLSHA256 string
	// ExternalFleetAdmissionBootstrapSigner* is a separately reviewed,
	// immutable signer identity for the artifact-only first-image bootstrap.
	// It is not a substitute for the normal release signer allowlist.
	ExternalFleetAdmissionBootstrapSignerRef string
	// ExternalFleetVerifier* is the read-only, separately credentialed pilot
	// evidence adapter. It is intentionally all-or-nothing: partial values do
	// not enable the direct-workload admission route.
	ExternalFleetVerifierURL                   string
	ExternalFleetVerifierTokenFile             string
	ExternalFleetEvidenceRegistrationTokenFile string
	ExternalFleetGitHubVerifierAppID           string
	ExternalFleetGitHubVerifierInstallationID  int64
	ExternalFleetGitHubVerifierPrivateKeyFile  string
	ExternalFleetGitHubVerifierRepositoryIDs   []string
	ExternalFleetGitHubCLIPath                 string
	ExternalFleetPublicBaseURL                 string
	ExternalFleetEvidenceAllowedCIDRs          []string

	ReleaseAdmissionMode                   string
	ReleaseAttestationIssuer               string
	ReleaseAttestationTrustMode            string
	ReleaseAttestationRepositories         []string
	ReleaseAttestationWorkflowRefs         []string
	ReleaseRequireSBOM                     bool
	ReleaseAttestationGitHubAppID          string
	ReleaseAttestationGitHubInstallationID int64
	ReleaseAttestationGitHubPrivateKeyFile string
	ReleaseAttestationRegistryAuthFile     string
	ReleaseRegistryNodePullReady           bool
	ReleaseAttestationGitHubAPIBaseURL     string
	ReleaseAttestationGHPath               string
	// Private release signing is used by the norn-signed-private trust adapter.
	// The local pilot reads an owner-only Ed25519 key file. The kms-helper
	// backend delegates signing to an absolute operator-owned executable.
	ReleasePrivateSigningBackend     string
	ReleasePrivateSigningKeyFile     string
	ReleasePrivateKMSHelper          string
	ReleasePrivateKMSKeyID           string
	ReleasePrivateTrustedSigningKeys []string
	LegacyTokenSigningUntil          time.Time
	RegistryURL                      string // GHCR registry (e.g. ghcr.io/username)
	ArtifactSigningPublicKey         string
	ArtifactDenySeverities           []string
	CosignPath                       string
	TrivyPath                        string
	NetworkMode                      string // local, tailnet, public
	// WorkloadConnector selects the scheduler/runtime boundary. nomad-consul
	// remains the production default; apple-container is an explicit local
	// macOS connector and is never selected by auto-detection.
	WorkloadConnector string

	NomadAddr                string // Nomad API address
	ConsulAddr               string // Consul API address
	HostMetricsPrometheusURL string // Optional trusted Prometheus origin
	HostMetricsHostname      string // Exact Nomad host label; defaults to OS hostname
	IngressURL               string // Regional Traefik origin used by Cloudflared
	// ExternalIngress disables local cloudflared mutation when DNS/global edge
	// routing is owned outside this Norn process.
	ExternalIngress bool
	// These mirror the HashiCorp client environment switches so production
	// startup can reject encrypted-but-unverified control-plane transport.
	NomadTLSSkipVerify  bool
	ConsulTLSSkipVerify bool

	S3Endpoint  string
	S3AccessKey string
	S3SecretKey string
	S3Region    string
	S3UseSSL    bool
	S3Provider  string
	S3ForcePath bool

	GarageAdminEndpoint string
	GarageAdminToken    string

	RedpandaBrokers []string
	RedpandaRPKPath string

	BeaconEnvironment string
	BeaconSinkURL     string
	BeaconSinkKeyID   string
	BeaconSinkSecret  string

	AllowedOrigins     string
	CFAccessTeamDomain string
	CFAccessAUD        string

	WebhookSecret          string // NORN_WEBHOOK_SECRET
	CloudflaredConfig      string // NORN_CLOUDFLARED_CONFIG
	CloudflaredBinary      string // NORN_CLOUDFLARED_BIN
	CloudflaredLaunchLabel string // NORN_CLOUDFLARED_LAUNCH_LABEL
	CloudflareAPIToken     string // NORN_CLOUDFLARE_API_TOKEN
	CloudflareZoneID       string // NORN_CLOUDFLARE_ZONE_ID
	CloudflareLogpushToken string // NORN_CLOUDFLARE_LOGPUSH_TOKEN
	CloudflareAPIBaseURL   string // NORN_CLOUDFLARE_API_BASE_URL

	// BuildTestExecution selects how build.test commands run: "legacy-unfenced"
	// (default, v2 behaviour: direct exec, no effect fencing) or "supervised"
	// (fenced effect executor with a cgroup-v2 runner). Supervised mode has no
	// fallback; incomplete configuration fails startup.
	BuildTestExecution   string        // NORN_BUILD_TEST_EXECUTION
	BuildTestTimeout     time.Duration // NORN_BUILD_TEST_TIMEOUT
	BuildTestPath        string        // NORN_BUILD_TEST_PATH (command PATH; nothing else is inherited)
	EffectSupervisorDir  string        // NORN_EFFECT_SUPERVISOR_ROOT
	EffectSigningKey     string        // NORN_EFFECT_SIGNING_KEY
	EffectRunnerBinary   string        // NORN_EFFECT_RUNNER_BINARY (default: norn-effect-runner beside the API binary)
	EffectRunnerSHA256   string        // NORN_EFFECT_RUNNER_SHA256 (optional pin)
	EffectCgroupRoot     string        // NORN_EFFECT_CGROUP_ROOT (delegated cgroup-v2 directory)
	SnapshotExecution    string        // NORN_SNAPSHOT_EXECUTION: supervised
	SnapshotPGDumpPath   string        // NORN_SNAPSHOT_PGDUMP_PATH
	SnapshotPGDumpSHA256 string        // NORN_SNAPSHOT_PGDUMP_SHA256
	SnapshotTimeout      time.Duration // NORN_SNAPSHOT_TIMEOUT
	MigrationExecution   string        // NORN_MIGRATION_EXECUTION: supervised
	MigrationTimeout     time.Duration // NORN_MIGRATION_TIMEOUT
	// SnapshotArtifactBudgetBytes bounds all private supervised snapshot dumps.
	// It must accommodate at least one hard-capped artifact in supervised mode.
	SnapshotArtifactBudgetBytes int64 // NORN_SNAPSHOT_ARTIFACT_BUDGET_BYTES

	// DatabaseProfile selects a deployment profile in the durable database
	// catalog. It is independent of Profile (security hardening). Unset keeps
	// v2 database routing (ambient libpq by database name).
	DatabaseProfile   string // NORN_DATABASE_PROFILE
	DatabaseSecretDir string // NORN_DATABASE_SECRET_DIR (owner-only; resolves secret: references)
	// WPColdStartGate opts the qualified WordPress startup
	// path into the private MySQL writer launch fence. It deliberately defaults
	// off: ordinary app.deploy retains its rolling-deploy behavior.
	WPColdStartGate bool // NORN_WORDPRESS_VERIFIED_TLS_COLD_START_GATE

	// Evidence archive (ADR 0001). Unset directory disables archiving; the
	// default mode is shadow (archive and verify, never delete).
	EvidenceArchiveDir      string // NORN_EVIDENCE_ARCHIVE_DIR (absolute, owner-only)
	EvidenceArchiveMode     string // NORN_EVIDENCE_ARCHIVE_MODE: shadow | prune
	EvidenceArchiveMaxBytes int64  // NORN_EVIDENCE_ARCHIVE_MAX_BYTES (hard capacity)
	EvidenceMinAge          string // NORN_EVIDENCE_MIN_AGE (retention floor before pruning, e.g. 720h)
	// EvidenceArchiveBackend selects the archive explicitly: "local" (the
	// consolidated local/Mini profile: NORN_EVIDENCE_ARCHIVE_DIR) or
	// "object" (the Fleet profile: an S3-compatible bucket with credentials
	// dedicated to the archive, read from owner-only files).
	EvidenceArchiveBackend       string // NORN_EVIDENCE_ARCHIVE_BACKEND
	EvidenceArchiveEndpoint      string // NORN_EVIDENCE_ARCHIVE_S3_ENDPOINT (host[:port])
	EvidenceArchiveBucket        string // NORN_EVIDENCE_ARCHIVE_S3_BUCKET
	EvidenceArchivePrefix        string // NORN_EVIDENCE_ARCHIVE_S3_PREFIX
	EvidenceArchiveRegion        string // NORN_EVIDENCE_ARCHIVE_S3_REGION
	EvidenceArchiveAccessKeyFile string // NORN_EVIDENCE_ARCHIVE_S3_ACCESS_KEY_FILE
	EvidenceArchiveSecretKeyFile string // NORN_EVIDENCE_ARCHIVE_S3_SECRET_KEY_FILE
	EvidenceArchiveCAFile        string // NORN_EVIDENCE_ARCHIVE_S3_CA_FILE (optional PEM bundle)
	// Evidence reserve admission: with an archive configured the durable
	// policy is enforced unless NORN_EVIDENCE_RESERVE=disabled is set
	// explicitly (removing archive configuration never disables it).
	EvidenceReserve              string        // NORN_EVIDENCE_RESERVE: enforce | disabled
	EvidenceReserveMaxPending    int           // NORN_EVIDENCE_RESERVE_MAX_PENDING
	EvidenceReserveMaxPendingAge time.Duration // NORN_EVIDENCE_RESERVE_MAX_PENDING_AGE
	EvidenceReserveSignedBytes   int64         // NORN_EVIDENCE_RESERVE_MAX_SIGNED_ACCEPTANCE_BYTES (0 disables this narrow gate)
	EvidenceReserveAttestBytes   int64         // NORN_EVIDENCE_RESERVE_MAX_RELEASE_ATTESTATION_BYTES
	EvidenceReserveAttestSet     bool          // explicit env presence; unset preserves the durable limit
	EvidenceReserveMinFreeBytes  int64         // NORN_EVIDENCE_RESERVE_MIN_FREE_BYTES (local archive headroom)
	// Diagnostic log collection (separate from evidence): unset directory
	// disables it. Limits bound the spool; the oldest output is dropped and
	// counted first.
	LogSpoolDir            string        // NORN_LOG_SPOOL_DIR (absolute, owner-only)
	LogSpoolMaxBytes       int64         // NORN_LOG_SPOOL_MAX_BYTES
	LogSpoolStreamMaxBytes int64         // NORN_LOG_SPOOL_STREAM_MAX_BYTES
	LogSpoolSegmentBytes   int64         // NORN_LOG_SPOOL_SEGMENT_BYTES
	LogCollectInterval     time.Duration // NORN_LOG_COLLECT_INTERVAL
}

func Load() *Config {
	environmentRaw, environmentExplicit := os.LookupEnv("NORN_ENVIRONMENT")
	_, attestationLimitExplicit := os.LookupEnv("NORN_EVIDENCE_RESERVE_MAX_RELEASE_ATTESTATION_BYTES")
	environment := strings.ToLower(strings.TrimSpace(environmentRaw))
	if !environmentExplicit {
		environment = "development"
	}
	return &Config{
		Profile:                                          strings.ToLower(envOr("NORN_PROFILE", "development")),
		FleetAuthorityOnly:                               envBoolOr("NORN_FLEET_AUTHORITY_ONLY", false),
		FleetEtcdExecutorEnabled:                         envBoolOr("NORN_FLEET_ETCD_EXECUTOR_ENABLED", false),
		FleetAppDeleteCoPermitEnabled:                    envBoolOr("NORN_FLEET_APP_DELETE_CO_PERMIT_ENABLED", false),
		FleetSavedPlanEffectEnabled:                      envBoolOr("NORN_FLEET_SAVED_PLAN_EFFECT_ENABLED", false),
		FleetExternalRemovalVerifierEnabled:              envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_VERIFIER_ENABLED", false),
		FleetExternalRemovalExecutionEnabled:             envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_EXECUTION_ENABLED", false),
		FleetExternalRemovalExecutionWithdrawalEnabled:   envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_EXECUTION_WITHDRAWAL_ENABLED", false),
		FleetExternalRemovalStageControllerEnabled:       envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_STAGE_CONTROLLER_ENABLED", false),
		FleetExternalRemovalRefreshInputEnabled:          envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_REFRESH_INPUT_ENABLED", false),
		FleetLifecyclePlanVerifierEnabled:                envBoolOr("NORN_FLEET_LIFECYCLE_PLAN_VERIFIER_ENABLED", false),
		FleetLifecycleTopologyDraftEnabled:               envBoolOr("NORN_FLEET_LIFECYCLE_TOPOLOGY_DRAFT_ENABLED", false),
		FleetLifecycleDraftRevisionEnabled:               envBoolOr("NORN_FLEET_LIFECYCLE_DRAFT_REVISION_ENABLED", false),
		FleetLifecycleStateReviewDiagnosticEnabled:       envBoolOr("NORN_FLEET_LIFECYCLE_STATE_REVIEW_DIAGNOSTIC_ENABLED", false),
		FleetLifecyclePlanInputDiagnosticEnabled:         envBoolOr("NORN_FLEET_LIFECYCLE_PLAN_INPUT_DIAGNOSTIC_ENABLED", false),
		FleetLifecyclePlanLauncherEnabled:                envBoolOr("NORN_FLEET_LIFECYCLE_PLAN_LAUNCHER_ENABLED", false),
		FleetLifecycleApprovalChallengeEnabled:           envBoolOr("NORN_FLEET_LIFECYCLE_APPROVAL_CHALLENGE_ENABLED", false),
		FleetContainedReviewPublicKey:                    os.Getenv("NORN_FLEET_CONTAINED_REVIEW_PUBLIC_KEY"),
		FleetContainedReviewVerifierEnabled:              envBoolOr("NORN_FLEET_CONTAINED_REVIEW_VERIFIER_ENABLED", false),
		FleetLifecycleApprovalReviewVerifierEnabled:      envBoolOr("NORN_FLEET_LIFECYCLE_APPROVAL_REVIEW_VERIFIER_ENABLED", false),
		FleetLifecycleExecutionVerifierEnabled:           envBoolOr("NORN_FLEET_LIFECYCLE_EXECUTION_VERIFIER_ENABLED", false),
		FleetLifecycleExecutionRequestEnabled:            envBoolOr("NORN_FLEET_LIFECYCLE_EXECUTION_REQUEST_ENABLED", false),
		FleetLifecycleProtectionDetailsEnabled:           envBoolOr("NORN_FLEET_LIFECYCLE_PROTECTION_DETAILS_ENABLED", false),
		FleetLifecycleRequestActorEnabled:                envBoolOr("NORN_FLEET_LIFECYCLE_REQUEST_ACTOR_ENABLED", false),
		FleetTargetRegistrationActorEnabled:              envBoolOr("NORN_FLEET_TARGET_REGISTRATION_ACTOR_ENABLED", false),
		FleetLifecycleExecutionClaimRetirementEnabled:    envBoolOr("NORN_FLEET_LIFECYCLE_EXECUTION_CLAIM_RETIREMENT_ENABLED", false),
		FleetLifecycleExecutionWithdrawalEnabled:         envBoolOr("NORN_FLEET_LIFECYCLE_EXECUTION_WITHDRAWAL_ENABLED", false),
		FleetLifecycleTerminalVerifierEnabled:            envBoolOr("NORN_FLEET_LIFECYCLE_TERMINAL_VERIFIER_ENABLED", false),
		FleetLifecycleWorkloadTargetID:                   os.Getenv("NORN_FLEET_LIFECYCLE_WORKLOAD_TARGET_ID"),
		FleetLifecycleWorkloadContractSHA256:             os.Getenv("NORN_FLEET_LIFECYCLE_WORKLOAD_CONTRACT_SHA256"),
		FleetExternalRemovalTerminalVerifierEnabled:      envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_TERMINAL_VERIFIER_ENABLED", false),
		FleetExternalRemovalInspectorEnabled:             envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_INSPECTOR_ENABLED", false),
		FleetExternalRemovalCatalogIntentEnabled:         envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_CATALOG_INTENT_ENABLED", false),
		FleetExternalRemovalHandoffObservationEnabled:    envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_HANDOFF_OBSERVATION_ENABLED", false),
		FleetExternalRemovalMarkerRequestEnabled:         envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_MARKER_REQUEST_ENABLED", false),
		FleetExternalRemovalInterruptionInspectorEnabled: envBoolOr("NORN_FLEET_EXTERNAL_REMOVAL_INTERRUPTION_INSPECTOR_ENABLED", false),
		FleetLifecycleInterruptionInspectorEnabled:       envBoolOr("NORN_FLEET_LIFECYCLE_INTERRUPTION_INSPECTOR_ENABLED", false),
		FleetCreateEnabled:                               envBoolOr("NORN_FLEET_CREATE_ENABLED", false),
		FleetSavedPlanProjectionPrivateKeyFile:           strings.TrimSpace(os.Getenv("NORN_FLEET_SAVED_PLAN_PROJECTION_PRIVATE_KEY_FILE")),
		FleetSavedPlanProjectionPublicKeySHA256:          strings.ToLower(strings.TrimSpace(os.Getenv("NORN_FLEET_SAVED_PLAN_PROJECTION_PUBLIC_KEY_SHA256"))),
		FleetSavedPlanProjectionSignerUID:                envIntOr("NORN_FLEET_SAVED_PLAN_PROJECTION_SIGNER_UID", -1),
		FleetPlatformReleaseIntentEnabled:                envBoolOr("NORN_FLEET_PLATFORM_RELEASE_INTENT_ENABLED", false),
		FleetPlatformRecoveryEnabled:                     envBoolOr("NORN_FLEET_PLATFORM_RECOVERY_ENABLED", false),
		FleetPlatformGenesisIntentPublicKeyFile:          strings.TrimSpace(os.Getenv("NORN_FLEET_PLATFORM_GENESIS_INTENT_PUBLIC_KEY_FILE")),
		FleetPlatformGenesisCompletionPublicKeyFile:      strings.TrimSpace(os.Getenv("NORN_FLEET_PLATFORM_GENESIS_COMPLETION_PUBLIC_KEY_FILE")),
		FleetPlatformRecoverySupervisorPublicKeyFile:     strings.TrimSpace(os.Getenv("NORN_FLEET_PLATFORM_RECOVERY_SUPERVISOR_PUBLIC_KEY_FILE")),
		FleetPlatformRecoverySupervisorID:                strings.TrimSpace(os.Getenv("NORN_FLEET_PLATFORM_RECOVERY_SUPERVISOR_ID")),
		Environment:                                      environment,
		EnvironmentExplicit:                              environmentExplicit,
		Port:                                             envOr("NORN_PORT", "8800"),
		BindAddr:                                         envOr("NORN_BIND_ADDR", "127.0.0.1"),
		PairingLoopbackListener:                          envBoolOr("NORN_PAIRING_LOOPBACK_LISTENER", false),
		DatabaseURL:                                      envOr("NORN_DATABASE_URL", "postgres://norn:norn@localhost:5432/norn_v2?sslmode=disable"),
		UIDir:                                            uiDir(),
		AppsDir:                                          envOr("NORN_APPS_DIR", os.Getenv("HOME")+"/projects"),
		AppCatalogReadOnly:                               envBoolOr("NORN_APP_CATALOG_READ_ONLY", false),
		FleetConfig:                                      os.Getenv("NORN_FLEET_CONFIG"),
		FleetGitHubAppID:                                 strings.TrimSpace(os.Getenv("NORN_FLEET_GITHUB_APP_ID")),
		FleetGitHubInstallationID:                        envInt64Or("NORN_FLEET_GITHUB_INSTALLATION_ID", 0),
		FleetGitHubPrivateKeyFile:                        strings.TrimSpace(os.Getenv("NORN_FLEET_GITHUB_PRIVATE_KEY_FILE")),
		FleetGitHubRepository:                            strings.TrimSpace(os.Getenv("NORN_FLEET_GITHUB_REPOSITORY")),
		FleetGitHubEnvironment:                           strings.ToLower(strings.TrimSpace(os.Getenv("NORN_FLEET_GITHUB_ENVIRONMENT"))),
		FleetGitHubDefaultBranch:                         envOr("NORN_FLEET_GITHUB_DEFAULT_BRANCH", "main"),
		FleetGitHubConfigPath:                            strings.TrimSpace(os.Getenv("NORN_FLEET_GITHUB_CONFIG_PATH")),
		FleetGitHubPilotRunID:                            strings.ToLower(strings.TrimSpace(os.Getenv("NORN_FLEET_GITHUB_PILOT_RUN_ID"))),
		FleetGitHubPlanWorkflow:                          envOr("NORN_FLEET_GITHUB_PLAN_WORKFLOW", "plan.yml"),
		FleetGitHubApplyWorkflow:                         envOr("NORN_FLEET_GITHUB_APPLY_WORKFLOW", "apply.yml"),
		FleetGitHubRecoverWorkflow:                       envOr("NORN_FLEET_GITHUB_RECOVER_WORKFLOW", "recover.yml"),
		FleetLegacyRecoveryHeadBinding:                   strings.TrimSpace(os.Getenv("NORN_FLEET_LEGACY_RECOVERY_HEAD_BINDING")),
		FleetGitHubAPIBaseURL:                            envOr("NORN_FLEET_GITHUB_API_BASE_URL", "https://api.github.com"),
		GitToken:                                         os.Getenv("NORN_GIT_TOKEN"),
		GitSSHKey:                                        os.Getenv("NORN_GIT_SSH_KEY"),
		APIToken:                                         os.Getenv("NORN_API_TOKEN"),
		RequireExplicitAuth:                              os.Getenv("NORN_REQUIRE_EXPLICIT_AUTH") == "true",
		StrictSecrets:                                    os.Getenv("NORN_STRICT_SECRETS") == "true" || strings.EqualFold(os.Getenv("NORN_PROFILE"), "production"),
		AuditSigningKey:                                  os.Getenv("NORN_AUDIT_SIGNING_KEY"),
		AuditPreviousSigningKeys:                         splitNonEmpty(os.Getenv("NORN_AUDIT_PREVIOUS_SIGNING_KEYS")),
		AuditRetentionDays:                               envIntOr("NORN_AUDIT_RETENTION_DAYS", 365),
		ControlAuthority:                                 strings.TrimSpace(os.Getenv("NORN_CONTROL_AUTHORITY")),
		OperationReplayTTL:                               envOptionalDuration("NORN_OPERATION_REPLAY_TTL"),
		PrivateInvocationEnabled:                         envBoolOr("NORN_PRIVATE_INVOCATION_ENABLED", false),
		FunctionV3PreviewEnabled:                         envBoolOr("NORN_FUNCTION_V3_PREVIEW_ENABLED", false),
		PrivateInvocationCurrentKeyID:                    strings.TrimSpace(os.Getenv("NORN_PRIVATE_INVOCATION_CURRENT_KEY_ID")),
		PrivateInvocationKeys:                            os.Getenv("NORN_PRIVATE_INVOCATION_KEYS"),
		WorkloadReleaseInputsEnabled:                     envBoolOr("NORN_WORKLOAD_RELEASE_INPUTS_ENABLED", false),
		WorkloadReleaseInputCurrentKeyID:                 strings.TrimSpace(os.Getenv("NORN_WORKLOAD_RELEASE_INPUT_CURRENT_KEY_ID")),
		WorkloadReleaseInputKeys:                         os.Getenv("NORN_WORKLOAD_RELEASE_INPUT_KEYS"),
		QualificationSigningKey:                          os.Getenv("NORN_QUALIFICATION_SIGNING_KEY"),
		TrustedQualificationSigningKeys:                  splitNonEmpty(os.Getenv("NORN_TRUSTED_QUALIFICATION_SIGNING_KEYS")),
		GitHubActionsOIDCAudience:                        strings.TrimSpace(os.Getenv("NORN_GITHUB_ACTIONS_OIDC_AUDIENCE")),
		GitHubActionsOIDCJWKSURL:                         envOr("NORN_GITHUB_ACTIONS_OIDC_JWKS_URL", "https://token.actions.githubusercontent.com/.well-known/jwks"),
		GitHubActionsAllowedRepositories:                 splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_ALLOWED_REPOSITORIES")),
		GitHubActionsReleaseBindings:                     splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_RELEASE_BINDINGS")),
		GitHubActionsAllowedWorkflowRefs:                 splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_ALLOWED_WORKFLOW_REFS")),
		GitHubActionsAllowedRefs:                         splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_ALLOWED_REFS")),
		GitHubActionsAllowedEvents:                       splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_ALLOWED_EVENTS")),
		GitHubActionsAllowedApps:                         splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_ALLOWED_APPS")),
		GitHubActionsAllowedEnvironments:                 splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_ALLOWED_ENVIRONMENTS")),
		GitHubActionsDefaultBranch:                       strings.TrimSpace(os.Getenv("NORN_GITHUB_ACTIONS_DEFAULT_BRANCH")),
		GitHubActionsTokenTTL:                            envDurationOr("NORN_GITHUB_ACTIONS_TOKEN_TTL", 15*time.Minute),
		AllowDevelopmentGitHubActionsOIDC:                envBoolOr("NORN_ALLOW_DEVELOPMENT_GITHUB_ACTIONS_OIDC", false),
		GitHubActionsFleetAllowedRepository:              strings.TrimSpace(os.Getenv("NORN_GITHUB_ACTIONS_FLEET_ALLOWED_REPOSITORY")),
		GitHubActionsFleetAllowedWorkflowRefs:            splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_FLEET_ALLOWED_WORKFLOW_REFS")),
		GitHubActionsFleetAllowedEnvironments:            splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_FLEET_ALLOWED_ENVIRONMENTS")),
		GitHubActionsFleetAllowedIntents:                 splitNonEmpty(os.Getenv("NORN_GITHUB_ACTIONS_FLEET_ALLOWED_INTENTS")),
		FleetOfflineReservationEnabled:                   envBoolOr("NORN_FLEET_OFFLINE_RESERVATION_ENABLED", false),
		FleetOfflineOwnerKeyID:                           strings.TrimSpace(os.Getenv("NORN_FLEET_OFFLINE_OWNER_KEY_ID")),
		FleetOfflineOwnerPublicKeyFile:                   strings.TrimSpace(os.Getenv("NORN_FLEET_OFFLINE_OWNER_PUBLIC_KEY_FILE")),
		FleetOfflineEvidenceVerifierURL:                  strings.TrimRight(strings.TrimSpace(os.Getenv("NORN_FLEET_OFFLINE_EVIDENCE_VERIFIER_URL")), "/"),
		FleetOfflineEvidenceTokenFile:                    strings.TrimSpace(os.Getenv("NORN_FLEET_OFFLINE_EVIDENCE_TOKEN_FILE")),
		FleetOfflineEffectV2Enabled:                      envBoolOr("NORN_FLEET_OFFLINE_EFFECT_V2_ENABLED", false),
		FleetOfflineVerifierReadEnabled:                  envBoolOr("NORN_FLEET_OFFLINE_VERIFIER_READ_ENABLED", false),
		FleetProtectedTerminalVerifierReadEnabled:        envBoolOr("NORN_FLEET_PROTECTED_TERMINAL_VERIFIER_READ_ENABLED", false),
		FleetOfflineEffectV2VerifierURL:                  strings.TrimRight(strings.TrimSpace(os.Getenv("NORN_FLEET_OFFLINE_EFFECT_V2_VERIFIER_URL")), "/"),
		FleetOfflineEffectV2TokenFile:                    strings.TrimSpace(os.Getenv("NORN_FLEET_OFFLINE_EFFECT_V2_TOKEN_FILE")),

		ExternalFleetAdmissionApp:                  strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_ADMISSION_APP")),
		ExternalFleetAdmissionNamespace:            strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_ADMISSION_NAMESPACE")),
		ExternalFleetAdmissionRuntimeJobID:         strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_ADMISSION_RUNTIME_JOB_ID")),
		ExternalFleetAdmissionRuntimeHCLSHA256:     strings.ToLower(strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_ADMISSION_RUNTIME_HCL_SHA256"))),
		ExternalFleetAdmissionMigrationJobID:       strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_ADMISSION_MIGRATION_JOB_ID")),
		ExternalFleetAdmissionMigrationHCLSHA256:   strings.ToLower(strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_ADMISSION_MIGRATION_HCL_SHA256"))),
		ExternalFleetAdmissionBootstrapSignerRef:   strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_ADMISSION_BOOTSTRAP_SIGNER_REF")),
		ExternalFleetVerifierURL:                   strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_VERIFIER_URL")),
		ExternalFleetVerifierTokenFile:             strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_VERIFIER_TOKEN_FILE")),
		ExternalFleetEvidenceRegistrationTokenFile: strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_EVIDENCE_REGISTRATION_TOKEN_FILE")),
		ExternalFleetGitHubVerifierAppID:           strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_GITHUB_VERIFIER_APP_ID")),
		ExternalFleetGitHubVerifierInstallationID:  envInt64Or("NORN_EXTERNAL_FLEET_GITHUB_VERIFIER_INSTALLATION_ID", 0),
		ExternalFleetGitHubVerifierPrivateKeyFile:  strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_GITHUB_VERIFIER_PRIVATE_KEY_FILE")),
		ExternalFleetGitHubVerifierRepositoryIDs:   splitNonEmpty(os.Getenv("NORN_EXTERNAL_FLEET_GITHUB_VERIFIER_REPOSITORY_IDS")),
		ExternalFleetGitHubCLIPath:                 strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_GITHUB_CLI_PATH")),
		ExternalFleetPublicBaseURL:                 strings.TrimSpace(os.Getenv("NORN_EXTERNAL_FLEET_PUBLIC_BASE_URL")),
		ExternalFleetEvidenceAllowedCIDRs:          splitNonEmpty(os.Getenv("NORN_EXTERNAL_FLEET_EVIDENCE_ALLOWED_CIDRS")),

		ReleaseAdmissionMode:                   strings.ToLower(envOr("NORN_RELEASE_ADMISSION_MODE", "keyed")),
		ReleaseAttestationIssuer:               strings.TrimSpace(os.Getenv("NORN_RELEASE_ATTESTATION_ISSUER")),
		ReleaseAttestationTrustMode:            strings.ToLower(envOr("NORN_RELEASE_ATTESTATION_TRUST_MODE", "github-public")),
		ReleaseAttestationRepositories:         splitNonEmpty(os.Getenv("NORN_RELEASE_ATTESTATION_ALLOWED_REPOSITORIES")),
		ReleaseAttestationWorkflowRefs:         splitNonEmpty(os.Getenv("NORN_RELEASE_ATTESTATION_ALLOWED_WORKFLOW_REFS")),
		ReleaseRequireSBOM:                     envBoolOr("NORN_RELEASE_REQUIRE_SBOM", false),
		ReleaseAttestationGitHubAppID:          strings.TrimSpace(os.Getenv("NORN_RELEASE_ATTESTATION_GITHUB_APP_ID")),
		ReleaseAttestationGitHubInstallationID: envInt64Or("NORN_RELEASE_ATTESTATION_GITHUB_INSTALLATION_ID", 0),
		ReleaseAttestationGitHubPrivateKeyFile: strings.TrimSpace(os.Getenv("NORN_RELEASE_ATTESTATION_GITHUB_PRIVATE_KEY_FILE")),
		ReleaseAttestationRegistryAuthFile:     strings.TrimSpace(os.Getenv("NORN_RELEASE_ATTESTATION_REGISTRY_AUTH_FILE")),
		ReleaseRegistryNodePullReady:           envBoolOr("NORN_RELEASE_REGISTRY_NODE_PULL_READY", false),
		ReleaseAttestationGitHubAPIBaseURL:     envOr("NORN_RELEASE_ATTESTATION_GITHUB_API_BASE_URL", "https://api.github.com"),
		ReleaseAttestationGHPath:               strings.TrimSpace(os.Getenv("NORN_RELEASE_ATTESTATION_GH_PATH")),
		ReleasePrivateSigningBackend:           strings.ToLower(strings.TrimSpace(os.Getenv("NORN_RELEASE_PRIVATE_SIGNING_BACKEND"))),
		ReleasePrivateSigningKeyFile:           strings.TrimSpace(os.Getenv("NORN_RELEASE_PRIVATE_SIGNING_KEY_FILE")),
		ReleasePrivateKMSHelper:                strings.TrimSpace(os.Getenv("NORN_RELEASE_PRIVATE_KMS_HELPER")),
		ReleasePrivateKMSKeyID:                 strings.TrimSpace(os.Getenv("NORN_RELEASE_PRIVATE_KMS_KEY_ID")),
		ReleasePrivateTrustedSigningKeys:       splitNonEmpty(os.Getenv("NORN_RELEASE_PRIVATE_TRUSTED_SIGNING_KEYS")),
		LegacyTokenSigningUntil:                envTimeOr("NORN_LEGACY_TOKEN_SIGNING_UNTIL", defaultLegacyTokenSigningUntil),
		RegistryURL:                            os.Getenv("NORN_REGISTRY_URL"),
		ArtifactSigningPublicKey:               os.Getenv("NORN_ARTIFACT_SIGNING_PUBLIC_KEY"),
		ArtifactDenySeverities:                 splitCSV(envOr("NORN_ARTIFACT_DENY_SEVERITIES", "HIGH,CRITICAL")),
		CosignPath:                             envOr("NORN_COSIGN_PATH", "cosign"),
		TrivyPath:                              envOr("NORN_TRIVY_PATH", "trivy"),
		NetworkMode:                            networkMode(envOr("NORN_NETWORK_MODE", "local")),
		WorkloadConnector:                      workloadConnector(envOr("NORN_WORKLOAD_CONNECTOR", "nomad-consul")),

		NomadAddr:                envOr("NORN_NOMAD_ADDR", "http://localhost:4646"),
		ConsulAddr:               envOr("NORN_CONSUL_ADDR", "http://localhost:8500"),
		HostMetricsPrometheusURL: os.Getenv("NORN_HOST_METRICS_PROMETHEUS_URL"),
		HostMetricsHostname:      os.Getenv("NORN_HOST_METRICS_HOSTNAME"),
		IngressURL:               strings.TrimRight(os.Getenv("NORN_INGRESS_URL"), "/"),
		ExternalIngress:          envBoolOr("NORN_EXTERNAL_INGRESS", false),
		NomadTLSSkipVerify:       envBoolOr("NOMAD_SKIP_VERIFY", false),
		ConsulTLSSkipVerify:      !envBoolOr("CONSUL_HTTP_SSL_VERIFY", true),

		S3Endpoint:          os.Getenv("NORN_S3_ENDPOINT"),
		S3AccessKey:         os.Getenv("NORN_S3_ACCESS_KEY"),
		S3SecretKey:         os.Getenv("NORN_S3_SECRET_KEY"),
		S3Region:            envOr("NORN_S3_REGION", "auto"),
		S3UseSSL:            os.Getenv("NORN_S3_USE_SSL") != "false",
		S3Provider:          envOr("NORN_S3_PROVIDER", "s3"),
		S3ForcePath:         os.Getenv("NORN_S3_FORCE_PATH_STYLE") == "true" || envOr("NORN_S3_PROVIDER", "s3") == "garage",
		GarageAdminEndpoint: os.Getenv("NORN_GARAGE_ADMIN_ENDPOINT"),
		GarageAdminToken:    os.Getenv("NORN_GARAGE_ADMIN_TOKEN"),

		RedpandaBrokers: splitCSV(os.Getenv("NORN_REDPANDA_BROKERS")),
		RedpandaRPKPath: envOr("NORN_RPK_PATH", "rpk"),

		BeaconEnvironment: envOr("NORN_BEACON_ENVIRONMENT", "mini"),
		BeaconSinkURL:     os.Getenv("NORN_BEACON_SINK_URL"),
		BeaconSinkKeyID:   os.Getenv("NORN_BEACON_SINK_KEY_ID"),
		BeaconSinkSecret:  os.Getenv("NORN_BEACON_SINK_SECRET"),

		AllowedOrigins:     os.Getenv("NORN_ALLOWED_ORIGINS"),
		CFAccessTeamDomain: os.Getenv("NORN_CF_ACCESS_TEAM_DOMAIN"),
		CFAccessAUD:        os.Getenv("NORN_CF_ACCESS_AUD"),

		WebhookSecret:          os.Getenv("NORN_WEBHOOK_SECRET"),
		CloudflaredConfig:      envOr("NORN_CLOUDFLARED_CONFIG", os.Getenv("HOME")+"/.cloudflared/config.yml"),
		CloudflaredBinary:      os.Getenv("NORN_CLOUDFLARED_BIN"),
		CloudflaredLaunchLabel: envOr("NORN_CLOUDFLARED_LAUNCH_LABEL", "com.norn.cloudflared"),
		CloudflareAPIToken:     firstEnv("NORN_CLOUDFLARE_API_TOKEN", "CLOUDFLARE_API_TOKEN"),
		CloudflareZoneID:       firstEnv("NORN_CLOUDFLARE_ZONE_ID", "CLOUDFLARE_ZONE_ID"),
		CloudflareLogpushToken: os.Getenv("NORN_CLOUDFLARE_LOGPUSH_TOKEN"),
		CloudflareAPIBaseURL:   envOr("NORN_CLOUDFLARE_API_BASE_URL", "https://api.cloudflare.com/client/v4"),

		BuildTestExecution:           strings.ToLower(strings.TrimSpace(envOr("NORN_BUILD_TEST_EXECUTION", "legacy-unfenced"))),
		BuildTestTimeout:             envDurationOr("NORN_BUILD_TEST_TIMEOUT", 30*time.Minute),
		BuildTestPath:                envOr("NORN_BUILD_TEST_PATH", "/usr/local/bin:/usr/bin:/bin"),
		EffectSupervisorDir:          strings.TrimSpace(os.Getenv("NORN_EFFECT_SUPERVISOR_ROOT")),
		EffectSigningKey:             os.Getenv("NORN_EFFECT_SIGNING_KEY"),
		EffectRunnerBinary:           strings.TrimSpace(os.Getenv("NORN_EFFECT_RUNNER_BINARY")),
		EffectRunnerSHA256:           strings.ToLower(strings.TrimSpace(os.Getenv("NORN_EFFECT_RUNNER_SHA256"))),
		EffectCgroupRoot:             strings.TrimSpace(os.Getenv("NORN_EFFECT_CGROUP_ROOT")),
		SnapshotExecution:            strings.ToLower(strings.TrimSpace(os.Getenv("NORN_SNAPSHOT_EXECUTION"))),
		SnapshotPGDumpPath:           strings.TrimSpace(os.Getenv("NORN_SNAPSHOT_PGDUMP_PATH")),
		SnapshotPGDumpSHA256:         strings.ToLower(strings.TrimSpace(os.Getenv("NORN_SNAPSHOT_PGDUMP_SHA256"))),
		SnapshotTimeout:              envDurationOr("NORN_SNAPSHOT_TIMEOUT", time.Hour),
		MigrationExecution:           strings.ToLower(strings.TrimSpace(os.Getenv("NORN_MIGRATION_EXECUTION"))),
		MigrationTimeout:             envDurationOr("NORN_MIGRATION_TIMEOUT", time.Hour),
		SnapshotArtifactBudgetBytes:  envInt64Or("NORN_SNAPSHOT_ARTIFACT_BUDGET_BYTES", 0),
		DatabaseProfile:              strings.TrimSpace(os.Getenv("NORN_DATABASE_PROFILE")),
		DatabaseSecretDir:            strings.TrimSpace(os.Getenv("NORN_DATABASE_SECRET_DIR")),
		WPColdStartGate:              envBoolOr("NORN_WORDPRESS_VERIFIED_TLS_COLD_START_GATE", false),
		EvidenceArchiveDir:           strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_DIR")),
		EvidenceArchiveMode:          strings.ToLower(envOr("NORN_EVIDENCE_ARCHIVE_MODE", "shadow")),
		EvidenceMinAge:               envOr("NORN_EVIDENCE_MIN_AGE", "720h"),
		EvidenceArchiveBackend:       strings.ToLower(strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_BACKEND"))),
		EvidenceArchiveEndpoint:      strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_S3_ENDPOINT")),
		EvidenceArchiveBucket:        strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_S3_BUCKET")),
		EvidenceArchivePrefix:        strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_S3_PREFIX")),
		EvidenceArchiveRegion:        strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_S3_REGION")),
		EvidenceArchiveAccessKeyFile: strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_S3_ACCESS_KEY_FILE")),
		EvidenceArchiveSecretKeyFile: strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_S3_SECRET_KEY_FILE")),
		EvidenceArchiveCAFile:        strings.TrimSpace(os.Getenv("NORN_EVIDENCE_ARCHIVE_S3_CA_FILE")),
		EvidenceReserve:              strings.ToLower(envOr("NORN_EVIDENCE_RESERVE", "enforce")),
		EvidenceReserveMaxPending:    envIntOr("NORN_EVIDENCE_RESERVE_MAX_PENDING", 10000),
		EvidenceReserveMaxPendingAge: envDurationOr("NORN_EVIDENCE_RESERVE_MAX_PENDING_AGE", 24*time.Hour),
		EvidenceReserveSignedBytes:   envInt64Or("NORN_EVIDENCE_RESERVE_MAX_SIGNED_ACCEPTANCE_BYTES", 0),
		EvidenceReserveAttestBytes:   envInt64Or("NORN_EVIDENCE_RESERVE_MAX_RELEASE_ATTESTATION_BYTES", 0),
		EvidenceReserveAttestSet:     attestationLimitExplicit,
		EvidenceReserveMinFreeBytes:  envInt64Or("NORN_EVIDENCE_RESERVE_MIN_FREE_BYTES", 1<<30),
		LogSpoolDir:                  strings.TrimSpace(os.Getenv("NORN_LOG_SPOOL_DIR")),
		LogSpoolMaxBytes:             envInt64Or("NORN_LOG_SPOOL_MAX_BYTES", 1<<30),
		LogSpoolStreamMaxBytes:       envInt64Or("NORN_LOG_SPOOL_STREAM_MAX_BYTES", 64<<20),
		LogSpoolSegmentBytes:         envInt64Or("NORN_LOG_SPOOL_SEGMENT_BYTES", 4<<20),
		LogCollectInterval:           envDurationOr("NORN_LOG_COLLECT_INTERVAL", 30*time.Second),
		EvidenceArchiveMaxBytes: func() int64 {
			value, err := strconv.ParseInt(envOr("NORN_EVIDENCE_ARCHIVE_MAX_BYTES", "10737418240"), 10, 64)
			if err != nil {
				return 0
			}
			return value
		}(),
	}
}

var (
	fleetLifecycleWorkloadTargetIDPattern = regexp.MustCompile(`^tgt_[0-9a-f]{64}$`)
	fleetLifecycleWorkloadSHA256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// FleetLifecycleWorkloadPinsValid is deliberately strict: configuration is
// not trimmed or case-folded, so a mistyped pin keeps the route off.
func (c *Config) FleetLifecycleWorkloadPinsValid() bool {
	return c != nil && fleetLifecycleWorkloadTargetIDPattern.MatchString(c.FleetLifecycleWorkloadTargetID) &&
		fleetLifecycleWorkloadSHA256Pattern.MatchString(c.FleetLifecycleWorkloadContractSHA256)
}

func (c *Config) Production() bool {
	return c != nil && strings.EqualFold(strings.TrimSpace(c.Profile), "production")
}

func (c *Config) IsFleetAuthorityOnly() bool {
	return c != nil && c.FleetAuthorityOnly
}

func (c *Config) IsAppCatalogReadOnly() bool {
	return c != nil && c.AppCatalogReadOnly
}

func (c *Config) EnvironmentID() string {
	if c == nil || strings.TrimSpace(c.Environment) == "" {
		return "development"
	}
	return strings.ToLower(strings.TrimSpace(c.Environment))
}

func (c *Config) ProfileID() string {
	if c == nil || strings.TrimSpace(c.Profile) == "" {
		return "development"
	}
	return strings.ToLower(strings.TrimSpace(c.Profile))
}

func uiDir() string {
	if explicit := strings.TrimSpace(os.Getenv("NORN_UI_DIR")); explicit != "" {
		if validUIDir(explicit) {
			return explicit
		}
	}
	return defaultUIDir()
}

func defaultUIDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	candidate := home + "/norn/current/ui"
	if validUIDir(candidate) {
		return candidate
	}
	return ""
}

func validUIDir(dir string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !info.IsDir() {
		return false
	}
	index, err := root.Stat("index.html")
	return err == nil && !index.IsDir()
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func envInt64Or(key string, fallback int64) int64 {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < 0 {
		return fallback
	}
	return parsed
}

func splitCSV(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func firstEnv(keys ...string) string {
	for _, key := range keys {
		if v := os.Getenv(key); v != "" {
			return v
		}
	}
	return ""
}

func envTimeOr(key, fallback string) time.Time {
	raw := envOr(key, fallback)
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed.UTC()
}

func envBoolOr(key string, fallback bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		return fallback
	}
	return parsed
}

func envIntOr(key string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return parsed
}

func envDurationOr(key string, fallback time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

// envOptionalDuration distinguishes an absent or explicit zero opt-in from an
// invalid configured value. Callers reject the negative sentinel and fail
// closed instead of silently disabling a requested policy.
func envOptionalDuration(key string) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return 0
	}
	parsed, err := time.ParseDuration(raw)
	if err != nil || parsed < 0 {
		return -1
	}
	return parsed
}

func splitNonEmpty(raw string) []string {
	values := []string{}
	for _, value := range strings.Split(raw, ",") {
		if value = strings.TrimSpace(value); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func networkMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "tailnet", "tailscale":
		return "tailnet"
	case "public":
		return "public"
	default:
		return "local"
	}
}

func workloadConnector(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "apple", "container", "apple-container":
		return "apple-container"
	case "", "nomad", "nomad-consul":
		return "nomad-consul"
	default:
		return strings.ToLower(strings.TrimSpace(value))
	}
}
