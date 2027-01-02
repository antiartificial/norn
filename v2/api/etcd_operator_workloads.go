package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	nomadapi "github.com/hashicorp/nomad/api"

	"norn/v2/api/config"
	"norn/v2/api/connector"
	"norn/v2/api/consul"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleetdeploy"
	"norn/v2/api/handler"
	"norn/v2/api/model"
	"norn/v2/api/nomad"
	"norn/v2/api/pipeline"
	"norn/v2/api/secrets"
	"norn/v2/api/store"
	"norn/v2/api/worker"
)

const (
	etcdOperatorDeployKind   = "app.deploy"
	etcdOperatorRollbackKind = "app.rollback"
	etcdOperatorRestartKind  = "app.restart"
	etcdOperatorMigrateKind  = "app.migrate"
	etcdOperatorScaleKind    = "app.scale"

	etcdOperatorBodyLimit      = 256 << 10
	etcdOperatorHealthTimeout  = 5 * time.Minute
	etcdOperatorMigrateTimeout = 10 * time.Minute
)

// etcdOperatorWorkloadStore is the minimal etcdstore contract needed by
// operator workload routes and execution. *etcdstore.V3OperationStore satisfies
// it directly.
type etcdOperatorWorkloadStore interface {
	Authority(ctx context.Context) (string, error)
	Accept(ctx context.Context, a store.OperationAcceptance) (store.AcceptedOperation, error)
	ResolveIdentity(ctx context.Context, i store.OperationRequestIdentity) (store.AcceptedOperation, error)
	ListOperations(ctx context.Context, limit int) ([]model.Operation, error)
	ListOperationsByKind(ctx context.Context, kind string, limit int) ([]model.Operation, error)
	ActiveDatabaseCatalog(ctx context.Context) (store.DatabaseCatalogRevision, error)
	DesiredReplicaCounts(ctx context.Context, app, region string) (map[string]int, error)
}

type etcdOperatorIdentityStore interface {
	RootAccessToken(ctx context.Context, tokenID string) (string, error)
}

type etcdOperatorMigrationRunner interface {
	RunMigration(ctx context.Context, spec *model.InfraSpec, image string, region model.ResolvedRegion, dbRevision int64, operationID string) (string, error)
}

type etcdOperatorSecretStore interface {
	List(app string) ([]string, error)
	Set(app string, updates map[string]string) error
	Delete(app string, key string) error
}

var etcdSecretKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type nomadMigrationRunner struct {
	nomad *nomad.Client
}

func (r *nomadMigrationRunner) RunMigration(ctx context.Context, spec *model.InfraSpec, image string, region model.ResolvedRegion, dbRevision int64, operationID string) (string, error) {
	if r == nil || r.nomad == nil {
		return "", fmt.Errorf("nomad client is unavailable for migration execution")
	}
	if spec == nil || strings.TrimSpace(spec.Migrations) == "" {
		return "", fmt.Errorf("app declares no migrations command")
	}
	jobID := fmt.Sprintf("%s-migrate-%s", spec.App, shortOpPrefix(operationID))
	proc := model.Process{
		Command: spec.Migrations,
		Function: &model.FunctionSpec{
			Timeout: etcdOperatorMigrateTimeout.String(),
		},
	}
	job := nomad.TranslateBatchAt(spec, "migrate", proc, image, nil, jobID, dbRevision)
	if job == nil {
		return "", fmt.Errorf("failed to translate migration batch job for %s", spec.App)
	}
	if region.NomadRegion != "" {
		job.Region = &region.NomadRegion
	}
	if _, err := r.nomad.SubmitJobRegion(job, region.NomadRegion); err != nil {
		return "", fmt.Errorf("submit migration job %s: %w", jobID, err)
	}
	deadline := time.NewTimer(etcdOperatorMigrateTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		allocs, err := r.nomad.JobAllocationsRegion(jobID, region.NomadRegion, spec.NomadNamespace)
		if err == nil && len(allocs) > 0 {
			allComplete := true
			for _, alloc := range allocs {
				switch alloc.ClientStatus {
				case "complete":
					if failed := migrationAllocFailed(alloc); failed != "" {
						return jobID, fmt.Errorf("migration job %s failed: %s", jobID, failed)
					}
				case "failed", "lost":
					return jobID, fmt.Errorf("migration job %s ended with status %s", jobID, alloc.ClientStatus)
				default:
					allComplete = false
				}
			}
			if allComplete {
				return jobID, nil
			}
		}
		select {
		case <-ctx.Done():
			return jobID, ctx.Err()
		case <-deadline.C:
			return jobID, fmt.Errorf("migration job %s timed out after %s", jobID, etcdOperatorMigrateTimeout)
		case <-ticker.C:
		}
	}
}

func migrationAllocFailed(alloc *nomadapi.AllocationListStub) string {
	if alloc == nil {
		return ""
	}
	for task, state := range alloc.TaskStates {
		if state != nil && state.Failed {
			return fmt.Sprintf("task %s failed", task)
		}
	}
	return ""
}

func shortOpPrefix(id string) string {
	cleaned := strings.ReplaceAll(strings.TrimSpace(id), "-", "")
	if len(cleaned) > 12 {
		return cleaned[:12]
	}
	if cleaned == "" {
		return "run"
	}
	return cleaned
}

type etcdOperatorWorkloadRuntime struct {
	cfg        *config.Config
	store      etcdOperatorWorkloadStore
	identities etcdOperatorIdentityStore
	workloads  connector.Connector
	migrations etcdOperatorMigrationRunner
	secrets    etcdOperatorSecretStore
	worker     *worker.OperationWorker
}

func newEtcdOperatorWorkloadRuntime(cfg *config.Config, operations *etcdstore.V3OperationStore, identities *etcdstore.AuthStore) (*etcdOperatorWorkloadRuntime, error) {
	if cfg == nil || operations == nil || identities == nil || strings.TrimSpace(cfg.NomadAddr) == "" {
		return nil, nil
	}
	nomadClient, err := nomad.NewClient(cfg.NomadAddr)
	if err != nil {
		return nil, fmt.Errorf("operator workload Nomad client: %w", err)
	}
	var consulClient *consul.Client
	if strings.TrimSpace(cfg.ConsulAddr) != "" {
		consulClient, err = consul.NewClient(cfg.ConsulAddr)
		if err != nil {
			return nil, fmt.Errorf("operator workload Consul client: %w", err)
		}
	}
	conn := connector.NewNomadConsul(nomadClient, consulClient)
	var secretStore etcdOperatorSecretStore
	if strings.TrimSpace(cfg.AppsDir) != "" {
		secretStore = secrets.NewManager(cfg.AppsDir)
	}
	rt := &etcdOperatorWorkloadRuntime{
		cfg:        cfg,
		store:      operations,
		identities: identities,
		workloads:  conn,
		migrations: &nomadMigrationRunner{nomad: nomadClient},
		secrets:    secretStore,
	}
	rt.worker = worker.NewOperationWorkerForKinds(
		operations,
		&etcdOperatorWorkloadExecutor{rt: rt},
		[]string{etcdOperatorDeployKind, etcdOperatorRollbackKind, etcdOperatorRestartKind, etcdOperatorMigrateKind, etcdOperatorScaleKind},
	)
	return rt, nil
}

func registerEtcdOperatorWorkloadRoutes(router chi.Router, rt *etcdOperatorWorkloadRuntime, read, write func(http.Handler) http.Handler) {
	registerEtcdOperatorWorkloadRoutesWithScale(router, rt, read, write, true)
}

func registerEtcdOperatorWorkloadRoutesWithScale(router chi.Router, rt *etcdOperatorWorkloadRuntime, read, write func(http.Handler) http.Handler, mountV1Scale bool) {
	if router == nil || rt == nil {
		return
	}
	router.With(read).Get("/api/v1/apps", rt.ListApps)
	router.With(read).Get("/api/v1/apps/{id}", rt.GetApp)
	router.With(read).Get("/api/v1/apps/{id}/operations", rt.ListAppOperations)
	router.With(read).Get("/api/v1/apps/{id}/logs", rt.StreamAppLogs)
	router.With(read).Get("/api/v1/apps/{id}/secrets", rt.ListAppSecrets)
	router.With(read).Get("/api/v1/apps/{id}/secrets/status", rt.AppSecretsStatus)
	router.With(write).Put("/api/v1/apps/{id}/secrets", rt.UpdateAppSecrets)
	router.With(write).Delete("/api/v1/apps/{id}/secrets/{key}", rt.DeleteAppSecret)
	router.With(write).Post("/api/v1/apps/{id}/deploy", rt.DeployApp)
	router.With(write).Post("/api/v1/apps/{id}/rollback", rt.RollbackApp)
	router.With(write).Post("/api/v1/apps/{id}/restart", rt.RestartApp)
	router.With(write).Post("/api/v1/apps/{id}/migrations", rt.MigrateApp)
	if mountV1Scale {
		router.With(write).Post("/api/v1/apps/{id}/scale", rt.ScaleApp)
	}

	// Compatibility routes used by existing v2 CLI and UI callers.
	router.With(read).Get("/api/apps", rt.ListApps)
	router.With(read).Get("/api/apps/{id}", rt.GetApp)
	router.With(read).Get("/api/apps/{id}/logs", rt.StreamAppLogs)
	router.With(read).Get("/api/apps/{id}/secrets", rt.ListAppSecrets)
	router.With(read).Get("/api/apps/{id}/secrets/status", rt.AppSecretsStatus)
	router.With(write).Put("/api/apps/{id}/secrets", rt.UpdateAppSecrets)
	router.With(write).Delete("/api/apps/{id}/secrets/{key}", rt.DeleteAppSecret)
	router.With(write).Post("/api/apps/{id}/deploy", rt.DeployApp)
	router.With(write).Post("/api/apps/{id}/rollback", rt.RollbackApp)
	router.With(write).Post("/api/apps/{id}/scale", rt.ScaleApp)
}

func (rt *etcdOperatorWorkloadRuntime) appStatus(ctx context.Context, spec *model.InfraSpec) model.AppStatus {
	status := model.AppStatus{Spec: spec}
	if spec == nil {
		return status
	}
	if rt.workloads != nil {
		status.WorkloadConnector = rt.workloads.Name()
		if value, err := rt.workloads.Status(ctx, spec.App); err == nil {
			status.NomadStatus = value
		}
	}
	for _, region := range spec.ResolvedRegions() {
		runningByProcess := make(map[string]int)
		if rt.workloads != nil {
			if allocs, err := rt.workloads.Poll(ctx, spec.App, region); err == nil {
				for _, alloc := range allocs {
					m := connector.ToModelAllocation(alloc)
					status.Allocations = append(status.Allocations, m)
					if m.Status == "running" {
						runningByProcess[m.TaskGroup]++
						if m.Healthy != nil && *m.Healthy {
							status.Healthy = true
						}
					}
				}
			}
		}
		desired := rt.effectiveDesiredReplicas(ctx, spec.App, region.Name)
		for name, proc := range spec.Processes {
			if proc.Schedule != "" || proc.Function != nil {
				continue
			}
			declared := proc.DeclaredReplicaCount()
			status.SpecReplicas += declared
			if override, ok := desired[name]; ok {
				status.LiveReplicas += override
				if override != declared {
					status.ScaleDrift = true
				}
			} else {
				status.LiveReplicas += runningByProcess[name]
			}
		}
	}
	return status
}

// discoverAllApps merges filesystem-discovered apps from cfg.AppsDir with the
// latest Git-authored infraspec.yaml snapshots recorded in etcd deploy
// operations. Filesystem checkout takes precedence in local/writable setups,
// while Fleet controllers without pre-baked catalog tarballs still resolve
// every deployed application deterministically.
func (rt *etcdOperatorWorkloadRuntime) discoverAllApps(ctx context.Context) ([]*model.InfraSpec, error) {
	byName := make(map[string]*model.InfraSpec)
	if rt.cfg != nil && strings.TrimSpace(rt.cfg.AppsDir) != "" {
		if specs, err := model.DiscoverAllApps(rt.cfg.AppsDir); err == nil {
			for _, spec := range specs {
				if existing, dup := byName[spec.App]; dup && existing != nil {
					return nil, fmt.Errorf("duplicate app definition for %s", spec.App)
				}
				byName[spec.App] = spec
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	if rt.store != nil {
		deploys, err := rt.store.ListOperationsByKind(ctx, etcdOperatorDeployKind, 100)
		if err == nil {
			for _, op := range deploys {
				if op.App == "" {
					continue
				}
				if _, exists := byName[op.App]; exists {
					continue
				}
				rawYAML, _ := op.Payload["infraspecYaml"].(string)
				if strings.TrimSpace(rawYAML) == "" {
					continue
				}
				if parsed, parseErr := model.ParseInfraSpecDocument([]byte(rawYAML)); parseErr == nil && parsed.App == op.App {
					byName[op.App] = parsed
				}
			}
		}
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]*model.InfraSpec, 0, len(names))
	for _, name := range names {
		out = append(out, byName[name])
	}
	return out, nil
}

func (rt *etcdOperatorWorkloadRuntime) discoverApp(ctx context.Context, app string) (*model.InfraSpec, error) {
	specs, err := rt.discoverAllApps(ctx)
	if err != nil {
		return nil, err
	}
	for _, candidate := range specs {
		if candidate.App == app {
			return candidate, nil
		}
	}
	return nil, nil
}

// mirrorInfraSpecToDisk writes a read-only mirror of a repo-submitted
// infraspec.yaml under cfg.AppsDir/<app>/infraspec.yaml when AppsDir is
// configured and writable (skipping quietly when AppCatalogReadOnly is set).
func (rt *etcdOperatorWorkloadRuntime) mirrorInfraSpecToDisk(app, rawYAML string) {
	if rt.cfg == nil || rt.cfg.AppCatalogReadOnly || strings.TrimSpace(rt.cfg.AppsDir) == "" || strings.TrimSpace(rawYAML) == "" {
		return
	}
	appDir := filepath.Join(rt.cfg.AppsDir, app)
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		return
	}
	tmp := filepath.Join(appDir, ".infraspec.yaml.tmp")
	target := filepath.Join(appDir, "infraspec.yaml")
	if err := os.WriteFile(tmp, []byte(rawYAML), 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
	}
}

func (rt *etcdOperatorWorkloadRuntime) ListApps(w http.ResponseWriter, r *http.Request) {
	specs, err := rt.discoverAllApps(r.Context())
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", "failed to discover apps")
		return
	}
	apps := make([]model.AppStatus, 0, len(specs))
	for _, spec := range specs {
		apps = append(apps, rt.appStatus(r.Context(), spec))
	}
	writeEtcdSourceJSON(w, http.StatusOK, apps)
}

func (rt *etcdOperatorWorkloadRuntime) GetApp(w http.ResponseWriter, r *http.Request) {
	app := chi.URLParam(r, "id")
	if !etcdFleetName(app) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_app_id", "app ID is invalid")
		return
	}
	spec, err := rt.discoverApp(r.Context(), app)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
		return
	}
	if spec == nil {
		handler.WriteControlProblem(w, r, http.StatusNotFound, "app_not_found", "app was not found")
		return
	}
	writeEtcdSourceJSON(w, http.StatusOK, rt.appStatus(r.Context(), spec))
}

func (rt *etcdOperatorWorkloadRuntime) ListAppOperations(w http.ResponseWriter, r *http.Request) {
	app := chi.URLParam(r, "id")
	if !etcdFleetName(app) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_app_id", "app ID is invalid")
		return
	}
	ops, err := rt.store.ListOperations(r.Context(), 100)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "operations_read_failed", "failed to list operations")
		return
	}
	filtered := make([]model.Operation, 0)
	for _, op := range ops {
		if op.App == app {
			op.AttachReceipt()
			filtered = append(filtered, op)
		}
	}
	writeEtcdSourceJSON(w, http.StatusOK, filtered)
}

func (rt *etcdOperatorWorkloadRuntime) ListAppSecrets(w http.ResponseWriter, r *http.Request) {
	app := chi.URLParam(r, "id")
	if !etcdFleetName(app) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_app_id", "app ID is invalid")
		return
	}
	if principal, ok := handler.AccessPrincipalFromRequest(r); ok && principal.App != "" && principal.App != app {
		handler.WriteControlProblem(w, r, http.StatusForbidden, "app_scope_mismatch", "token is bound to a different app")
		return
	}
	if rt.secrets == nil {
		writeEtcdSourceJSON(w, http.StatusOK, []string{})
		return
	}
	keys, err := rt.secrets.List(app)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			writeEtcdSourceJSON(w, http.StatusOK, []string{})
			return
		}
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "secrets_read_failed", err.Error())
		return
	}
	writeEtcdSourceJSON(w, http.StatusOK, normalizeEtcdSecretKeys(keys))
}

func (rt *etcdOperatorWorkloadRuntime) AppSecretsStatus(w http.ResponseWriter, r *http.Request) {
	app := chi.URLParam(r, "id")
	if !etcdFleetName(app) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_app_id", "app ID is invalid")
		return
	}
	if principal, ok := handler.AccessPrincipalFromRequest(r); ok && principal.App != "" && principal.App != app {
		handler.WriteControlProblem(w, r, http.StatusForbidden, "app_scope_mismatch", "token is bound to a different app")
		return
	}
	spec, err := rt.discoverApp(r.Context(), app)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
		return
	}
	if spec == nil {
		handler.WriteControlProblem(w, r, http.StatusNotFound, "app_not_found", "app was not found")
		return
	}

	declared := normalizeEtcdSecretKeys(spec.Secrets)
	encrypted := []string{}
	if rt.secrets != nil {
		if keys, listErr := rt.secrets.List(spec.App); listErr == nil {
			encrypted = normalizeEtcdSecretKeys(keys)
		}
	}

	declaredSet := make(map[string]bool, len(declared))
	for _, k := range declared {
		declaredSet[k] = true
	}
	encryptedSet := make(map[string]bool, len(encrypted))
	for _, k := range encrypted {
		encryptedSet[k] = true
	}

	status := handler.SecretStatus{
		App:                 spec.App,
		Declared:            declared,
		Encrypted:           encrypted,
		MissingEncrypted:    []string{},
		EncryptedUndeclared: []string{},
		PlainEnvWarnings:    []string{},
	}
	for _, key := range declared {
		if !encryptedSet[key] {
			status.MissingEncrypted = append(status.MissingEncrypted, key)
		}
	}
	for _, key := range encrypted {
		if !declaredSet[key] {
			status.EncryptedUndeclared = append(status.EncryptedUndeclared, key)
		}
	}

	networkMode := ""
	if rt.cfg != nil {
		networkMode = rt.cfg.NetworkMode
	}
	validation := model.ValidateSpecWithOptions(spec, model.ValidationOptions{NetworkMode: networkMode})
	for _, finding := range validation.Findings {
		if finding.Severity == "warning" && (strings.Contains(finding.Message, "plain env") || strings.Contains(finding.Message, "plaintext env")) {
			status.PlainEnvWarnings = append(status.PlainEnvWarnings, finding.Field)
		}
	}
	sort.Strings(status.PlainEnvWarnings)
	status.OK = len(status.MissingEncrypted) == 0 && len(status.EncryptedUndeclared) == 0 && len(status.PlainEnvWarnings) == 0
	writeEtcdSourceJSON(w, http.StatusOK, status)
}

func (rt *etcdOperatorWorkloadRuntime) UpdateAppSecrets(w http.ResponseWriter, r *http.Request) {
	app := chi.URLParam(r, "id")
	if !etcdFleetName(app) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_app_id", "app ID is invalid")
		return
	}
	if principal, ok := handler.AccessPrincipalFromRequest(r); ok && principal.App != "" && principal.App != app {
		handler.WriteControlProblem(w, r, http.StatusForbidden, "app_scope_mismatch", "token is bound to a different app")
		return
	}
	if rt.secrets == nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "secrets_unavailable", "secret store is unavailable")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, etcdOperatorBodyLimit))
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_secrets_request", err.Error())
		return
	}
	var updates map[string]string
	if err := json.Unmarshal(body, &updates); err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_secrets_request", "request body must be a JSON object of string key/value pairs")
		return
	}
	if len(updates) == 0 {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_secrets_request", "at least one secret key is required")
		return
	}
	keys := make([]string, 0, len(updates))
	for k := range updates {
		if !etcdSecretKeyPattern.MatchString(k) {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_secret_key", fmt.Sprintf("secret key %q must match ^[A-Za-z_][A-Za-z0-9_]*$", k))
			return
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if err := rt.secrets.Set(app, updates); err != nil {
		handler.WriteControlProblem(w, r, http.StatusInternalServerError, "secrets_update_failed", err.Error())
		return
	}
	writeEtcdSourceJSON(w, http.StatusOK, map[string]any{
		"status": "updated",
		"keys":   keys,
	})
}

func (rt *etcdOperatorWorkloadRuntime) DeleteAppSecret(w http.ResponseWriter, r *http.Request) {
	app := chi.URLParam(r, "id")
	if !etcdFleetName(app) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_app_id", "app ID is invalid")
		return
	}
	if principal, ok := handler.AccessPrincipalFromRequest(r); ok && principal.App != "" && principal.App != app {
		handler.WriteControlProblem(w, r, http.StatusForbidden, "app_scope_mismatch", "token is bound to a different app")
		return
	}
	if rt.secrets == nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "secrets_unavailable", "secret store is unavailable")
		return
	}
	key := chi.URLParam(r, "key")
	if !etcdSecretKeyPattern.MatchString(key) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_secret_key", fmt.Sprintf("secret key %q must match ^[A-Za-z_][A-Za-z0-9_]*$", key))
		return
	}
	if err := rt.secrets.Delete(app, key); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			handler.WriteControlProblem(w, r, http.StatusNotFound, "secret_not_found", "secret store for app was not found")
			return
		}
		handler.WriteControlProblem(w, r, http.StatusInternalServerError, "secrets_delete_failed", err.Error())
		return
	}
	writeEtcdSourceJSON(w, http.StatusOK, map[string]any{
		"status": "deleted",
		"key":    key,
	})
}

func normalizeEtcdSecretKeys(keys []string) []string {
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func (rt *etcdOperatorWorkloadRuntime) StreamAppLogs(w http.ResponseWriter, r *http.Request) {
	app := chi.URLParam(r, "id")
	if !etcdFleetName(app) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_app_id", "app ID is invalid")
		return
	}
	if principal, ok := handler.AccessPrincipalFromRequest(r); ok && principal.App != "" && principal.App != app {
		handler.WriteControlProblem(w, r, http.StatusForbidden, "app_logs_forbidden", "this credential may read only its own app's logs")
		return
	}
	if rt.workloads == nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "workload_connector_unavailable", "workload connector is unavailable")
		return
	}
	follow := r.URL.Query().Get("follow") == "true"
	reader, err := rt.workloads.StreamLogs(r.Context(), app, follow)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_logs_unavailable", err.Error())
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	flusher, canFlush := w.(http.Flusher)
	buf := make([]byte, 4096)
	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			if _, writeErr := w.Write(buf[:n]); writeErr != nil {
				return
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			return
		}
	}
}

type etcdOperatorDeployRequest struct {
	Image         string `json:"image,omitempty"`
	Ref           string `json:"ref,omitempty"`
	CommitSHA     string `json:"commitSha,omitempty"`
	Region        string `json:"region,omitempty"`
	InfraSpecYAML string `json:"infraspecYaml,omitempty"`
	RunMigrations *bool  `json:"runMigrations,omitempty"`
}

type etcdOperatorRollbackRequest struct {
	TargetOperationID string `json:"targetOperationId,omitempty"`
	Image             string `json:"image,omitempty"`
	Region            string `json:"region,omitempty"`
}

type etcdOperatorMigrateRequest struct {
	Image         string `json:"image"`
	Region        string `json:"region,omitempty"`
	InfraSpecYAML string `json:"infraspecYaml,omitempty"`
}

type etcdOperatorScaleRequest struct {
	Group  string `json:"group"`
	Count  int    `json:"count"`
	Region string `json:"region,omitempty"`
}

func (rt *etcdOperatorWorkloadRuntime) requireOperatorMutation(w http.ResponseWriter, r *http.Request) (string, string, handler.AccessPrincipal, store.OperationActor, string, bool) {
	app := chi.URLParam(r, "id")
	if !etcdFleetName(app) {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_app_id", "app ID is invalid")
		return "", "", handler.AccessPrincipal{}, store.OperationActor{}, "", false
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 200 {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_idempotency_key", "a non-empty Idempotency-Key of at most 200 characters is required")
		return "", "", handler.AccessPrincipal{}, store.OperationActor{}, "", false
	}
	principal, ok := handler.AccessPrincipalFromRequest(r)
	if !ok || principal.Source != handler.AccessPrincipalSourceManagedToken || principal.TokenID == "" || principal.CI != nil || !principal.Allows(handler.ScopeAPIWrite) {
		handler.WriteControlProblem(w, r, http.StatusForbidden, "insufficient_scope", "operator workload mutations require a non-CI managed api:write token")
		return "", "", handler.AccessPrincipal{}, store.OperationActor{}, "", false
	}
	if principal.App != "" && principal.App != app {
		handler.WriteControlProblem(w, r, http.StatusForbidden, "app_scope_mismatch", "token is bound to a different app")
		return "", "", handler.AccessPrincipal{}, store.OperationActor{}, "", false
	}
	root, err := rt.identities.RootAccessToken(r.Context(), principal.TokenID)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusConflict, "operation_actor_ambiguous", "managed token lineage is unavailable")
		return "", "", handler.AccessPrincipal{}, store.OperationActor{}, "", false
	}
	authority, err := rt.store.Authority(r.Context())
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "authority_unavailable", "control authority is unavailable")
		return "", "", handler.AccessPrincipal{}, store.OperationActor{}, "", false
	}
	actor := store.OperationActor{Issuer: authority + "/token-lineage", Subject: root}
	return app, key, principal, actor, authority, true
}

func resolveOperatorRegion(spec *model.InfraSpec, requested string) (model.ResolvedRegion, error) {
	regions := spec.ResolvedRegions()
	if len(regions) == 0 {
		return model.ResolvedRegion{}, fmt.Errorf("app declares no deployable regions")
	}
	if strings.TrimSpace(requested) == "" {
		return regions[0], nil
	}
	for _, region := range regions {
		if region.Name == requested {
			return region, nil
		}
	}
	return model.ResolvedRegion{}, fmt.Errorf("region %q is not declared by app %s", requested, spec.App)
}

func (rt *etcdOperatorWorkloadRuntime) resolveSpecForMutation(ctx context.Context, app, uploadedYAML string) (*model.InfraSpec, string, string, error) {
	if strings.TrimSpace(uploadedYAML) != "" {
		spec, err := model.ParseInfraSpecDocument([]byte(uploadedYAML))
		if err != nil {
			return nil, "", "", fmt.Errorf("invalid infraspec.yaml: %w", err)
		}
		if spec.App != app {
			return nil, "", "", fmt.Errorf("infraspec.yaml name %q does not match target app %q", spec.App, app)
		}
		sum := sha256.Sum256([]byte(uploadedYAML))
		return spec, uploadedYAML, "sha256:" + hex.EncodeToString(sum[:]), nil
	}
	if rt.cfg != nil && strings.TrimSpace(rt.cfg.AppsDir) != "" {
		diskPath := filepath.Join(rt.cfg.AppsDir, app, "infraspec.yaml")
		if raw, err := os.ReadFile(diskPath); err == nil {
			spec, loadErr := model.LoadInfraSpec(diskPath)
			if loadErr != nil {
				return nil, "", "", loadErr
			}
			sum := sha256.Sum256(raw)
			return spec, string(raw), "sha256:" + hex.EncodeToString(sum[:]), nil
		}
	}
	spec, err := rt.discoverApp(ctx, app)
	if err != nil || spec == nil {
		return spec, "", "", err
	}
	digest, _ := model.InfraSpecDigest(spec)
	return spec, "", digest, nil
}

func (rt *etcdOperatorWorkloadRuntime) acceptOperatorOperation(
	w http.ResponseWriter,
	r *http.Request,
	identity store.OperationRequestIdentity,
	principal handler.AccessPrincipal,
	op model.Operation,
	semantics map[string]interface{},
) {
	acceptance := store.OperationAcceptance{
		Identity:  identity,
		Operation: op,
		Audit: store.AcceptanceAuditContext{
			CredentialID: principal.TokenID,
			DeviceID:     principal.DeviceID,
			Source:       "etcd-operator-workloads",
			Scopes:       principal.Scopes,
		},
		Semantics: semantics,
		Admission: store.OperationAdmissionPolicy{
			OneActiveMutablePerApp: true,
		},
	}
	fp, err := store.CanonicalOperationRequestFingerprint(acceptance)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusInternalServerError, "operation_acceptance_failed", "failed to fingerprint operation")
		return
	}
	acceptance.Fingerprint = fp
	accepted, err := rt.store.Accept(r.Context(), acceptance)
	if err != nil {
		writeEtcdFleetAcceptanceError(w, r, err)
		return
	}
	if rawYAML, _ := op.Payload["infraspecYaml"].(string); rawYAML != "" {
		rt.mirrorInfraSpecToDisk(op.App, rawYAML)
	}
	accepted.Operation.AttachReceipt()
	w.Header().Set("Location", "/api/v1/operations/"+accepted.Operation.ID)
	status := http.StatusAccepted
	if accepted.Replayed {
		status = http.StatusOK
	}
	// Include operationId alongside Operation fields so both v1 Operation
	// callers and legacy CLI EnqueueResponse callers decode cleanly.
	rawOp, _ := json.Marshal(accepted.Operation)
	var response map[string]any
	_ = json.Unmarshal(rawOp, &response)
	if response == nil {
		response = map[string]any{}
	}
	response["operationId"] = accepted.Operation.ID
	if accepted.Replayed {
		response["replayed"] = true
	}
	writeEtcdSourceJSON(w, status, response)
}

func decodeStrictOperatorJSON(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) error {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, etcdOperatorBodyLimit))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("request body is required")
	}
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var trailing json.RawMessage
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("request body must contain a single JSON object")
	}
	return nil
}

func (rt *etcdOperatorWorkloadRuntime) DeployApp(w http.ResponseWriter, r *http.Request) {
	app, key, principal, actor, authority, ok := rt.requireOperatorMutation(w, r)
	if !ok {
		return
	}
	var req etcdOperatorDeployRequest
	if err := decodeStrictOperatorJSON(w, r, &req, false); err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_deploy_request", err.Error())
		return
	}
	image := strings.TrimSpace(req.Image)
	if image == "" {
		image = strings.TrimSpace(req.Ref)
	}
	commitSHA := strings.TrimSpace(req.CommitSHA)
	reqRegion := strings.TrimSpace(req.Region)
	if image == "" {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_deploy_request", "image (or ref) is required")
		return
	}
	spec, rawYAML, specDigest, err := rt.resolveSpecForMutation(r.Context(), app, req.InfraSpecYAML)
	if err != nil {
		if strings.TrimSpace(req.InfraSpecYAML) != "" {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_infraspec", err.Error())
		} else {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
		}
		return
	}
	if spec == nil || !spec.Deploy {
		handler.WriteControlProblem(w, r, http.StatusNotFound, "app_not_found", "deployable app was not found (supply infraspecYaml or enable deploy: true)")
		return
	}
	region, err := resolveOperatorRegion(spec, reqRegion)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_region", err.Error())
		return
	}
	runMigrations := spec.Migrations != ""
	if req.RunMigrations != nil {
		runMigrations = *req.RunMigrations && spec.Migrations != ""
	}
	var dbTargets string
	var dbRevision int64
	if spec.NamedDatabases() || runMigrations {
		catalog, err := rt.store.ActiveDatabaseCatalog(r.Context())
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusConflict, "database_catalog_unavailable", "an active database catalog is required")
			return
		}
		dbTargets, err = fleetdeploy.BindFirstFleetDeploymentDatabases(spec, rt.cfg.DatabaseProfile, catalog)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusConflict, "database_binding_invalid", err.Error())
			return
		}
		dbRevision = catalog.Revision
	}
	identity := store.OperationRequestIdentity{Authority: authority, Actor: actor, Kind: etcdOperatorDeployKind, Resource: "app/" + app, Key: key}
	now := time.Now().UTC()
	payload := map[string]interface{}{
		"app":              app,
		"image":            image,
		"commitSha":        commitSHA,
		"region":           region.Name,
		"nomadRegion":      region.NomadRegion,
		"runMigrations":    runMigrations,
		"databaseRevision": dbRevision,
		"databaseTargets":  dbTargets,
		"specDigest":       specDigest,
	}
	if rawYAML != "" {
		payload["infraspecYaml"] = rawYAML
	}
	op := model.Operation{
		ID:          uuid.NewSHA1(uuid.NameSpaceURL, []byte(authority+"\x00"+actor.Subject+"\x00"+etcdOperatorDeployKind+"\x00"+app+"\x00"+key)).String(),
		Kind:        etcdOperatorDeployKind,
		App:         app,
		SagaID:      uuid.NewSHA1(uuid.NameSpaceURL, []byte("saga\x00"+authority+"\x00"+actor.Subject+"\x00"+app+"\x00"+key)).String(),
		Ref:         image,
		Status:      model.OperationQueued,
		Risk:        "operator workload deployment",
		Source:      "etcd-operator-workloads",
		Message:     fmt.Sprintf("queued deploy of %s (%s) in %s", app, image, region.Name),
		StartedAt:   now,
		UpdatedAt:   now,
		MaxAttempts: 1,
		Payload:     payload,
	}
	semantics := map[string]interface{}{
		"app":              app,
		"image":            image,
		"commitSha":        commitSHA,
		"region":           region.Name,
		"runMigrations":    runMigrations,
		"databaseRevision": dbRevision,
		"specDigest":       specDigest,
	}
	rt.acceptOperatorOperation(w, r, identity, principal, op, semantics)
}

func (rt *etcdOperatorWorkloadRuntime) RollbackApp(w http.ResponseWriter, r *http.Request) {
	app, key, principal, actor, authority, ok := rt.requireOperatorMutation(w, r)
	if !ok {
		return
	}
	var req etcdOperatorRollbackRequest
	if err := decodeStrictOperatorJSON(w, r, &req, true); err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_rollback_request", err.Error())
		return
	}
	spec, err := rt.discoverApp(r.Context(), app)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
		return
	}
	if spec == nil || !spec.Deploy {
		handler.WriteControlProblem(w, r, http.StatusNotFound, "app_not_found", "deployable app was not found")
		return
	}
	region, err := resolveOperatorRegion(spec, strings.TrimSpace(req.Region))
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_region", err.Error())
		return
	}
	targetImage := strings.TrimSpace(req.Image)
	targetOpID := strings.TrimSpace(req.TargetOperationID)
	var targetSpecYAML string
	deploys, err := rt.store.ListOperationsByKind(r.Context(), etcdOperatorDeployKind, 100)
	if err != nil && targetImage == "" {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "rollback_history_unavailable", "failed to read deploy history")
		return
	}
	if targetImage == "" {
		targetImage, targetOpID, targetSpecYAML, err = selectRollbackTarget(deploys, app, targetOpID)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusConflict, "rollback_target_unavailable", err.Error())
			return
		}
	}
	identity := store.OperationRequestIdentity{Authority: authority, Actor: actor, Kind: etcdOperatorRollbackKind, Resource: "app/" + app, Key: key}
	now := time.Now().UTC()
	payload := map[string]interface{}{
		"app":               app,
		"image":             targetImage,
		"targetOperationId": targetOpID,
		"region":            region.Name,
		"nomadRegion":       region.NomadRegion,
	}
	if targetSpecYAML != "" {
		payload["infraspecYaml"] = targetSpecYAML
	}
	op := model.Operation{
		ID:          uuid.NewSHA1(uuid.NameSpaceURL, []byte(authority+"\x00"+actor.Subject+"\x00"+etcdOperatorRollbackKind+"\x00"+app+"\x00"+key)).String(),
		Kind:        etcdOperatorRollbackKind,
		App:         app,
		SagaID:      uuid.NewSHA1(uuid.NameSpaceURL, []byte("saga\x00"+authority+"\x00"+actor.Subject+"\x00"+etcdOperatorRollbackKind+"\x00"+app+"\x00"+key)).String(),
		Ref:         targetImage,
		Status:      model.OperationQueued,
		Risk:        "operator workload rollback",
		Source:      "etcd-operator-workloads",
		Message:     fmt.Sprintf("queued rollback of %s to %s in %s", app, targetImage, region.Name),
		StartedAt:   now,
		UpdatedAt:   now,
		MaxAttempts: 1,
		Payload:     payload,
	}
	semantics := map[string]interface{}{
		"app":               app,
		"image":             targetImage,
		"targetOperationId": targetOpID,
		"region":            region.Name,
	}
	rt.acceptOperatorOperation(w, r, identity, principal, op, semantics)
}

func selectRollbackTarget(deploys []model.Operation, app, requestedOpID string) (string, string, string, error) {
	var succeeded []model.Operation
	for _, op := range deploys {
		if op.App != app || op.Status != model.OperationSucceeded {
			continue
		}
		img, _ := op.Payload["image"].(string)
		if strings.TrimSpace(img) == "" {
			img = strings.TrimSpace(op.Ref)
		}
		if img == "" {
			continue
		}
		rawYAML, _ := op.Payload["infraspecYaml"].(string)
		if requestedOpID != "" && op.ID == requestedOpID {
			return img, op.ID, rawYAML, nil
		}
		succeeded = append(succeeded, op)
	}
	if requestedOpID != "" {
		return "", "", "", fmt.Errorf("succeeded deploy operation %q was not found for app %s", requestedOpID, app)
	}
	if len(succeeded) < 2 {
		return "", "", "", fmt.Errorf("at least two succeeded deployments are required for automatic rollback")
	}
	currentImg, _ := succeeded[0].Payload["image"].(string)
	if strings.TrimSpace(currentImg) == "" {
		currentImg = strings.TrimSpace(succeeded[0].Ref)
	}
	for _, candidate := range succeeded[1:] {
		img, _ := candidate.Payload["image"].(string)
		if strings.TrimSpace(img) == "" {
			img = strings.TrimSpace(candidate.Ref)
		}
		if img != "" && img != currentImg {
			rawYAML, _ := candidate.Payload["infraspecYaml"].(string)
			return img, candidate.ID, rawYAML, nil
		}
	}
	return "", "", "", fmt.Errorf("no prior deployment with a different image is available for rollback")
}

func (rt *etcdOperatorWorkloadRuntime) RestartApp(w http.ResponseWriter, r *http.Request) {
	app, key, principal, actor, authority, ok := rt.requireOperatorMutation(w, r)
	if !ok {
		return
	}
	spec, err := rt.discoverApp(r.Context(), app)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
		return
	}
	if spec == nil {
		handler.WriteControlProblem(w, r, http.StatusNotFound, "app_not_found", "app was not found")
		return
	}
	identity := store.OperationRequestIdentity{Authority: authority, Actor: actor, Kind: etcdOperatorRestartKind, Resource: "app/" + app, Key: key}
	now := time.Now().UTC()
	op := model.Operation{
		ID:          uuid.NewSHA1(uuid.NameSpaceURL, []byte(authority+"\x00"+actor.Subject+"\x00"+etcdOperatorRestartKind+"\x00"+app+"\x00"+key)).String(),
		Kind:        etcdOperatorRestartKind,
		App:         app,
		SagaID:      uuid.NewSHA1(uuid.NameSpaceURL, []byte("saga\x00"+authority+"\x00"+actor.Subject+"\x00"+etcdOperatorRestartKind+"\x00"+app+"\x00"+key)).String(),
		Ref:         app,
		Status:      model.OperationQueued,
		Risk:        "operator workload restart",
		Source:      "etcd-operator-workloads",
		Message:     fmt.Sprintf("queued restart for %s", app),
		StartedAt:   now,
		UpdatedAt:   now,
		MaxAttempts: 1,
		Payload:     map[string]interface{}{"app": app},
	}
	rt.acceptOperatorOperation(w, r, identity, principal, op, map[string]interface{}{"app": app})
}

func (rt *etcdOperatorWorkloadRuntime) ScaleApp(w http.ResponseWriter, r *http.Request) {
	app, key, principal, actor, authority, ok := rt.requireOperatorMutation(w, r)
	if !ok {
		return
	}
	var req etcdOperatorScaleRequest
	if err := decodeStrictOperatorJSON(w, r, &req, false); err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scale_request", err.Error())
		return
	}
	req.Group = strings.TrimSpace(req.Group)
	if !etcdFleetName(req.Group) || req.Count < 0 {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scale_request", "valid group and non-negative count are required")
		return
	}
	spec, err := rt.discoverApp(r.Context(), app)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
		return
	}
	if spec == nil || !spec.Deploy {
		handler.WriteControlProblem(w, r, http.StatusNotFound, "app_not_found", "deployable app was not found")
		return
	}
	process, found := spec.Processes[req.Group]
	if !found || process.Schedule != "" || process.Function != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "process_not_scalable", "group must be a declared service process")
		return
	}
	if err := validateEtcdScaleCount(rt.cfg, process, req.Count); err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "scale_outside_declared_bounds", err.Error())
		return
	}
	region, err := resolveOperatorRegion(spec, strings.TrimSpace(req.Region))
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_region", err.Error())
		return
	}
	identity := store.OperationRequestIdentity{Authority: authority, Actor: actor, Kind: etcdOperatorScaleKind, Resource: "app/" + app, Key: key}
	now := time.Now().UTC()
	payload := map[string]interface{}{
		"app":         app,
		"group":       req.Group,
		"count":       req.Count,
		"region":      region.Name,
		"nomadRegion": region.NomadRegion,
	}
	op := model.Operation{
		ID:          uuid.NewSHA1(uuid.NameSpaceURL, []byte(authority+"\x00"+actor.Subject+"\x00"+etcdOperatorScaleKind+"\x00"+app+"\x00"+key)).String(),
		Kind:        etcdOperatorScaleKind,
		App:         app,
		SagaID:      uuid.NewSHA1(uuid.NameSpaceURL, []byte("saga\x00"+authority+"\x00"+actor.Subject+"\x00"+etcdOperatorScaleKind+"\x00"+app+"\x00"+key)).String(),
		Ref:         region.Name + "/" + req.Group,
		Status:      model.OperationQueued,
		Risk:        "operator workload scale",
		Source:      "etcd-operator-workloads",
		Message:     fmt.Sprintf("queued scale for %s/%s process %q to %d", app, region.Name, req.Group, req.Count),
		StartedAt:   now,
		UpdatedAt:   now,
		MaxAttempts: 1,
		Payload:     payload,
	}
	semantics := map[string]interface{}{
		"app":    app,
		"group":  req.Group,
		"count":  req.Count,
		"region": region.Name,
	}
	rt.acceptOperatorOperation(w, r, identity, principal, op, semantics)
}

func (rt *etcdOperatorWorkloadRuntime) MigrateApp(w http.ResponseWriter, r *http.Request) {
	app, key, principal, actor, authority, ok := rt.requireOperatorMutation(w, r)
	if !ok {
		return
	}
	var req etcdOperatorMigrateRequest
	if err := decodeStrictOperatorJSON(w, r, &req, false); err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_migrate_request", err.Error())
		return
	}
	req.Image = strings.TrimSpace(req.Image)
	if req.Image == "" {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_migrate_request", "image is required")
		return
	}
	spec, rawYAML, specDigest, err := rt.resolveSpecForMutation(r.Context(), app, req.InfraSpecYAML)
	if err != nil {
		if strings.TrimSpace(req.InfraSpecYAML) != "" {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_infraspec", err.Error())
		} else {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
		}
		return
	}
	if spec == nil {
		handler.WriteControlProblem(w, r, http.StatusNotFound, "app_not_found", "app was not found")
		return
	}
	if strings.TrimSpace(spec.Migrations) == "" {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "migrations_not_declared", "app declares no migrations command")
		return
	}
	region, err := resolveOperatorRegion(spec, strings.TrimSpace(req.Region))
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_region", err.Error())
		return
	}
	catalog, err := rt.store.ActiveDatabaseCatalog(r.Context())
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusConflict, "database_catalog_unavailable", "an active database catalog is required")
		return
	}
	dbTargets, err := fleetdeploy.BindFirstFleetDeploymentDatabases(spec, rt.cfg.DatabaseProfile, catalog)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusConflict, "database_binding_invalid", err.Error())
		return
	}
	identity := store.OperationRequestIdentity{Authority: authority, Actor: actor, Kind: etcdOperatorMigrateKind, Resource: "app/" + app, Key: key}
	now := time.Now().UTC()
	payload := map[string]interface{}{
		"app":              app,
		"image":            req.Image,
		"region":           region.Name,
		"nomadRegion":      region.NomadRegion,
		"databaseRevision": catalog.Revision,
		"databaseTargets":  dbTargets,
		"specDigest":       specDigest,
	}
	if rawYAML != "" {
		payload["infraspecYaml"] = rawYAML
	}
	op := model.Operation{
		ID:          uuid.NewSHA1(uuid.NameSpaceURL, []byte(authority+"\x00"+actor.Subject+"\x00"+etcdOperatorMigrateKind+"\x00"+app+"\x00"+key)).String(),
		Kind:        etcdOperatorMigrateKind,
		App:         app,
		SagaID:      uuid.NewSHA1(uuid.NameSpaceURL, []byte("saga\x00"+authority+"\x00"+actor.Subject+"\x00"+etcdOperatorMigrateKind+"\x00"+app+"\x00"+key)).String(),
		Ref:         req.Image,
		Status:      model.OperationQueued,
		Risk:        "operator database migration",
		Source:      "etcd-operator-workloads",
		Message:     fmt.Sprintf("queued migration for %s (%s)", app, req.Image),
		StartedAt:   now,
		UpdatedAt:   now,
		MaxAttempts: 1,
		Payload:     payload,
	}
	semantics := map[string]interface{}{
		"app":              app,
		"image":            req.Image,
		"region":           region.Name,
		"databaseRevision": catalog.Revision,
		"specDigest":       specDigest,
	}
	rt.acceptOperatorOperation(w, r, identity, principal, op, semantics)
}

type etcdOperatorWorkloadExecutor struct {
	rt *etcdOperatorWorkloadRuntime
}

func (e *etcdOperatorWorkloadExecutor) specForExecution(ctx context.Context, op *model.Operation) (*model.InfraSpec, error) {
	if rawYAML, _ := op.Payload["infraspecYaml"].(string); strings.TrimSpace(rawYAML) != "" {
		return model.ParseInfraSpecDocument([]byte(rawYAML))
	}
	return e.rt.discoverApp(ctx, op.App)
}

func (e *etcdOperatorWorkloadExecutor) ExecuteOperation(ctx context.Context, op *model.Operation, claim store.OperationClaim) (*pipeline.OperationResult, error) {
	if e == nil || e.rt == nil || op == nil {
		return nil, fmt.Errorf("operator workload executor is unavailable")
	}
	switch op.Kind {
	case etcdOperatorDeployKind:
		return e.executeDeploy(ctx, op, claim, false)
	case etcdOperatorRollbackKind:
		return e.executeDeploy(ctx, op, claim, true)
	case etcdOperatorRestartKind:
		if e.rt.workloads == nil {
			return nil, fmt.Errorf("workload connector is unavailable")
		}
		if err := e.rt.workloads.Restart(ctx, op.App); err != nil {
			return pipeline.FencedFailedOperationResult(claim, "restart failed: "+err.Error()), nil
		}
		return pipeline.FencedCompletedOperationResult(claim, "restarted "+op.App, map[string]interface{}{"app": op.App}), nil
	case etcdOperatorMigrateKind:
		return e.executeMigrate(ctx, op, claim)
	case etcdOperatorScaleKind:
		return e.executeScale(ctx, op, claim)
	default:
		return nil, fmt.Errorf("unsupported operator workload kind %q", op.Kind)
	}
}

func (rt *etcdOperatorWorkloadRuntime) effectiveDesiredReplicas(ctx context.Context, app, region string) map[string]int {
	if rt == nil || rt.store == nil {
		return nil
	}
	counts := make(map[string]int)
	if stored, err := rt.store.DesiredReplicaCounts(ctx, app, region); err == nil {
		for k, v := range stored {
			counts[k] = v
		}
	}
	if scales, err := rt.store.ListOperationsByKind(ctx, etcdOperatorScaleKind, 100); err == nil {
		seen := make(map[string]bool)
		for _, op := range scales {
			if op.App != app || op.Status != model.OperationSucceeded {
				continue
			}
			opRegion, _ := op.Payload["region"].(string)
			if opRegion != "" && opRegion != region {
				continue
			}
			group, _ := op.Payload["group"].(string)
			if group == "" || seen[group] {
				continue
			}
			if count, ok := intFromAny(op.Payload["count"]); ok && count >= 0 {
				counts[group] = count
				seen[group] = true
			}
		}
	}
	if len(counts) == 0 {
		return nil
	}
	return counts
}

func (e *etcdOperatorWorkloadExecutor) effectiveDesiredReplicas(ctx context.Context, app, region string) map[string]int {
	if e == nil || e.rt == nil {
		return nil
	}
	return e.rt.effectiveDesiredReplicas(ctx, app, region)
}

func intFromAny(raw interface{}) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}

func (e *etcdOperatorWorkloadExecutor) executeScale(ctx context.Context, op *model.Operation, claim store.OperationClaim) (*pipeline.OperationResult, error) {
	if e.rt.workloads == nil {
		return nil, fmt.Errorf("workload connector is unavailable")
	}
	spec, err := e.specForExecution(ctx, op)
	if err != nil || spec == nil {
		return pipeline.FencedFailedOperationResult(claim, "app spec unavailable"), nil
	}
	group, _ := op.Payload["group"].(string)
	count, ok := intFromAny(op.Payload["count"])
	if strings.TrimSpace(group) == "" || !ok || count < 0 {
		return pipeline.FencedFailedOperationResult(claim, "invalid scale payload"), nil
	}
	regionName, _ := op.Payload["region"].(string)
	region, err := resolveOperatorRegion(spec, regionName)
	if err != nil {
		return pipeline.FencedFailedOperationResult(claim, err.Error()), nil
	}
	if err := e.rt.workloads.Scale(ctx, op.App, group, count); err != nil {
		return pipeline.FencedFailedOperationResult(claim, "scale failed: "+err.Error()), nil
	}
	if err := e.rt.workloads.WaitHealthy(ctx, op.App, region, etcdOperatorHealthTimeout); err != nil {
		return pipeline.FencedFailedOperationResult(claim, "scale health check failed: "+err.Error()), nil
	}
	return pipeline.FencedCompletedOperationResult(claim, fmt.Sprintf("scaled %s/%s to %d", op.App, group, count), map[string]interface{}{
		"app":    op.App,
		"group":  group,
		"count":  count,
		"region": region.Name,
	}), nil
}

func (e *etcdOperatorWorkloadExecutor) executeDeploy(ctx context.Context, op *model.Operation, claim store.OperationClaim, isRollback bool) (*pipeline.OperationResult, error) {
	spec, err := e.specForExecution(ctx, op)
	if err != nil || spec == nil {
		return pipeline.FencedFailedOperationResult(claim, "app spec unavailable"), nil
	}
	image, _ := op.Payload["image"].(string)
	regionName, _ := op.Payload["region"].(string)
	region, err := resolveOperatorRegion(spec, regionName)
	if err != nil {
		return pipeline.FencedFailedOperationResult(claim, err.Error()), nil
	}
	dbRevision := int64(0)
	if rawRev, ok := op.Payload["databaseRevision"].(float64); ok {
		dbRevision = int64(rawRev)
	} else if rawRev, ok := op.Payload["databaseRevision"].(int64); ok {
		dbRevision = rawRev
	}
	migrationsRan := false
	migrationJobID := ""
	runMigrations, _ := op.Payload["runMigrations"].(bool)
	if !isRollback && runMigrations && spec.Migrations != "" {
		if e.rt.migrations == nil {
			return pipeline.FencedFailedOperationResult(claim, "migration runner is unavailable"), nil
		}
		migrationJobID, err = e.rt.migrations.RunMigration(ctx, spec, image, region, dbRevision, op.ID)
		if err != nil {
			return pipeline.FencedFailedOperationResult(claim, "migration failed: "+err.Error()), nil
		}
		migrationsRan = true
	}
	desiredReplicas := e.effectiveDesiredReplicas(ctx, spec.App, region.Name)
	evalID, err := e.rt.workloads.Submit(ctx, connector.SubmitRequest{
		Spec:                 spec,
		Image:                image,
		Region:               region,
		DeploymentID:         op.ID,
		DatabaseRevision:     dbRevision,
		DesiredReplicaCounts: desiredReplicas,
	})
	if err != nil {
		return pipeline.FencedFailedOperationResult(claim, "nomad submit failed: "+err.Error()), nil
	}
	if err := e.rt.workloads.WaitHealthy(ctx, spec.App, region, etcdOperatorHealthTimeout); err != nil {
		return pipeline.FencedFailedOperationResult(claim, "deployment health check failed: "+err.Error()), nil
	}
	verb := "deployed"
	if isRollback {
		verb = "rolled back"
	}
	meta := map[string]interface{}{
		"app":              spec.App,
		"image":            image,
		"region":           region.Name,
		"evalId":           evalID,
		"databaseRevision": dbRevision,
		"migrationsRan":    migrationsRan,
	}
	if specDigest, _ := op.Payload["specDigest"].(string); specDigest != "" {
		meta["specDigest"] = specDigest
	}
	if migrationJobID != "" {
		meta["migrationJobId"] = migrationJobID
	}
	return pipeline.FencedCompletedOperationResult(claim, fmt.Sprintf("%s %s (%s)", verb, spec.App, image), meta), nil
}

func (e *etcdOperatorWorkloadExecutor) executeMigrate(ctx context.Context, op *model.Operation, claim store.OperationClaim) (*pipeline.OperationResult, error) {
	spec, err := e.specForExecution(ctx, op)
	if err != nil || spec == nil {
		return pipeline.FencedFailedOperationResult(claim, "app spec unavailable"), nil
	}
	image, _ := op.Payload["image"].(string)
	regionName, _ := op.Payload["region"].(string)
	region, err := resolveOperatorRegion(spec, regionName)
	if err != nil {
		return pipeline.FencedFailedOperationResult(claim, err.Error()), nil
	}
	dbRevision := int64(0)
	if rawRev, ok := op.Payload["databaseRevision"].(float64); ok {
		dbRevision = int64(rawRev)
	} else if rawRev, ok := op.Payload["databaseRevision"].(int64); ok {
		dbRevision = rawRev
	}
	if e.rt.migrations == nil {
		return pipeline.FencedFailedOperationResult(claim, "migration runner is unavailable"), nil
	}
	jobID, err := e.rt.migrations.RunMigration(ctx, spec, image, region, dbRevision, op.ID)
	if err != nil {
		return pipeline.FencedFailedOperationResult(claim, "migration failed: "+err.Error()), nil
	}
	return pipeline.FencedCompletedOperationResult(claim, fmt.Sprintf("migrated %s (%s)", spec.App, jobID), map[string]interface{}{
		"app":              spec.App,
		"image":            image,
		"region":           region.Name,
		"migrationJobId":   jobID,
		"databaseRevision": dbRevision,
	}), nil
}
