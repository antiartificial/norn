package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
	"norn/v2/api/store"
	"norn/v2/api/worker"
)

const (
	etcdOperatorDeployKind   = "app.deploy"
	etcdOperatorRollbackKind = "app.rollback"
	etcdOperatorRestartKind  = "app.restart"
	etcdOperatorMigrateKind  = "app.migrate"

	etcdOperatorBodyLimit      = 64 << 10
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
	rt := &etcdOperatorWorkloadRuntime{
		cfg:        cfg,
		store:      operations,
		identities: identities,
		workloads:  conn,
		migrations: &nomadMigrationRunner{nomad: nomadClient},
	}
	rt.worker = worker.NewOperationWorkerForKinds(
		operations,
		&etcdOperatorWorkloadExecutor{rt: rt},
		[]string{etcdOperatorDeployKind, etcdOperatorRollbackKind, etcdOperatorRestartKind, etcdOperatorMigrateKind},
	)
	return rt, nil
}

func registerEtcdOperatorWorkloadRoutes(router chi.Router, rt *etcdOperatorWorkloadRuntime, read, write func(http.Handler) http.Handler) {
	if router == nil || rt == nil {
		return
	}
	router.With(read).Get("/api/v1/apps", rt.ListApps)
	router.With(read).Get("/api/v1/apps/{id}", rt.GetApp)
	router.With(read).Get("/api/v1/apps/{id}/operations", rt.ListAppOperations)
	router.With(read).Get("/api/v1/apps/{id}/logs", rt.StreamAppLogs)
	router.With(write).Post("/api/v1/apps/{id}/deploy", rt.DeployApp)
	router.With(write).Post("/api/v1/apps/{id}/rollback", rt.RollbackApp)
	router.With(write).Post("/api/v1/apps/{id}/restart", rt.RestartApp)
	router.With(write).Post("/api/v1/apps/{id}/migrations", rt.MigrateApp)
}

func (rt *etcdOperatorWorkloadRuntime) appStatus(ctx context.Context, spec *model.InfraSpec) model.AppStatus {
	status := model.AppStatus{Spec: spec}
	if rt.workloads == nil {
		return status
	}
	status.WorkloadConnector = rt.workloads.Name()
	if value, err := rt.workloads.Status(ctx, spec.App); err == nil {
		status.NomadStatus = value
	}
	for _, region := range spec.ResolvedRegions() {
		allocs, err := rt.workloads.Poll(ctx, spec.App, region)
		if err != nil {
			continue
		}
		for _, alloc := range allocs {
			m := connector.ToModelAllocation(alloc)
			status.Allocations = append(status.Allocations, m)
			if m.Status == "running" && m.Healthy != nil && *m.Healthy {
				status.Healthy = true
			}
		}
	}
	return status
}

func (rt *etcdOperatorWorkloadRuntime) discoverApp(app string) (*model.InfraSpec, error) {
	specs, err := model.DiscoverAllApps(rt.cfg.AppsDir)
	if err != nil {
		return nil, err
	}
	var matched *model.InfraSpec
	for _, candidate := range specs {
		if candidate.App == app {
			if matched != nil {
				return nil, fmt.Errorf("duplicate app definition for %s", app)
			}
			matched = candidate
		}
	}
	return matched, nil
}

func (rt *etcdOperatorWorkloadRuntime) ListApps(w http.ResponseWriter, r *http.Request) {
	specs, err := model.DiscoverAllApps(rt.cfg.AppsDir)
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
	spec, err := rt.discoverApp(app)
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
	Image         string `json:"image"`
	CommitSHA     string `json:"commitSha,omitempty"`
	Region        string `json:"region,omitempty"`
	RunMigrations *bool  `json:"runMigrations,omitempty"`
}

type etcdOperatorRollbackRequest struct {
	TargetOperationID string `json:"targetOperationId,omitempty"`
	Image             string `json:"image,omitempty"`
	Region            string `json:"region,omitempty"`
}

type etcdOperatorMigrateRequest struct {
	Image  string `json:"image"`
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
	accepted.Operation.AttachReceipt()
	w.Header().Set("Location", "/api/v1/operations/"+accepted.Operation.ID)
	status := http.StatusAccepted
	if accepted.Replayed {
		status = http.StatusOK
	}
	writeEtcdSourceJSON(w, status, accepted.Operation)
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
	req.Image = strings.TrimSpace(req.Image)
	req.CommitSHA = strings.TrimSpace(req.CommitSHA)
	req.Region = strings.TrimSpace(req.Region)
	if req.Image == "" {
		handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_deploy_request", "image is required")
		return
	}
	spec, err := rt.discoverApp(app)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
		return
	}
	if spec == nil || !spec.Deploy {
		handler.WriteControlProblem(w, r, http.StatusNotFound, "app_not_found", "deployable app was not found")
		return
	}
	region, err := resolveOperatorRegion(spec, req.Region)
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
	op := model.Operation{
		ID:          uuid.NewSHA1(uuid.NameSpaceURL, []byte(authority+"\x00"+actor.Subject+"\x00"+etcdOperatorDeployKind+"\x00"+app+"\x00"+key)).String(),
		Kind:        etcdOperatorDeployKind,
		App:         app,
		SagaID:      uuid.NewSHA1(uuid.NameSpaceURL, []byte("saga\x00"+authority+"\x00"+actor.Subject+"\x00"+app+"\x00"+key)).String(),
		Ref:         req.Image,
		Status:      model.OperationQueued,
		Risk:        "operator workload deployment",
		Source:      "etcd-operator-workloads",
		Message:     fmt.Sprintf("queued deploy of %s (%s) in %s", app, req.Image, region.Name),
		StartedAt:   now,
		UpdatedAt:   now,
		MaxAttempts: 1,
		Payload: map[string]interface{}{
			"app":              app,
			"image":            req.Image,
			"commitSha":        req.CommitSHA,
			"region":           region.Name,
			"nomadRegion":      region.NomadRegion,
			"runMigrations":    runMigrations,
			"databaseRevision": dbRevision,
			"databaseTargets":  dbTargets,
		},
	}
	semantics := map[string]interface{}{
		"app":              app,
		"image":            req.Image,
		"commitSha":        req.CommitSHA,
		"region":           region.Name,
		"runMigrations":    runMigrations,
		"databaseRevision": dbRevision,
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
	spec, err := rt.discoverApp(app)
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
	if targetImage == "" {
		deploys, err := rt.store.ListOperationsByKind(r.Context(), etcdOperatorDeployKind, 100)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "rollback_history_unavailable", "failed to read deploy history")
			return
		}
		targetImage, targetOpID, err = selectRollbackTarget(deploys, app, targetOpID)
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusConflict, "rollback_target_unavailable", err.Error())
			return
		}
	}
	identity := store.OperationRequestIdentity{Authority: authority, Actor: actor, Kind: etcdOperatorRollbackKind, Resource: "app/" + app, Key: key}
	now := time.Now().UTC()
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
		Payload: map[string]interface{}{
			"app":               app,
			"image":             targetImage,
			"targetOperationId": targetOpID,
			"region":            region.Name,
			"nomadRegion":       region.NomadRegion,
		},
	}
	semantics := map[string]interface{}{
		"app":               app,
		"image":             targetImage,
		"targetOperationId": targetOpID,
		"region":            region.Name,
	}
	rt.acceptOperatorOperation(w, r, identity, principal, op, semantics)
}

func selectRollbackTarget(deploys []model.Operation, app, requestedOpID string) (string, string, error) {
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
		if requestedOpID != "" && op.ID == requestedOpID {
			return img, op.ID, nil
		}
		succeeded = append(succeeded, op)
	}
	if requestedOpID != "" {
		return "", "", fmt.Errorf("succeeded deploy operation %q was not found for app %s", requestedOpID, app)
	}
	if len(succeeded) < 2 {
		return "", "", fmt.Errorf("at least two succeeded deployments are required for automatic rollback")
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
			return img, candidate.ID, nil
		}
	}
	return "", "", fmt.Errorf("no prior deployment with a different image is available for rollback")
}

func (rt *etcdOperatorWorkloadRuntime) RestartApp(w http.ResponseWriter, r *http.Request) {
	app, key, principal, actor, authority, ok := rt.requireOperatorMutation(w, r)
	if !ok {
		return
	}
	spec, err := rt.discoverApp(app)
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
	spec, err := rt.discoverApp(app)
	if err != nil {
		handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "app_discovery_failed", err.Error())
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
		Payload: map[string]interface{}{
			"app":              app,
			"image":            req.Image,
			"region":           region.Name,
			"nomadRegion":      region.NomadRegion,
			"databaseRevision": catalog.Revision,
			"databaseTargets":  dbTargets,
		},
	}
	semantics := map[string]interface{}{
		"app":              app,
		"image":            req.Image,
		"region":           region.Name,
		"databaseRevision": catalog.Revision,
	}
	rt.acceptOperatorOperation(w, r, identity, principal, op, semantics)
}

type etcdOperatorWorkloadExecutor struct {
	rt *etcdOperatorWorkloadRuntime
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
	default:
		return nil, fmt.Errorf("unsupported operator workload kind %q", op.Kind)
	}
}

func (e *etcdOperatorWorkloadExecutor) executeDeploy(ctx context.Context, op *model.Operation, claim store.OperationClaim, isRollback bool) (*pipeline.OperationResult, error) {
	spec, err := e.rt.discoverApp(op.App)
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
	desiredReplicas, _ := e.rt.store.DesiredReplicaCounts(ctx, spec.App, region.Name)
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
	if migrationJobID != "" {
		meta["migrationJobId"] = migrationJobID
	}
	return pipeline.FencedCompletedOperationResult(claim, fmt.Sprintf("%s %s (%s)", verb, spec.App, image), meta), nil
}

func (e *etcdOperatorWorkloadExecutor) executeMigrate(ctx context.Context, op *model.Operation, claim store.OperationClaim) (*pipeline.OperationResult, error) {
	spec, err := e.rt.discoverApp(op.App)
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
