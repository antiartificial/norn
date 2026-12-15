package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"norn/v2/api/fleet"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/model"
	"norn/v2/api/pipeline"
	"norn/v2/api/store"
)

var (
	fleetCommitSHARe      = regexp.MustCompile(`^[0-9a-f]{40}$`)
	fleetPlanSHARe        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	fleetEvidenceDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

var fleetReconciliationPhases = lifecycle.Phases(lifecycle.V3, true)

type documentValidationRequest struct {
	Document      string `json:"document"`
	FleetDocument string `json:"fleetDocument,omitempty"`
}

func (h *Handler) ValidateFleetDocument(w http.ResponseWriter, r *http.Request) {
	var request documentValidationRequest
	if err := decodeControlJSONLimit(w, r, &request, maxDocumentValidationJSONBody); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_validation_request", err.Error())
		return
	}
	if strings.TrimSpace(request.Document) == "" {
		WriteControlProblem(w, r, http.StatusBadRequest, "validation_document_required", "document is required")
		return
	}
	if len(request.Document) > maxValidationDocumentBytes {
		WriteControlProblem(w, r, http.StatusBadRequest, "validation_document_too_large", "document must not exceed 65,536 bytes")
		return
	}
	_, report := fleet.ParseAndValidate([]byte(request.Document))
	writeJSON(w, report)
}

func (h *Handler) ValidateInfraSpecDocument(w http.ResponseWriter, r *http.Request) {
	var request documentValidationRequest
	if err := decodeControlJSONLimit(w, r, &request, maxDocumentValidationJSONBody); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_validation_request", err.Error())
		return
	}
	if strings.TrimSpace(request.Document) == "" {
		WriteControlProblem(w, r, http.StatusBadRequest, "validation_document_required", "document is required")
		return
	}
	if len(request.Document) > maxValidationDocumentBytes || len(request.FleetDocument) > maxValidationDocumentBytes {
		WriteControlProblem(w, r, http.StatusBadRequest, "validation_document_too_large", "document and fleetDocument must each not exceed 65,536 bytes")
		return
	}
	spec, err := model.ParseInfraSpecDocument([]byte(request.Document))
	if err != nil {
		writeJSON(w, model.ValidationResult{SchemaVersion: "norn.validation-report/v1", DocumentKind: "infraspec", Valid: false, Findings: []model.ValidationFinding{{Severity: "error", Code: "infraspec.document.decode-failed", Field: "document", Message: err.Error(), Remediation: "Fix YAML syntax and unknown fields."}}})
		return
	}
	options := model.ValidationOptions{NetworkMode: "local", StrictSecrets: r.URL.Query().Get("strictSecrets") == "true"}
	if h.cfg != nil {
		options.NetworkMode = h.cfg.NetworkMode
		options.StrictSecrets = options.StrictSecrets || h.cfg.StrictSecrets
	}
	report := model.ValidateSpecWithOptions(spec, options)
	report.SchemaVersion = "norn.validation-report/v1"
	report.DocumentKind = "infraspec"
	if strings.TrimSpace(request.FleetDocument) != "" {
		config, fleetReport := fleet.ParseAndValidate([]byte(request.FleetDocument))
		if !fleetReport.Valid {
			report.Valid = false
			for _, finding := range fleetReport.Findings {
				if finding.Severity == "error" {
					report.Findings = append(report.Findings, model.ValidationFinding{Severity: "error", Code: "infraspec.fleet-context.invalid", Field: "fleetDocument." + finding.Field, Message: finding.Message, Remediation: finding.Remediation})
				}
			}
		} else {
			fleet.ValidateInfraSpec(spec, config, report)
		}
	}
	writeJSON(w, report)
}

func (h *Handler) FleetInventory(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
		return
	}
	inventory, err := h.loadFleetInventory()
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_config_read_failed", "failed to read configured fleet document")
		return
	}
	writeJSON(w, inventory)
}

func (h *Handler) loadFleetInventory() (*fleet.Inventory, error) {
	path := ""
	if h.cfg != nil {
		path = strings.TrimSpace(h.cfg.FleetConfig)
	}
	// Source is intentionally a stable logical identifier, never the configured
	// checkout path. Fleet inventory is an authenticated API response and must
	// not disclose control-plane filesystem layout.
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
	config, report := fleet.ParseAndValidate(document)
	inventory.Digest = fleet.Digest(document)
	inventory.Document = config
	inventory.Validation = report
	if config != nil {
		inventory.NodePools = config.NodePools
	}
	return inventory, nil
}

func (h *Handler) PlanFleetCapacity(w http.ResponseWriter, r *http.Request) {
	_, ok := requireControlScope(w, r, ScopeAPIWrite)
	if !ok {
		return
	}
	if h.db == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_plan_store_unavailable", "durable operation storage is unavailable")
		return
	}
	var request fleet.PlanRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_request", err.Error())
		return
	}
	if len(request.Reason) > 1000 {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_request", "reason must not exceed 1000 characters")
		return
	}
	if request.Size != "" {
		request.Size = strings.TrimSpace(request.Size)
		if request.Size == "" {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_request", "size must not be blank")
			return
		}
	}
	if request.Strategy != "" {
		request.Strategy = strings.TrimSpace(request.Strategy)
		if request.Strategy == "" {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_request", "strategy must not be blank")
			return
		}
	}
	request.Reason = strings.TrimSpace(request.Reason)
	poolName := chi.URLParam(r, "pool")
	if !validAppIDRe.MatchString(poolName) {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_request", "node pool name is invalid")
		return
	}
	enqueue, ok := h.pipelineEnqueueRequest(w, r, r.Header.Get("Idempotency-Key"), map[string]interface{}{
		"action": "fleet.capacity-plan", "pool": poolName, "request": request,
	})
	if !ok {
		return
	}
	if replayed, found, resolveErr := h.resolveFleetCapacityPlanReplay(r.Context(), enqueue, poolName); resolveErr != nil {
		writeOperationAcceptanceError(w, r, resolveErr)
		return
	} else if found {
		replayed.AttachReceipt()
		writeJSON(w, replayed)
		return
	}
	inventory, err := h.loadFleetInventory()
	if err != nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_config_read_failed", "failed to read configured fleet document")
		return
	}
	if !inventory.Configured || inventory.Document == nil {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_not_configured", "set NORN_FLEET_CONFIG to a checked-out norn-fleet Cluster document")
		return
	}
	if inventory.Validation == nil || !inventory.Validation.Valid {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_config_invalid", "fleet document must pass validation before planning")
		return
	}
	current, ok := inventory.NodePools[poolName]
	if !ok {
		WriteControlProblem(w, r, http.StatusNotFound, "fleet_node_pool_not_found", "node pool not found")
		return
	}
	signingKey := ""
	if h.cfg != nil {
		signingKey = h.cfg.AuditSigningKey
	}
	plan, planErr := buildCapacityPlan(inventory, poolName, current, request, signingKey)
	if planErr != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "fleet_plan_unsafe", planErr.Error())
		return
	}
	now := time.Now().UTC()
	finished := now
	payloadBytes, _ := json.Marshal(plan)
	var payload map[string]interface{}
	_ = json.Unmarshal(payloadBytes, &payload)
	op := model.Operation{ID: plan.ID, Kind: "fleet.capacity-plan", Ref: poolName, Status: model.OperationSucceeded, Risk: "read-only infrastructure capacity plan; Git review and protected apply remain required", Source: "control-api", Message: "capacity plan recorded; no provider mutation performed", Payload: payload, Metadata: map[string]interface{}{"planId": plan.ID, "planDigest": plan.Digest, "signature": plan.Signature}, StartedAt: now, UpdatedAt: now, FinishedAt: &finished, MaxAttempts: 1}
	accepted, err := h.pipeline.QueueOperation(r.Context(), op, enqueue)
	if err != nil {
		if replayed, found, _ := h.resolveFleetCapacityPlanReplay(r.Context(), enqueue, poolName); found {
			replayed.AttachReceipt()
			writeJSON(w, replayed)
			return
		}
		writeOperationAcceptanceError(w, r, err)
		return
	}
	accepted.Operation.AttachReceipt()
	w.Header().Set("Location", "/api/v1/operations/"+accepted.Operation.ID)
	if accepted.Replayed {
		writeJSON(w, accepted.Operation)
		return
	}
	writeJSONStatus(w, http.StatusCreated, accepted.Operation)
}

func (h *Handler) resolveFleetCapacityPlanReplay(ctx context.Context, request pipeline.EnqueueRequest, poolName string) (model.Operation, bool, error) {
	accepted, err := h.pipeline.ResolveEnqueue(ctx, request, "fleet.capacity-plan", poolName)
	if errors.Is(err, store.ErrAcceptanceNotFound) {
		return model.Operation{}, false, nil
	}
	if err != nil {
		return model.Operation{}, false, err
	}
	if !acceptedRequestMatches(accepted, request) || accepted.Operation.Kind != "fleet.capacity-plan" || accepted.Operation.Ref != poolName {
		return model.Operation{}, false, &store.AcceptanceConflictError{Identity: store.OperationRequestIdentity{Kind: "fleet.capacity-plan", Resource: poolName}}
	}
	plan, planErr := typedCapacityPlan(&accepted.Operation)
	if planErr != nil || plan.Pool != poolName || !h.verifyCapacityPlan(plan) {
		return model.Operation{}, false, &store.AcceptanceSignatureError{Err: fmt.Errorf("accepted fleet capacity plan failed portable integrity verification")}
	}
	return accepted.Operation, true, nil
}

func (h *Handler) ListFleetPlans(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
		return
	}
	if h.db == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_plan_store_unavailable", "durable operation storage is unavailable")
		return
	}
	limit := 50
	ops, err := h.db.ListOperations(r.Context(), store.OperationFilter{Kind: "fleet.capacity-plan", Limit: limit})
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_plan_read_failed", "failed to read capacity plans")
		return
	}
	if ops == nil {
		ops = []model.Operation{}
	}
	for index := range ops {
		ops[index].AttachReceipt()
	}
	writeJSON(w, map[string]interface{}{"plans": ops, "count": len(ops)})
}

func (h *Handler) ListFleetReconciliations(w http.ResponseWriter, r *http.Request) {
	// The executor lane (plan-5-7 E2) is chosen by the principal and checks
	// the device platform; every other principal keeps requireFleetReadScope.
	var principal AccessPrincipal
	var ok bool
	if candidate, present := AccessPrincipalFromRequest(r); present && (IsFleetExecutorPrincipal(candidate) || isFleetAttemptCredential(candidate)) {
		principal, ok = h.requireFleetRunnerOrAttemptPrincipal(w, r)
	} else {
		principal, ok = requireFleetReadScope(w, r)
	}
	if !ok {
		return
	}
	if h.db == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_reconciliation_store_unavailable", "durable operation storage is unavailable")
		return
	}
	planID := chi.URLParam(r, "planID")
	if _, err := uuid.Parse(planID); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_id", "plan ID must be a UUID")
		return
	}
	plan, err := h.db.GetOperation(r.Context(), planID)
	if err == pgx.ErrNoRows || (err == nil && plan.Kind != "fleet.capacity-plan") {
		WriteControlProblem(w, r, http.StatusNotFound, "fleet_plan_not_found", "fleet capacity plan not found")
		return
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_plan_read_failed", "failed to read fleet capacity plan")
		return
	}
	// An executor principal has no plan read: it may read only the evidence
	// of an attempt it owns (runnerBoundRead below, executor branch of
	// fleetRunnerPrincipalOwnsAttempt).
	if !IsFleetExecutorPrincipal(principal) && !isFleetAttemptCredential(principal) && !h.fleetPlanReadable(r, plan) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_plan_read_forbidden", "workload token may read only its own approved fleet plan")
		return
	}
	attemptID := strings.TrimSpace(r.URL.Query().Get("attemptId"))
	runnerBoundRead := fleetRunnerReconciliationReadNeedsAttemptID(principal)
	if runnerBoundRead {
		if attemptID == "" {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "a Fleet runner must name its durable attempt to read reconciliation evidence")
			return
		}
		if _, parseErr := uuid.Parse(attemptID); parseErr != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_attempt_id", "attemptId must be a UUID")
			return
		}
		attempt, attemptErr := h.db.GetFleetRunnerAttempt(r.Context(), attemptID)
		if attemptErr == pgx.ErrNoRows || (attemptErr == nil && attempt.PlanID != planID) {
			WriteControlProblem(w, r, http.StatusNotFound, "fleet_runner_attempt_not_found", "fleet runner attempt not found for this plan")
			return
		}
		if attemptErr != nil {
			WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to read fleet runner attempt")
			return
		}
		if !fleetRunnerCanReadAttemptEvidence(principal, attempt) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "only the bound GitHub Actions runner may read this attempt's reconciliation evidence")
			return
		}
	}
	ops, err := h.db.ListOperations(r.Context(), store.OperationFilter{Kind: "fleet.reconciliation", Ref: planID, Limit: 100})
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_reconciliation_read_failed", "failed to read reconciliation checkpoints")
		return
	}
	if runnerBoundRead {
		ops = filterFleetReconciliationsForAttempt(ops, attemptID)
	}
	for index := range ops {
		ops[index].AttachReceipt()
	}
	preventSensitiveResponseCaching(w)
	writeJSON(w, map[string]interface{}{"schemaVersion": fleet.ReconciliationSchemaVersion, "planId": planID, "reconciliations": ops, "count": len(ops)})
}

func filterFleetReconciliationsForAttempt(ops []model.Operation, attemptID string) []model.Operation {
	filtered := make([]model.Operation, 0, len(ops))
	for index := range ops {
		boundID, _ := ops[index].Payload["attemptId"].(string)
		if boundID == attemptID {
			filtered = append(filtered, ops[index])
		}
	}
	return filtered
}

func fleetRunnerReconciliationReadNeedsAttemptID(principal AccessPrincipal) bool {
	return !principal.Allows(ScopeAPIRead)
}

func (h *Handler) RecordFleetReconciliation(w http.ResponseWriter, r *http.Request) {
	// Lane by principal (plan-5-7 E2): an executor principal on a
	// fleet-executor device, or exactly the GitHub lane's requireFleetOperateScope.
	principal, ok := h.requireFleetRunnerOrAttemptPrincipal(w, r)
	if !ok {
		return
	}
	executorLane := IsFleetExecutorPrincipal(principal) || isFleetAttemptCredential(principal)
	if h.db == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_reconciliation_store_unavailable", "durable operation storage is unavailable")
		return
	}
	planID := chi.URLParam(r, "planID")
	if _, err := uuid.Parse(planID); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_id", "plan ID must be a UUID")
		return
	}
	plan, err := h.db.GetOperation(r.Context(), planID)
	if err == pgx.ErrNoRows || (err == nil && plan.Kind != "fleet.capacity-plan") {
		WriteControlProblem(w, r, http.StatusNotFound, "fleet_plan_not_found", "fleet capacity plan not found")
		return
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_plan_read_failed", "failed to read fleet capacity plan")
		return
	}
	if principal.CI != nil && !h.fleetPlanReadable(r, plan) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_plan_read_forbidden", "fleet workload token is not bound to this approved plan")
		return
	}
	if executorLane {
		// The executor lane records evidence only for a converge plan that
		// verifies under the converge-aware verifier.
		if !h.fleetConvergePlanVerified(plan) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_plan_invalid", "converge plan failed integrity verification")
			return
		}
	} else {
		typedPlan, planErr := typedCapacityPlan(plan)
		if planErr != nil || !h.verifyCapacityPlan(typedPlan) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_plan_invalid", "fleet capacity plan failed portable integrity verification")
			return
		}
	}
	var request fleet.ReconciliationRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_reconciliation", err.Error())
		return
	}
	request.Message = strings.TrimSpace(request.Message)
	if err := validateFleetReconciliationRequest(request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_reconciliation", err.Error())
		return
	}
	idempotencyHeader := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if len(idempotencyHeader) > 200 {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_idempotency_key", "Idempotency-Key must not exceed 200 characters")
		return
	}
	generatedKey, _ := fleetReconciliationIdempotency(principal, planID, idempotencyHeader, request)
	if idempotencyHeader == "" {
		idempotencyHeader = generatedKey
	}
	var boundAttempt *model.FleetRunnerAttempt
	if request.AttemptID != "" {
		attempt, lookupErr := h.db.GetFleetRunnerAttempt(r.Context(), request.AttemptID)
		if lookupErr == pgx.ErrNoRows {
			WriteControlProblem(w, r, http.StatusNotFound, "fleet_runner_attempt_not_found", "fleet runner attempt not found")
			return
		}
		if lookupErr != nil {
			WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to read fleet runner attempt")
			return
		}
		if attempt.PlanID != planID || attempt.CommitSHA != request.CommitSHA || attempt.PlanSHA256 != request.PlanSHA256 {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_binding_conflict", "checkpoint does not match the attempt's reviewed input")
			return
		}
		if !fleetRunnerPrincipalOwnsAttempt(principal, attempt) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "only the bound GitHub Actions runner may record this attempt's reconciliation evidence")
			return
		}
		boundAttempt = attempt
	}
	if h.pipeline == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "operation_acceptance_unavailable", "durable signed operation acceptance is unavailable")
		return
	}
	enqueue, ok := h.pipelineEnqueueRequest(w, r, idempotencyHeader, map[string]interface{}{
		"action": "fleet.reconciliation", "planId": planID, "request": request,
	})
	if !ok {
		return
	}
	if executorLane {
		// validateFleetReconciliationRequest requires attemptId, so
		// boundAttempt is set. Ownership was checked against the attempt's
		// device above; the store
		// re-checks these immutable identifiers on the locked attempt row.
		enqueue.FleetReconciliation = &store.FleetReconciliationAdmission{
			PlanID: planID, AttemptID: request.AttemptID, RequireActiveAttempt: true,
			RunnerAttemptID: boundAttempt.RunnerAttemptID, WorkflowURL: boundAttempt.WorkflowURL,
		}
	} else {
		enqueue.FleetReconciliation = &store.FleetReconciliationAdmission{
			PlanID: planID, AttemptID: request.AttemptID, RequireActiveAttempt: true,
			RunnerAttemptID: canonicalRunnerAttemptID(principal.CI),
			WorkflowURL:     canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID),
		}
	}
	if replayed, found, resolveErr := h.resolveFleetReconciliationReplay(r.Context(), enqueue, planID); resolveErr != nil {
		writeOperationAcceptanceError(w, r, resolveErr)
		return
	} else if found {
		replayed.AttachReceipt()
		writeJSON(w, replayed)
		return
	}
	if boundAttempt != nil && (boundAttempt.CurrentPhase != request.Phase || (boundAttempt.Status != model.FleetRunnerAttemptQueued && boundAttempt.Status != model.FleetRunnerAttemptRunning)) {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_binding_conflict", "checkpoint does not match a live attempt's plan or phase")
		return
	}
	now := time.Now().UTC()
	finished := now
	payloadBytes, _ := json.Marshal(request)
	var payload map[string]interface{}
	_ = json.Unmarshal(payloadBytes, &payload)
	status := model.OperationSucceeded
	if request.Status == "failed" {
		status = model.OperationFailed
	}
	op := model.Operation{
		ID: uuid.NewString(), Kind: "fleet.reconciliation", Ref: planID, Status: status,
		Risk: "append-only infrastructure reconciliation evidence", Source: "fleet-runner",
		Message: request.Message, Payload: payload,
		Metadata:  map[string]interface{}{},
		StartedAt: now, UpdatedAt: now, FinishedAt: &finished, MaxAttempts: 1,
	}
	if op.Message == "" {
		op.Message = request.Phase + " " + request.Status
	}
	accepted, err := h.pipeline.QueueOperation(r.Context(), op, enqueue)
	if err != nil {
		if replayed, found, _ := h.resolveFleetReconciliationReplay(r.Context(), enqueue, planID); found {
			replayed.AttachReceipt()
			writeJSON(w, replayed)
			return
		}
		writeOperationAcceptanceError(w, r, err)
		return
	}
	accepted.Operation.AttachReceipt()
	w.Header().Set("Location", "/api/v1/operations/"+accepted.Operation.ID)
	if accepted.Replayed {
		writeJSON(w, accepted.Operation)
		return
	}
	writeJSONStatus(w, http.StatusCreated, accepted.Operation)
}

func (h *Handler) resolveFleetReconciliationReplay(ctx context.Context, request pipeline.EnqueueRequest, planID string) (model.Operation, bool, error) {
	accepted, err := h.pipeline.ResolveEnqueue(ctx, request, "fleet.reconciliation", planID)
	if errors.Is(err, store.ErrAcceptanceNotFound) {
		return model.Operation{}, false, nil
	}
	if err != nil {
		return model.Operation{}, false, err
	}
	if !acceptedRequestMatches(accepted, request) || accepted.Operation.Kind != "fleet.reconciliation" || accepted.Operation.Ref != planID {
		return model.Operation{}, false, &store.AcceptanceConflictError{Identity: store.OperationRequestIdentity{Kind: "fleet.reconciliation", Resource: planID}}
	}
	return accepted.Operation, true, nil
}

func validateActiveFleetAttemptEvidence(attempt fleet.RunnerAttempt, request fleet.ReconciliationRequest, now time.Time) error {
	if attempt.Status != "queued" && attempt.Status != "running" {
		return fmt.Errorf("runner attempt is %s and cannot record reconciliation evidence", attempt.Status)
	}
	if !attempt.HeartbeatExpiresAt.After(now) {
		return fmt.Errorf("runner attempt heartbeat lease has expired")
	}
	if request.Phase != attempt.CurrentPhase {
		return fmt.Errorf("reconciliation phase %s does not match current runner phase %s", request.Phase, attempt.CurrentPhase)
	}
	return nil
}

func validateFleetReconciliationRequest(request fleet.ReconciliationRequest) error {
	if request.SchemaVersion != fleet.ReconciliationSchemaVersion {
		return fmt.Errorf("schemaVersion must be %q", fleet.ReconciliationSchemaVersion)
	}
	if !lifecycle.ValidPhase(request.Phase) {
		return fmt.Errorf("phase is not supported")
	}
	if request.Status != "succeeded" && request.Status != "failed" {
		return fmt.Errorf("status must be succeeded or failed")
	}
	if !fleetCommitSHARe.MatchString(request.CommitSHA) {
		return fmt.Errorf("commitSha must be a lowercase 40-character Git SHA")
	}
	if !fleetPlanSHARe.MatchString(request.PlanSHA256) {
		return fmt.Errorf("planSha256 must be a lowercase SHA-256 digest")
	}
	if !fleetEvidenceDigestRe.MatchString(request.EvidenceDigest) {
		return fmt.Errorf("evidenceDigest must use sha256:<64 lowercase hex characters>")
	}
	if !fleet.ValidIngressInventoryCheckpoint(request) {
		return fmt.Errorf("ingress inventory must match its digest and a successful nodes_configured phase")
	}
	if strings.TrimSpace(request.AttemptID) == "" {
		return fmt.Errorf("attemptId is required for protected reconciliation evidence")
	}
	if _, err := uuid.Parse(request.AttemptID); err != nil {
		return fmt.Errorf("attemptId must be a UUID")
	}
	if request.StateSerial < 0 {
		return fmt.Errorf("stateSerial cannot be negative")
	}
	if request.Status == "succeeded" && request.Phase == "infrastructure_applied" && request.StateSerial == 0 {
		return fmt.Errorf("successful infrastructure_applied evidence requires a positive stateSerial")
	}
	if len(request.Message) > 1000 {
		return fmt.Errorf("message must not exceed 1000 characters")
	}
	if request.Phase == "postchange_verified" && request.Status == "succeeded" {
		single := request.ObservedProtectedApplyPoststate != nil || request.ProtectedApplyTerminalDigest != ""
		whole := request.ObservedProtectedFleetApplyPoststate != nil || request.ProtectedFleetApplyTerminalDigest != ""
		if single == whole {
			return fmt.Errorf("successful postchange_verified evidence requires exactly one protected terminal form")
		}
		if single && (!request.ObservedProtectedApplyPoststate.Valid() || !fleetEvidenceDigestRe.MatchString(request.ProtectedApplyTerminalDigest)) {
			return fmt.Errorf("single-target postchange_verified evidence differs")
		}
		if whole && (!request.ObservedProtectedFleetApplyPoststate.Valid() || !fleetEvidenceDigestRe.MatchString(request.ProtectedFleetApplyTerminalDigest)) {
			return fmt.Errorf("whole-fleet postchange_verified evidence differs")
		}
	} else if request.ObservedProtectedApplyPoststate != nil || request.ProtectedApplyTerminalDigest != "" ||
		request.ObservedProtectedFleetApplyPoststate != nil || request.ProtectedFleetApplyTerminalDigest != "" {
		return fmt.Errorf("protected apply poststate and terminal digest are valid only for successful postchange_verified evidence")
	}
	if request.AttemptID != "" {
		if _, err := uuid.Parse(request.AttemptID); err != nil {
			return fmt.Errorf("attemptId must be a UUID")
		}
	}
	return nil
}

func validateFleetReconciliationTransition(plan *model.Operation, existing []model.Operation, request fleet.ReconciliationRequest) error {
	phases := fleetRunnerPhases(fleetPlanRequiresDrain(plan))
	phaseIndex := -1
	for index, phase := range phases {
		if request.Phase == phase {
			phaseIndex = index
			break
		}
	}
	if phaseIndex < 0 {
		return fmt.Errorf("phase is not valid for this fleet plan")
	}
	succeeded := map[string]bool{}
	for _, op := range existing {
		commit, _ := op.Payload["commitSha"].(string)
		planSHA, _ := op.Payload["planSha256"].(string)
		if commit != request.CommitSHA || planSHA != request.PlanSHA256 {
			return fmt.Errorf("checkpoint binding differs from the existing reconciliation")
		}
		if op.Status != model.OperationSucceeded {
			continue
		}
		phase, _ := op.Payload["phase"].(string)
		succeeded[phase] = true
	}
	if request.Status == "failed" || succeeded[request.Phase] {
		return nil
	}
	if phaseIndex > 0 && !succeeded[phases[phaseIndex-1]] {
		required := phases[phaseIndex-1]
		return fmt.Errorf("phase %s requires successful %s evidence", request.Phase, required)
	}
	return nil
}

func fleetPlanRequiresDrain(plan *model.Operation) bool {
	if plan == nil {
		return false
	}
	action, _ := plan.Payload["action"].(string)
	current, _ := plan.Payload["current"].(map[string]interface{})
	proposed, _ := plan.Payload["proposed"].(map[string]interface{})
	currentDesired := numberAsFloat64(current["desired"])
	proposedDesired := numberAsFloat64(proposed["desired"])
	return lifecycle.RequiresDrain(action, currentDesired, proposedDesired)
}

func numberAsFloat64(value interface{}) float64 {
	switch typed := value.(type) {
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	case float64:
		return typed
	default:
		return 0
	}
}

func fleetReconciliationIdempotency(principal AccessPrincipal, planID, key string, request fleet.ReconciliationRequest) (string, string) {
	requestBytes, _ := json.Marshal(request)
	requestSum := sha256.Sum256(requestBytes)
	requestDigest := "sha256:" + hex.EncodeToString(requestSum[:])
	if key == "" {
		key = request.Phase + ":" + requestDigest
	}
	identity := principal.TokenID
	if identity == "" {
		identity = principal.Subject
	}
	keySum := sha256.Sum256([]byte("fleet.reconciliation\x00" + identity + "\x00" + planID + "\x00" + key))
	return "fleet.reconciliation:" + hex.EncodeToString(keySum[:]), requestDigest
}

func matchesFleetReconciliationRequest(op *model.Operation, requestDigest string) bool {
	if op == nil || op.Kind != "fleet.reconciliation" {
		return false
	}
	stored, _ := op.Metadata["requestDigest"].(string)
	return stored == requestDigest
}

func buildCapacityPlan(inventory *fleet.Inventory, poolName string, current fleet.NodePool, request fleet.PlanRequest, signingKey string) (*fleet.CapacityPlan, error) {
	if request.ProtectedApplyPrestate != nil || request.ProtectedApplyTransitionRule != nil {
		return nil, fmt.Errorf("single-target protected apply prestate requires the etcd Fleet controller")
	}
	form, err := request.ProtectedTerminalForm()
	if err != nil {
		return nil, err
	}
	if form == "whole-fleet" && signingKey == "" {
		return nil, fmt.Errorf("whole-fleet protected apply plan requires an audit signing key")
	}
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
	strategy := request.Strategy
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
	if signingKey == "" {
		findings = append(findings, fleet.Finding{Severity: "warning", Code: "fleet.plan.unsigned-development", Field: "signature", Message: "plan is durable but unsigned because NORN_AUDIT_SIGNING_KEY is not configured", Remediation: "Production mode requires an audit signing key."})
	}
	id := uuid.NewString()
	plan := &fleet.CapacityPlan{SchemaVersion: "norn.fleet-capacity-plan/v1", ID: id, Cluster: inventory.Document.Cluster.Name, Pool: poolName, Current: current, Proposed: proposed, Action: action, Strategy: strategy, Reason: strings.TrimSpace(request.Reason), SourceDigest: inventory.Digest, WorkflowURL: inventory.Document.Metadata.WorkflowURL, TemporaryRunnerSSH: request.TemporaryRunnerSSH, ProtectedFleetApplyPrestate: request.ProtectedFleetApplyPrestate, ProtectedFleetApplyRule: request.ProtectedFleetApplyRule, Findings: findings}
	sort.SliceStable(plan.Findings, func(i, j int) bool { return plan.Findings[i].Code < plan.Findings[j].Code })
	unsigned, _ := canonicalCapacityPlan(plan)
	sum := sha256.Sum256(unsigned)
	plan.Digest = "sha256:" + hex.EncodeToString(sum[:])
	if signingKey != "" {
		mac := hmac.New(sha256.New, []byte(signingKey))
		_, _ = mac.Write([]byte(plan.Digest))
		plan.Signature = "hmac-sha256:" + hex.EncodeToString(mac.Sum(nil))
	}
	return plan, nil
}

func canonicalCapacityPlan(plan *fleet.CapacityPlan) ([]byte, error) {
	canonical := *plan
	canonical.Digest = ""
	canonical.Signature = ""
	canonical.Findings = append([]fleet.Finding(nil), plan.Findings...)
	sort.SliceStable(canonical.Findings, func(i, j int) bool { return canonical.Findings[i].Code < canonical.Findings[j].Code })
	return json.Marshal(canonical)
}
