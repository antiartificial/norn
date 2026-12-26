package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"

	"norn/v2/api/auth"
	"norn/v2/api/beacon"
	"norn/v2/api/cloudflared"
	"norn/v2/api/config"
	"norn/v2/api/connector"
	"norn/v2/api/consul"
	"norn/v2/api/contract"
	"norn/v2/api/effect/supervisor"
	"norn/v2/api/engine"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/controller"
	"norn/v2/api/githubapp"
	"norn/v2/api/githubattestation"
	"norn/v2/api/handler"
	"norn/v2/api/hub"
	"norn/v2/api/model"
	"norn/v2/api/nomad"
	"norn/v2/api/observe"
	"norn/v2/api/pipeline"
	"norn/v2/api/privateattestation"
	"norn/v2/api/redpanda"
	containerruntime "norn/v2/api/runtime"
	"norn/v2/api/saga"
	"norn/v2/api/secrets"
	"norn/v2/api/startup"
	"norn/v2/api/storage"
	"norn/v2/api/store"
	"norn/v2/api/watch"
	"norn/v2/api/worker"
)

func main() {
	if handled, err := startup.WriteControlBackendProbe(os.Args[1:], os.Getenv, os.Stdout); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if handled, err := startup.WriteContractProbe(os.Args[1:], os.Stdout); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	startupCfg, err := startup.Parse(os.Getenv)
	if err != nil {
		log.Fatalf("startup configuration: %v", err)
	}
	backendCfg, err := startup.ParseControlBackend(os.Getenv)
	if err != nil {
		log.Fatalf("control backend: %v", err)
	}
	cfg := config.Load()
	reserveID := os.Getenv("NORN_LOCAL_RESERVE_OPERATION")
	localReserve := len(os.Args) == 2 && os.Args[1] == localReserveArgument
	if reserveID != "" || (len(os.Args) > 1 && os.Args[1] == localReserveArgument) {
		if !localReserve || !validHeldID(reserveID) || !cfg.FleetContainedReviewVerifierEnabled || startupCfg.StartupMode != startup.ModeActive || startupCfg.SchemaMode == startup.SchemaModeMigrateOnly {
			log.Fatal(errLocalReserve)
		}
	}
	localStart := len(os.Args) == 2 && os.Args[1] == containedStartArgument
	if localStart || os.Getenv("NORN_LOCAL_START_CREDENTIALS") != "" || os.Getenv("NORN_LOCAL_START_SHA256") != "" || (len(os.Args) > 1 && os.Args[1] == containedStartArgument) {
		if !localStart || !cfg.FleetContainedReviewVerifierEnabled || startupCfg.StartupMode != startup.ModeActive || startupCfg.SchemaMode == startup.SchemaModeMigrateOnly || os.Getenv("NORN_LOCAL_START_CREDENTIALS") == "" || os.Getenv("NORN_LOCAL_START_SHA256") == "" {
			log.Fatal(errPrivateStart)
		}
	}
	if cfg.FleetContainedReviewVerifierEnabled && ((!localStart && !localReserve && len(os.Args) != 1) || startupCfg.SchemaMode == startup.SchemaModeMigrateOnly || startupCfg.StartupMode == startup.ModePassive) {
		log.Fatal("isolated review credentials require the foreground runtime")
	}
	if err := loadLocalReviewCredentials(cfg, backendCfg, os.Getenv("CREDENTIALS_DIRECTORY")); err != nil {
		log.Fatal(err)
	}
	if err := validateControlSecurityForBackend(cfg, backendCfg); err != nil {
		log.Fatalf("security configuration: %v", err)
	}
	if localReserve {
		request, readErr := readLocalPlan(os.Stdin, reserveID)
		if readErr != nil || runEtcdFleetMode(cfg, backendCfg, nil, request) != nil {
			log.Fatal(errLocalReserve)
		}
		return
	}
	if localStart {
		request, readErr := readLocalStart(os.Stdin, os.Getenv("NORN_LOCAL_START_SHA256"))
		if readErr != nil || runEtcdFleetMode(cfg, backendCfg, &request, nil) != nil {
			log.Fatal(errPrivateStart)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == containedInstallArgument {
		if len(os.Args) != 2 {
			log.Fatal("unexpected local bootstrap arguments")
		}
		if err := installLocalReview(cfg, backendCfg, os.Getenv("NORN_LOCAL_REVIEW_BUNDLE")); err != nil {
			log.Fatalf("local review bootstrap failed, retain and isolate the fixture: %v", err)
		}
		return
	}
	if handled, err := runEtcdManagedCredentialBootstrap(os.Args[1:], cfg, backendCfg); handled {
		if err != nil {
			log.Fatalf("etcd managed credential bootstrap: %v", err)
		}
		return
	}
	if handled, err := runEtcdCatalogTokenIssue(os.Args[1:], cfg, backendCfg); handled {
		if err != nil {
			log.Fatalf("etcd catalog token issuance: %v", err)
		}
		return
	}
	if handled, err := runEtcdAdminTokenIssue(os.Args[1:], cfg, backendCfg); handled {
		if err != nil {
			log.Fatalf("etcd admin token issuance: %v", err)
		}
		return
	}
	if backendCfg.Backend == startup.BackendEtcd && backendCfg.SourceValidation {
		if err := startup.RequireEtcdSourceValidationStartup(startupCfg); err != nil {
			log.Fatalf("etcd source validation: %v", err)
		}
		if err := runEtcdSourceValidation(cfg, backendCfg); err != nil {
			log.Fatalf("etcd source validation: %v", err)
		}
		return
	}
	if backendCfg.Backend == startup.BackendEtcd {
		if startupCfg.SchemaMode == startup.SchemaModeMigrateOnly {
			if err := runEtcdMigrateOnly(backendCfg); err != nil {
				log.Fatalf("etcd migrate-only: %v", err)
			}
			return
		}
		if startupCfg.StartupMode == startup.ModePassive {
			if err := validatePassiveBind(cfg.BindAddr); err != nil {
				log.Fatalf("startup configuration: %v", err)
			}
			if err := runEtcdPassiveRuntime(cfg, backendCfg); err != nil {
				log.Fatalf("etcd passive runtime: %v", err)
			}
			return
		}
		if err := runEtcdFleetRuntime(cfg, backendCfg); err != nil {
			log.Fatalf("etcd fleet runtime: %v", err)
		}
		return
	}
	if err := startup.RequireRuntimeCapabilities(backendCfg); err != nil {
		log.Fatalf("control backend: %v", err)
	}
	databaseID := databaseIdentity(cfg.DatabaseURL, cfg.AuditSigningKey)
	if startupCfg.StartupMode == startup.ModePassive {
		if err := validatePassiveBind(cfg.BindAddr); err != nil {
			log.Fatalf("startup configuration: %v", err)
		}
	}

	// Establish schema compatibility before telemetry, runtime clients,
	// recovery, watchers, or workers. Passive mode must remain a read-only
	// database check and exposes only its three loopback status routes.
	requireQuiescentControlDB := os.Getenv("NORN_REQUIRE_QUIESCENT_CONTROL_DB") == "true"
	preserveQueuedFleetApplyDispatch := os.Getenv("NORN_PRESERVE_QUEUED_FLEET_APPLY_DISPATCH") == "true"
	if preserveQueuedFleetApplyDispatch && !requireQuiescentControlDB {
		log.Fatalf("NORN_PRESERVE_QUEUED_FLEET_APPLY_DISPATCH=true requires NORN_REQUIRE_QUIESCENT_CONTROL_DB=true")
	}
	var db *store.DB
	if requireQuiescentControlDB {
		if startupCfg.SchemaMode != startup.SchemaModeMigrateOnly {
			log.Fatalf("NORN_REQUIRE_QUIESCENT_CONTROL_DB=true requires NORN_SCHEMA_MODE=migrate-only")
		}
		db, err = store.ConnectMigration(cfg.DatabaseURL)
	} else {
		db, err = store.Connect(cfg.DatabaseURL)
	}
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer db.Close()
	var migrator *store.SchemaMigrator
	if requireQuiescentControlDB {
		migrator, err = store.NewQuiescentControlSchemaMigratorWithOptions(db, store.SchemaMigratorOptions{
			PreserveQueuedFleetApplyDispatch: preserveQueuedFleetApplyDispatch,
		})
	} else {
		migrator, err = store.NewControlSchemaMigrator(db)
	}
	if err != nil {
		log.Fatalf("schema migration catalog: %v", err)
	}
	schemaStatus, err := startup.ApplySchemaMode(context.Background(), migrator, startupCfg)
	if err != nil {
		log.Fatalf("schema: %v", err)
	}
	// A legacy-baseline promotion starts the newly migrated API only to prove
	// that the application inventory survived.  It owns the durable runtime
	// fence before any recovery, runtime client, watcher, or worker can start.
	// The process deliberately remains a small loopback maintenance server
	// after its authenticated finalize call: only the controlled restart below
	// can make the normal writer-bearing runtime available.
	if os.Getenv("NORN_LEGACY_BASELINE_MAINTENANCE") == "true" {
		serveLegacyBaselineMaintenance(cfg, db, databaseID, schemaStatus, startupCfg)
		return
	}
	if os.Getenv("NORN_RECOVERED_FORWARD_MAINTENANCE") == "true" {
		serveRecoveredForwardMaintenance(cfg, db, databaseID, schemaStatus, startupCfg)
		return
	}
	// A held legacy-baseline fence is a durable maintenance state.  A reboot or
	// an accidentally cleared launchd environment must never turn it into a
	// normal writer-bearing process.  Only the protected launcher supplies the
	// exact transition ID after it has verified preservation.
	var legacyActivationFence *store.RuntimeMutationFence
	var recoveredForwardActivation *recoveredForwardActivation
	if fence, active, fenceErr := db.RuntimeMutationFenceState(context.Background()); fenceErr != nil {
		log.Fatalf("legacy baseline fence state: %v", fenceErr)
	} else if active && strings.HasPrefix(fence.Owner, "legacy-baseline:") {
		transitionID := strings.TrimSpace(os.Getenv("NORN_LEGACY_BASELINE_ACTIVATE_TRANSITION_ID"))
		if startupCfg.StartupMode != startup.ModeActive || startupCfg.SchemaMode != startup.SchemaModeCheck ||
			!validLegacyBaselineTransitionID(transitionID) ||
			fence.Owner != "legacy-baseline:"+transitionID ||
			fence.Reason != "legacy baseline finalization requested" {
			log.Fatalf("legacy baseline maintenance fence remains active (owner=%q epoch=%d); recover through the exact protected transition", fence.Owner, fence.Epoch)
		}
		legacyActivationFence = &fence
	} else if active && strings.HasPrefix(fence.Owner, "recovered-forward:") {
		activation, activationErr := validateRecoveredForwardActivation(cfg, db, databaseID, SourceSHA, fence, os.Getenv)
		if activationErr != nil {
			log.Fatalf("recovered-forward maintenance fence remains active (owner=%q epoch=%d): %v", fence.Owner, fence.Epoch, activationErr)
		}
		recoveredForwardActivation = activation
	}
	// Initializing the Apple runtime can start its VM. Preserve the durable
	// handoff fence until its exact candidate is admitted; the Mini lane uses
	// Nomad/Consul, so fail closed rather than permit an unproven local-runtime
	// side effect before that release boundary.
	if (legacyActivationFence != nil || recoveredForwardActivation != nil) && cfg.WorkloadConnector == connector.AppleContainer {
		log.Fatal("protected maintenance activation does not permit apple-container before the exact fence release")
	}
	if startupCfg.SchemaMode == startup.SchemaModeMigrateOnly {
		log.Printf("schema migration complete at version %d", schemaStatus.CurrentMigrationVersion)
		return
	}
	if startupCfg.StartupMode == startup.ModePassive {
		srv := newPassiveServer(cfg.BindAddr, cfg.Port, Version, databaseID, schemaStatus, startupCfg)
		go func() {
			log.Printf("norn %s passive schema status listening on %s", Version, srv.Addr)
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				log.Fatalf("passive server: %v", err)
			}
		}()
		quit := make(chan os.Signal, 1)
		signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
		<-quit
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		_ = srv.Shutdown(shutdownCtx)
		return
	}
	var privateAttestationVerifier *githubattestation.Verifier
	var nornPrivateSigner privateattestation.Signer
	var nornPrivateVerifier *privateattestation.Verifier
	if cfg.ReleaseAttestationTrustMode == "github-private" {
		privateAttestationVerifier, err = githubattestation.New(githubattestation.Config{
			AppID: cfg.ReleaseAttestationGitHubAppID, InstallationID: cfg.ReleaseAttestationGitHubInstallationID,
			PrivateKeyFile: cfg.ReleaseAttestationGitHubPrivateKeyFile, RegistryAuthFile: cfg.ReleaseAttestationRegistryAuthFile,
			APIBaseURL: cfg.ReleaseAttestationGitHubAPIBaseURL, GHPath: cfg.ReleaseAttestationGHPath,
		}, nil)
		if err != nil {
			log.Fatalf("private GitHub attestation verifier: %v", err)
		}
	}
	if cfg.ReleaseAttestationTrustMode == "norn-signed-private" && (cfg.EnvironmentID() == "staging" || cfg.EnvironmentID() == "production") {
		nornPrivateVerifier, err = privateattestation.NewVerifier(cfg.ReleasePrivateTrustedSigningKeys)
		if err != nil {
			log.Fatalf("Norn private attestation verifier: %v", err)
		}
		if cfg.EnvironmentID() == "staging" {
			switch cfg.ReleasePrivateSigningBackend {
			case "local":
				nornPrivateSigner, err = privateattestation.NewLocalSigner(cfg.ReleasePrivateSigningKeyFile)
			case "kms-helper":
				nornPrivateSigner, err = privateattestation.NewHelperSigner(cfg.ReleasePrivateKMSHelper, cfg.ReleasePrivateKMSKeyID)
			default:
				err = fmt.Errorf("unsupported signing backend %q", cfg.ReleasePrivateSigningBackend)
			}
			if err != nil {
				log.Fatalf("Norn private attestation signer: %v", err)
			}
			if !nornPrivateVerifier.Trusts(nornPrivateSigner.KeyID()) {
				log.Fatalf("Norn private attestation signer key is not in NORN_RELEASE_PRIVATE_TRUSTED_SIGNING_KEYS")
			}
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	shutdownOTEL, err := observe.Setup(ctx, observe.ConfigFromEnv("norn-api"))
	cancel()
	if err != nil {
		log.Printf("WARNING: otel setup: %v", err)
	}
	observe.ConfigureLogging("norn-api")
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if shutdownOTEL != nil {
			_ = shutdownOTEL(ctx)
		}
	}()

	cloudflared.SetConfigPath(cfg.CloudflaredConfig)
	cloudflared.SetBinaryPath(cfg.CloudflaredBinary)
	cloudflared.SetLaunchLabel(cfg.CloudflaredLaunchLabel)

	// Recovery changes durable state. During a legacy-baseline activation the
	// exact finalization fence is still held here, so defer every recovery write
	// until the guarded admission boundary has released that exact fence.
	// This keeps the preservation proof meaningful through activation.
	recoverRuntimeState := func() {
		if err := db.ReconcileExecSessions(context.Background()); err != nil {
			log.Printf("WARNING: exec session lease recovery: %v", err)
		}
		if os.Getenv("NORN_SKIP_DEPLOYMENT_RECOVERY") == "true" {
			log.Println("deployment recovery skipped")
		} else if err := db.RecoverInFlightDeployments(context.Background()); err != nil {
			log.Printf("WARNING: deployment recovery: %v", err)
		}
		if os.Getenv("NORN_SKIP_OPERATION_RECOVERY") == "true" {
			log.Println("operation recovery skipped")
		} else if err := db.RecoverExpiredOperations(context.Background()); err != nil {
			log.Printf("WARNING: operation recovery: %v", err)
		}
	}
	if legacyActivationFence == nil && recoveredForwardActivation == nil {
		recoverRuntimeState()
	} else if legacyActivationFence != nil {
		log.Println("legacy baseline recovery deferred until exact activation fence release")
	} else {
		log.Println("recovered-forward recovery deferred until exact activation fence release")
	}
	if cfg.IsFleetAuthorityOnly() {
		serveFleetAuthorityOnly(cfg, db)
		return
	}

	// Nomad
	nomadClient, err := nomad.NewClient(cfg.NomadAddr)
	if err != nil {
		log.Printf("WARNING: nomad unavailable (%v)", err)
	} else {
		if err := nomadClient.Healthy(); err != nil {
			log.Printf("WARNING: nomad not healthy (%v)", err)
		} else {
			log.Println("nomad connected at " + cfg.NomadAddr)
		}
	}

	// Consul
	consulClient, err := consul.NewClient(cfg.ConsulAddr)
	if err != nil {
		log.Printf("WARNING: consul unavailable (%v)", err)
	} else {
		if err := consulClient.Healthy(); err != nil {
			log.Printf("WARNING: consul not healthy (%v)", err)
		} else {
			log.Println("consul connected at " + cfg.ConsulAddr)
		}
	}

	// S3
	var s3Client *storage.Client
	if cfg.S3Endpoint != "" {
		s3Client, err = storage.NewClient(storage.Config{
			Endpoint:            cfg.S3Endpoint,
			AccessKey:           cfg.S3AccessKey,
			SecretKey:           cfg.S3SecretKey,
			Region:              cfg.S3Region,
			UseSSL:              cfg.S3UseSSL,
			Provider:            cfg.S3Provider,
			ForcePathStyle:      cfg.S3ForcePath,
			GarageAdminEndpoint: cfg.GarageAdminEndpoint,
			GarageAdminToken:    cfg.GarageAdminToken,
		})
		if err != nil {
			log.Printf("WARNING: S3 storage unavailable (%v)", err)
		} else {
			log.Println("S3 storage connected at " + cfg.S3Endpoint)
		}
	}

	// Redpanda / Kafka
	var redpandaClient *redpanda.Client
	if len(cfg.RedpandaBrokers) > 0 {
		redpandaClient, err = redpanda.NewClient(redpanda.Config{
			Brokers: cfg.RedpandaBrokers,
			RPKPath: cfg.RedpandaRPKPath,
		})
		if err != nil {
			log.Printf("WARNING: redpanda unavailable (%v)", err)
		} else if err := redpandaClient.Healthy(context.Background()); err != nil {
			log.Printf("WARNING: redpanda not healthy (%v)", err)
		} else {
			log.Println("redpanda connected at " + strings.Join(cfg.RedpandaBrokers, ","))
		}
	}

	// WebSocket hub
	allowedOrigins := []string{"http://localhost:5173", "http://localhost:3000"}
	if cfg.AllowedOrigins != "" {
		for _, o := range strings.Split(cfg.AllowedOrigins, ",") {
			o = strings.TrimSpace(o)
			if o != "" {
				allowedOrigins = append(allowedOrigins, o)
			}
		}
	}
	ws := hub.New(allowedOrigins)
	ws.SetStore(db)

	beaconSvc := beacon.New(db, ws, beacon.Config{
		Environment: cfg.BeaconEnvironment,
		SinkURL:     cfg.BeaconSinkURL,
		SinkKeyID:   cfg.BeaconSinkKeyID,
		SinkSecret:  cfg.BeaconSinkSecret,
	})
	if cfg.BeaconSinkURL != "" {
		log.Println("beacon sink configured")
	}

	notifier := beacon.NewNotifier(db)
	beaconSvc.SetNotifier(notifier)

	// Saga store (archive-aware reads when an evidence archive is configured)
	historyStore, evidenceArchiver, err := configureEvidenceArchive(cfg, db, saga.NewPostgresStore(db.Pool))
	if err != nil {
		log.Fatalf("evidence archive: %v", err)
	}
	sagaStore := historyStore

	// Secrets manager
	sec := secrets.NewManager(cfg.AppsDir)
	var localEngine *engine.Engine
	var workloads connector.Connector
	var runtimeBackend containerruntime.Backend
	if cfg.WorkloadConnector == connector.AppleContainer {
		runtimeBackend = containerruntime.AppleContainer
		runtimeCtx, runtimeCancel := context.WithTimeout(context.Background(), 60*time.Second)
		err = engine.EnsureRuntime(runtimeCtx)
		runtimeCancel()
		if err != nil {
			log.Fatalf("apple-container runtime: %v", err)
		}
		localEngine, err = engine.New(db, beaconSvc, cfg.AppsDir)
		if err != nil {
			log.Fatalf("apple-container connector: %v", err)
		}
		localEngine.SetEnvironmentProvider(sec.EnvMap)
		workloads = connector.NewApple(localEngine)
	} else {
		runtimeBackend = containerruntime.Docker
		workloads = connector.NewNomadConsul(nomadClient, consulClient)
	}
	containerRuntime := containerruntime.New(runtimeBackend, cfg.RegistryURL)
	if err := workloads.Validate(&model.InfraSpec{}, cfg.Production()); err != nil && cfg.WorkloadConnector == connector.AppleContainer {
		log.Fatalf("workload connector: %v", err)
	}
	log.Printf("workload connector: %s (container runtime: %s)", workloads.Name(), containerRuntime.Backend())

	databaseTargets, err := configureDatabaseTargets(context.Background(), cfg, db)
	if err != nil {
		log.Fatalf("database targets: %v", err)
	}
	if databaseTargets == nil {
		log.Println("application databases use v2 routing (NORN_DATABASE_PROFILE unset)")
	} else {
		log.Printf("application database work binds catalog targets for profile %s", databaseTargets.ProfileID)
	}
	buildTestEffects, err := configureBuildTestEffects(cfg, db, supervisor.NewCgroupBackend)
	if err != nil {
		log.Fatalf("build.test execution: %v", err)
	}
	snapshotEffects, err := configureSnapshotEffects(cfg, db, supervisor.NewCgroupBackend)
	if err != nil {
		log.Fatalf("snapshot execution: %v", err)
	}
	migrationEffects, err := configureMigrationEffects(cfg, db, supervisor.NewCgroupBackend)
	if err != nil {
		log.Fatalf("migration execution: %v", err)
	}
	if buildTestEffects == nil {
		log.Println("build.test runs in legacy unfenced mode (NORN_BUILD_TEST_EXECUTION=legacy-unfenced)")
	} else {
		log.Println("build.test runs through the supervised external-effect executor")
	}

	// Deploy pipeline
	pipe := &pipeline.Pipeline{
		DB:                              db,
		CheckpointStore:                 db,
		Nomad:                           nomadClient,
		Consul:                          consulClient,
		Workloads:                       workloads,
		ContainerRuntime:                containerRuntime,
		WS:                              ws,
		SagaStore:                       sagaStore,
		Secrets:                         sec,
		AppsDir:                         cfg.AppsDir,
		GitToken:                        cfg.GitToken,
		GitSSHKey:                       cfg.GitSSHKey,
		RegistryURL:                     cfg.RegistryURL,
		NetworkMode:                     cfg.NetworkMode,
		IngressURL:                      cfg.IngressURL,
		ExternalIngress:                 cfg.ExternalIngress,
		Production:                      cfg.Production(),
		StrictSecrets:                   cfg.StrictSecrets,
		ArtifactSigningPublicKey:        cfg.ArtifactSigningPublicKey,
		ArtifactDenySeverities:          cfg.ArtifactDenySeverities,
		CosignPath:                      cfg.CosignPath,
		TrivyPath:                       cfg.TrivyPath,
		ReleaseAdmissionMode:            cfg.ReleaseAdmissionMode,
		ReleaseEnvironment:              cfg.EnvironmentID(),
		ReleaseAttestationTrustMode:     cfg.ReleaseAttestationTrustMode,
		ReleaseRegistryAuthFile:         cfg.ReleaseAttestationRegistryAuthFile,
		ReleaseRegistryNodePullReady:    cfg.ReleaseRegistryNodePullReady,
		ExternalFleetBootstrapSignerRef: externalFleetBootstrapSignerForPipeline(cfg),
		TrustedQualificationSigningKeys: cfg.TrustedQualificationSigningKeys,
		ReleaseAttestationIssuer:        cfg.ReleaseAttestationIssuer,
		ReleaseAttestationRepositories:  cfg.ReleaseAttestationRepositories,
		ReleaseAttestationWorkflowRefs:  cfg.ReleaseAttestationWorkflowRefs,
		ReleaseRequireSBOM:              cfg.ReleaseRequireSBOM,
		Beacon:                          beaconSvc,
		Storage:                         s3Client,
		SnapshotObjects:                 s3Client,
		Redpanda:                        redpandaClient,
		BuildTestEffects:                buildTestEffects,
		SnapshotEffects:                 snapshotEffects,
		MigrationEffects:                migrationEffects,
		DatabaseTargets:                 databaseTargets,
		WPColdStartGate:                 cfg.WPColdStartGate,
	}
	if privateAttestationVerifier != nil {
		pipe.VerifyPrivateKeylessAttestations = privateAttestationVerifier.Verify
	}
	if nornPrivateVerifier != nil {
		pipe.VerifyNornPrivateAttestations = nornPrivateVerifier.Verify
	}
	scaleEffects, err := pipeline.NewNomadScaleEffects(db, nomadClient)
	if err != nil {
		log.Fatalf("configure durable app.scale effects: %v", err)
	}
	pipe.ScaleEffects = scaleEffects
	restartEffects, err := pipeline.NewNomadRestartEffects(db, nomadClient)
	if err != nil {
		log.Fatalf("configure durable app.restart effects: %v", err)
	}
	pipe.RestartEffects = restartEffects
	cronPauseEffects, err := pipeline.NewNomadCronPauseEffects(db, nomadClient)
	if err != nil {
		log.Fatalf("configure durable app.cron-pause effects: %v", err)
	}
	pipe.CronPauseEffects = cronPauseEffects
	cronResumeEffects, err := pipeline.NewNomadCronResumeEffects(db, nomadClient, pipe)
	if err != nil {
		log.Fatalf("configure durable app.cron-resume effects: %v", err)
	}
	pipe.CronResumeEffects = cronResumeEffects
	cronScheduleEffects, err := pipeline.NewNomadCronScheduleEffects(db, nomadClient, pipe)
	if err != nil {
		log.Fatalf("configure durable app.cron-schedule effects: %v", err)
	}
	pipe.CronScheduleEffects = cronScheduleEffects
	if nomadClient != nil {
		cronTriggerEffects, triggerErr := pipeline.NewCronTriggerEffects(db, nomadClient)
		if triggerErr != nil {
			log.Printf("WARNING: cron trigger effects unavailable: %v", triggerErr)
		} else {
			pipe.CronTriggerEffects = cronTriggerEffects
		}
	}
	canaryPromotionEffects, err := pipeline.NewNomadCanaryPromotionEffects(db, nomadClient)
	if err != nil {
		log.Fatalf("configure durable app.canary-promote effects: %v", err)
	}
	pipe.CanaryPromotionEffects = canaryPromotionEffects
	cloudflaredEffects, err := pipeline.NewCloudflaredEffects(db)
	if err != nil {
		log.Fatalf("configure durable cloudflared effects: %v", err)
	}
	pipe.CloudflaredEffects = cloudflaredEffects

	// Construct the acceptance boundary and verify any retained private
	// invocation envelopes before a worker can claim operations.
	h := handler.New(db, nomadClient, consulClient, ws, cfg, pipe, beaconSvc, sec, sagaStore, s3Client, redpandaClient)
	h.ConfigureWorkloads(workloads, localEngine, containerRuntime)
	h.ConfigurePrivateReleaseSigner(nornPrivateSigner)
	if cfg.EnvironmentID() == "staging" && externalFleetVerifierRequested(cfg) {
		verifier, verifierErr := handler.ExternalFleetDeploymentVerifierFromConfig(cfg)
		if verifierErr != nil {
			log.Fatalf("external Fleet deployment verifier: %v", verifierErr)
		}
		h.ConfigureExternalFleetDeploymentVerifier(verifier)
	}
	if err := h.OperationStoreError(); err != nil {
		log.Fatalf("operation acceptance: %v", err)
	}
	pipe.SetOperationStore(h.OperationStore())
	if err := preflightConfiguredPrivateInvocationKeys(context.Background(), cfg, h.OperationStore()); err != nil {
		log.Fatalf("private invocation startup preflight: %v", err)
	}
	functionV3Admission, functionV3Worker, err := configureFunctionV3(cfg, db, pipe, nomadClient, sec, h.OperationStore())
	if err != nil {
		log.Fatalf("function v3 startup: %v", err)
	}
	if functionV3Worker != nil && os.Getenv("NORN_SKIP_OPERATION_WORKER") == "true" {
		log.Fatal("function v3 requires the claimed operation worker")
	}
	if functionV3Worker != nil && evidenceArchiver == nil {
		log.Fatal("function v3 requires an evidence archiver")
	}

	// This is the final normal-startup boundary before any worker, watcher, or
	// effect executor can admit work.  A legacy maintenance POST never clears
	// the durable fence; this exact candidate process does, only after its
	// dependencies and full route graph have been constructed successfully.
	if legacyActivationFence != nil {
		if err := validateLegacyBaselineActivationBinary(strings.TrimSpace(os.Getenv("NORN_LEGACY_BASELINE_CANDIDATE_SHA")), SourceSHA); err != nil {
			log.Fatalf("legacy baseline activation binary identity: %v", err)
		}
		if err := db.ReleaseRuntimeMutationFence(context.Background(), *legacyActivationFence); err != nil {
			log.Fatalf("legacy baseline activation fence: %v", err)
		}
		if active, err := db.RuntimeMutationFenceActive(context.Background()); err != nil || active {
			log.Fatalf("legacy baseline activation fence did not clear: active=%t err=%v", active, err)
		}
		log.Printf("legacy baseline transition %q activated at runtime admission boundary", strings.TrimSpace(os.Getenv("NORN_LEGACY_BASELINE_ACTIVATE_TRANSITION_ID")))
		recoverRuntimeState()
	}
	if recoveredForwardActivation != nil {
		if err := db.ReleaseRuntimeMutationFence(context.Background(), recoveredForwardActivation.fence); err != nil {
			log.Fatalf("recovered-forward activation fence: %v", err)
		}
		if active, err := db.RuntimeMutationFenceActive(context.Background()); err != nil || active {
			log.Fatalf("recovered-forward activation fence did not clear: active=%t err=%v", active, err)
		}
		log.Printf("recovered-forward transition %q activated candidate %s at runtime admission boundary", recoveredForwardActivation.transitionID, recoveredForwardActivation.candidateSHA)
		recoverRuntimeState()
	}
	// The durable event poller is a watcher too; don't start it until any
	// recovered-forward/legacy admission fence has been released by this exact
	// candidate. Ordinary startup reaches here with no held transition fence.
	go ws.Run()
	// This writes the durable evidence reserve policy. A legacy-baseline
	// candidate may write it only after its exact binary identity released the
	// held fence, leaving the preservation comparison free of candidate writes.
	if err := applyEvidenceReservePolicy(context.Background(), cfg, db, evidenceArchiver != nil); err != nil {
		log.Fatalf("evidence reserve: %v", err)
	}
	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	if localEngine != nil {
		localEngine.Start(workerCtx)
		defer localEngine.Stop()
	}
	if os.Getenv("NORN_SKIP_OPERATION_WORKER") == "true" {
		log.Println("operation worker skipped")
	} else {
		opWorker := worker.NewOperationWorker(db, pipe)
		go opWorker.Run(workerCtx)
		if functionV3Worker != nil {
			go functionV3Worker.Run(workerCtx, 2*time.Second)
			go (&worker.FunctionInvocationCleanupConsumer{Store: db, Remote: nomadClient}).Run(workerCtx, 5*time.Second)
		}
	}
	if evidenceArchiver != nil {
		log.Printf("evidence archive enabled in %s mode", evidenceArchiver.Mode)
		go runEvidenceArchiver(workerCtx, evidenceArchiver, time.Minute)
	}
	if cfg.WorkloadConnector == connector.AppleContainer {
		if os.Getenv("NORN_SKIP_ENGINE_WATCHER") == "true" {
			log.Println("apple-container watcher skipped")
		} else {
			engineWatcher := watch.NewEngineWatcher(localEngine, beaconSvc, cfg.AppsDir)
			go engineWatcher.Run(workerCtx)
		}
	} else if os.Getenv("NORN_SKIP_NOMAD_WATCHER") == "true" {
		log.Println("nomad allocation watcher skipped")
	} else {
		nomadWatcher := watch.NewNomadAllocationWatcher(nomadClient, consulClient, beaconSvc, cfg.AppsDir)
		go nomadWatcher.Run(workerCtx)
	}

	logSpool, logCollector, err := configureLogCollection(cfg, nomadClient)
	if err != nil {
		log.Fatalf("log collection: %v", err)
	}
	if logSpool != nil {
		defer logSpool.Close()
		h.SetLogSpool(logSpool)
	}
	if logCollector != nil {
		log.Printf("log collection enabled in %s", cfg.LogSpoolDir)
		go logCollector.Run(workerCtx, cfg.LogCollectInterval)
	}

	// Router
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   allowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Content-Type", "Authorization", "Cf-Access-Jwt-Assertion", "Idempotency-Key", "X-Norn-Step-Up"},
		AllowCredentials: true,
	}))

	// CF Access auth
	if cfg.CFAccessTeamDomain != "" && cfg.CFAccessAUD != "" {
		cfValidator := auth.NewCFAccessValidator(cfg.CFAccessTeamDomain, cfg.CFAccessAUD)
		r.Use(cfValidator.Middleware)
		log.Println("CF Access auth enabled")
	}
	r.Use(h.WakeGatewayHostMiddleware)

	// Control authorization also enforces Cloudflare-only explicit-auth
	// configurations. The CF validator authenticates assertions when present;
	// this layer rejects their absence on protected routes.
	if cfg.APIToken != "" || cfg.RequireExplicitAuth {
		r.Use(bearerAuth(cfg.APIToken, h, cfg.RequireExplicitAuth))
		log.Println("control authorization enabled")
	}
	r.Use(h.MutationAuditMiddleware)
	r.Use(h.ProductionMutationAdmissionMiddleware)
	r.Use(h.EvidenceReserveAdmissionMiddleware)
	r.Use(h.AccessMiddleware)
	r.Get("/metrics", h.Metrics)

	r.Route("/api", func(r chi.Router) {
		r.Get("/health", h.Health)
		r.Get("/metrics", h.Metrics)
		r.Get("/runtime", h.RuntimeInfo)
		r.Get("/version", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"version": Version, "sourceSha": SourceSHA})
		})
		r.Get("/schema", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(schemaPayload(Version, databaseID, schemaStatus, startupCfg))
		})

		r.Post("/webhooks/{provider}", h.Webhook)
		r.Get("/webhooks/deliveries", h.ListWebhookDeliveries)
		r.Post("/webhooks/deliveries/{id}/replay", h.ReplayWebhookDelivery)

		r.Get("/stats", h.Stats)
		r.Get("/observability/bundle", h.ObservabilityBundle)
		r.Get("/observability/alerts.yml", h.PrometheusAlerts)
		r.Get("/observability/prometheus.yml", h.PrometheusConfig)
		r.Post("/observability/services/install", h.ObservabilityServicesInstall)
		r.Get("/services/manifest", h.ServiceManifest)
		r.Get("/ops/platform", h.PlatformOps)
		r.Get("/operator/inbox", h.OperatorInbox)
		r.Get("/operator/cron", h.OperatorCronOverview)
		r.Get("/operator/wake-targets", h.OperatorWakeTargets)
		r.Get("/operator/deploy-confidence", h.OperatorDeployConfidence)
		r.Get("/operator/snapshot-readiness", h.OperatorSnapshotReadiness)
		r.Get("/operator/auth-hints", h.OperatorAuthHints)
		r.Get("/operator/actions", h.OperatorActions)
		r.Get("/platform/releases", h.PlatformReleases)
		r.Post("/platform/releases/{sha}/rollback", h.PlatformRollbackRelease)
		r.Get("/ops/contextdb", h.ContextDBOps)
		r.Post("/ops/contextdb/feedback/{eventID}/rollback", h.ContextDBRollbackFeedback)
		r.Get("/apps", h.ListApps)
		r.Get("/deployments", h.ListDeployments)
		r.Get("/deployments/{id}/steps", h.ListDeploymentSteps)
		r.Get("/operations", h.ListOperations)
		r.Get("/operations/active", h.ActiveOperations)
		r.Get("/operations/{id}", h.GetOperation)
		r.Get("/alerts/rules", h.AlertRules)
		r.Get("/resources/suggestions", h.ResourceSuggestions)
		r.Get("/tuning/recommendations", h.TuningRecommendations)
		r.Get("/events", h.ListEvents)
		r.Post("/events", h.CreateEvent)
		r.Get("/events/active", h.ActiveIncidents)
		r.Get("/events/correlated", h.CorrelatedEvents)
		r.Post("/events/reconcile", h.ReconcileEvents)
		r.Get("/events/{id}", h.GetEvent)
		r.Post("/events/{id}/ack", h.AcknowledgeEvent)
		r.Post("/events/{id}/snooze", h.SnoozeEvent)
		r.Post("/events/{id}/open", h.OpenEvent)
		r.Get("/events/sinks", h.EventSinks)
		r.Post("/events/test", h.TestEvent)
		r.Post("/incidents/action", h.IncidentAction)
		r.Get("/validate", h.ValidateAll)
		r.Get("/validate/{id}", h.ValidateApp)
		r.Get("/secrets/status", h.SecretsStatusAll)
		r.Get("/secrets/migration-plan", h.SecretsMigrationPlan)
		r.Get("/saga", h.ListRecentSaga)
		r.Get("/saga/{sagaId}", h.GetSagaEvents)
		r.Get("/cloudflared/ingress", h.CloudflaredIngress)
		r.Get("/access/events", h.AccessEvents)
		r.Get("/access/patterns", h.AccessPatterns)
		r.Post("/access/observations", h.RecordAccessObservations)
		r.Get("/access/cloudflare/status", h.CloudflareAccessStatus)
		r.Post("/access/cloudflare/sync", h.CloudflareAccessSync)
		r.Post("/access/cloudflare/logpush", h.CloudflareLogpush)
		r.HandleFunc("/a/{app}", h.WakeGatewayAppAlias)
		r.HandleFunc("/a/{app}/*", h.WakeGatewayAppAlias)
		r.HandleFunc("/wake-gateway/{host}", h.WakeGateway)
		r.HandleFunc("/wake-gateway/{host}/*", h.WakeGateway)

		r.Get("/notifications/channels", h.ListNotificationChannels)
		r.Post("/notifications/channels", h.CreateNotificationChannel)
		r.Post("/notifications/channels/bootstrap", h.BootstrapNotificationChannels)
		r.Post("/notifications/channels/{id}/test", h.TestNotificationChannel)
		r.Delete("/notifications/channels/{id}", h.DeleteNotificationChannel)
		r.Get("/deploy-groups", h.ListDeployGroups)
		r.Post("/deploy-groups/{name}/deploy", h.DeployGroup)

		r.Get("/access/grants", h.ListAccessGrants)
		r.Post("/access/grants", h.CreateAccessGrant)
		r.Delete("/access/grants/{id}", h.DeleteAccessGrant)
		r.Post("/access/tokens", h.CreateAccessToken)

		r.Get("/ops/contextdb/evaluator-readiness", h.EvaluatorReadiness)

		r.Get("/v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
			writeControlCapabilitiesForConfig(cfg, w, r)
		})
		r.Get("/v1/openapi.yaml", contract.ServeOpenAPI)
		r.Post("/v1/enrollments", h.StartDeviceEnrollment)
		r.Get("/v1/enrollments", h.ListDeviceEnrollments)
		r.Post("/v1/enrollments/approve", h.ApproveDeviceEnrollment)
		r.Post("/v1/enrollments/{id}/exchange", h.ExchangeDeviceEnrollment)
		r.Get("/v1/devices", h.ListDevices)
		r.Delete("/v1/devices/{id}", h.RevokeDevice)
		r.Post("/v1/auth/rotate", h.RotateCurrentToken)
		r.Post("/v1/auth/revoke", h.RevokeCurrentToken)
		r.Post("/v1/auth/github-actions/exchange", h.ExchangeGitHubActionsOIDC)
		r.Post("/v1/auth/step-up/challenges", h.CreateStepUpChallenge)
		r.Post("/v1/auth/step-up/challenges/{id}/verify", h.VerifyStepUpChallenge)
		r.Get("/v1/apps", h.ListApps)
		r.Post("/v1/apps", h.CreateApp)
		if !cfg.IsAppCatalogReadOnly() && !cfg.IsFleetAuthorityOnly() {
			if err := registerLaunchLocal(r, os.Getenv("NORN_LAUNCH_CONFIG"), localExecutorRoot(cfg)); err != nil {
				log.Fatal(err)
			}
		}
		r.With(handler.ValidateAppID).Get("/v1/apps/{id}", h.GetApp)
		r.With(handler.ValidateAppID).Get("/v1/apps/{id}/scale-status", h.GetAppScaleStatus)
		r.With(handler.ValidateAppID).Put("/v1/apps/{id}/deployment", h.UpdateAppDeployment)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/releases/preflight", h.QueueReleasePreflight)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/private-attestations", h.CreatePrivateReleaseAttestation)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/releases/deployments", h.QueueReleaseDeployment)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/external-deployments/begin", h.BeginExternalFleetDeploymentAdmission)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/external-deployments/resume", h.ResumeExternalFleetDeploymentAdmission)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/external-deployments/admit", h.AdmitExternalFleetDeploymentV4)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/external-deployments/cleanup", h.CompleteExternalFleetDeploymentCleanup)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/external-deployments/reconcile", h.ReconcileExternalFleetDeploymentAdmission)
		r.With(handler.ValidateAppID).Get("/v1/apps/{id}/external-deployments/context/{admissionId}", h.GetExternalFleetDeploymentAdmissionContext)
		// Deprecated compatibility alias: it delegates to the same v4-only
		// handler and is intentionally absent from the public OpenAPI contract.
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/external-deployments", h.AdmitExternalFleetDeploymentV4)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/releases/rollbacks", h.QueueReleaseRollback)
		r.With(handler.ValidateAppID).Get("/v1/apps/{id}/qualifications", h.ListReleaseQualifications)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/qualifications", h.CreateReleaseQualification)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/promotions", h.QueueReleasePromotion)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/exec-sessions", h.CreateExecSession)
		r.With(handler.ValidateAppID).Get("/v1/apps/{id}/snapshots", h.ListAppSnapshotsV1)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/snapshots", h.QueueAppSnapshot)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/snapshots/retention", h.QueueAppSnapshotRetention)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/snapshots/{snapshot}/restore", h.QueueAppSnapshotRestore)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/migrations", h.QueueAppMigration)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/rollbacks", h.QueueAppRollback)
		r.Get("/v1/deployments", h.ListDeploymentsV1)
		r.Get("/v1/deployments/{id}", h.GetDeploymentV1)
		r.Get("/v1/deployments/{id}/steps", h.ListDeploymentStepsV1)
		r.Get("/v1/services/manifest", h.ServiceManifestV1)
		r.With(handler.ValidateAppID).Get("/v1/apps/{id}/databases/health", h.AppDatabaseHealth)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/databases/baseline", h.RecordDatabaseBaseline)
		r.With(handler.ValidateAppID).Get("/v1/apps/{id}/sagas/{sagaId}", h.GetAppSagaHistory)
		r.With(handler.ValidateAppID).Get("/v1/apps/{id}/logs/history", h.GetAppLogHistory)
		r.Get("/v1/evidence/archive", h.GetEvidenceArchiveHealth)
		r.Get("/v1/database/catalog", h.GetDatabaseCatalog)
		r.Post("/v1/database/catalog/activations", h.ActivateDatabaseCatalog)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/operations/{operationID}/deployment-reconciliation", h.QueueDeploymentReconciliation)
		r.With(handler.ValidateAppID).Post("/v1/apps/{id}/operations/{operationID}/cron-trigger-reconciliation", h.QueueCronTriggerReconciliation)
		r.Post("/v1/validate/infraspec", h.ValidateInfraSpecDocument)
		r.Post("/v1/fleet/validate", h.ValidateFleetDocument)
		r.Get("/v1/fleet/node-pools", h.FleetInventory)
		r.Get("/v1/fleet/plans", h.ListFleetPlans)
		r.Get("/v1/fleet/github", h.FleetGitHubStatus)
		r.Get("/v1/fleet/plans/{planID}/reconciliations", h.ListFleetReconciliations)
		r.Post("/v1/fleet/plans/{planID}/reconciliations", h.RecordFleetReconciliation)
		r.Get("/v1/fleet/plans/{planID}/attempts", h.ListFleetRunnerAttempts)
		r.Post("/v1/fleet/plans/{planID}/attempts", h.StartFleetRunnerAttempt)
		r.Get("/v1/fleet/plans/{planID}/attempts/{attemptID}", h.GetFleetRunnerAttempt)
		r.Get("/v1/fleet/plans/{planID}/attempts/{attemptID}/approved-terminal", h.GetApprovedFleetTerminal)
		r.Post("/v1/fleet/plans/{planID}/attempts/{attemptID}/validate-fence", h.ValidateFleetRunnerFenceBinding)
		r.Post("/v1/fleet/plans/{planID}/attempts/{attemptID}/heartbeat", h.HeartbeatFleetRunnerAttempt)
		r.Post("/v1/fleet/plans/{planID}/attempts/{attemptID}/advance", h.AdvanceFleetRunnerAttempt)
		r.Post("/v1/fleet/plans/{planID}/attempts/{attemptID}/cancel", h.CancelFleetRunnerAttempt)
		r.Post("/v1/fleet/plans/{planID}/github/pull-request", h.CreateFleetGitHubPullRequest)
		r.Post("/v1/fleet/plans/{planID}/github/prepare", h.PrepareFleetGitHubApply)
		r.Post("/v1/fleet/plans/{planID}/github/prepare/reset", h.ResetFleetGitHubPreparation)
		r.Post("/v1/fleet/plans/{planID}/github/execute", h.ExecuteFleetGitHubApply)
		r.Post("/v1/fleet/plans/{planID}/github/rerun", h.RerunFleetGitHubApply)
		r.Post("/v1/fleet/plans/{planID}/github/dispatch", h.DispatchFleetGitHubApply)
		r.Post("/v1/fleet/plans/{planID}/github/reconcile", h.ReconcileFleetGitHubReservation)
		r.Post("/v1/fleet/node-pools/{pool}/plan", h.PlanFleetCapacity)
		r.Get("/v1/exec-sessions", h.ListExecSessions)
		r.Get("/v1/exec-sessions/{id}", h.GetExecSession)
		r.Delete("/v1/exec-sessions/{id}", h.CancelExecSession)
		r.Get("/v1/exec-sessions/{id}/stream", h.ExecSessionStream)
		r.Get("/v1/releases", h.PlatformReleases)
		r.Get("/v1/host/status", h.HostStatus)
		r.Get("/v1/host/metrics", h.HostMetrics)
		r.Get("/v1/host/metrics/history", h.HostMetricsHistory)
		r.Get("/v1/host/runtime", h.RuntimeInfo)
		r.Get("/v1/production/readiness", h.ProductionReadiness)
		r.Get("/v1/production/drills", h.ListRecoveryDrills)
		r.Post("/v1/production/drills", h.StartRecoveryDrill)
		r.Post("/v1/production/drills/{id}/complete", h.CompleteRecoveryDrill)
		r.Get("/v1/audit/mutations", h.MutationAuditEvents)
		r.Post("/v1/audit/mutations/{id}/incident", h.AcknowledgeMutationAuditIncident)
		r.Get("/v1/events/info", ws.HandleInfo)
		r.Get("/v1/events", ws.HandleConnect)
		r.Get("/v1/operations", h.ListOperations)
		r.Get("/v1/operations/active", h.ActiveOperations)
		r.Get("/v1/operations/{id}", h.GetOperation)
		r.Get("/v1/operations/{id}/mysql-restore-inspection", h.GetMySQLRestoreInspection)
		r.Post("/v1/operations/{id}/cancel", h.CancelOperation)
		r.Post("/v1/platform/preflights", h.QueuePlatformPreflight)
		r.Post("/v1/platform/upgrades", h.QueuePlatformUpgrade)
		r.Post("/v1/platform/rollbacks", h.QueuePlatformRollback)
		r.Post("/v1/platform/smoke", h.QueuePlatformSmoke)
		r.Post("/v1/host/assurances", h.QueueHostAssurance)

		r.Route("/apps/{id}", func(r chi.Router) {
			r.Use(handler.ValidateAppID)
			r.Get("/", h.GetApp)
			r.Post("/preflight", h.Preflight)
			r.Post("/deploy", h.Deploy)
			r.Get("/logs", h.StreamLogs)
			r.Post("/restart", h.RestartApp)
			r.Post("/scale", h.ScaleApp)
			r.Post("/rollback", h.Rollback)
			r.Get("/secrets", h.ListSecrets)
			r.Get("/secrets/status", h.SecretsStatusApp)
			r.Put("/secrets", h.UpdateSecrets)
			r.Delete("/secrets/{key}", h.DeleteSecret)
			r.Get("/snapshots", h.ListSnapshots)
			r.Post("/snapshots/retention", h.ApplySnapshotRetention)
			r.Post("/snapshots/{ts}/restore", h.RestoreSnapshot)
			r.Get("/cron/history", h.CronHistory)
			r.Post("/cron/trigger", h.CronTrigger)
			r.Post("/cron/pause", h.CronPause)
			r.Post("/cron/resume", h.CronResume)
			r.Put("/cron/schedule", h.CronUpdateSchedule)
			// Function invocation has one execution boundary: signed acceptance
			// followed by the claimed worker. An incomplete capability is an
			// explicit unavailable endpoint; it must never fall back to the
			// legacy HTTP-to-Nomad submission path.
			r.Post("/invoke", functionInvocationRoute(functionV3Admission))
			r.Get("/function/history", h.FunctionHistory)
			r.Get("/canary", h.CanaryStatus)
			r.Post("/promote", h.PromoteCanary)
			r.Post("/snapshots/export", h.ExportSnapshot)
			r.Get("/snapshots/remote", h.ListRemoteSnapshots)
			r.Post("/snapshots/import", h.ImportSnapshot)
			r.Post("/forge", h.Forge)
			r.Post("/teardown", h.Teardown)
			r.Post("/endpoints/toggle", h.ToggleEndpoint)
			r.Get("/exec", h.ExecAlloc)
		})
	})

	r.Get("/ws", ws.HandleConnect)

	// Serve UI static files
	if cfg.UIDir != "" {
		fileServer(r, cfg.UIDir)
	}

	srv := &http.Server{
		Addr:              cfg.BindAddr + ":" + cfg.Port,
		Handler:           otelhttp.NewHandler(r, "norn.api"),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 20,
	}

	go func() {
		log.Printf("norn v2 %s listening on %s:%s", Version, cfg.BindAddr, cfg.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("shutting down...")
	workerCancel()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	srv.Shutdown(shutdownCtx)
}

func pairingOnlyHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		root := "/api/v1/fleet/platform-operator/enrollments"
		allowed := r.Method == http.MethodPost && (r.URL.Path == root || r.URL.Path == root+"/approve" ||
			(strings.HasPrefix(r.URL.Path, root+"/") && strings.HasSuffix(r.URL.Path, "/exchange")))
		if !allowed {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type legacyBaselineFinalizeRequest struct {
	TransitionID string `json:"transitionId"`
	Owner        string `json:"owner"`
	Epoch        int64  `json:"epoch"`
}

func serveLegacyBaselineMaintenance(cfg *config.Config, db *store.DB, databaseID string, schemaStatus store.SchemaStatus, startupCfg startup.Config) {
	r, err := newLegacyBaselineMaintenanceHandler(cfg, db, databaseID, schemaStatus, startupCfg, strings.TrimSpace(os.Getenv("NORN_LEGACY_BASELINE_TRANSITION_ID")))
	if err != nil {
		log.Fatalf("legacy baseline maintenance: %v", err)
	}
	srv := &http.Server{Addr: cfg.BindAddr + ":" + cfg.Port, Handler: r, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 1 << 20}
	go func() {
		log.Printf("norn %s legacy baseline preservation listening on %s", Version, srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("legacy baseline maintenance server: %v", err)
		}
	}()
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	_ = srv.Shutdown(shutdownCtx)
}

// newLegacyBaselineMaintenanceHandler is split from the process lifecycle so
// the exact read/finalize boundary can be exercised against a disposable
// PostgreSQL database. A finalize request is durable but intentionally does
// not release the fence; only a verified normal candidate startup can do that.
func newLegacyBaselineMaintenanceHandler(cfg *config.Config, db *store.DB, databaseID string, schemaStatus store.SchemaStatus, startupCfg startup.Config, transitionID string) (http.Handler, error) {
	if startupCfg.StartupMode != startup.ModeActive || startupCfg.SchemaMode != startup.SchemaModeCheck {
		return nil, fmt.Errorf("legacy baseline maintenance requires active/check startup")
	}
	if err := validatePassiveBind(cfg.BindAddr); err != nil {
		return nil, fmt.Errorf("legacy baseline maintenance requires a loopback bind: %w", err)
	}
	if len(cfg.APIToken) < 32 {
		return nil, fmt.Errorf("legacy baseline maintenance requires a 32-byte NORN_API_TOKEN")
	}
	if !validLegacyBaselineTransitionID(transitionID) {
		return nil, fmt.Errorf("legacy baseline maintenance requires a valid transition ID")
	}
	owner := "legacy-baseline:" + transitionID
	fence, active, err := db.RuntimeMutationFenceState(context.Background())
	if err != nil {
		return nil, fmt.Errorf("legacy baseline maintenance fence state: %w", err)
	}
	if !active {
		fence, err = db.AcquireRuntimeMutationFence(context.Background(), owner, "preserve legacy baseline until verified finalize")
		if err != nil {
			return nil, fmt.Errorf("legacy baseline maintenance fence: %w", err)
		}
	} else if fence.Owner != owner || (fence.Reason != "preserve legacy baseline until verified finalize" && fence.Reason != "legacy baseline finalization requested") {
		return nil, fmt.Errorf("legacy baseline maintenance fence belongs to %q at epoch %d", fence.Owner, fence.Epoch)
	}
	// These clients are read-only observers.  They back the same authenticated
	// preservation surfaces the protected wrapper compares, without starting a
	// recovery loop, effect executor, watcher, or worker.
	nomadClient, err := nomad.NewClient(cfg.NomadAddr)
	if err != nil {
		return nil, fmt.Errorf("legacy baseline maintenance nomad client: %w", err)
	}
	consulClient, err := consul.NewClient(cfg.ConsulAddr)
	if err != nil {
		return nil, fmt.Errorf("legacy baseline maintenance consul client: %w", err)
	}
	readHandler := handler.New(db, nomadClient, consulClient, nil, cfg, nil, nil, nil, nil, nil, nil)
	readHandler.ConfigureWorkloads(connector.NewNomadConsul(nomadClient, consulClient), nil, nil)
	var finalizedMu sync.Mutex
	finalized := fence.Reason == "legacy baseline finalization requested"
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet && req.Method != http.MethodHead && req.Method != http.MethodOptions && !(req.Method == http.MethodPost && req.URL.Path == "/api/v1/platform/legacy-baseline/finalize") {
				http.Error(w, "legacy baseline preservation maintenance is active", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			authorization := req.Header.Get("Authorization")
			if !strings.HasPrefix(authorization, "Bearer ") || subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(authorization, "Bearer ")), []byte(cfg.APIToken)) != 1 {
				http.Error(w, "a valid bearer token is required", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	status := func(w http.ResponseWriter, _ *http.Request) {
		finalizedMu.Lock()
		isFinalized := finalized
		finalizedMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "maintenance": "legacy-baseline-preservation", "transitionId": transitionID, "owner": owner, "epoch": fence.Epoch, "finalized": isFinalized, "schema": schemaPayload(Version, databaseID, schemaStatus, startupCfg)})
	}
	r.Get("/api/health", readHandler.Health)
	r.Get("/api/version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"version": Version, "sourceSha": SourceSHA})
	})
	r.Get("/api/schema", status)
	r.Get("/api/v1/platform/legacy-baseline/status", status)
	r.Get("/api/apps", readHandler.ListApps)
	r.Get("/api/services/manifest", readHandler.ServiceManifest)
	r.Post("/api/v1/platform/legacy-baseline/finalize", func(w http.ResponseWriter, req *http.Request) {
		authorization := req.Header.Get("Authorization")
		if !strings.HasPrefix(authorization, "Bearer ") || subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(authorization, "Bearer ")), []byte(cfg.APIToken)) != 1 {
			http.Error(w, "a valid bearer token is required", http.StatusUnauthorized)
			return
		}
		finalizedMu.Lock()
		if finalized {
			finalizedMu.Unlock()
			http.Error(w, "legacy baseline maintenance was already finalized", http.StatusConflict)
			return
		}
		var request legacyBaselineFinalizeRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 8<<10)).Decode(&request); err != nil || request.TransitionID != transitionID || request.Owner != owner || request.Epoch != fence.Epoch {
			finalizedMu.Unlock()
			http.Error(w, "exact transition ID, owner, and fence epoch are required", http.StatusBadRequest)
			return
		}
		if err := db.MarkRuntimeMutationFenceFinalizationRequested(req.Context(), fence); err != nil {
			finalizedMu.Unlock()
			http.Error(w, "legacy baseline fence ownership was lost", http.StatusConflict)
			return
		}
		finalized = true
		finalizedMu.Unlock()
		status(w, req)
	})
	return r, nil
}

func validLegacyBaselineTransitionID(value string) bool {
	if value == "" || len(value) > 200 {
		return false
	}
	for i, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._/@:+-", r) {
			if i == 0 && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
				return false
			}
			continue
		}
		return false
	}
	return true
}

// validateLegacyBaselineActivationBinary binds the one-shot launchd
// activation to the source identity compiled into this API process.  The
// wrapper has already verified the release manifest and managed executable;
// this is the final independent check immediately before its durable fence is
// released.
func validateLegacyBaselineActivationBinary(expected, embedded string) error {
	if !validLegacyBaselineSourceSHA(expected) {
		return fmt.Errorf("candidate source SHA is not an exact lowercase commit")
	}
	if !validLegacyBaselineSourceSHA(embedded) {
		return fmt.Errorf("API binary has no exact embedded source SHA")
	}
	if subtle.ConstantTimeCompare([]byte(expected), []byte(embedded)) != 1 {
		return fmt.Errorf("API binary source SHA does not match the exact candidate")
	}
	return nil
}

func validLegacyBaselineSourceSHA(value string) bool {
	if len(value) != 40 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}

const (
	recoveredForwardEvidenceSchema    = "norn.recovered-forward-evidence/v1"
	recoveredForwardEvidenceSchemaV2  = "norn.recovered-forward-evidence/v2"
	recoveredForwardEvidenceSchemaV3  = "norn.recovered-forward-evidence/v3"
	recoveredForwardReceiptSchema     = "norn.recovered-forward-preservation/v1"
	recoveredForwardHeldReasonPrefix  = "preserve recovered-forward:"
	recoveredForwardFinalReasonPrefix = "recovered-forward finalized:"
	recoveredForwardStatusPath        = "/api/v1/platform/recovered-forward/status"
	recoveredForwardPreservationPath  = "/api/v1/platform/recovered-forward/preservation"
	recoveredForwardFinalizePath      = "/api/v1/platform/recovered-forward/finalize"
)

var recoveredForwardDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type recoveredForwardEvidence struct {
	Schema                       string `json:"schema"`
	TransitionID                 string `json:"transitionId"`
	SourceSHA                    string `json:"sourceSHA"`
	CandidateSHA                 string `json:"candidateSHA"`
	DatabaseIdentity             string `json:"databaseIdentity"`
	RecoveryFenceSHA256          string `json:"recoveryFenceSHA256"`
	AdoptionReceiptSHA256        string `json:"adoptionReceiptSHA256"`
	IncidentBindingSHA256        string `json:"incidentBindingSHA256"`
	LedgerSHA256                 string `json:"ledgerSHA256"`
	ReconciliationSHA256         string `json:"reconciliationSHA256"`
	BackupProofSHA256            string `json:"backupProofSHA256"`
	BackupSHA256                 string `json:"backupSHA256"`
	BackupBytes                  int64  `json:"backupBytes"`
	ShadowReceiptSHA256          string `json:"shadowReceiptSHA256"`
	BeforeDigest                 string `json:"beforeDigest"`
	IncidentCandidateSHA         string `json:"incidentCandidateSHA"`
	IncidentBeforeDigest         string `json:"incidentBeforeDigest"`
	PreservationCapture          string `json:"preservationCapture"`
	CarriedForwardEvidenceSHA256 string `json:"carriedForwardEvidenceSHA256"`
	CarriedForwardEvidencePath   string `json:"carriedForwardEvidencePath"`
	Signature                    string `json:"signature"`
}

var recoveredForwardEvidenceFields = map[string]map[string]struct{}{
	recoveredForwardEvidenceSchema: fieldSet(
		"schema", "transitionId", "sourceSHA", "candidateSHA", "databaseIdentity",
		"recoveryFenceSHA256", "adoptionReceiptSHA256", "incidentBindingSHA256", "ledgerSHA256",
		"reconciliationSHA256", "backupProofSHA256", "backupSHA256", "backupBytes",
		"shadowReceiptSHA256", "beforeDigest", "signature",
	),
	recoveredForwardEvidenceSchemaV2: fieldSet(
		"schema", "transitionId", "sourceSHA", "candidateSHA", "databaseIdentity",
		"recoveryFenceSHA256", "adoptionReceiptSHA256", "incidentBindingSHA256", "ledgerSHA256",
		"reconciliationSHA256", "backupProofSHA256", "backupSHA256", "backupBytes",
		"shadowReceiptSHA256", "incidentCandidateSHA", "incidentBeforeDigest", "beforeDigest", "signature",
	),
	recoveredForwardEvidenceSchemaV3: fieldSet(
		"schema", "transitionId", "sourceSHA", "candidateSHA", "databaseIdentity",
		"recoveryFenceSHA256", "adoptionReceiptSHA256", "incidentBindingSHA256", "ledgerSHA256",
		"reconciliationSHA256", "incidentCandidateSHA", "incidentBeforeDigest", "beforeDigest",
		"preservationCapture", "carriedForwardEvidenceSHA256", "carriedForwardEvidencePath",
		"backupProofSHA256", "backupSHA256", "backupBytes", "shadowReceiptSHA256", "signature",
	),
}

func fieldSet(fields ...string) map[string]struct{} {
	result := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		result[field] = struct{}{}
	}
	return result
}

type recoveredForwardPreservationReceipt struct {
	Schema               string `json:"schema"`
	TransitionID         string `json:"transitionId"`
	CandidateSHA         string `json:"candidateSHA"`
	SourceEvidenceSHA256 string `json:"sourceEvidenceSHA256"`
	BeforeDigest         string `json:"beforeDigest"`
	AfterDigest          string `json:"afterDigest"`
	PreservationMatched  bool   `json:"preservationMatched"`
	FinalizedAt          string `json:"finalizedAt"`
	Signature            string `json:"signature"`
}

type recoveredForwardFinalizeRequest struct {
	TransitionID        string          `json:"transitionId"`
	Owner               string          `json:"owner"`
	Epoch               int64           `json:"epoch"`
	PreservationReceipt json.RawMessage `json:"preservationReceipt"`
}

type recoveredForwardActivation struct {
	transitionID string
	candidateSHA string
	fence        store.RuntimeMutationFence
}

func recoveredForwardEnv(getenv func(string) string, suffix string) string {
	return strings.TrimSpace(getenv("NORN_RECOVERED_FORWARD_" + suffix))
}

func validateRecoveredForwardEvidence(path, expectedFileSHA, expectedSourceSHA, expectedCandidateSHA, databaseID string, cfg *config.Config) (recoveredForwardEvidence, string, error) {
	var evidence recoveredForwardEvidence
	data, fileSHA, schema, err := readOwnerOnlySignedRecoveredForwardEvidence(path, expectedFileSHA, cfg.AuditSigningKey, &evidence)
	if err != nil {
		return evidence, "", fmt.Errorf("source evidence: %w", err)
	}
	if !recoveredForwardEvidenceHasExactFields(data, schema) {
		return evidence, "", fmt.Errorf("source evidence fields are not exact for schema %q", schema)
	}
	if !validLegacyBaselineTransitionID(evidence.TransitionID) || evidence.SourceSHA != expectedSourceSHA ||
		!validLegacyBaselineSourceSHA(evidence.SourceSHA) || evidence.CandidateSHA != expectedCandidateSHA ||
		!validLegacyBaselineSourceSHA(evidence.CandidateSHA) || evidence.DatabaseIdentity != databaseID ||
		evidence.BackupBytes <= 0 || !recoveredForwardDigestPattern.MatchString(evidence.BeforeDigest) {
		return evidence, "", fmt.Errorf("source evidence transition, source/candidate, database identity, backup size, or baseline digest binding is invalid")
	}
	for label, value := range map[string]string{
		"recovery fence":   evidence.RecoveryFenceSHA256,
		"adoption receipt": evidence.AdoptionReceiptSHA256,
		"incident binding": evidence.IncidentBindingSHA256,
		"ledger":           evidence.LedgerSHA256,
		"reconciliation":   evidence.ReconciliationSHA256,
		"backup proof":     evidence.BackupProofSHA256,
		"backup artifact":  evidence.BackupSHA256,
		"shadow receipt":   evidence.ShadowReceiptSHA256,
	} {
		if !recoveredForwardDigestPattern.MatchString(value) {
			return evidence, "", fmt.Errorf("source evidence %s digest is invalid", label)
		}
	}
	if schema != recoveredForwardEvidenceSchema {
		if !validLegacyBaselineSourceSHA(evidence.IncidentCandidateSHA) ||
			!recoveredForwardDigestPattern.MatchString(evidence.IncidentBeforeDigest) {
			return evidence, "", fmt.Errorf("source evidence incident candidate or baseline binding is invalid")
		}
	}
	if schema == recoveredForwardEvidenceSchemaV3 {
		if evidence.PreservationCapture != "carried-forward-verified" ||
			!recoveredForwardDigestPattern.MatchString(evidence.CarriedForwardEvidenceSHA256) {
			return evidence, "", fmt.Errorf("version 3 source evidence lacks a valid carried-forward preservation binding")
		}
		if err := verifyRecoveredForwardEvidenceChain(path, evidence, cfg.AuditSigningKey); err != nil {
			return evidence, "", fmt.Errorf("source evidence carry-forward chain: %w", err)
		}
	}
	return evidence, fileSHA, nil
}

func readOwnerOnlySignedRecoveredForwardEvidence(path, expectedSHA, key string, evidence *recoveredForwardEvidence) ([]byte, string, string, error) {
	if !filepath.IsAbs(path) || !recoveredForwardDigestPattern.MatchString(expectedSHA) {
		return nil, "", "", fmt.Errorf("an absolute evidence path and exact lowercase SHA-256 are required")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !recoveredForwardOwnedByCurrentUser(info) {
		return nil, "", "", fmt.Errorf("evidence must be a regular owner-only mode-0600 file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, "", "", err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return nil, "", "", fmt.Errorf("evidence file changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 64<<10+1))
	if err != nil || len(data) > 64<<10 {
		return nil, "", "", fmt.Errorf("evidence file is unreadable or too large")
	}
	sum := sha256.Sum256(data)
	fileSHA := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(fileSHA), []byte(expectedSHA)) != 1 {
		return nil, "", "", fmt.Errorf("evidence file digest does not match the protected binding")
	}
	if err := rejectDuplicateJSONKeys(data); err != nil {
		return nil, "", "", err
	}
	var topLevel map[string]json.RawMessage
	if err := json.Unmarshal(data, &topLevel); err != nil || topLevel == nil {
		return nil, "", "", fmt.Errorf("signed evidence must be a JSON object")
	}
	var schema string
	if err := json.Unmarshal(topLevel["schema"], &schema); err != nil {
		return nil, "", "", fmt.Errorf("signed evidence schema is missing")
	}
	fields, ok := recoveredForwardEvidenceFields[schema]
	if !ok {
		return nil, "", "", fmt.Errorf("signed document schema is unsupported")
	}
	if err := decodeExactJSON(data, evidence); err != nil {
		return nil, "", "", err
	}
	if err := decodeExactSignedJSON(data, schema, key, evidence); err != nil {
		return nil, "", "", err
	}
	var actual map[string]json.RawMessage
	if err := json.Unmarshal(data, &actual); err != nil || len(actual) != len(fields) {
		return nil, "", "", fmt.Errorf("signed evidence field set is not exact")
	}
	for field := range actual {
		if _, ok := fields[field]; !ok {
			return nil, "", "", fmt.Errorf("signed evidence field set is not exact: %s", field)
		}
	}
	return data, fileSHA, schema, nil
}

func recoveredForwardEvidenceHasExactFields(data []byte, schema string) bool {
	expected, ok := recoveredForwardEvidenceFields[schema]
	if !ok {
		return false
	}
	var actual map[string]json.RawMessage
	if json.Unmarshal(data, &actual) != nil || len(actual) != len(expected) {
		return false
	}
	for field := range actual {
		if _, ok := expected[field]; !ok {
			return false
		}
	}
	return true
}

func verifyRecoveredForwardEvidenceChain(path string, evidence recoveredForwardEvidence, key string) error {
	evidencePath := filepath.Clean(path)
	resolvedEvidencePath, err := filepath.EvalSymlinks(evidencePath)
	if err != nil || resolvedEvidencePath != evidencePath {
		return fmt.Errorf("version 3 evidence path must be canonical and contain no symlinks")
	}
	bundle := filepath.Dir(evidencePath)
	root := filepath.Dir(bundle)
	rootInfo, err := os.Lstat(root)
	if err != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() || rootInfo.Mode().Perm() != 0o700 || !recoveredForwardOwnedByCurrentUser(rootInfo) {
		return fmt.Errorf("version 3 transition root must be invoking-user-owned mode 0700")
	}
	if filepath.Base(bundle) != "retarget-"+evidence.CandidateSHA || filepath.Base(evidencePath) != "source-evidence.json" {
		return fmt.Errorf("version 3 evidence path is outside its exact candidate bundle")
	}
	bundleInfo, err := os.Lstat(bundle)
	if err != nil || bundleInfo.Mode()&os.ModeSymlink != 0 || !bundleInfo.IsDir() || bundleInfo.Mode().Perm() != 0o700 || !recoveredForwardOwnedByCurrentUser(bundleInfo) {
		return fmt.Errorf("version 3 candidate bundle must be invoking-user-owned mode 0700")
	}
	baseline := evidence
	expectedPath := evidence.CarriedForwardEvidencePath
	expectedSHA := evidence.CarriedForwardEvidenceSHA256
	seen := map[string]struct{}{evidence.CandidateSHA: {}}
	for depth := 0; depth < 32; depth++ {
		priorPath := filepath.Clean(expectedPath)
		if !filepath.IsAbs(expectedPath) || priorPath != expectedPath {
			return fmt.Errorf("prior evidence path must be absolute and canonical")
		}
		resolvedPriorPath, err := filepath.EvalSymlinks(priorPath)
		if err != nil || resolvedPriorPath != priorPath {
			return fmt.Errorf("prior evidence path must contain no symlinks")
		}
		priorInfo, err := os.Lstat(priorPath)
		if err != nil || priorInfo.Mode()&os.ModeSymlink != 0 || !priorInfo.Mode().IsRegular() || priorInfo.Mode().Perm() != 0o600 || !recoveredForwardOwnedByCurrentUser(priorInfo) {
			return fmt.Errorf("prior evidence must be an invoking-user-owned mode-0600 regular file")
		}
		priorDir := filepath.Dir(priorPath)
		fixedPath := filepath.Join(root, "transition.json.source-evidence.json")
		priorCandidate := ""
		if priorPath != fixedPath {
			if filepath.Dir(priorDir) != root || filepath.Base(priorPath) != "source-evidence.json" {
				return fmt.Errorf("prior evidence path is outside the fixed or versioned transition bundle")
			}
			name := filepath.Base(priorDir)
			if len(name) != len("retarget-")+40 || !strings.HasPrefix(name, "retarget-") {
				return fmt.Errorf("prior evidence directory is not candidate-versioned")
			}
			priorCandidate = strings.TrimPrefix(name, "retarget-")
			if !validLegacyBaselineSourceSHA(priorCandidate) {
				return fmt.Errorf("prior evidence candidate identity is invalid")
			}
			priorBundle, err := os.Lstat(priorDir)
			if err != nil || priorBundle.Mode()&os.ModeSymlink != 0 || !priorBundle.IsDir() || priorBundle.Mode().Perm() != 0o700 || !recoveredForwardOwnedByCurrentUser(priorBundle) {
				return fmt.Errorf("prior evidence bundle must be invoking-user-owned mode 0700")
			}
			if _, duplicate := seen[priorCandidate]; duplicate {
				return fmt.Errorf("prior evidence chain repeats a candidate identity")
			}
			seen[priorCandidate] = struct{}{}
		}
		var prior recoveredForwardEvidence
		priorRaw, priorSHA, priorSchema, err := readOwnerOnlySignedRecoveredForwardEvidence(priorPath, expectedSHA, key, &prior)
		if err != nil {
			return fmt.Errorf("prior evidence failed verification: %w", err)
		}
		_ = priorRaw
		if priorSchema != recoveredForwardEvidenceSchemaV2 && priorSchema != recoveredForwardEvidenceSchemaV3 {
			return fmt.Errorf("prior evidence must use version 2 or version 3 schema")
		}
		if priorSHA != expectedSHA || prior.TransitionID != baseline.TransitionID || prior.SourceSHA != baseline.SourceSHA ||
			prior.DatabaseIdentity != baseline.DatabaseIdentity || prior.RecoveryFenceSHA256 != baseline.RecoveryFenceSHA256 ||
			prior.AdoptionReceiptSHA256 != baseline.AdoptionReceiptSHA256 || prior.IncidentBindingSHA256 != baseline.IncidentBindingSHA256 ||
			prior.LedgerSHA256 != baseline.LedgerSHA256 || prior.ReconciliationSHA256 != baseline.ReconciliationSHA256 ||
			prior.IncidentCandidateSHA != baseline.IncidentCandidateSHA || prior.IncidentBeforeDigest != baseline.IncidentBeforeDigest ||
			prior.BeforeDigest != baseline.BeforeDigest || (priorCandidate != "" && prior.CandidateSHA != priorCandidate) {
			return fmt.Errorf("prior evidence does not preserve the exact source baseline")
		}
		if priorSchema == recoveredForwardEvidenceSchemaV2 {
			if priorPath != fixedPath {
				return fmt.Errorf("initial version 2 source evidence must use the fixed transition path")
			}
			return nil
		}
		if prior.PreservationCapture != "carried-forward-verified" || !recoveredForwardDigestPattern.MatchString(prior.CarriedForwardEvidenceSHA256) {
			return fmt.Errorf("prior version 3 evidence lacks a valid carry-forward binding")
		}
		expectedPath = prior.CarriedForwardEvidencePath
		expectedSHA = prior.CarriedForwardEvidenceSHA256
	}
	return fmt.Errorf("version 3 evidence chain exceeds the 32-candidate safety limit")
}

func validateRecoveredForwardReceipt(raw []byte, cfg *config.Config, evidence recoveredForwardEvidence, evidenceSHA, candidateSHA string) (recoveredForwardPreservationReceipt, string, error) {
	var receipt recoveredForwardPreservationReceipt
	if len(raw) == 0 || len(raw) > 64<<10 {
		return receipt, "", fmt.Errorf("preservation receipt is empty or too large")
	}
	if err := decodeExactSignedJSON(raw, recoveredForwardReceiptSchema, cfg.AuditSigningKey, &receipt); err != nil {
		return receipt, "", fmt.Errorf("preservation receipt: %w", err)
	}
	if receipt.TransitionID != evidence.TransitionID || receipt.CandidateSHA != candidateSHA ||
		receipt.SourceEvidenceSHA256 != evidenceSHA || receipt.BeforeDigest != evidence.BeforeDigest ||
		!recoveredForwardDigestPattern.MatchString(receipt.BeforeDigest) || receipt.AfterDigest != receipt.BeforeDigest ||
		!receipt.PreservationMatched {
		return receipt, "", fmt.Errorf("preservation receipt does not match the exact transition, candidate, source evidence, and unchanged baseline")
	}
	finalizedAt, err := time.Parse(time.RFC3339, receipt.FinalizedAt)
	if err != nil || finalizedAt.Location() != time.UTC || finalizedAt.Format(time.RFC3339) != receipt.FinalizedAt {
		return receipt, "", fmt.Errorf("preservation receipt timestamp must be canonical UTC RFC3339")
	}
	sum := sha256.Sum256(raw)
	return receipt, hex.EncodeToString(sum[:]), nil
}

// readOwnerOnlySignedJSON verifies a regular owner-only file, its exact raw
// digest, strict JSON shape and a domain-separated HMAC over canonical sorted
// compact JSON with the signature field omitted.
func readOwnerOnlySignedJSON(path, expectedSHA, schema, key string, destination any) ([]byte, string, error) {
	if !filepath.IsAbs(path) || !recoveredForwardDigestPattern.MatchString(expectedSHA) {
		return nil, "", fmt.Errorf("an absolute evidence path and exact lowercase SHA-256 are required")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !recoveredForwardOwnedByCurrentUser(info) {
		return nil, "", fmt.Errorf("evidence must be a regular owner-only mode-0600 file")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		return nil, "", fmt.Errorf("evidence file changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 64<<10+1))
	if err != nil || len(data) > 64<<10 {
		return nil, "", fmt.Errorf("evidence file is unreadable or too large")
	}
	sum := sha256.Sum256(data)
	fileSHA := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(fileSHA), []byte(expectedSHA)) != 1 {
		return nil, "", fmt.Errorf("evidence file digest does not match the protected binding")
	}
	if err := decodeExactSignedJSON(data, schema, key, destination); err != nil {
		return nil, "", err
	}
	return data, fileSHA, nil
}

func decodeExactSignedJSON(data []byte, schema, key string, destination any) error {
	if len(key) < 32 {
		return fmt.Errorf("audit signing key must contain at least 32 bytes")
	}
	if err := decodeExactJSON(data, destination); err != nil {
		return err
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	var actualSchema, signature string
	if err := json.Unmarshal(fields["schema"], &actualSchema); err != nil || actualSchema != schema {
		return fmt.Errorf("signed document schema must be %q", schema)
	}
	if err := json.Unmarshal(fields["signature"], &signature); err != nil || !strings.HasPrefix(signature, "hmac-sha256:") {
		return fmt.Errorf("signed document signature format is invalid")
	}
	delete(fields, "signature")
	canonical, err := json.Marshal(fields) // encoding/json sorts map keys and compacts values.
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(schema + "\x00"))
	_, _ = mac.Write(canonical)
	provided, err := hex.DecodeString(strings.TrimPrefix(signature, "hmac-sha256:"))
	if err != nil || len(provided) != sha256.Size || subtle.ConstantTimeCompare(provided, mac.Sum(nil)) != 1 {
		return fmt.Errorf("signed document HMAC verification failed")
	}
	return nil
}

// decodeExactJSON rejects duplicate object keys and non-exact JSON field
// spellings before decoding. encoding/json otherwise accepts case-insensitive
// struct field matches and silently keeps the last duplicate value.
func decodeExactJSON(data []byte, destination any) error {
	if err := rejectDuplicateJSONKeys(data); err != nil {
		return fmt.Errorf("invalid JSON shape: %w", err)
	}
	typeOf := reflect.TypeOf(destination)
	if typeOf == nil || typeOf.Kind() != reflect.Pointer || typeOf.Elem().Kind() != reflect.Struct {
		return fmt.Errorf("JSON destination must be a struct pointer")
	}
	allowed := make(map[string]struct{}, typeOf.Elem().NumField())
	for index := 0; index < typeOf.Elem().NumField(); index++ {
		field := typeOf.Elem().Field(index)
		name := strings.Split(field.Tag.Get("json"), ",")[0]
		if name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		allowed[name] = struct{}{}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return fmt.Errorf("JSON document must be an object")
	}
	for name := range fields {
		if _, ok := allowed[name]; !ok {
			return fmt.Errorf("JSON field spelling is not exact or is unknown: %s", name)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return fmt.Errorf("invalid JSON shape: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("trailing JSON content")
	}
	return nil
}

func rejectDuplicateJSONKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := scanJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON content")
	}
	return nil
}

func scanJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delimiter {
	case '{':
		seen := map[string]struct{}{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("object key is not a string")
			}
			if _, ok := seen[key]; ok {
				return fmt.Errorf("duplicate JSON object key: %s", key)
			}
			seen[key] = struct{}{}
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return fmt.Errorf("invalid JSON object terminator")
		}
	case '[':
		for decoder.More() {
			if err := scanJSONValue(decoder); err != nil {
				return err
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return fmt.Errorf("invalid JSON array terminator")
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter")
	}
	return nil
}

func serveRecoveredForwardMaintenance(cfg *config.Config, db *store.DB, databaseID string, schemaStatus store.SchemaStatus, startupCfg startup.Config) {
	h, err := newRecoveredForwardMaintenanceHandler(cfg, db, databaseID, schemaStatus, startupCfg, os.Getenv)
	if err != nil {
		log.Fatalf("recovered-forward maintenance: %v", err)
	}
	srv := &http.Server{Addr: cfg.BindAddr + ":" + cfg.Port, Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 1 << 20}
	go func() {
		log.Printf("norn %s recovered-forward Mini preservation listening on %s", Version, srv.Addr)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("recovered-forward maintenance server: %v", err)
		}
	}()
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	_ = srv.Shutdown(shutdownCtx)
}

func newRecoveredForwardMaintenanceHandler(cfg *config.Config, db *store.DB, databaseID string, schemaStatus store.SchemaStatus, startupCfg startup.Config, getenv func(string) string) (http.Handler, error) {
	if startupCfg.StartupMode != startup.ModeActive || startupCfg.SchemaMode != startup.SchemaModeCheck {
		return nil, fmt.Errorf("recovered-forward maintenance requires active/check startup")
	}
	if err := validatePassiveBind(cfg.BindAddr); err != nil {
		return nil, fmt.Errorf("recovered-forward maintenance requires a loopback bind: %w", err)
	}
	if len(cfg.APIToken) < 32 || len(cfg.AuditSigningKey) < 32 {
		return nil, fmt.Errorf("recovered-forward maintenance requires strong API and audit signing keys")
	}
	transitionID := recoveredForwardEnv(getenv, "TRANSITION_ID")
	candidateSHA := recoveredForwardEnv(getenv, "CANDIDATE_SHA")
	sourceSHA := recoveredForwardEnv(getenv, "SOURCE_SHA")
	evidencePath := recoveredForwardEnv(getenv, "SOURCE_EVIDENCE_PATH")
	evidenceDigest := recoveredForwardEnv(getenv, "SOURCE_EVIDENCE_SHA256")
	receiptPath := recoveredForwardEnv(getenv, "PRESERVATION_RECEIPT_PATH")
	if !validLegacyBaselineTransitionID(transitionID) || !validLegacyBaselineSourceSHA(candidateSHA) ||
		candidateSHA != SourceSHA || !validLegacyBaselineSourceSHA(sourceSHA) || evidencePath == "" || receiptPath == "" {
		return nil, fmt.Errorf("recovered-forward maintenance requires exact transition, source, candidate, evidence, and receipt bindings")
	}
	evidence, sourceEvidenceSHA, err := validateRecoveredForwardEvidence(evidencePath, evidenceDigest, sourceSHA, candidateSHA, databaseID, cfg)
	if err != nil {
		return nil, err
	}
	if evidence.TransitionID != transitionID {
		return nil, fmt.Errorf("source evidence transition ID differs from the protected transition")
	}
	owner := "recovered-forward:" + transitionID
	heldReason := recoveredForwardHeldReasonPrefix + sourceEvidenceSHA
	fence, active, err := db.RuntimeMutationFenceState(context.Background())
	if err != nil {
		return nil, fmt.Errorf("recovered-forward maintenance fence state: %w", err)
	}
	if !active {
		fence, err = db.AcquireRuntimeMutationFence(context.Background(), owner, heldReason)
		if err != nil {
			return nil, fmt.Errorf("recovered-forward maintenance fence acquisition: %w", err)
		}
	} else if fence.Owner != owner {
		return nil, fmt.Errorf("recovered-forward fence belongs to %q at epoch %d", fence.Owner, fence.Epoch)
	}
	finalized := false
	if fence.Reason != heldReason {
		prefix := recoveredForwardFinalReasonPrefix + sourceEvidenceSHA + ":"
		if !strings.HasPrefix(fence.Reason, prefix) {
			return nil, fmt.Errorf("recovered-forward fence reason does not bind the verified source evidence")
		}
		persistedReceiptSHA := strings.TrimPrefix(fence.Reason, prefix)
		if !recoveredForwardDigestPattern.MatchString(persistedReceiptSHA) {
			return nil, fmt.Errorf("persisted recovered-forward receipt digest is malformed")
		}
		receiptRaw, actualSHA, receiptErr := readOwnerOnlySignedJSON(receiptPath, persistedReceiptSHA, recoveredForwardReceiptSchema, cfg.AuditSigningKey, &recoveredForwardPreservationReceipt{})
		if receiptErr != nil || actualSHA != persistedReceiptSHA {
			return nil, fmt.Errorf("persisted recovered-forward preservation receipt could not be verified: %v", receiptErr)
		}
		if _, _, receiptErr = validateRecoveredForwardReceipt(receiptRaw, cfg, evidence, sourceEvidenceSHA, candidateSHA); receiptErr != nil {
			return nil, fmt.Errorf("persisted recovered-forward preservation receipt is invalid: %w", receiptErr)
		}
		finalized = true
	}
	nomadClient, err := nomad.NewClient(cfg.NomadAddr)
	if err != nil {
		return nil, fmt.Errorf("recovered-forward maintenance nomad observer: %w", err)
	}
	consulClient, err := consul.NewClient(cfg.ConsulAddr)
	if err != nil {
		return nil, fmt.Errorf("recovered-forward maintenance consul observer: %w", err)
	}
	readHandler := handler.New(db, nomadClient, consulClient, nil, cfg, nil, nil, nil, nil, nil, nil)
	readHandler.ConfigureWorkloads(connector.NewNomadConsul(nomadClient, consulClient), nil, nil)
	var finalizedMu sync.Mutex
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet && req.Method != http.MethodHead && req.Method != http.MethodOptions && !(req.Method == http.MethodPost && req.URL.Path == recoveredForwardFinalizePath) {
				http.Error(w, "recovered-forward preservation maintenance is active", http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			authorization := req.Header.Get("Authorization")
			if !strings.HasPrefix(authorization, "Bearer ") || subtle.ConstantTimeCompare([]byte(strings.TrimPrefix(authorization, "Bearer ")), []byte(cfg.APIToken)) != 1 {
				http.Error(w, "a valid bearer token is required", http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	status := func(w http.ResponseWriter, _ *http.Request) {
		finalizedMu.Lock()
		isFinalized := finalized
		finalizedMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok", "maintenance": "recovered-forward-preservation", "transitionId": transitionID,
			"owner": owner, "epoch": fence.Epoch, "finalized": isFinalized,
			"sourceEvidenceSHA256": sourceEvidenceSHA, "sourceSHA": sourceSHA, "candidateSHA": candidateSHA,
			"runtimeTopology": "single-node-mini", "fleetAPIConsulted": false, "etcdConsulted": false,
			"schema": schemaPayload(Version, databaseID, schemaStatus, startupCfg),
		})
	}
	r.Get("/api/health", readHandler.Health)
	r.Get("/api/version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"version": Version, "sourceSha": SourceSHA})
	})
	r.Get("/api/schema", status)
	r.Get(recoveredForwardStatusPath, status)
	r.Get(recoveredForwardPreservationPath, status)
	// These are the exact Mini-local read surfaces consumed by the protected
	// stable_state digest: API app specs/allocations, service manifest and the
	// health endpoint's Nomad/Consul workload observations. No Fleet/etcd client
	// is constructed or queried by this maintenance server.
	r.Get("/api/apps", readHandler.ListApps)
	r.Get("/api/services/manifest", readHandler.ServiceManifest)
	r.Post(recoveredForwardFinalizePath, func(w http.ResponseWriter, req *http.Request) {
		finalizedMu.Lock()
		if finalized {
			finalizedMu.Unlock()
			http.Error(w, "recovered-forward maintenance was already finalized", http.StatusConflict)
			return
		}
		var request recoveredForwardFinalizeRequest
		body, err := io.ReadAll(http.MaxBytesReader(w, req.Body, 72<<10))
		if err != nil || decodeExactJSON(body, &request) != nil {
			finalizedMu.Unlock()
			http.Error(w, "invalid exact recovered-forward finalize request", http.StatusBadRequest)
			return
		}
		if request.TransitionID != transitionID || request.Owner != owner || request.Epoch != fence.Epoch || len(request.PreservationReceipt) == 0 {
			finalizedMu.Unlock()
			http.Error(w, "exact transition ID, owner, epoch, and signed preservation receipt are required", http.StatusBadRequest)
			return
		}
		_, receiptSHA, err := validateRecoveredForwardReceipt(request.PreservationReceipt, cfg, evidence, sourceEvidenceSHA, candidateSHA)
		if err != nil {
			finalizedMu.Unlock()
			http.Error(w, "preservation receipt rejected: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := writeOwnerOnlyFileAtomically(receiptPath, request.PreservationReceipt); err != nil {
			finalizedMu.Unlock()
			http.Error(w, "could not persist verified preservation receipt", http.StatusInternalServerError)
			return
		}
		if err := db.MarkRecoveredForwardFinalizationRequested(req.Context(), fence, sourceEvidenceSHA, receiptSHA); err != nil {
			finalizedMu.Unlock()
			http.Error(w, "recovered-forward fence ownership was lost", http.StatusConflict)
			return
		}
		finalized = true
		finalizedMu.Unlock()
		status(w, req)
	})
	return r, nil
}

func writeOwnerOnlyFileAtomically(path string, data []byte) error {
	if !filepath.IsAbs(path) || len(data) == 0 || len(data) > 64<<10 {
		return fmt.Errorf("receipt destination must be absolute and payload bounded")
	}
	parent := filepath.Dir(path)
	parentInfo, err := os.Lstat(parent)
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode()&os.ModeSymlink != 0 || parentInfo.Mode().Perm() != 0o700 || !recoveredForwardOwnedByCurrentUser(parentInfo) {
		return fmt.Errorf("receipt parent must be a non-symlink mode-0700 directory")
	}
	if existingInfo, statErr := os.Lstat(path); statErr == nil {
		if !existingInfo.Mode().IsRegular() || existingInfo.Mode().Perm() != 0o600 || !recoveredForwardOwnedByCurrentUser(existingInfo) {
			return fmt.Errorf("existing receipt is not a regular owner-only file")
		}
		existing, readErr := os.ReadFile(path)
		if readErr == nil && hmac.Equal(existing, data) {
			return nil
		}
		return fmt.Errorf("receipt destination already exists with different contents")
	} else if !os.IsNotExist(statErr) {
		return statErr
	}
	tmp, err := os.CreateTemp(parent, ".recovered-forward-receipt-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmpName, path); err != nil {
		return err
	}
	directory, err := os.Open(parent)
	if err != nil {
		return err
	}
	if err := directory.Sync(); err != nil {
		directory.Close()
		return err
	}
	if err := directory.Close(); err != nil {
		return err
	}
	return nil
}

func recoveredForwardOwnedByCurrentUser(info os.FileInfo) bool {
	stat := reflect.ValueOf(info.Sys())
	if !stat.IsValid() {
		return false
	}
	if stat.Kind() == reflect.Pointer {
		if stat.IsNil() {
			return false
		}
		stat = stat.Elem()
	}
	uid := stat.FieldByName("Uid")
	if !uid.IsValid() {
		return false
	}
	switch uid.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return uid.Uint() == uint64(os.Geteuid())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return uid.Int() == int64(os.Geteuid())
	default:
		return false
	}
}

func validateRecoveredForwardActivation(cfg *config.Config, db *store.DB, databaseID, embeddedCandidateSHA string, fence store.RuntimeMutationFence, getenv func(string) string) (*recoveredForwardActivation, error) {
	transitionID := recoveredForwardEnv(getenv, "TRANSITION_ID")
	activateID := recoveredForwardEnv(getenv, "ACTIVATE_TRANSITION_ID")
	sourceSHA := recoveredForwardEnv(getenv, "SOURCE_SHA")
	candidateSHA := recoveredForwardEnv(getenv, "CANDIDATE_SHA")
	evidencePath := recoveredForwardEnv(getenv, "SOURCE_EVIDENCE_PATH")
	evidenceDigest := recoveredForwardEnv(getenv, "SOURCE_EVIDENCE_SHA256")
	receiptPath := recoveredForwardEnv(getenv, "PRESERVATION_RECEIPT_PATH")
	receiptDigest := recoveredForwardEnv(getenv, "PRESERVATION_RECEIPT_SHA256")
	if !validLegacyBaselineTransitionID(transitionID) || activateID != transitionID || fence.Owner != "recovered-forward:"+transitionID ||
		!validLegacyBaselineSourceSHA(sourceSHA) || !validLegacyBaselineSourceSHA(candidateSHA) || candidateSHA != embeddedCandidateSHA ||
		!validLegacyBaselineSourceSHA(embeddedCandidateSHA) || !recoveredForwardDigestPattern.MatchString(receiptDigest) {
		return nil, fmt.Errorf("exact transition, source, candidate, receipt, and activation bindings are required")
	}
	evidence, evidenceSHA, err := validateRecoveredForwardEvidence(evidencePath, evidenceDigest, sourceSHA, candidateSHA, databaseID, cfg)
	if err != nil {
		return nil, err
	}
	if evidence.TransitionID != transitionID {
		return nil, fmt.Errorf("source evidence transition ID differs from the activation transition")
	}
	receiptRaw, actualReceiptSHA, err := readOwnerOnlySignedJSON(receiptPath, receiptDigest, recoveredForwardReceiptSchema, cfg.AuditSigningKey, &recoveredForwardPreservationReceipt{})
	if err != nil {
		return nil, fmt.Errorf("preservation receipt: %w", err)
	}
	_, verifiedReceiptSHA, err := validateRecoveredForwardReceipt(receiptRaw, cfg, evidence, evidenceSHA, candidateSHA)
	if err != nil || actualReceiptSHA != verifiedReceiptSHA {
		return nil, fmt.Errorf("preservation receipt binding failed: %v", err)
	}
	expectedReason := recoveredForwardFinalReasonPrefix + evidenceSHA + ":" + actualReceiptSHA
	if fence.Reason != expectedReason {
		return nil, fmt.Errorf("persisted recovered-forward fence reason does not bind verified source and preservation receipt")
	}
	return &recoveredForwardActivation{transitionID: transitionID, candidateSHA: candidateSHA, fence: fence}, nil
}

func validateControlSecurity(cfg *config.Config) error {
	return validateControlSecurityForBackend(cfg, startup.ControlBackendConfig{Backend: startup.BackendPostgres})
}

// preflightConfiguredPrivateInvocationKeys leaves the existing runtime fully
// dormant unless its capability is explicitly enabled. When enabled, the
// control store is read before workers or HTTP serving begin so a restored
// record cannot become unreadable after the process accepts traffic.
func preflightConfiguredPrivateInvocationKeys(ctx context.Context, cfg *config.Config, operations store.OperationStore) error {
	if cfg == nil || !cfg.PrivateInvocationEnabled {
		return nil
	}
	ring, err := startup.PrivateInvocationKeyRingFromRuntimeConfig(true, cfg.PrivateInvocationCurrentKeyID, cfg.PrivateInvocationKeys)
	if err != nil {
		return err
	}
	invocationStore, ok := operations.(store.PrivateInvocationStore)
	if !ok {
		return fmt.Errorf("private invocation store is unavailable")
	}
	return startup.PreflightPrivateInvocationKeys(ctx, invocationStore, ring)
}

func validateControlSecurityForBackend(cfg *config.Config, backend startup.ControlBackendConfig) error {
	if cfg == nil {
		return fmt.Errorf("configuration is required")
	}
	if cfg.FunctionV3PreviewEnabled && (!cfg.PrivateInvocationEnabled || backend.Backend != startup.BackendPostgres) {
		return fmt.Errorf("NORN_FUNCTION_V3_PREVIEW_ENABLED requires private invocation acceptance on PostgreSQL")
	}
	if cfg.OperationReplayTTL < 0 {
		return fmt.Errorf("NORN_OPERATION_REPLAY_TTL must be zero or a positive Go duration")
	}
	if _, err := startup.PrivateInvocationKeyRingFromRuntimeConfig(cfg.PrivateInvocationEnabled, cfg.PrivateInvocationCurrentKeyID, cfg.PrivateInvocationKeys); err != nil {
		return err
	}
	if cfg.APIToken != "" && len(cfg.APIToken) < 32 {
		return fmt.Errorf("NORN_API_TOKEN must contain at least 32 bytes")
	}
	profile, environment, err := validateProfileEnvironment(cfg)
	if err != nil {
		return err
	}
	if cfg.IsFleetAuthorityOnly() {
		return validateFleetAuthorityOnly(cfg, profile, environment)
	}
	fleetGitHubConfigured := strings.TrimSpace(cfg.FleetGitHubAppID) != "" || cfg.FleetGitHubInstallationID != 0 || strings.TrimSpace(cfg.FleetGitHubPrivateKeyFile) != "" || strings.TrimSpace(cfg.FleetGitHubRepository) != "" || strings.TrimSpace(cfg.FleetGitHubConfigPath) != "" || strings.TrimSpace(cfg.FleetGitHubEnvironment) != ""
	if fleetGitHubConfigured {
		if cfg.FleetGitHubEnvironment != "staging" && cfg.FleetGitHubEnvironment != "production" {
			return fmt.Errorf("Fleet GitHub bridge requires NORN_FLEET_GITHUB_ENVIRONMENT=staging or production")
		}
		if cfg.FleetGitHubEnvironment != environment {
			return fmt.Errorf("NORN_FLEET_GITHUB_ENVIRONMENT must match NORN_ENVIRONMENT for a Fleet GitHub control plane")
		}
	}
	if cfg.ReleaseAdmissionMode == "" {
		cfg.ReleaseAdmissionMode = "keyed"
	}
	if cfg.ReleaseAttestationTrustMode == "" {
		cfg.ReleaseAttestationTrustMode = "github-public"
	}
	if cfg.ReleaseAdmissionMode != "keyed" && cfg.ReleaseAdmissionMode != "keyless" && cfg.ReleaseAdmissionMode != "attested" {
		return fmt.Errorf("NORN_RELEASE_ADMISSION_MODE must be keyed, keyless, or attested")
	}
	if cfg.ReleaseAttestationTrustMode != "github-public" && cfg.ReleaseAttestationTrustMode != "github-private" && cfg.ReleaseAttestationTrustMode != "norn-signed-private" {
		return fmt.Errorf("NORN_RELEASE_ATTESTATION_TRUST_MODE must be github-public, github-private, or norn-signed-private")
	}
	if cfg.ReleaseAttestationTrustMode == "github-private" && cfg.ReleaseAdmissionMode != "keyless" {
		return fmt.Errorf("github-private attestation trust requires NORN_RELEASE_ADMISSION_MODE=keyless")
	}
	if cfg.ReleaseAttestationTrustMode == "norn-signed-private" && cfg.ReleaseAdmissionMode != "attested" {
		return fmt.Errorf("norn-signed-private attestation trust requires NORN_RELEASE_ADMISSION_MODE=attested")
	}
	if (cfg.ReleaseAdmissionMode == "keyless" || cfg.ReleaseAdmissionMode == "attested") && (strings.TrimSpace(cfg.ReleaseAttestationIssuer) != "https://token.actions.githubusercontent.com" || len(cfg.ReleaseAttestationRepositories) == 0 || len(cfg.ReleaseAttestationWorkflowRefs) == 0 || !cfg.ReleaseRequireSBOM) {
		return fmt.Errorf("attestation-based release admission requires a GitHub issuer, repository and signer workflow policies, and SBOM verification")
	}
	if cfg.ReleaseAttestationTrustMode == "github-private" {
		if !cfg.ReleaseRegistryNodePullReady {
			return fmt.Errorf("github-private attestation trust requires NORN_RELEASE_REGISTRY_NODE_PULL_READY=true after scheduler/node pull credentials are provisioned")
		}
		if _, err := githubattestation.New(githubattestation.Config{AppID: cfg.ReleaseAttestationGitHubAppID, InstallationID: cfg.ReleaseAttestationGitHubInstallationID, PrivateKeyFile: cfg.ReleaseAttestationGitHubPrivateKeyFile, RegistryAuthFile: cfg.ReleaseAttestationRegistryAuthFile, APIBaseURL: cfg.ReleaseAttestationGitHubAPIBaseURL, GHPath: cfg.ReleaseAttestationGHPath}, nil); err != nil {
			return fmt.Errorf("NORN_RELEASE_ATTESTATION_TRUST_MODE=github-private requires a complete isolated private verifier: %w", err)
		}
	}
	if cfg.ReleaseAttestationTrustMode == "norn-signed-private" && (environment == "staging" || environment == "production") {
		if !cfg.ReleaseRegistryNodePullReady {
			return fmt.Errorf("norn-signed-private attestation trust requires NORN_RELEASE_REGISTRY_NODE_PULL_READY=true after scheduler/node pull credentials are provisioned")
		}
		if err := privateattestation.ValidateOwnerOnlyFile(cfg.ReleaseAttestationRegistryAuthFile); err != nil {
			return fmt.Errorf("norn-signed-private attestation trust requires an owner-only registry auth file: %w", err)
		}
		if _, err := privateattestation.NewVerifier(cfg.ReleasePrivateTrustedSigningKeys); err != nil {
			return fmt.Errorf("norn-signed-private trusted key configuration: %w", err)
		}
		if environment == "production" {
			if cfg.ReleasePrivateSigningBackend != "" || cfg.ReleasePrivateSigningKeyFile != "" || cfg.ReleasePrivateKMSHelper != "" || cfg.ReleasePrivateKMSKeyID != "" {
				return fmt.Errorf("production norn-signed-private verifier must not be configured with signing authority")
			}
		} else {
			var signer privateattestation.Signer
			var signerErr error
			switch cfg.ReleasePrivateSigningBackend {
			case "local":
				signer, signerErr = privateattestation.NewLocalSigner(cfg.ReleasePrivateSigningKeyFile)
			case "kms-helper":
				signer, signerErr = privateattestation.NewHelperSigner(cfg.ReleasePrivateKMSHelper, cfg.ReleasePrivateKMSKeyID)
			default:
				return fmt.Errorf("staging norn-signed-private trust requires NORN_RELEASE_PRIVATE_SIGNING_BACKEND=local or kms-helper")
			}
			if signerErr != nil {
				return fmt.Errorf("norn-signed-private signer: %w", signerErr)
			}
			verifier, _ := privateattestation.NewVerifier(cfg.ReleasePrivateTrustedSigningKeys)
			if !verifier.Trusts(signer.KeyID()) {
				return fmt.Errorf("norn-signed-private signer key must be present in NORN_RELEASE_PRIVATE_TRUSTED_SIGNING_KEYS")
			}
		}
	}
	if (environment == "staging" || environment == "production") && (strings.TrimSpace(cfg.GitHubActionsOIDCAudience) == "" || len(cfg.GitHubActionsReleaseBindings) == 0 || len(cfg.GitHubActionsAllowedWorkflowRefs) == 0 || len(cfg.GitHubActionsAllowedRefs) == 0 || len(cfg.GitHubActionsAllowedEvents) == 0 || len(cfg.GitHubActionsAllowedEnvironments) == 0 || cfg.GitHubActionsDefaultBranch == "") {
		return fmt.Errorf("staging/production requires exact GitHub Actions app-to-repository bindings plus workflow and lane allowlists")
	}
	for _, binding := range cfg.GitHubActionsReleaseBindings {
		if !validGitHubActionsReleaseBinding(binding) {
			return fmt.Errorf("NORN_GITHUB_ACTIONS_RELEASE_BINDINGS entries must be app=owner/repo@repositoryID@ownerID")
		}
	}
	if environment == "staging" || environment == "production" {
		for _, workflowRef := range cfg.GitHubActionsAllowedWorkflowRefs {
			if !immutableGitHubWorkflowRef(workflowRef) {
				return fmt.Errorf("NORN_GITHUB_ACTIONS_ALLOWED_WORKFLOW_REFS entries must be exact workflow paths pinned to a full lowercase commit SHA")
			}
		}
		for _, workflowRef := range cfg.ReleaseAttestationWorkflowRefs {
			if !immutableGitHubWorkflowRef(workflowRef) {
				return fmt.Errorf("NORN_RELEASE_ATTESTATION_WORKFLOW_REFS entries must be exact workflow paths pinned to a full lowercase commit SHA")
			}
		}
		for _, workflowRef := range cfg.GitHubActionsFleetAllowedWorkflowRefs {
			if !immutableGitHubWorkflowRef(workflowRef) {
				return fmt.Errorf("NORN_GITHUB_ACTIONS_FLEET_ALLOWED_WORKFLOW_REFS entries must be exact workflow paths pinned to a full lowercase commit SHA")
			}
		}
	}
	workloadConnector := cfg.WorkloadConnector
	if workloadConnector == "" {
		workloadConnector = connector.NomadConsul
	}
	if workloadConnector != connector.NomadConsul && workloadConnector != connector.AppleContainer {
		return fmt.Errorf("NORN_WORKLOAD_CONNECTOR must be nomad-consul or apple-container")
	}
	if err := validateAllowedOrigins(cfg.AllowedOrigins, profile == "production"); err != nil {
		return err
	}
	if environment == "staging" {
		if err := handler.ValidateQualificationSigningConfiguration(cfg.QualificationSigningKey, nil, true); err != nil {
			return fmt.Errorf("NORN_ENVIRONMENT=staging requires a valid Ed25519 NORN_QUALIFICATION_SIGNING_KEY: %w", err)
		}
		if qualificationKeyOverlapsAuditKeys(cfg, cfg.QualificationSigningKey) {
			return fmt.Errorf("NORN_QUALIFICATION_SIGNING_KEY must be distinct from NORN_AUDIT_SIGNING_KEY")
		}
	}
	if environment == "production" {
		if strings.TrimSpace(cfg.QualificationSigningKey) != "" {
			return fmt.Errorf("production must not be configured with the staging qualification signing key")
		}
		if len(cfg.TrustedQualificationSigningKeys) == 0 {
			return fmt.Errorf("NORN_ENVIRONMENT=production requires NORN_TRUSTED_QUALIFICATION_SIGNING_KEYS")
		}
		for _, key := range cfg.TrustedQualificationSigningKeys {
			if err := handler.ValidateQualificationSigningConfiguration("", []string{key}, false); err != nil {
				return fmt.Errorf("every NORN_TRUSTED_QUALIFICATION_SIGNING_KEYS entry must be an Ed25519 public key: %w", err)
			}
			if qualificationKeyOverlapsAuditKeys(cfg, key) {
				return fmt.Errorf("trusted qualification signing keys must be distinct from NORN_AUDIT_SIGNING_KEY")
			}
		}
	}
	if environment == "staging" || environment == "production" {
		if strings.TrimSpace(cfg.GitHubActionsOIDCAudience) == "" || len(cfg.GitHubActionsAllowedRepositories) == 0 || len(cfg.GitHubActionsAllowedWorkflowRefs) == 0 || len(cfg.GitHubActionsAllowedRefs) == 0 || len(cfg.GitHubActionsAllowedEvents) == 0 || len(cfg.GitHubActionsAllowedApps) == 0 || len(cfg.GitHubActionsAllowedEnvironments) == 0 || !validGitHubActionsDefaultBranch(cfg.GitHubActionsDefaultBranch) {
			return fmt.Errorf("staging/production requires explicit NORN_GITHUB_ACTIONS_OIDC_* release identity allowlists and a valid NORN_GITHUB_ACTIONS_DEFAULT_BRANCH")
		}
		parsed, err := url.Parse(cfg.GitHubActionsOIDCJWKSURL)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() != "token.actions.githubusercontent.com" || parsed.Path != "/.well-known/jwks" {
			return fmt.Errorf("NORN_GITHUB_ACTIONS_OIDC_JWKS_URL must be the fixed GitHub issuer JWKS")
		}
	}
	if err := validateAllowedOrigins(cfg.AllowedOrigins, profile == "production"); err != nil {
		return err
	}
	cfDomainConfigured := strings.TrimSpace(cfg.CFAccessTeamDomain) != ""
	cfAudienceConfigured := strings.TrimSpace(cfg.CFAccessAUD) != ""
	if cfDomainConfigured != cfAudienceConfigured {
		return fmt.Errorf("NORN_CF_ACCESS_TEAM_DOMAIN and NORN_CF_ACCESS_AUD must be configured together")
	}
	if cfg.RequireExplicitAuth && cfg.APIToken == "" && !cfDomainConfigured {
		return fmt.Errorf("NORN_REQUIRE_EXPLICIT_AUTH requires NORN_API_TOKEN or Cloudflare Access")
	}
	if cfg.APIToken == "" {
		bind := strings.TrimSpace(cfg.BindAddr)
		ip := net.ParseIP(bind)
		if bind != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return fmt.Errorf("NORN_API_TOKEN is required when binding beyond loopback")
		}
	}
	if profile == "production" {
		if backend.Backend == startup.BackendEtcd {
			if err := backend.ValidateEtcdProductionTransport(); err != nil {
				return err
			}
		}
		if !filepath.IsAbs(strings.TrimSpace(cfg.CosignPath)) || !filepath.IsAbs(strings.TrimSpace(cfg.TrivyPath)) {
			return fmt.Errorf("NORN_PROFILE=production requires absolute NORN_COSIGN_PATH and NORN_TRIVY_PATH; PATH lookup is not permitted")
		}
		if workloadConnector != connector.NomadConsul {
			return fmt.Errorf("NORN_PROFILE=production requires NORN_WORKLOAD_CONNECTOR=nomad-consul")
		}
		if cfg.ReleaseAdmissionMode != "keyless" && !(cfg.ReleaseAdmissionMode == "attested" && cfg.ReleaseAttestationTrustMode == "norn-signed-private") {
			return fmt.Errorf("NORN_PROFILE=production requires keyless or Norn signed private attestation admission")
		}
		if strings.TrimSpace(cfg.ReleaseAttestationIssuer) == "" || len(cfg.ReleaseAttestationRepositories) == 0 || len(cfg.ReleaseAttestationWorkflowRefs) == 0 || !cfg.ReleaseRequireSBOM {
			return fmt.Errorf("NORN_PROFILE=production requires keyless release attestation issuer/repository/workflow and SBOM policy")
		}
		if !cfg.RequireExplicitAuth {
			return fmt.Errorf("NORN_PROFILE=production requires NORN_REQUIRE_EXPLICIT_AUTH=true")
		}
		if !cfg.StrictSecrets {
			return fmt.Errorf("NORN_PROFILE=production requires strict secret validation")
		}
		if !secureEndpoint(cfg.NomadAddr) {
			return fmt.Errorf("NORN_PROFILE=production requires an https NORN_NOMAD_ADDR")
		}
		if cfg.NomadTLSSkipVerify {
			return fmt.Errorf("NORN_PROFILE=production forbids NOMAD_SKIP_VERIFY")
		}
		if !secureEndpoint(cfg.ConsulAddr) {
			return fmt.Errorf("NORN_PROFILE=production requires an https NORN_CONSUL_ADDR")
		}
		if cfg.ConsulTLSSkipVerify {
			return fmt.Errorf("NORN_PROFILE=production requires CONSUL_HTTP_SSL_VERIFY=true")
		}
		if backend.Backend != startup.BackendEtcd && !secureDatabaseDSN(cfg.DatabaseURL) {
			return fmt.Errorf("NORN_PROFILE=production requires PostgreSQL sslmode=verify-full")
		}
		if strings.TrimSpace(cfg.RegistryURL) == "" {
			return fmt.Errorf("NORN_PROFILE=production requires NORN_REGISTRY_URL")
		}
		if cfg.ReleaseAdmissionMode == "keyed" && strings.TrimSpace(cfg.ArtifactSigningPublicKey) == "" {
			return fmt.Errorf("NORN_PROFILE=production requires NORN_ARTIFACT_SIGNING_PUBLIC_KEY")
		}
		if len(cfg.ArtifactDenySeverities) == 0 {
			return fmt.Errorf("NORN_PROFILE=production requires NORN_ARTIFACT_DENY_SEVERITIES")
		}
		if len(cfg.AuditSigningKey) < 32 {
			return fmt.Errorf("NORN_PROFILE=production requires NORN_AUDIT_SIGNING_KEY with at least 32 bytes")
		}
		for _, key := range cfg.AuditPreviousSigningKeys {
			if len(key) < 32 {
				return fmt.Errorf("NORN_AUDIT_PREVIOUS_SIGNING_KEYS entries must contain at least 32 bytes")
			}
		}
		if cfg.AuditRetentionDays < 90 {
			return fmt.Errorf("NORN_PROFILE=production requires NORN_AUDIT_RETENTION_DAYS of at least 90")
		}
		if time.Now().UTC().Before(cfg.LegacyTokenSigningUntil) {
			return fmt.Errorf("NORN_PROFILE=production requires legacy token signing to be retired")
		}
	}
	return nil
}

func validateProfileEnvironment(cfg *config.Config) (string, string, error) {
	if cfg == nil {
		return "", "", fmt.Errorf("configuration is required")
	}
	profile := strings.ToLower(strings.TrimSpace(cfg.Profile))
	if profile == "" {
		profile = "development"
	}
	if profile != "development" && profile != "production" {
		return "", "", fmt.Errorf("NORN_PROFILE must be development or production")
	}
	environment := cfg.EnvironmentID()
	if environment != "development" && environment != "staging" && environment != "production" {
		return "", "", fmt.Errorf("NORN_ENVIRONMENT must be development, staging, or production")
	}
	if profile == "production" {
		if !cfg.EnvironmentExplicit {
			return "", "", fmt.Errorf("NORN_PROFILE=production requires explicit NORN_ENVIRONMENT=staging or production before this control plane can start; set the release lane during migration")
		}
		if environment != "staging" && environment != "production" {
			return "", "", fmt.Errorf("NORN_PROFILE=production requires NORN_ENVIRONMENT=staging or production; development is not a safe production-profile lane")
		}
	}
	// A production lane must retain the existing production substrate and
	// mutation hardening. Staging may deliberately run either profile.
	if environment == "production" && profile != "production" {
		return "", "", fmt.Errorf("NORN_ENVIRONMENT=production requires NORN_PROFILE=production")
	}
	return profile, environment, nil
}

// validateFleetAuthorityOnly keeps a staging Fleet control plane strongly
// authenticated and durably auditable without requiring an application release
// lane or a Nomad/Consul substrate it intentionally does not operate.
func validateFleetAuthorityOnly(cfg *config.Config, profile, environment string) error {
	if profile != "development" || !cfg.EnvironmentExplicit || environment != "staging" {
		return fmt.Errorf("NORN_FLEET_AUTHORITY_ONLY=true requires NORN_PROFILE=development and explicit NORN_ENVIRONMENT=staging")
	}
	if !cfg.RequireExplicitAuth || len(cfg.APIToken) < 32 {
		return fmt.Errorf("Fleet authority-only mode requires NORN_REQUIRE_EXPLICIT_AUTH=true and a 32-byte NORN_API_TOKEN")
	}
	if !cfg.IsAppCatalogReadOnly() {
		return fmt.Errorf("Fleet authority-only mode requires NORN_APP_CATALOG_READ_ONLY=true")
	}
	if !secureDatabaseDSN(cfg.DatabaseURL) {
		return fmt.Errorf("Fleet authority-only mode requires PostgreSQL sslmode=verify-full")
	}
	if len(cfg.AuditSigningKey) < 32 || cfg.AuditRetentionDays < 90 {
		return fmt.Errorf("Fleet authority-only mode requires a 32-byte NORN_AUDIT_SIGNING_KEY and NORN_AUDIT_RETENTION_DAYS of at least 90")
	}
	if strings.TrimSpace(cfg.AllowedOrigins) == "" || validateAllowedOrigins(cfg.AllowedOrigins, true) != nil {
		return fmt.Errorf("Fleet authority-only mode requires explicit HTTPS NORN_ALLOWED_ORIGINS")
	}
	if strings.TrimSpace(cfg.FleetConfig) == "" || strings.TrimSpace(cfg.FleetGitHubAppID) == "" || cfg.FleetGitHubInstallationID <= 0 || strings.TrimSpace(cfg.FleetGitHubPrivateKeyFile) == "" || strings.TrimSpace(cfg.FleetGitHubRepository) == "" || strings.TrimSpace(cfg.FleetGitHubConfigPath) == "" || cfg.FleetGitHubEnvironment != "staging" || strings.TrimRight(strings.TrimSpace(cfg.FleetGitHubAPIBaseURL), "/") != "https://api.github.com" {
		return fmt.Errorf("Fleet authority-only mode requires a complete staging Fleet GitHub App and NORN_FLEET_CONFIG")
	}
	if strings.TrimSpace(cfg.GitHubActionsOIDCAudience) == "" || strings.TrimSpace(cfg.GitHubActionsOIDCJWKSURL) != "https://token.actions.githubusercontent.com/.well-known/jwks" || strings.TrimSpace(cfg.GitHubActionsFleetAllowedRepository) == "" || len(cfg.GitHubActionsFleetAllowedWorkflowRefs) == 0 || !exactStringSet(cfg.GitHubActionsAllowedRefs, "refs/heads/main") || !(exactStringSet(cfg.GitHubActionsAllowedEvents, "push", "workflow_dispatch") || exactStringSet(cfg.GitHubActionsAllowedEvents, "push", "workflow_dispatch", "workflow_run")) || !(cfg.IsWorkPilotAuthority() || exactStringSet(cfg.GitHubActionsFleetAllowedEnvironments, "staging") || exactStringSet(cfg.GitHubActionsFleetAllowedEnvironments, "work-staging")) || !(exactStringSet(cfg.GitHubActionsFleetAllowedIntents, "apply", "recover") || exactStringSet(cfg.GitHubActionsFleetAllowedIntents, "apply", "recover", handler.FleetObserveIntent)) {
		return fmt.Errorf("Fleet authority-only mode requires exact GitHub Actions Fleet OIDC repository/workflow, protected main ref, push/workflow_dispatch events (optionally workflow_run for pinned recovery), one matching GitHub environment, and apply/recover intents (plus the optional observe intent)")
	}
	fleetDocument, err := os.ReadFile(cfg.FleetConfig)
	if err != nil {
		return fmt.Errorf("Fleet authority-only mode cannot read NORN_FLEET_CONFIG: %w", err)
	}
	fleetConfig, fleetReport := fleet.ParseAndValidate(fleetDocument)
	if !fleetReport.Valid || fleetConfig == nil || strings.TrimSpace(fleetConfig.Metadata.Repository) != cfg.FleetGitHubRepository || fleetConfig.Metadata.Environment != "staging" || !fleetRepositoryTupleMatches(cfg.GitHubActionsFleetAllowedRepository, cfg.FleetGitHubRepository) {
		return fmt.Errorf("Fleet authority-only mode requires NORN_FLEET_CONFIG metadata and the Fleet OIDC repository tuple to match NORN_FLEET_GITHUB_REPOSITORY")
	}
	workflowURL, err := url.Parse(strings.TrimSpace(fleetConfig.Metadata.WorkflowURL))
	if err != nil || workflowURL.Scheme != "https" || workflowURL.Host != "github.com" || workflowURL.Path != "/"+cfg.FleetGitHubRepository+"/actions/workflows/"+cfg.FleetGitHubApplyWorkflow || strings.TrimSpace(cfg.FleetGitHubDefaultBranch) != "main" {
		return fmt.Errorf("Fleet authority-only mode requires NORN_FLEET_CONFIG workflowURL and Fleet GitHub apply workflow to target protected main in NORN_FLEET_GITHUB_REPOSITORY")
	}
	for _, workflowRef := range cfg.GitHubActionsFleetAllowedWorkflowRefs {
		if !immutableGitHubWorkflowRef(workflowRef) || !strings.HasPrefix(workflowRef, cfg.FleetGitHubRepository+"/.github/workflows/") {
			return fmt.Errorf("NORN_GITHUB_ACTIONS_FLEET_ALLOWED_WORKFLOW_REFS entries must be exact pinned workflows in NORN_FLEET_GITHUB_REPOSITORY")
		}
	}
	if exactStringSet(cfg.GitHubActionsAllowedEvents, "push", "workflow_dispatch", "workflow_run") {
		pinnedRecover := false
		for _, workflowRef := range cfg.GitHubActionsFleetAllowedWorkflowRefs {
			if strings.HasPrefix(workflowRef, cfg.FleetGitHubRepository+"/.github/workflows/recover.yml@") {
				pinnedRecover = true // The loop above already verified the full immutable SHA.
				break
			}
		}
		if !(cfg.IsWorkPilotAuthority() || exactStringSet(cfg.GitHubActionsFleetAllowedEnvironments, "work-staging")) || !pinnedRecover {
			return fmt.Errorf("Fleet authority-only workflow_run requires an isolated work environment and an immutable recover.yml workflow ref")
		}
	}
	if (cfg.ReleaseAdmissionMode != "" && cfg.ReleaseAdmissionMode != "keyed") || (cfg.ReleaseAttestationTrustMode != "" && cfg.ReleaseAttestationTrustMode != "github-public") || len(cfg.GitHubActionsReleaseBindings) != 0 || len(cfg.GitHubActionsAllowedWorkflowRefs) != 0 || len(cfg.GitHubActionsAllowedEnvironments) != 0 || strings.TrimSpace(cfg.QualificationSigningKey) != "" || len(cfg.TrustedQualificationSigningKeys) != 0 || strings.TrimSpace(cfg.ReleasePrivateSigningBackend) != "" || strings.TrimSpace(cfg.ReleasePrivateSigningKeyFile) != "" || strings.TrimSpace(cfg.ReleasePrivateKMSHelper) != "" || strings.TrimSpace(cfg.ReleasePrivateKMSKeyID) != "" {
		return fmt.Errorf("Fleet authority-only mode must not configure application release or private signing authority")
	}
	// The direct-workload bridge is the one intentionally narrow exception to
	// the authority-only application-route exclusion. A partial verifier must
	// never leave the process serving a route that cannot independently verify
	// its Fleet evidence.
	if externalFleetAdmissionRequested(cfg) {
		if !externalFleetVerifierConfigured(cfg) {
			return fmt.Errorf("Fleet authority-only mode requires a complete external Fleet admission bridge and verifier when any external admission setting is present")
		}
		if err := validateFleetAuthorityOnlyExternalCatalog(cfg); err != nil {
			return err
		}
	}
	return nil
}

const (
	fleetAuthorityExternalApp                = "hello-norn-mysql"
	fleetAuthorityExternalSourceRepository   = "antiartificial/norn"
	fleetAuthorityExternalArtifactRepository = "ghcr.io/antiartificial/hello-norn-mysql"
	fleetAuthorityExternalBootstrapWorkflow  = "antiartificial/norn/.github/workflows/hello-norn-mysql-bootstrap-image.yml"
)

// validateFleetAuthorityOnlyExternalCatalog binds the narrowly allowed direct
// workload API to a single read-only catalog entry. The external handler reads
// this same specification to bind CI source, image repository, and regions.
func validateFleetAuthorityOnlyExternalCatalog(cfg *config.Config) error {
	if cfg == nil || strings.TrimSpace(cfg.AppsDir) == "" {
		return fmt.Errorf("Fleet authority-only external admission requires a readable NORN_APPS_DIR catalog")
	}
	if cfg.ExternalFleetAdmissionApp != fleetAuthorityExternalApp {
		return fmt.Errorf("Fleet authority-only external admission requires NORN_EXTERNAL_FLEET_ADMISSION_APP=%s", fleetAuthorityExternalApp)
	}
	bootstrapWorkflow, _, _ := strings.Cut(cfg.ExternalFleetAdmissionBootstrapSignerRef, "@")
	if bootstrapWorkflow != fleetAuthorityExternalBootstrapWorkflow {
		return fmt.Errorf("Fleet authority-only external admission requires bootstrap signer workflow %s", fleetAuthorityExternalBootstrapWorkflow)
	}
	info, err := os.Stat(cfg.AppsDir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("Fleet authority-only external admission requires a readable NORN_APPS_DIR catalog")
	}
	specs, err := model.DiscoverAllApps(cfg.AppsDir)
	if err != nil {
		return fmt.Errorf("Fleet authority-only external admission cannot read NORN_APPS_DIR: %w", err)
	}
	var selected *model.InfraSpec
	for _, spec := range specs {
		if spec != nil && spec.App == fleetAuthorityExternalApp {
			if selected != nil {
				return fmt.Errorf("Fleet authority-only external admission requires exactly one %s catalog spec", fleetAuthorityExternalApp)
			}
			selected = spec
		}
	}
	if selected == nil || selected.Deploy || selected.Repo == nil {
		return fmt.Errorf("Fleet authority-only external admission requires the fixed deploy:false %s catalog spec with a server-owned repository", fleetAuthorityExternalApp)
	}
	if source, ok := model.CanonicalGitHubRepository(selected.Repo.URL); !ok || source != fleetAuthorityExternalSourceRepository {
		return fmt.Errorf("Fleet authority-only external admission requires %s to use canonical source repository %s", fleetAuthorityExternalApp, fleetAuthorityExternalSourceRepository)
	}
	if selected.Build == nil || !model.IsContentAddressedImage(selected.Build.Image) {
		return fmt.Errorf("Fleet authority-only external admission requires %s to pin an authorized digest image", fleetAuthorityExternalApp)
	}
	if repository, ok := model.ReleaseArtifactRepository(selected, cfg.RegistryURL); !ok || repository != fleetAuthorityExternalArtifactRepository {
		return fmt.Errorf("Fleet authority-only external admission requires %s to authorize digest repository %s", fleetAuthorityExternalApp, fleetAuthorityExternalArtifactRepository)
	}
	return nil
}

func exactStringSet(values []string, expected ...string) bool {
	if len(values) != len(expected) {
		return false
	}
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			return false
		}
		seen[value] = true
	}
	for _, value := range expected {
		if !seen[value] {
			return false
		}
	}
	return true
}

func fleetRepositoryTupleMatches(value, repository string) bool {
	parts := strings.Split(strings.TrimSpace(value), "@")
	if len(parts) != 3 || parts[0] != repository {
		return false
	}
	for _, id := range parts[1:] {
		parsed, err := strconv.ParseInt(id, 10, 64)
		if err != nil || parsed <= 0 {
			return false
		}
	}
	return true
}

func validGitHubActionsReleaseBinding(value string) bool {
	app, tuple, ok := strings.Cut(strings.TrimSpace(value), "=")
	if !ok || app == "" || tuple == "" || strings.ContainsAny(app, "@/") {
		return false
	}
	parts := strings.Split(tuple, "@")
	if len(parts) != 3 || !strings.Contains(parts[0], "/") || strings.TrimSpace(parts[0]) == "" {
		return false
	}
	for _, id := range parts[1:] {
		parsed, err := strconv.ParseInt(id, 10, 64)
		if err != nil || parsed <= 0 {
			return false
		}
	}
	return true
}

// immutableGitHubWorkflowRef accepts only a concrete workflow path whose ref is
// a full commit SHA. Runtime claim authorization separately binds this suffix
// to GitHub's workflow_sha/job_workflow_sha claim.
func immutableGitHubWorkflowRef(value string) bool {
	value = strings.TrimSpace(value)
	separator := strings.LastIndexByte(value, '@')
	if separator <= 0 || separator == len(value)-1 {
		return false
	}
	workflowPath, sha := value[:separator], value[separator+1:]
	if strings.ContainsAny(workflowPath, "*?[") || !strings.Contains(workflowPath, "/.github/workflows/") || (!strings.HasSuffix(workflowPath, ".yml") && !strings.HasSuffix(workflowPath, ".yaml")) || len(sha) != 40 {
		return false
	}
	for _, character := range sha {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func validGitHubActionsDefaultBranch(value string) bool {
	branch := strings.TrimSpace(value)
	if branch == "" || len(branch) > 200 || strings.HasPrefix(branch, "refs/") || strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") || strings.HasPrefix(branch, ".") || strings.HasSuffix(branch, ".") || strings.HasSuffix(branch, ".lock") || strings.Contains(branch, "//") || strings.Contains(branch, "..") || strings.Contains(branch, "@{") {
		return false
	}
	for _, r := range branch {
		if r <= ' ' || r == 0x7f || strings.ContainsRune("~^:?*[\\", r) {
			return false
		}
	}
	return true
}

func qualificationKeyOverlapsAuditKeys(cfg *config.Config, qualificationKey string) bool {
	if cfg == nil || qualificationKey == "" {
		return false
	}
	auditKeys := make([]string, 0, 1+len(cfg.AuditPreviousSigningKeys))
	auditKeys = append(auditKeys, cfg.AuditSigningKey)
	auditKeys = append(auditKeys, cfg.AuditPreviousSigningKeys...)
	for _, auditKey := range auditKeys {
		if auditKey != "" && len(auditKey) == len(qualificationKey) && subtle.ConstantTimeCompare([]byte(auditKey), []byte(qualificationKey)) == 1 {
			return true
		}
	}
	return false
}

func validateAllowedOrigins(raw string, production bool) error {
	for _, value := range strings.Split(raw, ",") {
		origin := strings.TrimSpace(value)
		if origin == "" {
			continue
		}
		if strings.Contains(origin, "*") {
			return fmt.Errorf("NORN_ALLOWED_ORIGINS cannot contain wildcards")
		}
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Host == "" || parsed.User != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || (parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return fmt.Errorf("NORN_ALLOWED_ORIGINS entry %q must be an HTTP(S) origin without credentials, paths, queries, or fragments", origin)
		}
		if production && parsed.Scheme != "https" {
			host := strings.ToLower(parsed.Hostname())
			ip := net.ParseIP(host)
			if host != "localhost" && (ip == nil || !ip.IsLoopback()) {
				return fmt.Errorf("NORN_PROFILE=production requires HTTPS allowed origins except for loopback development clients")
			}
		}
	}
	return nil
}

func secureEndpoint(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && strings.EqualFold(parsed.Scheme, "https") && parsed.Host != "" && parsed.User == nil
}

func secureDatabaseDSN(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(parsed.Scheme)
	return (scheme == "postgres" || scheme == "postgresql") && parsed.Host != "" && strings.EqualFold(parsed.Query().Get("sslmode"), "verify-full")
}

func bearerAuth(token string, h *handler.Handler, requireExplicit bool) func(http.Handler) http.Handler {
	return controlBearerAuth(token, h, requireExplicit, false)
}

// fleetAuthorityBearerAuth is bearerAuth for the authority-only router, the
// only PG router that serves the Fleet executor lane: the executor principal
// and the attempt-bound credential reach exactly their route sets there. Every
// other router (bearerAuth) refuses both on every route, so the general
// router's GitHub-lane attempt routes never admit them (plan-5-7 E6).
func fleetAuthorityBearerAuth(token string, h *handler.Handler) func(http.Handler) http.Handler {
	return controlBearerAuth(token, h, true, true)
}

func controlBearerAuth(token string, h *handler.Handler, requireExplicit, fleetExecutorLane bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Capabilities stay publicly discoverable, but a client that supplies a
			// credential receives its own granted scopes. Invalid supplied
			// credentials fail closed rather than silently degrading to anonymous.
			if r.URL.Path == "/api/v1/capabilities" {
				if claims, ok := auth.CFAccessClaimsFromRequest(r); ok {
					subject := strings.TrimSpace(claims.Email)
					if subject == "" {
						subject = strings.TrimSpace(claims.Subject)
					}
					next.ServeHTTP(w, handler.WithAccessPrincipal(r, &handler.AccessPrincipal{Subject: subject, Scopes: []string{handler.ScopeAdmin}}))
					return
				}
				authorization := r.Header.Get("Authorization")
				if authorization == "" {
					next.ServeHTTP(w, r)
					return
				}
				if token != "" && strings.HasPrefix(authorization, "Bearer ") && subtle.ConstantTimeCompare([]byte(authorization[7:]), []byte(token)) == 1 {
					next.ServeHTTP(w, handler.WithAccessPrincipal(r, &handler.AccessPrincipal{Subject: "control-plane", Scopes: []string{handler.ScopeAdmin}, Legacy: true}))
					return
				}
				if strings.HasPrefix(authorization, "Bearer ") && h != nil {
					if principal, ok := h.VerifyAccessToken(authorization[7:]); ok {
						next.ServeHTTP(w, handler.WithAccessPrincipal(r, principal))
						return
					}
				}
				handler.WriteControlProblem(w, r, http.StatusUnauthorized, "unauthorized", "a valid bearer token is required")
				return
			}
			if publicControlPathForMode(r.URL.Path, requireExplicit) || publicEnrollmentRequest(r) || publicGitHubActionsExchangeRequest(r) {
				next.ServeHTTP(w, r)
				return
			}
			requiredScope := controlScopeForRequest(r)
			if claims, ok := auth.CFAccessClaimsFromRequest(r); ok {
				subject := strings.TrimSpace(claims.Email)
				if subject == "" {
					subject = strings.TrimSpace(claims.Subject)
				}
				next.ServeHTTP(w, handler.WithAccessPrincipal(r, &handler.AccessPrincipal{
					Subject: subject, Scopes: []string{handler.ScopeAdmin}, Source: handler.AccessPrincipalSourceCloudflareAccess,
				}))
				return
			}
			authorization := r.Header.Get("Authorization")
			if token != "" && strings.HasPrefix(authorization, "Bearer ") && subtle.ConstantTimeCompare([]byte(authorization[7:]), []byte(token)) == 1 {
				next.ServeHTTP(w, handler.WithAccessPrincipal(r, &handler.AccessPrincipal{
					Subject: "control-plane", Scopes: []string{handler.ScopeAdmin}, Legacy: true, Source: handler.AccessPrincipalSourceSharedAPI,
				}))
				return
			}
			if strings.HasPrefix(authorization, "Bearer ") && h != nil {
				if principal, ok := h.VerifyAccessToken(authorization[7:]); ok {
					// The executor principal and the attempt-bound credential
					// are decided by their exact route sets alone (plan-5-7
					// E6); the generic scope check never runs for them.
					if restricted, allowed := fleetLaneAdmits(principal, r); restricted {
						if !allowed || !fleetExecutorLane {
							handler.WriteControlProblem(w, r, http.StatusForbidden, "insufficient_scope", "this credential may not call this route")
							return
						}
						next.ServeHTTP(w, handler.WithAccessPrincipal(r, principal))
						return
					}
					if !principal.Allows(requiredScope) && !allowsScopedRead(principal, r, requiredScope) && !allowsReleaseOperatorWrite(principal, r, requiredScope) && !allowsFleetOperatorWrite(principal, r, requiredScope) && !allowsFleetObservationIngest(principal, r) {
						handler.WriteControlProblem(w, r, http.StatusForbidden, "insufficient_scope", "token lacks required scope "+requiredScope)
						return
					}
					next.ServeHTTP(w, handler.WithAccessPrincipal(r, principal))
					return
				}
			}
			if !requireExplicit {
				directIP := directClientIP(r)
				if directIP != nil && directIP.IsLoopback() && !hasForwardedClient(r) {
					next.ServeHTTP(w, r)
					return
				}
				ip := clientIPFromRequest(r)
				if h != nil && h.HasActiveGrant(ip) {
					next.ServeHTTP(w, r)
					return
				}
			}
			handler.WriteControlProblem(w, r, http.StatusUnauthorized, "unauthorized", "a valid bearer token is required")
		})
	}
}

func publicEnrollmentRequest(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	if r.URL.Path == "/api/v1/enrollments" {
		return true
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	return len(parts) == 5 && parts[0] == "api" && parts[1] == "v1" && parts[2] == "enrollments" && parts[4] == "exchange"
}

// The exchange accepts a GitHub-issued bearer assertion, rather than a Norn
// token, and validates it in the dedicated handler. Keep this method/path
// exception exact so other auth routes retain normal control-plane admission.
func publicGitHubActionsExchangeRequest(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/api/v1/auth/github-actions/exchange"
}

func publicControlPath(path string) bool {
	return publicControlPathForMode(path, false)
}

func publicControlPathForMode(path string, requireExplicit bool) bool {
	if path == "/api/health" || path == "/api/version" || path == "/api/v1/openapi.yaml" || path == "/api/v1/capabilities" {
		return true
	}
	if requireExplicit && path == "/metrics" {
		return false
	}
	// Development keeps local discovery and scrape compatibility. In explicit
	// auth mode these endpoints expose host, process, and service inventory, so
	// Prometheus and operators must authenticate like every other control client.
	if !requireExplicit && (path == "/metrics" || path == "/api/metrics" || path == "/api/services/manifest") {
		return true
	}
	return path == "/api/webhooks/github" || path == "/api/webhooks/gitea" ||
		strings.HasPrefix(path, "/api/a/") || strings.HasPrefix(path, "/api/wake-gateway/") ||
		path == "/api/access/cloudflare/logpush" || (!strings.HasPrefix(path, "/api/") && path != "/ws")
}

func controlScopeForRequest(r *http.Request) string {
	path := r.URL.Path
	if scope, ok := fleetExecutorScopeForRequest(r.Method, path); ok {
		return scope
	}
	switch {
	case path == "/ws" || path == "/api/v1/events":
		return handler.ScopeEventsRead
	case path == "/api/v1/events/info":
		return handler.ScopeEventsRead
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/cancel") && strings.HasPrefix(path, "/api/v1/operations/"):
		return ""
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && exactOperationPath(path):
		// Workflow tokens may poll only their own app/lane operation. The handler
		// loads the operation and applies that binding; this is not generic read.
		return ""
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/fleet/verifier/plans/") && strings.HasSuffix(path, "/terminal-receipt"):
		// The route checks the exact dedicated managed-token principal itself.
		return ""
	case (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(path, "/api/v1/fleet/plans/") && (strings.Contains(path, "/attempts/") || strings.HasSuffix(path, "/reconciliations")):
		// A fleet:operate OIDC token is allowed only through the handler's exact
		// runner-attempt ownership checks; generic API reads still use api:read.
		return ""
	case path == "/api/v1/auth/rotate" || path == "/api/v1/auth/revoke":
		return ""
	case r.Method == http.MethodGet && strings.Contains(path, "/external-deployments/context/"):
		// The handler validates the exact fleet:external-admission principal;
		// requiring api:read here would incorrectly reject that constrained CI
		// identity before its server-owned admission context can be checked.
		return ""
	case r.Method == http.MethodPost && (strings.HasSuffix(path, "/releases/preflight") || strings.HasSuffix(path, "/releases/deployments") || strings.HasSuffix(path, "/releases/rollbacks") || strings.HasSuffix(path, "/private-attestations") || strings.HasSuffix(path, "/qualifications") || strings.HasSuffix(path, "/promotions") || strings.HasSuffix(path, "/external-deployments") || strings.HasSuffix(path, "/external-deployments/begin") || strings.HasSuffix(path, "/external-deployments/resume") || strings.HasSuffix(path, "/external-deployments/admit") || strings.HasSuffix(path, "/external-deployments/cleanup") || strings.HasSuffix(path, "/external-deployments/reconcile")):
		// The global middleware authenticates the Norn token but the release
		// handlers own their exact scope plus app/environment/CI binding.
		return ""
	case strings.HasPrefix(path, "/api/v1/auth/step-up/") || strings.HasPrefix(path, "/api/v1/exec-sessions") || strings.HasSuffix(path, "/exec-sessions"):
		return handler.ScopeAppsExec
	case path == "/api/v1/enrollments" || path == "/api/v1/enrollments/approve" || strings.HasPrefix(path, "/api/v1/devices"):
		return handler.ScopeAdmin
	case path == "/api/v1/validate/infraspec" || path == "/api/v1/fleet/validate":
		return handler.ScopeAPIRead
	case r.Method == http.MethodPost && path == "/api/v1/fleet/targets":
		// Registration needs platform:operate (Q7); the handler re-checks it.
		return handler.ScopePlatformOperate
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v1/fleet/targets/") && (path == "/api/v1/fleet/targets/abandon-plan" || strings.HasSuffix(path, "/fence/release")):
		// Release and abandon-plan need admin, with no step-up (H3, Q7).
		return handler.ScopeAdmin
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v1/fleet/resources/") && !strings.Contains(strings.TrimPrefix(path, "/api/v1/fleet/resources/"), "/"):
		// Creating a resource binds it to a target: platform:operate, as
		// registration (Q7); the handler re-checks it.
		return handler.ScopePlatformOperate
	case r.Method != http.MethodGet && r.Method != http.MethodHead && handler.FleetPlanRunnerScopedPath(path):
		// M17: only plan-scoped paths defer to the handler; a resource or
		// target named attempts-* must not skip the scope check.
		// Fleet handlers require the dedicated fleet:operate scope and exact
		// bound GitHub Actions identity. Authentication still happens here; the
		// handler performs the final ownership authorization decision.
		return ""
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v1/fleet/plans/") && strings.HasSuffix(path, "/github/reconcile"):
		// Reservation reconciliation is an operator action; the handler binds
		// it to the exact plan and verifies the authoritative GitHub outcome.
		return handler.ScopeFleetOperate
	case strings.HasSuffix(path, "/exec"):
		return handler.ScopeAppsExec
	case path == "/api/access/tokens":
		return handler.ScopeAdmin
	case strings.HasPrefix(path, "/api/v1/platform/"):
		return handler.ScopePlatformOperate
	case strings.HasPrefix(path, "/api/v1/host/") && r.Method != http.MethodGet && r.Method != http.MethodHead:
		return handler.ScopeHostOperate
	case strings.HasPrefix(path, "/api/platform/") && r.Method != http.MethodGet && r.Method != http.MethodHead:
		return handler.ScopePlatformOperate
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		return handler.ScopeAPIRead
	default:
		return handler.ScopeAPIWrite
	}
}

func allowsScopedRead(principal *handler.AccessPrincipal, r *http.Request, requiredScope string) bool {
	return principal != nil && r.Method == http.MethodGet && requiredScope == handler.ScopeAPIRead && exactOperationPath(r.URL.Path) && (principal.Allows(handler.ScopeReleaseStage) || principal.Allows(handler.ScopeReleaseQualify) || principal.Allows(handler.ScopeReleasePromote) || principal.Allows(handler.ScopeReleaseRollback))
}

func allowsReleaseOperatorWrite(principal *handler.AccessPrincipal, r *http.Request, requiredScope string) bool {
	return principal != nil && r.Method != http.MethodGet && principal.CI == nil && principal.Allows(handler.ScopeAPIWrite) && (requiredScope == handler.ScopeReleaseStage || requiredScope == handler.ScopeReleaseQualify || requiredScope == handler.ScopeReleasePromote || requiredScope == handler.ScopeReleaseRollback)
}

func allowsFleetOperatorWrite(principal *handler.AccessPrincipal, r *http.Request, requiredScope string) bool {
	return principal != nil && r.Method != http.MethodGet && principal.CI == nil && principal.Allows(handler.ScopeAPIWrite) && requiredScope == handler.ScopeFleetOperate
}

// allowsFleetObservationIngest lets a fleet:operate CI token reach exactly
// POST /api/v1/fleet/resources/{name}/observations. The generic check
// (api:write for a POST under /fleet/resources) stays as is for every other
// resource path; the handler then requires the observe intent, a protected
// ref, the Fleet repository and an environment alias bound to the target.
func allowsFleetObservationIngest(principal *handler.AccessPrincipal, r *http.Request) bool {
	// RawPath must be empty: an escaped path (for example %2F) routes on its
	// raw form in chi, so the decoded path checked here would not be the
	// route that serves the request.
	if principal == nil || r.Method != http.MethodPost || principal.CI == nil || r.URL.RawPath != "" || !handler.FleetObservationPath(r.URL.Path) {
		return false
	}
	for _, scope := range principal.Scopes {
		if scope == handler.ScopeFleetOperate {
			return true
		}
	}
	return false
}

func exactOperationPath(path string) bool {
	id := strings.TrimPrefix(path, "/api/v1/operations/")
	return id != path && id != "" && id != "active" && !strings.Contains(id, "/")
}

func writeControlCapabilities(w http.ResponseWriter, r *http.Request) {
	writeControlCapabilitiesForConfig(nil, w, r)
}

func writeControlCapabilitiesForConfig(cfg *config.Config, w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	profile := "development"
	if cfg != nil && strings.TrimSpace(cfg.Profile) != "" {
		profile = strings.ToLower(strings.TrimSpace(cfg.Profile))
	}
	principalInfo := map[string]interface{}{"authenticated": false, "scopes": []string{}}
	if principal, ok := handler.AccessPrincipalFromRequest(r); ok {
		w.Header().Set("Cache-Control", "private, no-store")
		principalInfo = map[string]interface{}{
			"authenticated": true, "subject": principal.Subject,
			"scopes": append([]string(nil), principal.Scopes...), "legacy": principal.Legacy,
		}
		if principal.DeviceID != "" {
			principalInfo["deviceId"] = principal.DeviceID
		}
		if !principal.ExpiresAt.IsZero() {
			principalInfo["expiresAt"] = principal.ExpiresAt.UTC()
		}
	}
	if cfg != nil && cfg.IsFleetAuthorityOnly() {
		features := []string{"fleet-authority-only-v1", "device-enrollment", "token-rotation", "token-revocation", "device-listing", "principal-scope-discovery-v1", "scoped-access-tokens", "durable-operations", "durable-mutation-audit", "fleet-v1", "fleet-inventory", "durable-fleet-capacity-plans", "fleet-reconciliation-v1", "fleet-runner-attempts-v1", "fleet-github-app-v1", "fleet-github-reconcile-v1", "github-actions-oidc-exchange-v1", "fleet-target-fence-v1", "fleet-resource-v1"}
		endpoints := map[string]string{
			"operationList": "/api/v1/operations", "activeOperations": "/api/v1/operations/active",
			"enrollments": "/api/v1/enrollments", "devices": "/api/v1/devices", "tokenRotate": "/api/v1/auth/rotate", "tokenRevoke": "/api/v1/auth/revoke",
			"operations": "/api/v1/operations/{id}", "mutationAudit": "/api/v1/audit/mutations", "fleetValidation": "/api/v1/fleet/validate", "fleetNodePools": "/api/v1/fleet/node-pools", "fleetPlans": "/api/v1/fleet/plans", "fleetReconciliations": "/api/v1/fleet/plans/{planID}/reconciliations", "fleetRunnerAttempts": "/api/v1/fleet/plans/{planID}/attempts", "fleetGitHub": "/api/v1/fleet/github", "fleetGitHubPullRequest": "/api/v1/fleet/plans/{planID}/github/pull-request", "fleetGitHubDispatch": "/api/v1/fleet/plans/{planID}/github/dispatch", "fleetGitHubReconcile": "/api/v1/fleet/plans/{planID}/github/reconcile", "fleetTargets": "/api/v1/fleet/targets", "fleetResources": "/api/v1/fleet/resources",
		}
		features, endpoints = withExternalFleetAdmissionCapabilities(cfg, features, endpoints)
		features, endpoints = withFleetExecutorCapabilities(features, endpoints)
		if cfg.FleetProtectedTerminalVerifierReadEnabled && cfg.FleetGitHubRepository == protectedTerminalVerifierRepository {
			features = append(features, "fleet-protected-terminal-verifier-read-v1")
			endpoints["fleetProtectedTerminalVerifierRead"] = "/api/v1/fleet/verifier/plans/{planID}/attempts/{attemptID}/terminal-receipt"
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"protocolVersion": 1, "serverVersion": Version,
			"environment": map[string]string{"id": cfg.EnvironmentID(), "profile": profile},
			"authority":   "fleet-only",
			"features":    features,
			"auth": map[string]interface{}{
				"scopes": handler.AccessTokenScopeNames(), "principal": principalInfo,
				"githubActionsExchange": "/api/v1/auth/github-actions/exchange",
				"enrollmentScopes":      []string{handler.ScopeAPIRead, handler.ScopeAPIWrite, handler.ScopePlatformOperate},
				// fleet:execute is grantable only alone and only to the
				// fleet-executor platform (plan-5-7 E1/E6).
				"enrollmentScopesByPlatform": fleetExecutorEnrollmentScopes(),
				"websocketBearerHeader":      false, "websocketQueryToken": false, "deviceEnrollment": true,
			},
			"endpoints": endpoints,
		})
		return
	}
	releaseConfigured := releasePipelineConfigured(cfg)
	features := []string{
		"durable-operations", "event-cursor-replay", "platform-preflight", "platform-upgrade",
		"platform-rollback", "platform-smoke", "host-assurance", "scoped-access-tokens",
		"openapi-3.1", "standard-problems", "event-stream-info", "event-gap-detection",
		"event-heartbeat", "event-subscriptions", "operation-cancellation", "typed-operation-receipts",
		"versioned-resources", "device-enrollment", "token-rotation", "token-revocation", "device-listing",
		"device-key-step-up", "exec-sessions", "exec-audit", "exec-session-expiry", "exec-protocol-v1", "host-metrics", "host-metrics-history", "host-runtime", "workload-connectors-v1", "apple-container-local", "app-creation", "durable-app-recovery-v1", "durable-snapshots", "standalone-migrations", "regional-deployments", "versioned-deployment-history-v1", "service-instance-placement-v2", "principal-scope-discovery-v1", "consul-traefik-ingress", "production-readiness", "durable-mutation-audit", "production-mutation-admission", "recovery-drill-receipts", "document-validation", "fleet-v1", "fleet-inventory", "durable-fleet-capacity-plans", "fleet-reconciliation-v1", "fleet-runner-attempts-v1", "fleet-github-app-v1",
	}
	if releaseConfigured {
		features = append(features, "release-provenance-v1", "release-qualifications-v2", "release-promotions-v1", "github-actions-oidc-exchange-v1", "release-app-repository-bindings-v1")
		if cfg.ReleaseAttestationTrustMode == "norn-signed-private" {
			features = append(features, "norn-signed-private-v1")
		}
	}
	endpoints := map[string]string{
		"events": "/api/v1/events", "operationList": "/api/v1/operations", "activeOperations": "/api/v1/operations/active", "operations": "/api/v1/operations/{id}", "mysqlRestoreInspection": "/api/v1/operations/{id}/mysql-restore-inspection",
		"platformPreflights": "/api/v1/platform/preflights", "platformUpgrades": "/api/v1/platform/upgrades",
		"platformRollbacks": "/api/v1/platform/rollbacks", "platformSmoke": "/api/v1/platform/smoke", "hostAssurances": "/api/v1/host/assurances",
		"openapi": "/api/v1/openapi.yaml", "eventInfo": "/api/v1/events/info", "apps": "/api/v1/apps", "appCreation": "/api/v1/apps", "appDeployment": "/api/v1/apps/{id}/deployment", "deployments": "/api/v1/deployments", "deployment": "/api/v1/deployments/{id}", "deploymentSteps": "/api/v1/deployments/{id}/steps", "serviceManifest": "/api/v1/services/manifest",
		"appSnapshots": "/api/v1/apps/{id}/snapshots", "appSnapshotRetention": "/api/v1/apps/{id}/snapshots/retention", "appSnapshotRestore": "/api/v1/apps/{id}/snapshots/{snapshot}/restore", "appMigrations": "/api/v1/apps/{id}/migrations", "appRollbacks": "/api/v1/apps/{id}/rollbacks",
		"appDatabaseHealth": "/api/v1/apps/{id}/databases/health", "databaseCatalog": "/api/v1/database/catalog", "databaseCatalogActivations": "/api/v1/database/catalog/activations", "appScaleStatus": "/api/v1/apps/{id}/scale-status", "appSagaHistory": "/api/v1/apps/{id}/sagas/{sagaId}", "appLogHistory": "/api/v1/apps/{id}/logs/history", "evidenceArchive": "/api/v1/evidence/archive",
		"releases": "/api/v1/releases", "hostStatus": "/api/v1/host/status", "hostMetrics": "/api/v1/host/metrics", "hostMetricsHistory": "/api/v1/host/metrics/history", "hostRuntime": "/api/v1/host/runtime", "productionReadiness": "/api/v1/production/readiness", "recoveryDrills": "/api/v1/production/drills", "mutationAudit": "/api/v1/audit/mutations", "enrollments": "/api/v1/enrollments",
		"devices": "/api/v1/devices", "tokenRotate": "/api/v1/auth/rotate", "tokenRevoke": "/api/v1/auth/revoke",
		"stepUpChallenges": "/api/v1/auth/step-up/challenges", "execSessions": "/api/v1/exec-sessions",
		"infraSpecValidation": "/api/v1/validate/infraspec", "fleetValidation": "/api/v1/fleet/validate", "fleetNodePools": "/api/v1/fleet/node-pools", "fleetPlans": "/api/v1/fleet/plans", "fleetReconciliations": "/api/v1/fleet/plans/{planID}/reconciliations", "fleetRunnerAttempts": "/api/v1/fleet/plans/{planID}/attempts", "fleetGitHub": "/api/v1/fleet/github", "fleetGitHubPullRequest": "/api/v1/fleet/plans/{planID}/github/pull-request", "fleetGitHubDispatch": "/api/v1/fleet/plans/{planID}/github/dispatch", "fleetGitHubReconcile": "/api/v1/fleet/plans/{planID}/github/reconcile",
	}
	if releaseConfigured {
		endpoints["githubActionsExchange"] = "/api/v1/auth/github-actions/exchange"
		endpoints["releasePreflight"] = "/api/v1/apps/{id}/releases/preflight"
		if cfg.ReleaseAttestationTrustMode == "norn-signed-private" {
			endpoints["privateReleaseAttestations"] = "/api/v1/apps/{id}/private-attestations"
		}
		endpoints["releaseDeployments"] = "/api/v1/apps/{id}/releases/deployments"
		endpoints["releaseQualifications"] = "/api/v1/apps/{id}/qualifications"
		endpoints["releasePromotions"] = "/api/v1/apps/{id}/promotions"
		endpoints["releaseRollbacks"] = "/api/v1/apps/{id}/releases/rollbacks"
	}
	features, endpoints = withExternalFleetAdmissionCapabilities(cfg, features, endpoints)
	if os.Getenv("NORN_LAUNCH_CONFIG") != "" && !cfg.IsAppCatalogReadOnly() {
		features = append(features, "guided-launch-v1")
		endpoints["launchReviews"] = "/api/v1/launch/reviews"
		endpoints["launchInbox"] = "/api/v1/launch/inbox"
		if localExecutorRoot(cfg) != "" {
			if alias := localLaunchOperator(r); alias != "" {
				principalInfo["launchOperator"] = alias
			}
			features = append(features, "launch-executor-local-v1")
			endpoints["launchDeployment"] = "/api/v1/launch/reviews/{id}/deployment"
		}
	}
	if cfg.IsAppCatalogReadOnly() {
		features = withoutCapability(features, "app-creation")
		features = append(features, "app-catalog-read-only-v1")
		delete(endpoints, "appCreation")
		delete(endpoints, "appDeployment")
	}
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"protocolVersion": 1,
		"serverVersion":   Version,
		"environment":     map[string]string{"id": cfg.EnvironmentID(), "profile": profile},
		"features":        features,
		"auth": map[string]interface{}{
			"scopes":                handler.AccessTokenScopeNames(),
			"websocketBearerHeader": true,
			"websocketQueryToken":   false,
			"deviceEnrollment":      true,
			"principal":             principalInfo,
			"stepUp": map[string]interface{}{
				"purposes": []string{"exec"}, "algorithm": "ES256", "publicKeyFormat": "P-256-X9.63",
				"challengeTTLSeconds": 120, "header": "X-Norn-Step-Up",
			},
			"tokens": map[string]interface{}{
				"deviceTTLSeconds": 2592000, "rotation": "atomic", "revocation": "registry",
			},
		},
		// #nosec G101 -- this map advertises endpoint paths; it contains no credentials.
		"endpoints": endpoints,
	})
}

func withoutCapability(features []string, capability string) []string {
	filtered := features[:0]
	for _, feature := range features {
		if feature != capability {
			filtered = append(filtered, feature)
		}
	}
	return filtered
}

func withExternalFleetAdmissionCapabilities(cfg *config.Config, features []string, endpoints map[string]string) ([]string, map[string]string) {
	if !externalFleetAdmissionCapabilityConfigured(cfg) {
		return features, endpoints
	}
	features = append(features, "external-fleet-deployment-admission-v4")
	endpoints["externalFleetAdmissionBegin"] = "/api/v1/apps/{id}/external-deployments/begin"
	endpoints["externalFleetAdmissionResume"] = "/api/v1/apps/{id}/external-deployments/resume"
	endpoints["externalFleetAdmissionAdmit"] = "/api/v1/apps/{id}/external-deployments/admit"
	endpoints["externalFleetAdmissionCleanup"] = "/api/v1/apps/{id}/external-deployments/cleanup"
	endpoints["externalFleetAdmissionContext"] = "/api/v1/apps/{id}/external-deployments/context/{admissionId}"
	endpoints["externalFleetAdmissionReconcile"] = "/api/v1/apps/{id}/external-deployments/reconcile"
	return features, endpoints
}

// releasePipelineConfigured makes the advertised release surface truthful. It
// is intentionally conservative: a server must have an explicit release lane,
// app-to-repository binding, and the lane's signing/trust material before the
// UI exposes release monitoring or governance affordances.
func releasePipelineConfigured(cfg *config.Config) bool {
	if cfg == nil || (cfg.EnvironmentID() != "staging" && cfg.EnvironmentID() != "production") || len(cfg.GitHubActionsReleaseBindings) == 0 || len(cfg.GitHubActionsAllowedWorkflowRefs) == 0 || len(cfg.GitHubActionsAllowedRefs) == 0 || len(cfg.GitHubActionsAllowedEvents) == 0 || len(cfg.GitHubActionsAllowedEnvironments) == 0 || strings.TrimSpace(cfg.GitHubActionsOIDCAudience) == "" || strings.TrimSpace(cfg.GitHubActionsDefaultBranch) == "" {
		return false
	}
	if cfg.ReleaseAdmissionMode != "keyed" && cfg.ReleaseAdmissionMode != "keyless" && cfg.ReleaseAdmissionMode != "attested" {
		return false
	}
	if cfg.EnvironmentID() == "staging" {
		return strings.TrimSpace(cfg.QualificationSigningKey) != ""
	}
	return len(cfg.TrustedQualificationSigningKeys) > 0
}

// externalFleetBootstrapSignerForPipeline is deliberately stricter than a
// lone workflow-ref environment value. The release verifier can recognize the
// first-image signer only when the entire disabled-by-default external bridge
// is server-pinned; an incomplete bridge cannot widen normal release trust.
func externalFleetBootstrapSignerForPipeline(cfg *config.Config) string {
	if !externalFleetBridgeConfigured(cfg) {
		return ""
	}
	return cfg.ExternalFleetAdmissionBootstrapSignerRef
}

func externalFleetBridgeConfigured(cfg *config.Config) bool {
	return cfg != nil && (cfg.EnvironmentID() == "staging" || cfg.EnvironmentID() == "production") && strings.TrimSpace(cfg.ExternalFleetAdmissionApp) != "" && strings.TrimSpace(cfg.ExternalFleetAdmissionNamespace) != "" && strings.TrimSpace(cfg.ExternalFleetAdmissionMigrationJobID) != "" && strings.TrimSpace(cfg.ExternalFleetAdmissionRuntimeJobID) != "" && cfg.ExternalFleetAdmissionMigrationJobID != cfg.ExternalFleetAdmissionRuntimeJobID && lowerSHA256(cfg.ExternalFleetAdmissionMigrationHCLSHA256) && lowerSHA256(cfg.ExternalFleetAdmissionRuntimeHCLSHA256) && cfg.ExternalFleetAdmissionMigrationHCLSHA256 != cfg.ExternalFleetAdmissionRuntimeHCLSHA256 && externalFleetBootstrapSignerRef(cfg.ExternalFleetAdmissionBootstrapSignerRef) && !externalFleetSignerInNormalAllowlist(cfg.ExternalFleetAdmissionBootstrapSignerRef, cfg.ReleaseAttestationWorkflowRefs)
}

func externalFleetVerifierRequested(cfg *config.Config) bool {
	return cfg != nil && (strings.TrimSpace(cfg.ExternalFleetVerifierURL) != "" || strings.TrimSpace(cfg.ExternalFleetVerifierTokenFile) != "" || strings.TrimSpace(cfg.ExternalFleetEvidenceRegistrationTokenFile) != "" || strings.TrimSpace(cfg.ExternalFleetGitHubVerifierAppID) != "" || cfg.ExternalFleetGitHubVerifierInstallationID != 0 || strings.TrimSpace(cfg.ExternalFleetGitHubVerifierPrivateKeyFile) != "" || len(cfg.ExternalFleetGitHubVerifierRepositoryIDs) != 0 || strings.TrimSpace(cfg.ExternalFleetGitHubCLIPath) != "" || strings.TrimSpace(cfg.ExternalFleetPublicBaseURL) != "" || len(cfg.ExternalFleetEvidenceAllowedCIDRs) != 0)
}

func externalFleetBridgeRequested(cfg *config.Config) bool {
	return cfg != nil && (strings.TrimSpace(cfg.ExternalFleetAdmissionApp) != "" || strings.TrimSpace(cfg.ExternalFleetAdmissionNamespace) != "" || strings.TrimSpace(cfg.ExternalFleetAdmissionMigrationJobID) != "" || strings.TrimSpace(cfg.ExternalFleetAdmissionMigrationHCLSHA256) != "" || strings.TrimSpace(cfg.ExternalFleetAdmissionRuntimeJobID) != "" || strings.TrimSpace(cfg.ExternalFleetAdmissionRuntimeHCLSHA256) != "" || strings.TrimSpace(cfg.ExternalFleetAdmissionBootstrapSignerRef) != "")
}

func externalFleetAdmissionRequested(cfg *config.Config) bool {
	return externalFleetBridgeRequested(cfg) || externalFleetVerifierRequested(cfg)
}

func externalFleetAdmissionCapabilityConfigured(cfg *config.Config) bool {
	if !externalFleetVerifierConfigured(cfg) {
		return false
	}
	return !cfg.IsFleetAuthorityOnly() || validateFleetAuthorityOnlyExternalCatalog(cfg) == nil
}

func externalFleetVerifierConfigured(cfg *config.Config) bool {
	return cfg != nil && cfg.EnvironmentID() == "staging" && externalFleetBridgeConfigured(cfg) && externalFleetVerifierRequested(cfg) && strings.TrimSpace(cfg.ExternalFleetVerifierURL) != "" && strings.TrimSpace(cfg.ExternalFleetVerifierTokenFile) != "" && strings.TrimSpace(cfg.ExternalFleetEvidenceRegistrationTokenFile) != "" && strings.TrimSpace(cfg.ExternalFleetGitHubVerifierAppID) != "" && cfg.ExternalFleetGitHubVerifierInstallationID > 0 && strings.TrimSpace(cfg.ExternalFleetGitHubVerifierPrivateKeyFile) != "" && len(cfg.ExternalFleetGitHubVerifierRepositoryIDs) > 0 && strings.TrimSpace(cfg.ExternalFleetGitHubCLIPath) != "" && strings.TrimSpace(cfg.ExternalFleetPublicBaseURL) != "" && len(cfg.ExternalFleetEvidenceAllowedCIDRs) > 0
}

func externalFleetSignerInNormalAllowlist(value string, allowed []string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

func externalFleetBootstrapSignerRef(value string) bool {
	path, _, found := strings.Cut(strings.TrimSpace(value), "@")
	return found && strings.HasSuffix(path, ".github/workflows/hello-norn-mysql-bootstrap-image.yml") && immutableGitHubWorkflowRef(value)
}

func lowerSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

// fleetAuthorityOnlyRouter is intentionally separate from the general router.
// Keeping the allowlist here makes an accidental workload, host-maintenance,
// or release route visible in review instead of relying on a denylist.
func fleetAuthorityOnlyRouter(cfg *config.Config, db *store.DB) http.Handler {
	h, err := newFleetAuthorityOnlyHandler(cfg, db)
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_authority_unavailable", "Fleet authority verifier initialization failed")
		})
	}
	return fleetAuthorityOnlyRouterWithHandler(cfg, h)
}

// fleetAuthorityOnlyRouterWithHandler keeps the constrained route allowlist
// independently testable after startup has constructed its optional verifier.
func fleetAuthorityOnlyRouterWithHandler(cfg *config.Config, h *handler.Handler) http.Handler {
	return fleetAuthorityOnlyRouterWithWatcher(cfg, h, nil)
}

// fleetAuthorityOnlyRouterWithWatcher is the allowlist plus the executor lane
// (plan-5-7 E6). watcher is the converge watcher, nil when this process runs
// none (no reconciler); the rescan route then answers 502 and the resource
// view reports no watcher verdict.
func fleetAuthorityOnlyRouterWithWatcher(cfg *config.Config, h *handler.Handler, watcher *controller.Watcher) http.Handler {
	allowedOrigins := []string{}
	for _, origin := range strings.Split(cfg.AllowedOrigins, ",") {
		if origin = strings.TrimSpace(origin); origin != "" {
			allowedOrigins = append(allowedOrigins, origin)
		}
	}
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: allowedOrigins, AllowedMethods: []string{"GET", "POST", "DELETE", "OPTIONS"},
		AllowedHeaders: []string{"Content-Type", "Authorization", "Idempotency-Key"}, AllowCredentials: true,
	}))
	r.Use(fleetAuthorityBearerAuth(cfg.APIToken, h))
	r.Use(h.MutationAuditMiddleware)
	registerPGFleetProtectedTerminalVerifierRoute(r, cfg, h, h.FleetTerminalVerifierDB())

	r.Get("/api/health", h.FleetAuthorityHealth)
	r.Get("/api/version", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"version": Version, "sourceSha": SourceSHA})
	})
	r.Get("/api/operations", h.ListOperations)
	r.Get("/api/operations/active", h.ActiveOperations)
	r.Get("/api/operations/{id}", h.GetOperation)
	r.Post("/api/access/tokens", h.CreateAccessToken)
	r.Route("/api/v1", func(r chi.Router) {
		r.Get("/capabilities", func(w http.ResponseWriter, r *http.Request) { writeControlCapabilitiesForConfig(cfg, w, r) })
		r.Post("/enrollments", h.StartDeviceEnrollment)
		r.Get("/enrollments", h.ListDeviceEnrollments)
		r.Post("/enrollments/approve", h.ApproveDeviceEnrollment)
		r.Post("/enrollments/{id}/exchange", h.ExchangeDeviceEnrollment)
		r.Get("/devices", h.ListDevices)
		r.Delete("/devices/{id}", h.RevokeDevice)
		r.Post("/auth/github-actions/exchange", h.ExchangeGitHubActionsOIDC)
		r.Post("/auth/rotate", h.RotateCurrentToken)
		r.Post("/auth/revoke", h.RevokeCurrentToken)
		r.Get("/audit/mutations", h.MutationAuditEvents)
		r.Get("/operations", h.ListOperations)
		r.Get("/operations/active", h.ActiveOperations)
		r.Get("/operations/{id}", h.GetOperation)
		r.Post("/operations/{id}/cancel", h.CancelOperation)
		r.Post("/fleet/validate", h.ValidateFleetDocument)
		r.Get("/fleet/node-pools", h.FleetInventory)
		r.Get("/fleet/plans", h.ListFleetPlans)
		r.Get("/fleet/github", h.FleetGitHubStatus)
		r.Get("/fleet/plans/{planID}/reconciliations", h.ListFleetReconciliations)
		r.Post("/fleet/plans/{planID}/reconciliations", h.RecordFleetReconciliation)
		r.Get("/fleet/plans/{planID}/attempts", h.ListFleetRunnerAttempts)
		r.Post("/fleet/plans/{planID}/attempts", h.StartFleetRunnerAttempt)
		r.Get("/fleet/plans/{planID}/attempts/{attemptID}", h.GetFleetRunnerAttempt)
		r.Get("/fleet/plans/{planID}/attempts/{attemptID}/approved-terminal", h.GetApprovedFleetTerminal)
		r.Post("/fleet/plans/{planID}/attempts/{attemptID}/validate-fence", h.ValidateFleetRunnerFenceBinding)
		r.Post("/fleet/plans/{planID}/attempts/{attemptID}/heartbeat", h.HeartbeatFleetRunnerAttempt)
		r.Post("/fleet/plans/{planID}/attempts/{attemptID}/advance", h.AdvanceFleetRunnerAttempt)
		r.Post("/fleet/plans/{planID}/attempts/{attemptID}/cancel", h.CancelFleetRunnerAttempt)
		r.Post("/fleet/plans/{planID}/github/pull-request", h.CreateFleetGitHubPullRequest)
		r.Post("/fleet/plans/{planID}/github/prepare", h.PrepareFleetGitHubApply)
		r.Post("/fleet/plans/{planID}/github/prepare/reset", h.ResetFleetGitHubPreparation)
		r.Post("/fleet/plans/{planID}/github/execute", h.ExecuteFleetGitHubApply)
		r.Post("/fleet/plans/{planID}/github/rerun", h.RerunFleetGitHubApply)
		r.Post("/fleet/plans/{planID}/github/dispatch", h.DispatchFleetGitHubApply)
		r.Post("/fleet/plans/{planID}/github/reconcile", h.ReconcileFleetGitHubReservation)
		r.Post("/fleet/node-pools/{pool}/plan", h.PlanFleetCapacity)
		fleetTargets := h.FleetTargetRoutes()
		r.Post("/fleet/targets", fleetTargets.Register)
		r.Post("/fleet/targets/abandon-plan", fleetTargets.AbandonPlan)
		r.Get("/fleet/targets/{targetID}", fleetTargets.Get)
		r.Get("/fleet/targets/{targetID}/fence", fleetTargets.Fence)
		r.Post("/fleet/targets/{targetID}/fence/release", fleetTargets.Release)
		fleetResources := h.FleetResourceRoutes()
		var rescanner handler.ConvergeRescanner = fleetUnavailableRescanner{}
		var decisions handler.ConvergeDecisionSource
		if watcher != nil {
			rescanner, decisions = watcher, watcher
		}
		// Without the facts reader desired.converge, approve_converge,
		// resumeApproved and the converge blockers are all absent.
		fleetResources.SetConvergeFacts(h.ConvergeFactsReader(decisions))
		r.Get("/fleet/resources", fleetResources.List)
		r.Post("/fleet/resources/{name}", fleetResources.Create)
		r.Get("/fleet/resources/{name}", fleetResources.Get)
		r.Post("/fleet/resources/{name}/desired", fleetResources.SetDesired)
		r.Get("/fleet/resources/{name}/observations", fleetResources.ListObservations)
		r.Post("/fleet/resources/{name}/observations", fleetResources.AppendObservation)
		// Executor lane (plan-5-7 E6): authority-only and etcd runtime only,
		// never on the general router. The scope matcher (bearerAuth) admits
		// the executor principal to exactly executor.ExecutorRoutes.
		r.Post("/fleet/resources/{name}/execution-mode", fleetResources.SetExecutionMode)
		fleetConverge := h.FleetConvergeRoutes(rescanner)
		r.Post("/fleet/resources/{name}/converge", fleetConverge.Rescan)
		r.Post("/fleet/plans/{planID}/converge/approve", fleetConverge.Approve)
		fleetExecutorOps := h.FleetExecutorOpsRoutes()
		r.Post("/fleet/plans/{planID}/credential-grants", fleetExecutorOps.Grant)
		r.Post("/fleet/plans/{planID}/preflight-completions", fleetExecutorOps.PreflightComplete)
		r.Post("/fleet/plans/{planID}/converge-refusals", fleetExecutorOps.Refuse)
		r.Post("/fleet/plans/{planID}/provider-evidence", fleetExecutorOps.ProviderEvidence)
		r.Post("/fleet/executor/stop-attestations", fleetExecutorOps.StopAttestation)
		if externalFleetAdmissionCapabilityConfigured(cfg) {
			r.With(handler.ValidateAppID).Post("/apps/{id}/external-deployments/begin", h.BeginExternalFleetDeploymentAdmission)
			r.With(handler.ValidateAppID).Post("/apps/{id}/external-deployments/resume", h.ResumeExternalFleetDeploymentAdmission)
			r.With(handler.ValidateAppID).Post("/apps/{id}/external-deployments/admit", h.AdmitExternalFleetDeploymentV4)
			r.With(handler.ValidateAppID).Post("/apps/{id}/external-deployments/cleanup", h.CompleteExternalFleetDeploymentCleanup)
			r.With(handler.ValidateAppID).Post("/apps/{id}/external-deployments/reconcile", h.ReconcileExternalFleetDeploymentAdmission)
			r.With(handler.ValidateAppID).Get("/apps/{id}/external-deployments/context/{admissionId}", h.GetExternalFleetDeploymentAdmissionContext)
		}
	})
	// The static management shell contains no credentials. API access remains
	// independently authenticated; enabling the UI never enables runtime workers.
	if cfg.UIDir != "" {
		fileServer(r, cfg.UIDir)
	}
	return r
}

// wireFleetAuthorityExecutorLane wires the executor lane's non-route parts on
// the PG authority (plan-5-7 E6) and returns the converge watcher, which is
// nil unless reconciler is (the watcher runs only where the reconciler runs).
// The recorder's Admissible is false for an abandoned plan (so a rescan after
// a mode round-trip records a fresh plan) and true for a refused one (so a
// rescan never records the same commit again). It is also false for a plan
// that has no runner attempt or dispatch row and whose fence revalidation
// window (M4) has closed with the plan still older than the window's end:
// admission would refuse it forever, so the next Rescan supersedes it with a
// fresh plan (a poll's exists decision settles the resource and does not).
func wireFleetAuthorityExecutorLane(cfg *config.Config, h *handler.Handler, db *store.DB, reconciler *controller.Reconciler, github controller.CommitSource) *controller.Watcher {
	h.SetFleetExecutorStartVerifier(newFleetStartVerifier(cfg.FleetGitHubRepository, github))
	recorder := h.ConvergePlanRecorder()
	recorder.Admissible = func(ctx context.Context, planID string) (bool, error) {
		abandoned, err := db.IsFleetPlanAbandonedForPlan(ctx, planID)
		if err != nil || abandoned {
			return false, err
		}
		stale, err := db.IsFleetPlanRevalidationStale(ctx, planID, time.Now().UTC())
		if err != nil {
			// Fail toward admissible: a read error must not supersede a plan.
			log.Printf("fleet converge: revalidation staleness of plan %s: %v", planID, err)
			return true, nil
		}
		return !stale, nil
	}
	return newFleetConvergeWatcher(reconciler, cfg, github, db, recorder, db)
}

func newFleetAuthorityOnlyHandler(cfg *config.Config, db *store.DB) (*handler.Handler, error) {
	pipe := &pipeline.Pipeline{DB: db}
	h := handler.New(db, nil, nil, nil, cfg, pipe, nil, nil, nil, nil, nil)
	if err := h.OperationStoreError(); err != nil {
		return nil, fmt.Errorf("Fleet authority operation acceptance: %w", err)
	}
	pipe.SetOperationStore(h.OperationStore())
	if !externalFleetAdmissionRequested(cfg) {
		return h, nil
	}
	if !externalFleetVerifierConfigured(cfg) {
		return nil, fmt.Errorf("external Fleet verifier configuration is incomplete")
	}
	if err := validateFleetAuthorityOnlyExternalCatalog(cfg); err != nil {
		return nil, err
	}
	verifier, err := handler.ExternalFleetDeploymentVerifierFromConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("external Fleet deployment verifier: %w", err)
	}
	h.ConfigureExternalFleetDeploymentVerifier(verifier)
	return h, nil
}

func serveFleetAuthorityOnly(cfg *config.Config, db *store.DB) {
	h, err := newFleetAuthorityOnlyHandler(cfg, db)
	if err != nil {
		log.Fatalf("Fleet authority-only startup: %v", err)
	}
	var reconciler *controller.Reconciler
	reconcilerEnabled, err := fleetReconcilerEnabled(os.Getenv)
	if err != nil {
		log.Fatalf("Fleet authority-only startup: %v", err)
	}
	if reconcilerEnabled {
		reconciler = newFleetReconciler(db, func(err error) bool { return errors.Is(err, store.ErrFleetResourceNotFound) })
		// Resource reads report this reconciler's liveness (WP13).
		h.SetFleetControllerLiveness(reconciler)
	}
	// The converge watcher and the start-time protected-branch re-check use
	// their own E3 client. The watcher runs only where the reconciler runs.
	// Without a (valid) GitHub App the watcher does not run and every fresh
	// executor start is refused as unverified (fail closed).
	var github controller.CommitSource
	if githubConfig := fleetGitHubConfig(cfg); githubapp.Configured(githubConfig) {
		if client, githubErr := githubapp.New(githubConfig, nil); githubErr != nil {
			log.Printf("WARNING: Fleet authority-only: Fleet GitHub App unavailable, converge watcher disabled and executor starts refused: %v", githubErr)
		} else {
			github = client
		}
	}
	watcher := wireFleetAuthorityExecutorLane(cfg, h, db, reconciler, github)
	var routes http.Handler = fleetAuthorityOnlyRouterWithWatcher(cfg, h, watcher)
	stopReconciler := func() {}
	if reconciler != nil {
		routes = fleetReconcilerNotify(reconciler)(routes)
		stopReconciler = startFleetReconciler(context.Background(), reconciler)
		log.Print("Fleet resource reconciler enabled (observe-only; writes Fleet status only)")
	}
	stopWatcher := func() {}
	if watcher != nil {
		stopWatcher = startFleetConvergeWatcher(context.Background(), watcher)
		log.Print("Fleet converge watcher enabled (records converge plans for controller-mode resources)")
	}
	srv := &http.Server{
		Addr: cfg.BindAddr + ":" + cfg.Port, Handler: otelhttp.NewHandler(routes, "norn.fleet-authority"),
		ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 1 << 20,
	}
	go func() {
		log.Printf("norn Fleet authority %s listening on %s:%s", Version, cfg.BindAddr, cfg.Port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server: %v", err)
		}
	}()
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	stopWatcher()
	stopReconciler()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	_ = srv.Shutdown(shutdownCtx)
}

func clientIPFromRequest(r *http.Request) string {
	directIP := directClientIP(r)
	if directIP != nil && directIP.IsLoopback() {
		if cfIP := net.ParseIP(strings.TrimSpace(r.Header.Get("CF-Connecting-IP"))); cfIP != nil {
			return cfIP.String()
		}
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			parts := strings.Split(forwarded, ",")
			if forwardedIP := net.ParseIP(strings.TrimSpace(parts[0])); forwardedIP != nil {
				return forwardedIP.String()
			}
		}
	}
	if directIP != nil {
		return directIP.String()
	}
	return r.RemoteAddr
}

func directClientIP(r *http.Request) net.IP {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return net.ParseIP(strings.TrimSpace(host))
}

func hasForwardedClient(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("CF-Connecting-IP")) != "" || strings.TrimSpace(r.Header.Get("X-Forwarded-For")) != ""
}

func fileServer(r chi.Router, dir string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		log.Printf("UI file server unavailable: %v", err)
		return
	}
	rootFS := root.FS()
	fileHandler := http.FileServerFS(rootFS)
	r.Get("/*", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/ws" {
			http.NotFound(w, r)
			return
		}
		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "."
		}
		if _, err := fs.Stat(rootFS, name); errors.Is(err, fs.ErrNotExist) {
			http.ServeFileFS(w, r, rootFS, "index.html")
			return
		}
		fileHandler.ServeHTTP(w, r)
	})
}
