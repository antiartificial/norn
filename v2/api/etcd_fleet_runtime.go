package main

// The normal etcd router is deliberately narrow. Fleet capacity plans are
// signed intent receipts and do not contact a provider, so they are the first
// normal control aggregate that can run wholly on the v3 etcd store.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"norn/v2/api/config"
	"norn/v2/api/consul"
	"norn/v2/api/database"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/controller"
	"norn/v2/api/fleet/savedplaneffect"
	"norn/v2/api/githubapp"
	"norn/v2/api/handler"
	"norn/v2/api/model"
	"norn/v2/api/nomad"
	"norn/v2/api/observe"
	"norn/v2/api/pipeline"
	"norn/v2/api/startup"
	"norn/v2/api/store"
	"norn/v2/api/worker"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

const (
	etcdCanaryWorkerEnv        = "NORN_ETCD_CANARY_WORKER"
	etcdCanaryHTTPPreviewEnv   = "NORN_ETCD_CANARY_HTTP_PREVIEW"
	etcdWorkloadReleaseHTTPEnv = "NORN_ETCD_WORKLOAD_RELEASE_HTTP"
)

func runEtcdFleetRuntime(cfg *config.Config, backend startup.ControlBackendConfig) error {
	return runEtcdFleetMode(cfg, backend, nil, nil)
}
func runEtcdFleetMode(cfg *config.Config, backend startup.ControlBackendConfig, start *localStartInput, reserve *localReserveInput) error {
	if start != nil && reserve != nil {
		return errLocalReserve
	}
	if (start != nil || reserve != nil) && (cfg == nil || !cfg.FleetContainedReviewVerifierEnabled || !strings.HasPrefix(backend.EtcdPrefix, containedInstallPrefix) || backend.EtcdCAFile == "") {
		return errPrivateStart
	}
	if cfg == nil || backend.Backend != startup.BackendEtcd || backend.SourceValidation {
		return fmt.Errorf("normal etcd Fleet runtime is not configured")
	}
	if !cfg.RequireExplicitAuth || len(cfg.APIToken) < 32 || len(cfg.AuditSigningKey) < 32 || strings.TrimSpace(cfg.ControlAuthority) == "" {
		return fmt.Errorf("etcd Fleet runtime requires explicit auth, a 32-byte API token and audit key, and control authority")
	}
	if !cfg.FleetContainedReviewVerifierEnabled && !strings.HasPrefix(backend.EtcdPrefix, containedInstallPrefix) {
		otelCtx, otelCancel := context.WithTimeout(context.Background(), 5*time.Second)
		shutdownOTEL, otelErr := observe.Setup(otelCtx, observe.ConfigFromEnv("norn-api"))
		otelCancel()
		if otelErr != nil {
			log.Printf("WARNING: otel setup: %v", otelErr)
		}
		observe.ConfigureLogging("norn-api")
		defer func() {
			if shutdownOTEL != nil {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = shutdownOTEL(shutdownCtx)
			}
		}()
	}
	signer, err := store.NewHMACAcceptanceSigner(cfg.AuditSigningKey, cfg.AuditPreviousSigningKeys...)
	if err != nil {
		return fmt.Errorf("acceptance signer: %w", err)
	}
	client, err := newEtcdClient(backend)
	if err != nil {
		return fmt.Errorf("etcd client: %w", err)
	}
	defer client.Close()
	healthPrefix := backend.EtcdPrefix
	// Isolated runtime identities have no root namespace listing permission.
	if strings.HasPrefix(healthPrefix, containedInstallPrefix) {
		healthPrefix += "/qualification"
	}
	if err := checkEtcdSourceHealth(context.Background(), client, healthPrefix); err != nil {
		return fmt.Errorf("etcd availability: %w", err)
	}
	if err := requireInitialEtcdBootstrap(context.Background(), client, backend.EtcdPrefix, cfg.APIToken); err != nil {
		return fmt.Errorf("etcd bootstrap: %w", err)
	}
	operations, err := etcdstore.NewV3OperationStoreWithPolicy(client, backend.EtcdPrefix, cfg.ControlAuthority, signer, store.AcceptancePolicy{ReplayTTL: cfg.OperationReplayTTL})
	if err != nil {
		return err
	}
	// A qualification namespace must never fall back to the general router
	// or construct provider clients and background workers.
	if strings.HasPrefix(backend.EtcdPrefix, containedInstallPrefix) || cfg.FleetContainedReviewVerifierEnabled {
		observerPin, revision := verifyLocalMode(cfg, backend, client, reserve != nil)
		if revision <= 0 {
			return errors.New("isolated review installation could not be verified")
		}
		ids, err := installedRoleIDs(client, backend.EtcdPrefix)
		if err != nil {
			return err
		}
		guard := installedRegistryGuard(client, backend.EtcdPrefix, revision, observerPin != "", ids)
		if !guard(context.Background()) {
			return errors.New("isolated registry changed during startup")
		}
		fenced := containedKV{KV: client, Lease: client, installed: installationComparisons(backend.EtcdPrefix, revision, observerPin != "", ids)}
		if reserve != nil {
			fenced.installed = append(fenced.installed, reservePinComparison(backend.EtcdPrefix, revision))
		}
		isolated, err := etcdstore.NewV3OperationStoreWithPolicy(fenced, backend.EtcdPrefix, cfg.ControlAuthority, signer, store.AcceptancePolicy{ReplayTTL: cfg.OperationReplayTTL})
		if err != nil {
			return err
		}
		if reserve != nil {
			if observerPin == "" || len(ids) != 5 || !validReaderSet(ids) {
				return errLocalReserve
			}
			return runInstalledReservation(isolated.WithContainedReviewPin(cfg.FleetContainedReviewPublicKey), guard, *reserve)
		}
		if start != nil {
			if observerPin == "" || len(ids) != 5 || !validReaderSet(ids) {
				return errPrivateStart
			}
			return runInstalledStart(isolated.WithContainedReviewPin(cfg.FleetContainedReviewPublicKey), guard, *start)
		}
		return serveLocalReview(cfg, observerPin, ids, guard, etcdstore.NewAuthStore(client, backend.EtcdPrefix), isolated.WithContainedReviewPin(cfg.FleetContainedReviewPublicKey))
	}
	catalogWorker := worker.NewOperationWorkerForKinds(operations, &pipeline.EtcdCatalogExecutor{Catalog: operations}, []string{pipeline.CatalogActivationKind})
	if err := preflightConfiguredPrivateInvocationKeys(context.Background(), cfg, operations); err != nil {
		return fmt.Errorf("private invocation startup preflight: %w", err)
	}
	identities := etcdstore.NewAuthStore(client, backend.EtcdPrefix)
	var metricsToken string
	if tokenPath := strings.TrimSpace(os.Getenv("NORN_METRICS_TOKEN_FILE")); tokenPath != "" {
		metricsToken, err = handler.ReadMetricsToken(tokenPath)
		if err != nil {
			return fmt.Errorf("load Norn metrics credential: %w", err)
		}
	}
	githubConfig := fleetGitHubConfig(cfg)
	var fleetGitHub *githubapp.Client
	if githubapp.Configured(githubConfig) {
		fleetGitHub, err = githubapp.New(githubConfig, nil)
		if err != nil {
			return fmt.Errorf("configure Fleet GitHub App: %w", err)
		}
	}
	workerCtx, stopWorker := context.WithCancel(context.Background())
	var workerWG sync.WaitGroup
	var deploy *etcdFleetDeployRuntime
	defer func() {
		stopWorker()
		workerWG.Wait()
		if deploy != nil {
			_ = deploy.secrets.Close()
		}
	}()
	workerEnabled, canaryHTTPEnabled, err := etcdCanaryPreviewFlags(os.Getenv)
	if err != nil {
		return err
	}
	var canary *etcdCanaryRuntime
	if workerEnabled {
		canary, err = newEtcdCanaryRuntime(cfg, operations)
		if err != nil {
			return fmt.Errorf("configure etcd canary worker: %w", err)
		}
	}
	scaleWorkerEnabled := strings.EqualFold(strings.TrimSpace(os.Getenv(etcdScaleWorkerEnv)), "true")
	scaleHTTPEnabled := strings.EqualFold(strings.TrimSpace(os.Getenv(etcdScaleHTTPEnv)), "true")
	if scaleHTTPEnabled && !scaleWorkerEnabled {
		return fmt.Errorf("%s requires %s=true", etcdScaleHTTPEnv, etcdScaleWorkerEnv)
	}
	var scale *etcdScaleRuntime
	if scaleWorkerEnabled {
		scale, err = newEtcdScaleRuntime(cfg, operations)
		if err != nil {
			return fmt.Errorf("configure etcd scale worker: %w", err)
		}
	}
	deployConfig := strings.TrimSpace(os.Getenv(etcdFleetDeployWorkerConfigEnv))
	if deployConfig != "" {
		deploy, err = newEtcdFleetDeployRuntime(workerCtx, cfg, operations, deployConfig)
		if err != nil {
			return fmt.Errorf("configure etcd Fleet deploy worker: %w", err)
		}
	}
	releaseHTTPEnabled := strings.EqualFold(strings.TrimSpace(os.Getenv(etcdFleetReleaseHTTPEnv)), "true")
	qualificationHTTPEnabled := strings.EqualFold(strings.TrimSpace(os.Getenv(etcdFleetQualificationHTTPEnv)), "true")
	workloadReleaseHTTPEnabled := strings.EqualFold(strings.TrimSpace(os.Getenv(etcdWorkloadReleaseHTTPEnv)), "true")
	var releaseVerifier *pipeline.Pipeline
	if releaseHTTPEnabled {
		if deployConfig == "" {
			return fmt.Errorf("%s requires %s", etcdFleetReleaseHTTPEnv, etcdFleetDeployWorkerConfigEnv)
		}
		releaseVerifier, err = newEtcdFleetReleaseVerifier(cfg)
		if err != nil {
			return fmt.Errorf("configure etcd Fleet release admission: %w", err)
		}
	}
	if qualificationHTTPEnabled {
		if !releaseHTTPEnabled || deployConfig == "" {
			return fmt.Errorf("%s requires %s=true and %s", etcdFleetQualificationHTTPEnv, etcdFleetReleaseHTTPEnv, etcdFleetDeployWorkerConfigEnv)
		}
		if err := handler.ValidateReleaseQualificationSigningKey(cfg.QualificationSigningKey); err != nil {
			return fmt.Errorf("configure V3 staging qualification issuer: %w", err)
		}
	}
	var workloadQualificationKeys []string
	if workloadReleaseHTTPEnabled {
		if cfg.EnvironmentID() != "staging" || !qualificationHTTPEnabled || deploy == nil || deploy.workloadKeys == nil || deploy.lineage == nil {
			return fmt.Errorf("%s requires staging, %s=true, private workload keys, and the configured Fleet deploy runtime", etcdWorkloadReleaseHTTPEnv, etcdFleetQualificationHTTPEnv)
		}
		workloadQualificationKeys, err = handler.ReleaseQualificationVerificationKeys(cfg.TrustedQualificationSigningKeys, cfg.QualificationSigningKey)
		if err != nil {
			return fmt.Errorf("configure workload release qualification trust: %w", err)
		}
	}
	var operatorWorkloads *etcdOperatorWorkloadRuntime
	if strings.TrimSpace(cfg.NomadAddr) != "" && !strings.EqualFold(strings.TrimSpace(os.Getenv("NORN_ETCD_OPERATOR_WORKLOADS")), "false") {
		operatorWorkloads, err = newEtcdOperatorWorkloadRuntime(cfg, operations, identities)
		if err != nil {
			return fmt.Errorf("configure etcd operator workload runtime: %w", err)
		}
	}
	router := chi.NewRouter()
	router.Use(middleware.RequestID, middleware.Recoverer)
	var reconciler *controller.Reconciler
	reconcilerEnabled, err := fleetReconcilerEnabled(os.Getenv)
	if err != nil {
		return err
	}
	if reconcilerEnabled {
		reconciler = newFleetReconciler(operations, func(err error) bool { return errors.Is(err, etcdstore.ErrFleetResourceNotFound) })
		router.Use(fleetReconcilerNotify(reconciler))
	}
	executorLaneEnabled := cfg.FleetEtcdExecutorEnabled
	if executorLaneEnabled && fleetGitHub == nil {
		return fmt.Errorf("NORN_FLEET_ETCD_EXECUTOR_ENABLED requires a configured Fleet GitHub App")
	}
	if executorLaneEnabled && reconciler == nil {
		return fmt.Errorf("NORN_FLEET_ETCD_EXECUTOR_ENABLED requires %s=true", fleetReconcilerEnv)
	}
	if cfg.FleetSavedPlanEffectEnabled {
		if !executorLaneEnabled {
			return fmt.Errorf("NORN_FLEET_SAVED_PLAN_EFFECT_ENABLED requires NORN_FLEET_ETCD_EXECUTOR_ENABLED=true")
		}
		projectionSigner, signerErr := savedplaneffect.LoadProjectionSigner(cfg.FleetSavedPlanProjectionPrivateKeyFile, cfg.FleetSavedPlanProjectionPublicKeySHA256, cfg.FleetSavedPlanProjectionSignerUID)
		if signerErr != nil {
			return fmt.Errorf("configure service-owned pinned saved-plan projection signer: %w", signerErr)
		}
		if signerErr = operations.SetSavedPlanEffectProjectionSigner(projectionSigner); signerErr != nil {
			return fmt.Errorf("configure saved-plan projection signer: %w", signerErr)
		}
	}
	router.Get("/api/health", sourceValidationHealthHandler(client, backend.EtcdPrefix))
	router.Get("/api/version", func(w http.ResponseWriter, r *http.Request) {
		writeEtcdSourceJSON(w, http.StatusOK, map[string]string{"version": Version})
	})
	router.Get("/api/v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
		writeEtcdSourceJSON(w, http.StatusOK, etcdFleetCapabilities(cfg, canaryHTTPEnabled, fleetGitHub != nil, releaseHTTPEnabled, scaleHTTPEnabled, workloadReleaseHTTPEnabled, operatorWorkloads != nil))
	})
	// Fleet runners carry fleet:operate only for their own attempts and
	// reconciliation checkpoints. Inventory and general operation reads still
	// require api:read.
	read := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead)
	if metricsToken != "" {
		var metricsNomad *nomad.Client
		if cfg.NomadAddr != "" {
			metricsNomad, err = nomad.NewClient(cfg.NomadAddr)
			if err != nil {
				log.Printf("WARNING: metrics Nomad client unavailable: %v", err)
				metricsNomad = nil
			}
		}
		var metricsConsul *consul.Client
		if cfg.ConsulAddr != "" {
			metricsConsul, err = consul.NewClient(cfg.ConsulAddr)
			if err != nil {
				log.Printf("WARNING: metrics Consul client unavailable: %v", err)
				metricsConsul = nil
			}
		}
		metricsHandler := handler.NewMetricsHandler(cfg, metricsNomad, metricsConsul)
		router.Get("/metrics", func(w http.ResponseWriter, r *http.Request) {
			handler.MetricsTokenAuth(metricsToken, metricsHandler).ServeHTTP(w, r)
		})
	}
	plan := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIWrite)
	platformOperate := etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)
	catalogActivate := etcdManagedTokenAuth(cfg, identities, handler.ScopeCatalogActivate)
	router.With(read).Get("/api/v1/fleet/node-pools", etcdFleetInventory(cfg))
	router.With(read).Get("/api/v1/apps/{id}/fleet-target", etcdFleetAppTargetRead(cfg, operations))
	router.With(read).Get("/api/v1/apps/{id}/workload-release-policy", etcdFleetWorkloadReleasePolicyRead(cfg, operations))
	router.With(platformOperate).Put("/api/v1/apps/{id}/workload-release-policy", etcdFleetWorkloadReleasePolicyConfigure(cfg, operations))
	if releaseHTTPEnabled {
		releaseStage := etcdManagedTokenAuth(cfg, identities, handler.ScopeReleaseStage)
		router.With(releaseStage).Post("/api/v1/apps/{id}/releases/deployments", etcdFleetReleaseDeployment(cfg, operations, releaseVerifier))
	}
	if qualificationHTTPEnabled {
		qualificationAuth := etcdManagedTokenAuth(cfg, identities, handler.ScopeReleaseQualify, handler.ScopeAPIWrite)
		router.With(qualificationAuth).Post("/api/v1/apps/{id}/qualifications", etcdFleetReleaseQualification(cfg, operations, identities))
	}
	if workloadReleaseHTTPEnabled {
		releaseStage := etcdManagedTokenAuth(cfg, identities, handler.ScopeReleaseStage)
		router.With(releaseStage).Post("/api/v1/apps/{id}/workload-releases", etcdWorkloadReleaseAdmission(cfg, operations, identities,
			deploy.workloadKeys, deploy.lineage, workloadQualificationKeys))
	}
	router.With(platformOperate).Put("/api/v1/apps/{id}/fleet-target", etcdFleetAppTargetConfigure(cfg, operations))
	router.With(read).Get("/api/v1/database/catalog", etcdFleetDatabaseCatalog(operations))
	router.With(catalogActivate).Post("/api/v1/database/catalog/activations", etcdFleetCatalogActivation(operations))
	router.With(read).Get("/api/v1/fleet/plans", etcdFleetPlans(operations))
	router.With(plan).Post("/api/v1/fleet/node-pools/{pool}/plan", etcdFleetPlan(cfg, operations))
	if canaryHTTPEnabled {
		router.With(plan).Post("/api/v1/apps/{id}/promote", etcdCanaryPromote(cfg, operations, identities, canary))
	}
	if scaleHTTPEnabled {
		router.With(plan).Post("/api/v1/apps/{id}/scale", etcdScaleApp(cfg, operations, identities, scale))
		router.With(read).Get("/api/v1/apps/{id}/scale-status", etcdScaleStatus(cfg, operations, scale))
	}
	if operatorWorkloads != nil {
		registerEtcdOperatorWorkloadRoutesWithScale(router, operatorWorkloads, read, plan, !scaleHTTPEnabled)
	}
	operationRead := read
	if releaseHTTPEnabled {
		operationRead = etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead, handler.ScopeReleaseStage)
	}
	var commits controller.CommitSource
	if fleetGitHub != nil {
		commits = fleetGitHub
	}
	watcher := registerEtcdFleetControllerRoutes(router, cfg, identities, operations, fleetGitHub, commits, reconciler, executorLaneEnabled)
	registerEtcdPlatformReleaseIntentRoutes(router, cfg, identities, operations)
	registerEtcdPlatformGenesisImportRoutes(router, cfg, identities, operations)
	registerEtcdPlatformReleaseRecoveryRoutes(router, cfg, identities, operations)
	registerEtcdFleetDeploymentRecoveryRoutes(router, cfg, identities, operations)
	offlineOwnerKey, offlineReservationVerifier, err := newOfflineReservationRuntime(cfg)
	if err != nil {
		return fmt.Errorf("configure offline Fleet reservation: %w", err)
	}
	offlineEffectSource, err := newOfflineEffectEvidenceSourceV2(cfg, operations)
	if err != nil {
		return fmt.Errorf("configure offline Fleet effect v2 evidence: %w", err)
	}
	registerEtcdFleetOfflineRoutes(router, cfg, identities, operations, offlineOwnerKey, offlineReservationVerifier, offlineEffectSource)
	registerEtcdFleetAppDeleteCoPermitRoute(router, cfg, identities, operations, executorLaneEnabled)
	registerEtcdFleetSavedPlanEffectRoutes(router, cfg, identities, operations, executorLaneEnabled)
	registerEtcdExternalRemovalVerifierRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalExecutionRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalTerminalRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalInspectorRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalMarkerRoutes(router, cfg, identities, operations)
	registerEtcdExternalRemovalInterruptionInspectorRoutes(router, cfg, identities, operations)
	registerEtcdLifecycleInterruptionInspectorRoutes(router, cfg, identities, operations)
	registerEtcdFleetCreateRoutes(router, cfg, identities, operations, executorLaneEnabled)
	router.With(operationRead).Get("/api/v1/operations/{id}", etcdFleetOperation(operations, canaryHTTPEnabled, cfgIfFleetRelease(releaseHTTPEnabled, cfg)))
	if fleetGitHub != nil {
		router.With(plan).Post("/api/v1/fleet/plans/{planID}/github/dispatch", etcdFleetGitHubDispatch(cfg, operations, fleetGitHub))
		router.With(plan).Post("/api/v1/fleet/plans/{planID}/github/pull-request", etcdFleetGitHubPullRequest(cfg, operations, fleetGitHub))
	}
	registerEtcdFleetCredentialRoutes(router, cfg, identities, executorLaneEnabled)
	registerEtcdFleetExecutorEnrollmentRoutes(router, cfg, identities, executorLaneEnabled)
	registerEtcdPlatformOperatorEnrollmentRoutes(router, cfg, identities)
	router.NotFound(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/ws" {
			handler.WriteControlProblem(w, r, http.StatusNotImplemented, "backend_route_unsupported", "route is not implemented by the etcd normal Fleet capability set")
			return
		}
		http.NotFound(w, r)
	})
	srv := &http.Server{Addr: cfg.BindAddr + ":" + cfg.Port, Handler: otelhttp.NewHandler(router, "norn.api"), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 1 << 20}
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("etcd Fleet runtime listen: %w", err)
	}
	defer listener.Close()
	var pairingListener net.Listener
	var pairingServer *http.Server
	if cfg.PairingLoopbackListener {
		bind := net.ParseIP(strings.TrimSpace(cfg.BindAddr))
		if bind == nil || !bind.IsPrivate() {
			return fmt.Errorf("pairing loopback listener requires a distinct private NORN_BIND_ADDR")
		}
		pairingListener, err = net.Listen("tcp4", net.JoinHostPort("127.0.0.1", cfg.Port))
		if err != nil {
			return fmt.Errorf("etcd Fleet pairing loopback listen: %w", err)
		}
		defer pairingListener.Close()
		pairingServer = &http.Server{Handler: otelhttp.NewHandler(pairingOnlyHandler(router), "norn.pairing"), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 1 << 20}
	}
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)
	// Complete selected runtime and listener preflights before any worker can
	// claim queued work. Invalid release policy or a failed bind must not leave
	// a short window for a deployment effect.
	runWorker := func(value *worker.OperationWorker) {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			value.Run(workerCtx)
		}()
	}
	runWorker(catalogWorker)
	if canary != nil {
		runWorker(canary.worker)
		log.Printf("etcd canary operation worker enabled; HTTP preview=%t", canaryHTTPEnabled)
	}
	if scale != nil {
		runWorker(scale.worker)
		log.Printf("etcd app.scale operation worker enabled; HTTP=%t", scaleHTTPEnabled)
	}
	if deploy != nil {
		runWorker(deploy.worker)
		log.Print("etcd Fleet app.deploy worker enabled for signed claimed operations")
	}
	if operatorWorkloads != nil && operatorWorkloads.worker != nil {
		runWorker(operatorWorkloads.worker)
		log.Print("etcd operator workload worker enabled (deploy, rollback, restart, migrate)")
	}
	if reconciler != nil {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			reconciler.Run(workerCtx)
		}()
		log.Print("etcd Fleet resource reconciler enabled (observe-only; writes Fleet status only)")
	}
	if watcher != nil {
		workerWG.Add(1)
		go func() {
			defer workerWG.Done()
			watcher.Run(workerCtx)
		}()
		log.Print("etcd Fleet converge watcher enabled (records converge plans for controller-mode resources)")
	}
	errCh := make(chan error, 2)
	if pairingServer != nil {
		go func() {
			log.Printf("norn etcd Fleet pairing listener on 127.0.0.1:%s", cfg.Port)
			if e := pairingServer.Serve(pairingListener); e != nil && e != http.ErrServerClosed {
				errCh <- e
			}
		}()
	}
	go func() {
		log.Printf("norn %s etcd Fleet runtime listening on %s", Version, srv.Addr)
		if e := srv.Serve(listener); e != nil && e != http.ErrServerClosed {
			errCh <- e
		}
	}()
	select {
	case e := <-errCh:
		stopWorker()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if pairingServer != nil {
			_ = pairingServer.Shutdown(ctx)
		}
		_ = srv.Shutdown(ctx)
		return e
	case <-quit:
		stopWorker()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if pairingServer != nil {
			_ = pairingServer.Shutdown(ctx)
		}
		return srv.Shutdown(ctx)
	}
}

func etcdCanaryPreviewFlags(getenv func(string) string) (workerEnabled, httpEnabled bool, err error) {
	workerEnabled = strings.EqualFold(strings.TrimSpace(getenv(etcdCanaryWorkerEnv)), "true")
	httpEnabled = strings.EqualFold(strings.TrimSpace(getenv(etcdCanaryHTTPPreviewEnv)), "true")
	if httpEnabled && !workerEnabled {
		return false, false, fmt.Errorf("%s requires %s=true", etcdCanaryHTTPPreviewEnv, etcdCanaryWorkerEnv)
	}
	return workerEnabled, httpEnabled, nil
}

func etcdFleetCapabilities(cfg *config.Config, canaryHTTPEnabled bool, githubEnabled ...bool) map[string]interface{} {
	features := []string{"fleet-lifecycle-directory-v1", "fleet-lifecycle-request-v1", "fleet-lifecycle-read-v1", "etcd-normal-router-v1", "fleet-authority-only-v1", "fleet-v1", "managed-token-revocation", "managed-token-lifecycle", "fleet-github-oidc-exchange", "signed-operation-acceptance", "fleet-inventory", "fleet-app-target-configuration", "durable-fleet-capacity-plans", "database-catalog-inspection", "postgresql-catalog-activation", "fleet-target-fence-v1", "fleet-resource-v1", "fleet-offline-attempt-admission-v1", "fleet-offline-effect-grant-inert-v1", "fleet-offline-device-enrollment-v1"}
	endpoints := map[string]string{"fleetLifecycleDirectory": "/api/v1/fleet/lifecycle/operations", "fleetLifecycleRequest": "/api/v1/fleet/lifecycle/requests", "fleetLifecycleOperation": "/api/v1/fleet/lifecycle/operations/{operationID}", "fleetNodePools": "/api/v1/fleet/node-pools", "fleetAppTarget": "/api/v1/apps/{id}/fleet-target", "fleetPlans": "/api/v1/fleet/plans", "fleetPlan": "/api/v1/fleet/node-pools/{pool}/plan", "operation": "/api/v1/operations/{id}", "databaseCatalog": "/api/v1/database/catalog", "databaseCatalogActivations": "/api/v1/database/catalog/activations", "tokenRotate": "/api/v1/auth/rotate", "tokenRevoke": "/api/v1/auth/revoke", "fleetOIDCExchange": "/api/v1/auth/github-actions/exchange", "fleetTargets": "/api/v1/fleet/targets", "fleetResources": "/api/v1/fleet/resources", "fleetOfflineAttempt": "/api/v1/fleet/offline/plans/{planID}/attempt", "fleetOfflineEffectGrants": "/api/v1/fleet/offline/attempts/{planID}/{attemptID}/effect-grants", "fleetOfflineEnrollments": "/api/v1/fleet/offline/enrollments", "fleetOfflineEnrollmentApproval": "/api/v1/fleet/offline/enrollments/approve", "fleetOfflineEnrollmentExchange": "/api/v1/fleet/offline/enrollments/{id}/exchange", "fleetOfflineDevice": "/api/v1/fleet/offline/devices/{id}"}
	if cfg != nil && cfg.FleetLifecycleRequestActorEnabled {
		features = append(features, "fleet-lifecycle-request-actor-v1")
		endpoints["fleetLifecycleRequestActor"] = "/api/v1/fleet/lifecycle/request-actor"
	}
	if cfg != nil && cfg.FleetTargetRegistrationActorEnabled {
		features = append(features, "fleet-target-registration-actor-v1")
		endpoints["fleetTargetRegistrationActor"] = "/api/v1/fleet/target-registration-actor"
	}
	features = append(features, "fleet-lifecycle-reservation-read-v1")
	features = append(features, "fleet-lifecycle-progress-v1")
	features = append(features, "fleet-target-directory-v1")
	endpoints["fleetTargetDirectory"] = "/api/v1/fleet/targets"
	features = append(features, "fleet-lifecycle-effect-start-read-v1")
	endpoints["fleetLifecycleReservation"] = "/api/v1/fleet/lifecycle/operations/{operationID}/reservation"
	if cfg != nil && cfg.FleetLifecyclePlanVerifierEnabled && cfg.FleetLifecycleTopologyDraftEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		features = append(features, "fleet-lifecycle-topology-draft-v1")
		endpoints["fleetLifecycleTopologyDraft"] = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-drafts/{draftID}"
		features = append(features, "fleet-lifecycle-topology-draft-directory-v1")
		endpoints["fleetLifecycleTopologyDraftDirectory"] = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests"
		features = append(features, "fleet-lifecycle-topology-draft-request-v1")
		endpoints["fleetLifecycleTopologyDraftRequest"] = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests/{draftID}"
		features = append(features, "fleet-lifecycle-topology-draft-diagnostic-v1")
		endpoints["fleetLifecycleTopologyDraftDiagnostic"] = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests/{draftID}/diagnostic"
		features = append(features, "fleet-lifecycle-topology-draft-queue-v1")
		endpoints["fleetLifecycleTopologyDraftQueue"] = "/api/v1/fleet/lifecycle/topology-draft-requests"
		features = append(features, "fleet-lifecycle-topology-draft-poll-v1")
		endpoints["fleetLifecycleTopologyDraftPoll"] = "/api/v1/fleet/lifecycle/topology-draft-controller/poll"
		if cfg.FleetLifecycleDraftRevisionEnabled {
			features = append(features, "fleet-lifecycle-draft-revision-v1")
			endpoints["fleetLifecycleDraftRevision"] = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-drafts/{draftID}/successors/{successorID}/revision-report"
			features = append(features, "fleet-lifecycle-draft-revision-request-v1", "fleet-lifecycle-draft-revision-queue-v1")
			endpoints["fleetLifecycleDraftRevisionRequest"] = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-drafts/{draftID}/successors/{successorID}/revision-request"
			endpoints["fleetLifecycleDraftRevisionQueue"] = "/api/v1/fleet/lifecycle/draft-revision-requests"
			features = append(features, "fleet-lifecycle-draft-revision-poll-v1")
			endpoints["fleetLifecycleDraftRevisionPoll"] = "/api/v1/fleet/lifecycle/draft-revision-controller/poll"
		}
	}
	if cfg != nil && cfg.FleetLifecyclePlanVerifierEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		if cfg.FleetLifecyclePlanLauncherEnabled {
			features = append(features, "fleet-lifecycle-plan-launch-v1")
			features = append(features, "fleet-lifecycle-reported-plan-handoff-v1")
			endpoints["fleetLifecyclePlanLaunch"] = "/api/v1/fleet/lifecycle/operations/{operationID}/plan-launch"
			endpoints["fleetLifecyclePlanLaunchQueue"] = "/api/v1/fleet/lifecycle/plan-launches"
			endpoints["fleetLifecycleReportedPlanQueue"] = "/api/v1/fleet/lifecycle/reported-plan-launches"
			endpoints["fleetLifecycleReportedPlanSelection"] = "/api/v1/fleet/lifecycle/operations/{operationID}/reported-plan-selection"
		}
		features = append(features, "fleet-lifecycle-plan-verifier-v1")
		features = append(features, "fleet-lifecycle-plan-selection-v1")
		features = append(features, "fleet-lifecycle-plan-verification-v1")
		features = append(features, "fleet-lifecycle-plan-verification-retry-v1")
		endpoints["fleetLifecyclePlanSelection"] = "/api/v1/fleet/lifecycle/operations/{operationID}/plan-selection"
		endpoints["fleetLifecyclePlanVerification"] = "/api/v1/fleet/lifecycle/operations/{operationID}/plan-verification"
		endpoints["fleetLifecyclePlanVerificationRetry"] = "/api/v1/fleet/lifecycle/operations/{operationID}/plan-verification/retry"
		if cfg.FleetLifecycleApprovalChallengeEnabled {
			features = append(features, "fleet-lifecycle-approval-challenge-v1")
			endpoints["fleetLifecycleApprovalChallenge"] = "/api/v1/fleet/lifecycle/operations/{operationID}/approval-challenge"
			if cfg.FleetLifecycleApprovalReviewVerifierEnabled {
				features = append(features, "fleet-lifecycle-approval-review-v1")
				endpoints["fleetLifecycleApprovalReviewSelection"] = "/api/v1/fleet/lifecycle/operations/{operationID}/approval-review-selection"
				endpoints["fleetLifecycleApprovalReview"] = "/api/v1/fleet/lifecycle/operations/{operationID}/approval-review"
				endpoints["fleetLifecycleApprovalReviewQueue"] = "/api/v1/fleet/lifecycle/approval-review-queue"
				if cfg.FleetLifecycleExecutionVerifierEnabled && cfg.FleetLifecycleExecutionRequestEnabled {
					features = append(features, "fleet-lifecycle-controller-poll-v1")
					endpoints["fleetLifecycleControllerPoll"] = "/api/v1/fleet/lifecycle/execution-controller/poll"
					features = append(features, "fleet-lifecycle-execution-request-v1")
					endpoints["fleetLifecycleExecutionRequest"] = "/api/v1/fleet/lifecycle/operations/{operationID}/execution-request"
					if cfg.FleetLifecycleExecutionClaimRetirementEnabled {
						features = append(features, "fleet-lifecycle-execution-claim-retirement-v1")
						endpoints["fleetLifecycleExecutionClaimRetirement"] = "/api/v1/fleet/lifecycle/operations/{operationID}/execution-request/retire-claim"
					}
					if cfg.FleetLifecycleExecutionWithdrawalEnabled {
						features = append(features, "fleet-lifecycle-execution-withdrawal-v1")
						endpoints["fleetLifecycleExecutionWithdrawal"] = "/api/v1/fleet/lifecycle/operations/{operationID}/execution-request/withdraw"
					}
					endpoints["fleetLifecycleExecutionRequestQueue"] = "/api/v1/fleet/lifecycle/execution-requests"
				}
			}
		}
		endpoints["fleetLifecyclePlanVerificationQueue"] = "/api/v1/fleet/lifecycle/plan-verifications"
		endpoints["fleetLifecycleVerifiedPlan"] = "/api/v1/fleet/lifecycle/operations/{operationID}/verified-plan"
	}
	if cfg != nil && cfg.FleetExternalRemovalVerifierEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		features = append(features, "fleet-external-removal-verifier-v1")
		endpoints["fleetExternalRemovalStart"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-start"
		endpoints["fleetExternalRemovalPlan"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-plan"
		endpoints["fleetExternalRemovalApproval"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-approval"
		endpoints["fleetExternalRemovalApprovalRequest"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-approval-request"
		endpoints["fleetExternalRemovalAdmission"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-admission"
		endpoints["fleetExternalRemovalReservation"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-reservation"
		if cfg.FleetExternalRemovalExecutionEnabled {
			features = append(features, "fleet-external-removal-execution-requests-v1")
			endpoints["fleetExternalRemovalExecutionRequest"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-execution-request"
			if cfg.FleetExternalRemovalExecutionWithdrawalEnabled {
				features = append(features, "fleet-external-removal-execution-withdrawal-v1")
				endpoints["fleetExternalRemovalExecutionWithdrawal"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-execution-request/withdraw"
			}
			endpoints["fleetExternalRemovalExecutionPreflight"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-execution-request/preflight"
			endpoints["fleetExternalRemovalExecutionDispatch"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-execution-dispatch"
			endpoints["fleetExternalRemovalExecutionQueue"] = "/api/v1/fleet/external-removal/execution-queue"
		}
		if cfg.FleetExternalRemovalStageControllerEnabled {
			features = append(features, "fleet-external-removal-stage-requests-v1")
			if cfg.FleetExternalRemovalRefreshInputEnabled {
				features = append(features, "fleet-external-removal-refresh-input-stage-v1")
			}
			endpoints["fleetExternalRemovalStageRequests"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-stages/{stage}"
			endpoints["fleetExternalRemovalStageQueue"] = "/api/v1/fleet/external-removal/stage-queue"
		}
	}
	if cfg != nil && cfg.FleetExternalRemovalTerminalVerifierEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		features = append(features, "fleet-external-removal-terminal-verifier-v1")
		features = append(features, "fleet-external-removal-contract-disclosure-v1")
		endpoints["fleetExternalRemovalTerminal"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-terminal"
		endpoints["fleetExternalRemovalBackend"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-backend"
	}
	if cfg != nil && cfg.FleetExternalRemovalInspectorEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		features = append(features, "fleet-external-removal-inspection-v1")
		endpoints["fleetExternalRemovalInspection"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-inspection"
		endpoints["fleetExternalRemovalInspectionQueue"] = "/api/v1/fleet/external-removal/inspection-queue"
		if cfg.FleetExternalRemovalCatalogIntentEnabled {
			features = append(features, "fleet-external-removal-catalog-intent-v1")
			endpoints["fleetExternalRemovalCatalogIntent"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-catalog-intent"
		}
		if cfg.FleetExternalRemovalHandoffObservationEnabled {
			features = append(features, "fleet-external-removal-handoff-observation-v1")
			endpoints["fleetExternalRemovalHandoffObservation"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-handoff-observation"
		}
	}
	if cfg != nil && cfg.FleetExternalRemovalMarkerRequestEnabled && cfg.FleetExternalRemovalVerifierEnabled && cfg.FleetExternalRemovalTerminalVerifierEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		features = append(features, "fleet-external-removal-marker-request-v1")
		endpoints["fleetExternalRemovalMarkerRequests"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests"
		features = append(features, "fleet-external-removal-marker-review-v1")
		endpoints["fleetExternalRemovalMarkerReview"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests/{candidateID}/review"
		features = append(features, "fleet-external-removal-marker-challenge-v1")
		endpoints["fleetExternalRemovalMarkerChallenge"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests/{candidateID}/approval-challenge"
		if cfg.FleetLifecycleApprovalReviewVerifierEnabled {
			features = append(features, "fleet-external-removal-marker-approval-observation-v1")
			endpoints["fleetExternalRemovalMarkerReviewSelection"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests/{candidateID}/review-selection"
			endpoints["fleetExternalRemovalMarkerApprovalObservation"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests/{candidateID}/review-observation"
			endpoints["fleetExternalRemovalMarkerApprovalReviewQueue"] = "/api/v1/fleet/external-removal/marker-approval-review-queue"
		}
	}
	if cfg != nil && cfg.FleetExternalRemovalInterruptionInspectorEnabled && cfg.FleetExternalRemovalVerifierEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		features = append(features, "fleet-external-removal-interruption-inspection-v1")
		endpoints["fleetExternalRemovalInterruptionInspection"] = "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-interruption-inspection"
		endpoints["fleetExternalRemovalInterruptionQueue"] = "/api/v1/fleet/external-removal/interruption-inspection-queue"
	}
	if cfg != nil && cfg.FleetLifecycleInterruptionInspectorEnabled && cfg.FleetLifecycleExecutionVerifierEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		features = append(features, "fleet-lifecycle-interruption-inspection-v1")
		endpoints["fleetLifecycleInterruptionInspection"] = "/api/v1/fleet/lifecycle/operations/{operationID}/interruption-inspection"
		endpoints["fleetLifecycleInterruptionQueue"] = "/api/v1/fleet/lifecycle/interruption-inspection-queue"
	}
	if strings.TrimSpace(os.Getenv("NORN_METRICS_TOKEN_FILE")) != "" {
		features = append(features, "prometheus-metrics-v1")
		endpoints["metrics"] = "/metrics"
	}
	unsupported := []string{"app-mutations", "fleet-runner-attempts", "fleet-github-bridge", "operation-cancellation"}
	if cfg != nil && cfg.FleetPlatformReleaseIntentEnabled {
		features = append(features, "fleet-platform-release-intent-v1")
		endpoints["fleetPlatformReleases"] = "/api/v1/fleet/platform-releases"
	}
	if cfg != nil && cfg.FleetOfflineReservationEnabled {
		features = append(features, "fleet-offline-owner-reservation-v1")
		endpoints["fleetOfflineReservation"] = "/api/v1/fleet/offline/plans/{planID}/reservation"
	}
	if cfg != nil && cfg.FleetOfflineEffectV2Enabled {
		features = append(features, "fleet-offline-effect-evidence-v2")
		endpoints["fleetOfflineEffectV2"] = "/api/v1/fleet/offline/attempts/{planID}/{attemptID}/effect-grants/v2"
	}
	if cfg != nil && cfg.FleetOfflineVerifierReadEnabled {
		features = append(features, "fleet-offline-verifier-read-v1")
		endpoints["fleetOfflineVerifierRead"] = "/api/v1/fleet/offline/verifier/plans/{planID}/attempts/{attemptID}"
	}
	if cfg != nil && cfg.FleetProtectedTerminalVerifierReadEnabled && cfg.FleetGitHubRepository == protectedTerminalVerifierRepository && len(githubEnabled) > 0 && githubEnabled[0] {
		features = append(features, "fleet-protected-terminal-verifier-read-v1")
		endpoints["fleetProtectedTerminalVerifierRead"] = "/api/v1/fleet/verifier/plans/{planID}/attempts/{attemptID}/terminal-receipt"
	}
	if len(githubEnabled) > 0 && githubEnabled[0] {
		features = append(features, "fleet-github-pull-request", "fleet-github-protected-dispatch", "fleet-runner-attempts-v1", "fleet-reconciliation-v1")
		endpoints["fleetGitHubPullRequest"] = "/api/v1/fleet/plans/{planID}/github/pull-request"
		endpoints["fleetGitHubDispatch"] = "/api/v1/fleet/plans/{planID}/github/dispatch"
		endpoints["fleetRunnerAttempts"] = "/api/v1/fleet/plans/{planID}/attempts"
		endpoints["fleetReconciliations"] = "/api/v1/fleet/plans/{planID}/reconciliations"
		if cfg != nil && cfg.FleetEtcdExecutorEnabled {
			features, endpoints = withFleetExecutorCapabilities(features, endpoints)
		}
		unsupported = []string{"app-mutations", "operation-cancellation"}
	}
	if canaryHTTPEnabled {
		features = append(features, "durable-canary-promotion-preview")
		endpoints["appCanaryPromote"] = "/api/v1/apps/{id}/promote"
		unsupported[0] = "other-app-mutations"
	}
	if len(githubEnabled) > 1 && githubEnabled[1] {
		features = append(features, "staging-fleet-release-admission-v1")
		endpoints["appReleaseDeployment"] = "/api/v1/apps/{id}/releases/deployments"
		unsupported[0] = "other-app-mutations"
	}
	if len(githubEnabled) > 2 && githubEnabled[2] {
		features = append(features, "durable-app-scale-etcd-preview")
		endpoints["appScale"] = "/api/v1/apps/{id}/scale"
		endpoints["appScaleStatus"] = "/api/v1/apps/{id}/scale-status"
		unsupported[0] = "other-app-mutations"
	}
	if len(githubEnabled) > 3 && githubEnabled[3] {
		features = append(features, "staging-workload-release-admission-v1")
		endpoints["appWorkloadRelease"] = "/api/v1/apps/{id}/workload-releases"
		unsupported[0] = "other-app-mutations"
	}
	if len(githubEnabled) > 4 && githubEnabled[4] {
		features = append(features, "operator-workloads-etcd-v1")
		endpoints["apps"] = "/api/v1/apps"
		endpoints["app"] = "/api/v1/apps/{id}"
		endpoints["appOperations"] = "/api/v1/apps/{id}/operations"
		endpoints["appLogs"] = "/api/v1/apps/{id}/logs"
		endpoints["appDeploy"] = "/api/v1/apps/{id}/deploy"
		endpoints["appRollback"] = "/api/v1/apps/{id}/rollback"
		endpoints["appRestart"] = "/api/v1/apps/{id}/restart"
		endpoints["appMigrations"] = "/api/v1/apps/{id}/migrations"
		filtered := make([]string, 0, len(unsupported))
		for _, item := range unsupported {
			if item != "app-mutations" && item != "other-app-mutations" {
				filtered = append(filtered, item)
			}
		}
		unsupported = filtered
	}
	auth := map[string]interface{}{
		"scopes":                handler.AccessTokenScopeNames(),
		"principal":             map[string]interface{}{"authenticated": false, "scopes": []string{}},
		"websocketBearerHeader": false, "websocketQueryToken": false,
	}
	if cfg != nil && cfg.FleetEtcdExecutorEnabled && len(githubEnabled) > 0 && githubEnabled[0] {
		auth["enrollmentScopesByPlatform"] = fleetExecutorEnrollmentScopes()
	}
	return map[string]interface{}{
		"protocolVersion": 1, "serverVersion": Version, "backend": "etcd", "mode": "normal-fleet",
		"environment": map[string]string{"id": cfg.EnvironmentID(), "profile": cfg.ProfileID()},
		// Native clients use this authority marker to avoid requesting app and
		// host inventories that the narrow Fleet router does not expose.
		"authority": "fleet-only",
		"features":  features, "endpoints": endpoints, "unsupported": unsupported,
		"auth": auth,
	}
}

type etcdCanaryRuntime struct {
	worker   *worker.OperationWorker
	pipeline *pipeline.Pipeline
	nomad    *nomad.Client
}

func newEtcdCanaryRuntime(cfg *config.Config, operations *etcdstore.V3OperationStore) (*etcdCanaryRuntime, error) {
	if cfg == nil || operations == nil || strings.TrimSpace(cfg.NomadAddr) == "" {
		return nil, fmt.Errorf("etcd canary worker requires configured Nomad and operation stores")
	}
	nomadClient, err := nomad.NewClient(cfg.NomadAddr)
	if err != nil {
		return nil, err
	}
	effectStore, err := etcdstore.NewV3CanaryEffectReservations(operations)
	if err != nil {
		return nil, err
	}
	effects, err := pipeline.NewNomadCanaryPromotionEffectsWithStore(effectStore, nomadClient)
	if err != nil {
		return nil, err
	}
	p := &pipeline.Pipeline{OperationStore: operations, Nomad: nomadClient, CanaryPromotionEffects: effects}
	return &etcdCanaryRuntime{worker: worker.NewOperationWorkerForKinds(operations, p, []string{"app.canary-promote"}), pipeline: p, nomad: nomadClient}, nil
}

func etcdFleetInventory(cfg *config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		inventory, err := loadEtcdFleetInventory(cfg)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_config_read_failed", "failed to read configured fleet document")
			return
		}
		writeEtcdSourceJSON(w, http.StatusOK, inventory)
	}
}
func loadEtcdFleetInventory(cfg *config.Config) (*fleet.Inventory, error) {
	path := ""
	if cfg != nil {
		path = strings.TrimSpace(cfg.FleetConfig)
	}
	source := ""
	if path != "" {
		source = filepath.Base(filepath.Clean(path))
	}
	inventory := &fleet.Inventory{SchemaVersion: "norn.fleet-inventory/v1", Configured: path != "", Source: source, NodePools: map[string]fleet.NodePool{}}
	if path == "" {
		return inventory, nil
	}
	document, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	parsed, report := fleet.ParseAndValidate(document)
	inventory.Digest = fleet.Digest(document)
	inventory.Document = parsed
	inventory.Validation = report
	if parsed != nil {
		inventory.NodePools = parsed.NodePools
	}
	return inventory, nil
}
func etcdFleetPlans(operations *etcdstore.V3OperationStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ops, err := operations.ListOperationsByKind(r.Context(), "fleet.capacity-plan", 50)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_plan_read_failed", "failed to read capacity plans")
			return
		}
		plans := make([]model.Operation, 0)
		for _, op := range ops {
			op.AttachReceipt()
			plans = append(plans, op)
		}
		writeEtcdSourceJSON(w, http.StatusOK, map[string]interface{}{"plans": plans, "count": len(plans)})
	}
}
func cfgIfFleetRelease(enabled bool, cfg *config.Config) *config.Config {
	if enabled {
		return cfg
	}
	return nil
}

func etcdFleetOperation(operations *etcdstore.V3OperationStore, allowCanary bool, releaseConfig ...*config.Config) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := handler.AccessPrincipalFromRequest(r)
		if !ok || principal.Source != handler.AccessPrincipalSourceManagedToken || (!principal.Allows(handler.ScopeAPIRead) && !principal.Allows(handler.ScopeReleaseStage)) {
			handler.WriteControlProblem(w, r, http.StatusForbidden, "insufficient_scope", "Fleet capacity-plan reads require a managed api:read principal")
			return
		}
		op, err := operations.GetOperation(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusNotFound, "operation_not_found", "operation not found")
			return
		}
		allowed := principal.Allows(handler.ScopeAPIRead) && (op.Kind == "fleet.capacity-plan" || op.Kind == pipeline.CatalogActivationKind || op.Kind == "app.scale" || (allowCanary && op.Kind == "app.canary-promote"))
		if !allowed && len(releaseConfig) > 0 && releaseConfig[0] != nil && op.Kind == "app.deploy" {
			allowed = principal.Allows(handler.ScopeAPIRead) || fleetReleaseOperationReadable(*releaseConfig[0], principal, *op)
		}
		if !allowed {
			handler.WriteControlProblem(w, r, http.StatusNotFound, "operation_not_found", "operation not found")
			return
		}
		op.AttachReceipt()
		writeEtcdSourceJSON(w, http.StatusOK, op)
	}
}

func etcdFleetDatabaseCatalog(operations *etcdstore.V3OperationStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := handler.AccessPrincipalFromRequest(r)
		if !ok || principal.Source != handler.AccessPrincipalSourceManagedToken || !principal.Allows(handler.ScopeAPIRead) {
			handler.WriteControlProblem(w, r, http.StatusForbidden, "insufficient_scope", "database catalog inspection requires a managed api:read principal")
			return
		}
		active, err := operations.ActiveDatabaseCatalog(r.Context())
		if errors.Is(err, etcdstore.ErrNotFound) {
			handler.WriteControlProblem(w, r, http.StatusNotFound, "database_catalog_not_active", "no database catalog revision is active")
			return
		}
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusInternalServerError, "database_catalog_unreadable", "the active database catalog could not be verified")
			return
		}
		writeEtcdSourceJSON(w, http.StatusOK, database.InspectCatalog(active.Revision, active.Digest, active.Catalog))
	}
}

func etcdFleetPlan(cfg *config.Config, operations *etcdstore.V3OperationStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pool := chi.URLParam(r, "pool")
		if !etcdFleetName(pool) {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_request", "node pool name is invalid")
			return
		}
		key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if key == "" || len(key) > 200 {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_idempotency_key", "a non-empty Idempotency-Key of at most 200 characters is required")
			return
		}
		principal, ok := handler.AccessPrincipalFromRequest(r)
		if !ok || principal.TokenID == "" {
			handler.WriteControlProblem(w, r, http.StatusUnauthorized, "unauthorized", "a managed etcd access token is required")
			return
		}
		if principal.CI != nil || !principal.Allows(handler.ScopeAPIWrite) {
			handler.WriteControlProblem(w, r, http.StatusForbidden, "insufficient_scope", "Fleet capacity planning requires a non-CI api:write operator")
			return
		}
		var request fleet.PlanRequest
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&request); err != nil {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_request", "invalid request body")
			return
		}
		var trailing interface{}
		if err := decoder.Decode(&trailing); err != io.EOF {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_request", "request body must contain one JSON value")
			return
		}
		authority, err := operations.Authority(r.Context())
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "authority_unavailable", "control authority is unavailable")
			return
		}
		identity := store.OperationRequestIdentity{Authority: authority, Actor: store.OperationActor{Issuer: "norn://managed-token", Subject: principal.TokenID}, Kind: "fleet.capacity-plan", Resource: pool, Key: key}
		// Resolve before reading mutable Fleet configuration. A verified receipt
		// is immutable evidence for this identity, including when the document
		// that informed its original plan has changed or disappeared.
		if accepted, resolveErr := operations.ResolveIdentity(r.Context(), identity); resolveErr == nil {
			if !etcdFleetReplayRequestMatches(accepted, pool, request) {
				handler.WriteControlProblem(w, r, http.StatusConflict, "idempotency_key_reused", "Idempotency-Key was already used for a different operation request")
				return
			}
			accepted.Operation.AttachReceipt()
			w.Header().Set("Location", "/api/v1/operations/"+accepted.Operation.ID)
			writeEtcdSourceJSON(w, http.StatusOK, accepted.Operation)
			return
		} else if !errors.Is(resolveErr, store.ErrAcceptanceNotFound) {
			writeEtcdFleetAcceptanceError(w, r, resolveErr)
			return
		}
		inventory, err := loadEtcdFleetInventory(cfg)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_config_read_failed", "failed to read configured fleet document")
			return
		}
		if !inventory.Configured || inventory.Document == nil || inventory.Validation == nil || !inventory.Validation.Valid {
			handler.WriteControlProblem(w, r, http.StatusConflict, "fleet_not_configured", "a valid NORN_FLEET_CONFIG is required before planning")
			return
		}
		current, ok := inventory.NodePools[pool]
		if !ok {
			handler.WriteControlProblem(w, r, http.StatusNotFound, "fleet_node_pool_not_found", "node pool not found")
			return
		}
		plan, err := buildEtcdCapacityPlan(inventory, pool, current, request, cfg.AuditSigningKey)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "fleet_plan_unsafe", err.Error())
			return
		}
		// A replay must reproduce the same signed plan payload before acceptance
		// compares its fingerprint. The durable request identity is the stable
		// source for this receipt ID; random IDs would turn an identical retry
		// into an idempotency conflict.
		plan.ID = uuid.NewSHA1(uuid.NameSpaceURL, []byte(cfg.ControlAuthority+"\x00"+principal.TokenID+"\x00"+pool+"\x00"+key)).String()
		if err := refreshEtcdCapacityPlanSignature(plan, cfg.AuditSigningKey); err != nil {
			handler.WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_plan_signing_failed", "failed to sign Fleet capacity plan")
			return
		}
		payloadBytes, _ := json.Marshal(plan)
		payload := map[string]interface{}{}
		_ = json.Unmarshal(payloadBytes, &payload)
		now := time.Now().UTC()
		finished := now
		op := model.Operation{ID: plan.ID, Kind: "fleet.capacity-plan", Ref: pool, Status: model.OperationSucceeded, Risk: "read-only infrastructure capacity plan; Git review and protected apply remain required", Source: "etcd-control-api", Message: "capacity plan recorded; no provider mutation performed", Payload: payload, Metadata: map[string]interface{}{"planId": plan.ID, "planDigest": plan.Digest, "signature": plan.Signature}, StartedAt: now, UpdatedAt: now, FinishedAt: &finished, MaxAttempts: 1}
		acceptance := store.OperationAcceptance{Identity: identity, Operation: op, Audit: store.AcceptanceAuditContext{CredentialID: principal.TokenID, DeviceID: principal.DeviceID, Source: "etcd-normal-fleet", Scopes: principal.Scopes}, Semantics: map[string]interface{}{"pool": pool, "request": request, "planDigest": plan.Digest}}
		acceptance.Fingerprint, err = store.CanonicalOperationRequestFingerprint(acceptance)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusInternalServerError, "operation_acceptance_failed", "failed to fingerprint operation")
			return
		}
		accepted, err := operations.Accept(r.Context(), acceptance)
		if err != nil {
			writeEtcdFleetAcceptanceError(w, r, err)
			return
		}
		accepted.Operation.AttachReceipt()
		w.Header().Set("Location", "/api/v1/operations/"+accepted.Operation.ID)
		status := http.StatusCreated
		if accepted.Replayed {
			status = http.StatusOK
		}
		writeEtcdSourceJSON(w, status, accepted.Operation)
	}
}

func etcdFleetReplayRequestMatches(accepted store.AcceptedOperation, pool string, request fleet.PlanRequest) bool {
	var receipt struct {
		Kind      string `json:"kind"`
		Resource  string `json:"resource"`
		Semantics struct {
			Pool    string            `json:"pool"`
			Request fleet.PlanRequest `json:"request"`
		} `json:"semantics"`
	}
	if err := json.Unmarshal(accepted.Intent.RequestCanonicalBytes, &receipt); err != nil {
		return false
	}
	return receipt.Kind == "fleet.capacity-plan" && receipt.Resource == pool && receipt.Semantics.Pool == pool && reflect.DeepEqual(receipt.Semantics.Request, request)
}
func etcdFleetName(value string) bool {
	if value == "" {
		return false
	}
	for i, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') || (i == 0 && r == '-') {
			return false
		}
	}
	return true
}

func writeEtcdFleetAcceptanceError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrAcceptanceExpired) {
		handler.WriteControlProblem(w, r, http.StatusGone, "operation_replay_expired", "the accepted request's replay window expired; use a new Idempotency-Key after reviewing its operation receipt")
		return
	}
	if errors.Is(err, store.ErrAcceptanceConflict) {
		handler.WriteControlProblem(w, r, http.StatusConflict, "idempotency_key_reused", "Idempotency-Key was already used for a different operation request")
		return
	}
	if errors.Is(err, store.ErrAcceptanceAdmission) {
		handler.WriteControlProblem(w, r, http.StatusConflict, "app_operation_active", "another app operation is active")
		return
	}
	if errors.Is(err, store.ErrAcceptanceIndeterminate) {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "operation_acceptance_indeterminate", "operation acceptance is indeterminate; retry with the same Idempotency-Key")
		return
	}
	handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "operation_acceptance_failed", "failed to accept Fleet capacity plan")
}
func buildEtcdCapacityPlan(inventory *fleet.Inventory, pool string, current fleet.NodePool, request fleet.PlanRequest, key string) (*fleet.CapacityPlan, error) {
	proposed := current
	if request.Desired != nil {
		proposed.Desired = *request.Desired
	}
	if request.Size != "" {
		proposed.Size = strings.TrimSpace(request.Size)
		if proposed.Size == "" {
			return nil, fmt.Errorf("size must not be blank")
		}
	}
	strategy := strings.TrimSpace(request.Strategy)
	if strategy == "" {
		strategy = current.Replacement.Strategy
	}
	if strategy == "" {
		strategy = "blueGreen"
	}
	if strategy != "blueGreen" && strategy != "rolling" {
		return nil, fmt.Errorf("strategy must be blueGreen or rolling")
	}
	if proposed.Desired < current.Min || proposed.Desired > current.Max {
		return nil, fmt.Errorf("desired capacity must remain between min %d and max %d", current.Min, current.Max)
	}
	if proposed.Size != current.Size && strategy != "blueGreen" {
		return nil, fmt.Errorf("VM size changes require blueGreen replacement")
	}
	action := "reconcile"
	if proposed.Size != current.Size {
		action = "replace"
	} else if proposed.Desired != current.Desired {
		action = "scale"
	}
	findings := []fleet.Finding{}
	if action == "reconcile" {
		findings = append(findings, fleet.Finding{Severity: "info", Code: "fleet.plan.no-desired-change", Field: "proposed", Message: "desired state is unchanged; the runner should reconcile drift only"})
	}
	if proposed.Desired < current.Desired {
		findings = append(findings, fleet.Finding{Severity: "warning", Code: "fleet.plan.downsize.requires-live-evidence", Field: "proposed.desired", Message: "downsize approval requires live reservation, rollout, failure-headroom, pending-allocation, volume, and singleton checks", Remediation: "Attach Norn assurance evidence to the protected apply review."})
	}
	if action == "replace" {
		findings = append(findings, fleet.Finding{Severity: "info", Code: "fleet.plan.blue-green.required", Field: "strategy", Message: "new nodes must enroll and pass readiness before old nodes drain"})
	}
	if _, err := request.ProtectedTerminalForm(); err != nil {
		return nil, err
	}
	plan := &fleet.CapacityPlan{SchemaVersion: "norn.fleet-capacity-plan/v1", ID: uuid.NewString(), Cluster: inventory.Document.Cluster.Name, Pool: pool, Current: current, Proposed: proposed, Action: action, Strategy: strategy, Reason: strings.TrimSpace(request.Reason), SourceDigest: inventory.Digest, WorkflowURL: inventory.Document.Metadata.WorkflowURL, TemporaryRunnerSSH: request.TemporaryRunnerSSH, ProtectedApplyPrestate: request.ProtectedApplyPrestate, ProtectedApplyTransitionRule: request.ProtectedApplyTransitionRule, ProtectedFleetApplyPrestate: request.ProtectedFleetApplyPrestate, ProtectedFleetApplyRule: request.ProtectedFleetApplyRule, Findings: findings}
	sort.SliceStable(plan.Findings, func(i, j int) bool { return plan.Findings[i].Code < plan.Findings[j].Code })
	canonical := *plan
	canonical.Findings = append([]fleet.Finding(nil), plan.Findings...)
	bytes, err := json.Marshal(canonical)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(bytes)
	plan.Digest = "sha256:" + hex.EncodeToString(sum[:])
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(plan.Digest))
	plan.Signature = "hmac-sha256:" + hex.EncodeToString(mac.Sum(nil))
	return plan, nil
}

func refreshEtcdCapacityPlanSignature(plan *fleet.CapacityPlan, key string) error {
	canonical := *plan
	canonical.Digest, canonical.Signature = "", ""
	canonical.Findings = append([]fleet.Finding(nil), plan.Findings...)
	sort.SliceStable(canonical.Findings, func(i, j int) bool { return canonical.Findings[i].Code < canonical.Findings[j].Code })
	bytes, err := json.Marshal(canonical)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(bytes)
	plan.Digest = "sha256:" + hex.EncodeToString(sum[:])
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(plan.Digest))
	plan.Signature = "hmac-sha256:" + hex.EncodeToString(mac.Sum(nil))
	return nil
}

// registerEtcdFleetControllerRoutes mounts the Fleet target, resource and
// runner routes of the etcd runtime and, with executorLane, the executor-lane
// routes; it returns the converge watcher (nil without executorLane, when this
// process runs no reconciler, or has no Fleet GitHub App). The executor lane
// (plan-5-7 E6) needs the GitHub App: the watcher, the start-time
// protected-branch re-check and the runner routes all do. The watcher runs
// only where the reconciler runs.
func registerEtcdFleetControllerRoutes(router chi.Router, cfg *config.Config, identities *etcdstore.AuthStore, operations *etcdstore.V3OperationStore, fleetGitHub *githubapp.Client, commits controller.CommitSource, reconciler *controller.Reconciler, executorLane bool) *controller.Watcher {
	registerEtcdFleetTargetRoutes(router, cfg, identities, operations, fleetGitHub)
	var liveness handler.FleetControllerLiveness
	if reconciler != nil {
		liveness = reconciler
	}
	var lane *etcdFleetExecutorLane
	var watcher *controller.Watcher
	if fleetGitHub != nil && executorLane {
		lane = &etcdFleetExecutorLane{devices: identities}
		watcher = newFleetConvergeWatcher(reconciler, cfg, commits, operations, handler.NewEtcdConvergePlanRecorder(cfg, operations), operations)
		if watcher != nil {
			lane.decisions = watcher
		}
	}
	registerEtcdFleetResourceRoutes(router, cfg, identities, operations, fleetGitHub, liveness, lane)
	if fleetGitHub == nil {
		return watcher
	}
	registerEtcdFleetProtectedTerminalVerifierRoute(router, cfg, identities, operations)
	fleetRunner := handler.NewEtcdFleetRunnerHandler(cfg, operations, fleetGitHub)
	// fleet:operate for the GitHub lane. Gated off, the lane principals are
	// refused by the exact-scope check, as before the executor lane existed.
	runnerAuth := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetOperate)
	if executorLane {
		// The executor lane's device platform check and start-time re-check;
		// the executor principal and the attempt-bound credential take their
		// own exact route sets.
		fleetRunner = fleetRunner.WithDeviceLookup(identities).
			WithStartVerifier(newFleetStartVerifier(cfg.FleetGitHubRepository, commits))
		runnerAuth = etcdFleetLaneAuth(cfg, identities, handler.ScopeFleetOperate)
	}
	router.With(runnerAuth).Get("/api/v1/fleet/plans/{planID}/attempts", fleetRunner.List)
	router.With(runnerAuth).Post("/api/v1/fleet/plans/{planID}/attempts", fleetRunner.Create)
	router.With(runnerAuth).Get("/api/v1/fleet/plans/{planID}/attempts/{attemptID}", fleetRunner.Get)
	router.With(runnerAuth).Get("/api/v1/fleet/plans/{planID}/attempts/{attemptID}/terminal-receipt", fleetRunner.TerminalReceipt)
	router.With(runnerAuth).Get("/api/v1/fleet/plans/{planID}/attempts/{attemptID}/approved-terminal", fleetRunner.ApprovedFleetTerminal)
	router.With(runnerAuth).Post("/api/v1/fleet/plans/{planID}/attempts/{attemptID}/validate-fence", fleetRunner.ValidateFenceBinding)
	router.With(runnerAuth).Post("/api/v1/fleet/plans/{planID}/attempts/{attemptID}/heartbeat", fleetRunner.Heartbeat)
	router.With(runnerAuth).Post("/api/v1/fleet/plans/{planID}/attempts/{attemptID}/advance", fleetRunner.Advance)
	router.With(runnerAuth).Post("/api/v1/fleet/plans/{planID}/attempts/{attemptID}/cancel", fleetRunner.Cancel)
	router.With(runnerAuth).Get("/api/v1/fleet/plans/{planID}/reconciliations", fleetRunner.ListReconciliations)
	router.With(runnerAuth).Post("/api/v1/fleet/plans/{planID}/reconciliations", fleetRunner.Reconcile)
	if !executorLane {
		return watcher
	}
	var rescanner handler.ConvergeRescanner = fleetUnavailableRescanner{}
	if watcher != nil {
		rescanner = watcher
	}
	registerEtcdFleetExecutorRoutes(router, cfg, identities, operations, rescanner, fleetGitHub)
	return watcher
}

// registerEtcdFleetCredentialRoutes mounts the credential self-service routes.
// A credential may retire itself regardless of its application scopes, but
// the executor principal and the attempt-bound credential reach only their
// own route sets (plan-5-7 E6): the executor may rotate, neither may revoke.
// Without executorLane both are refused here too.
func registerEtcdFleetCredentialRoutes(router chi.Router, cfg *config.Config, identities *etcdstore.AuthStore, executorLane bool) {
	managed := etcdFleetLaneAuthGated(cfg, identities, executorLane)
	// GitHub's short-lived assertion is the credential for this route; a Norn
	// bearer token does not exist until the durable exchange succeeds.
	router.Post("/api/v1/auth/github-actions/exchange", handler.NewFleetGitHubActionsOIDCExchanger(cfg, identities))
	router.With(managed).Post("/api/v1/auth/rotate", func(w http.ResponseWriter, r *http.Request) {
		handler.RotateManagedToken(cfg, identities, nil, w, r)
	})
	router.With(managed).Post("/api/v1/auth/revoke", func(w http.ResponseWriter, r *http.Request) {
		handler.RevokeManagedToken(identities, nil, w, r)
	})
}

// registerEtcdFleetExecutorEnrollmentRoutes mounts the normal pairing and
// revocation protocol against the etcd identity aggregate only while the
// executor lane is active. The handler admits fleet:execute only by itself and
// only for fleet-executor devices.
func registerEtcdFleetExecutorEnrollmentRoutes(router chi.Router, cfg *config.Config, identities *etcdstore.AuthStore, executorLane bool) {
	if !executorLane {
		return
	}
	enrollment := handler.NewEtcdFleetExecutorEnrollmentHandler(cfg, identities)
	admin := etcdManagedTokenAuth(cfg, identities, handler.ScopeAdmin)
	router.Post("/api/v1/enrollments", enrollment.StartDeviceEnrollment)
	router.With(admin).Get("/api/v1/enrollments", enrollment.ListDeviceEnrollments)
	router.With(admin).Post("/api/v1/enrollments/approve", enrollment.ApproveDeviceEnrollment)
	router.Post("/api/v1/enrollments/{id}/exchange", enrollment.ExchangeDeviceEnrollment)
	router.With(admin).Get("/api/v1/devices", enrollment.ListDevices)
	router.With(admin).Delete("/api/v1/devices/{id}", enrollment.RevokeDevice)
}

// A separate pairing lane is present only with the established platform
// release intent gate. It grants no Fleet executor scope.
func registerEtcdPlatformOperatorEnrollmentRoutes(router chi.Router, cfg *config.Config, identities *etcdstore.AuthStore) {
	if !cfg.FleetPlatformReleaseIntentEnabled {
		return
	}
	enrollment := handler.NewEtcdPlatformOperatorEnrollmentHandler(cfg, identities)
	admin := etcdManagedTokenAuth(cfg, identities, handler.ScopeAdmin)
	root := "/api/v1/fleet/platform-operator"
	router.Post(root+"/enrollments", enrollment.StartDeviceEnrollment)
	router.With(admin).Get(root+"/enrollments", enrollment.ListDeviceEnrollments)
	router.With(admin).Post(root+"/enrollments/approve", enrollment.ApproveDeviceEnrollment)
	router.Post(root+"/enrollments/{id}/exchange", enrollment.ExchangeDeviceEnrollment)
	router.With(admin).Get(root+"/devices", enrollment.ListDevices)
	router.With(admin).Delete(root+"/devices/{id}", enrollment.RevokeDevice)
}

// serveLocalReview exposes only an isolated operator and review surface.
func serveLocalReview(cfg *config.Config, observerPin string, ids map[string]string, guard func(context.Context) bool, identities *etcdstore.AuthStore, operations *etcdstore.V3OperationStore) error {
	r := chi.NewRouter()
	r.Use(middleware.RequestID, middleware.Recoverer)
	r.Use(etcdManagedTokenAuth(cfg, identities))
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			p, ok := handler.AccessPrincipalFromRequest(req)
			if !ok || p.Legacy || p.DeviceID != "" || p.CI != nil || p.TokenID == "" || ids[p.Subject] != p.TokenID || !allowedReaderRequest(req, p.Subject) {
				handler.WriteControlProblem(w, req, http.StatusForbidden, "isolated_identity_required", "installed qualification identity required")
				return
			}
			if guard == nil || !guard(req.Context()) {
				w.Header().Set("Cache-Control", "private, no-store")
				handler.WriteControlProblem(w, req, http.StatusServiceUnavailable, "isolated_registry_unconfirmed", "installed qualification registry could not be verified")
				return
			}
			next.ServeHTTP(w, req)
		})
	})
	read := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead)
	operator := etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)
	targets := handler.NewEtcdFleetTargetRoutes(cfg, operations, nil)
	const prefix = "/api/v1/fleet"
	planning := false
	allowed := map[string]bool{}
	if mode := os.Getenv("NORN_LOCAL_REVIEW_PLANNING"); mode != "" {
		if mode != "1" || len(ids) != 5 || !validReaderSet(ids) || observerPin == "" {
			return errors.New("local planning requires an isolated held-reader installation")
		}
		for _, raw := range strings.Split(os.Getenv("NORN_LOCAL_PLANNING_TARGETS"), ",") {
			u, err := uuid.Parse(raw)
			key := "contained://qualification/" + raw
			if err != nil || u.Version() != 4 || u.Variant() != uuid.RFC4122 || u.String() != raw || allowed[key] || len(allowed) >= 16 {
				return errors.New("invalid local planning target list")
			}
			allowed[key] = true
		}
		planning = true
	}
	const operationPath = prefix + "/lifecycle/operations/{operationID}"
	if planning {
		scoped := func(challenge bool, next http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, req *http.Request) {
				p, ok := handler.AccessPrincipalFromRequest(req)
				ctx, err := operations.CheckContainedPlanningScope(req.Context(), chi.URLParam(req, "operationID"), challenge, allowed)
				if !ok || p.Subject != "fleet-contained-review-operator:qualification" || err != nil {
					handler.WriteControlProblem(w, req, 403, "local_planning_scope_required", "a matching isolated install operation is required")
					return
				}
				next(w, req.WithContext(ctx))
			}
		}
		r.With(operator).Post(operationPath+"/plan-selection", scoped(false, handler.FleetLifecyclePlanSelection(operations)))
		r.With(operator).Post(operationPath+"/plan-verification", scoped(false, handler.FleetLifecyclePlanVerification(operations, false)))
		r.With(operator).Post(operationPath+"/approval-challenge", scoped(true, handler.FleetLifecycleApprovalChallenge(operations)))
	}
	// Advertise only routes served by this isolated installation. A collector
	// token permits individual reads but never advertises an operator handoff.
	r.With(read).Get("/api/v1/capabilities", func(w http.ResponseWriter, req *http.Request) {
		p, ok := handler.AccessPrincipalFromRequest(req)
		if !ok || p.TokenID == "" || ids[p.Subject] != p.TokenID {
			handler.WriteControlProblem(w, req, http.StatusForbidden, "isolated_identity_required", "installed qualification identity required")
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		features := []string{"fleet-authority-only-v1", "fleet-lifecycle-read-v1"}
		endpoints := map[string]string{"fleetLifecycleOperation": prefix + "/lifecycle/operations/{operationID}"}
		if p.Subject == "fleet-contained-review-operator:qualification" {
			features = append(features, "fleet-lifecycle-directory-v1", "fleet-lifecycle-request-v1")
			if planning {
				features = append(features, "fleet-lifecycle-contained-planning-v1", "fleet-lifecycle-plan-selection-v1", "fleet-lifecycle-plan-verification-v1", "fleet-lifecycle-approval-challenge-v1")
				endpoints["fleetLifecyclePlanSelection"] = operationPath + "/plan-selection"
				endpoints["fleetLifecyclePlanVerification"] = operationPath + "/plan-verification"
				endpoints["fleetLifecycleApprovalChallenge"] = operationPath + "/approval-challenge"
			}
			features = append(features, "fleet-lifecycle-contained-start-history-v1")
			endpoints["fleetLifecycleContainedStartHistory"] = prefix + "/lifecycle/contained/operations/{operationID}/start-history"
			endpoints["fleetLifecycleDirectory"] = prefix + "/lifecycle/operations"
			endpoints["fleetLifecycleRequest"] = prefix + "/lifecycle/requests"
			if observerPin != "" {
				features = append(features, "fleet-lifecycle-contained-bot-request-v1")
				endpoints["fleetLifecycleContainedBotRequest"] = prefix + "/lifecycle/contained/operations/{operationID}/bot-request"
			}
		}
		writeEtcdSourceJSON(w, http.StatusOK, map[string]any{
			"protocolVersion": 1, "serverVersion": Version, "backend": "etcd", "mode": "local-review", "authority": "fleet-only",
			"features": features, "endpoints": endpoints, "environment": map[string]string{"id": cfg.EnvironmentID(), "profile": cfg.ProfileID()},
			"auth": map[string]any{"scopes": p.Scopes, "principal": map[string]any{"authenticated": true, "subject": p.Subject, "scopes": p.Scopes, "expiresAt": p.ExpiresAt}, "websocketBearerHeader": false, "websocketQueryToken": false},
		})
	})
	r.With(operator).Get(prefix+"/targets", handler.FleetTargetList(operations))
	r.With(read).Get(prefix+"/targets/{targetID}", targets.Get)
	r.With(operator).Get(prefix+"/lifecycle/operations", handler.FleetLifecycleList(operations))
	r.With(read).Get(prefix+"/lifecycle/operations/{operationID}", handler.FleetLifecycleRead(operations))
	r.With(operator).Post(prefix+"/lifecycle/requests", handler.FleetLifecycleRequest(operations))
	registerContainedReviewRoutes(r, cfg, identities, operations)
	if ids[authoritySubject] != "" && ids[journalSubject] != "" {
		projection := heldProjection(operations.WithContainedReviewPin(cfg.FleetContainedReviewPublicKey).NewContainedHeldReader())
		r.With(read).Get(prefix+"/lifecycle/contained/operations/{operationID}/reader-window", projection)
		r.With(read).Get(prefix+"/lifecycle/contained/operations/{operationID}/reader-operation", projection)
		r.With(read).Get(prefix+"/lifecycle/contained/operations/{operationID}/reader-target", projection)
		r.With(read).Get(prefix+"/lifecycle/contained/operations/{operationID}/held-reservation", projection)
	}
	if observerPin != "" {
		authority := operations.ContainedRequestAuthority(observerPin)
		if authority == nil {
			return errors.New("independent request authority unavailable")
		}
		r.With(operator).Post(prefix+"/lifecycle/contained/operations/{operationID}/bot-request", handler.FleetContainedBotRequest(authority))
		r.With(operator).Get(prefix+"/lifecycle/contained/operations/{operationID}/bot-request", handler.FleetContainedBotStatus(authority))
	}
	addr := net.JoinHostPort("127.0.0.1", cfg.Port)
	surface, closeUI, uiErr := containedUI(r, cfg.UIDir, addr)
	if uiErr != nil {
		return uiErr
	}
	defer closeUI()
	srv := &http.Server{Addr: addr, Handler: surface, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 20 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 1 << 20}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	err := srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
