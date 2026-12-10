package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"norn/v2/api/config"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/executor"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/githubapp"
	"norn/v2/api/model"
	"norn/v2/api/pipeline"
	"norn/v2/api/store"
)

// EtcdFleetRunnerHandler shares the PG route's request and identity validators
// while admitting all mutations through the etcd signed operation aggregate.
// The normal Fleet router registers these routes only with a complete
// protected-dispatch bridge and externally fenced recovery contract.
type EtcdFleetRunnerHandler struct {
	operations *etcdstore.V3OperationStore
	control    *Handler
	github     fleetApplyRunObserver
	devices    fleetExecutorDeviceLookup
	// startVerifier re-verifies a fresh executor start's commit (nil: none).
	startVerifier FleetExecutorStartVerifier
}

// fleetExecutorDeviceLookup is the live-device read behind the executor lane's
// platform check (the PG handler's ActiveAccessDevice).
type fleetExecutorDeviceLookup interface {
	ActiveAccessDevice(ctx context.Context, id string) (*store.AccessDevice, error)
}

// WithDeviceLookup wires the device lookup the executor lane needs. Without it
// every executor principal is refused (fail closed), so the GitHub lane is
// unaffected.
func (h *EtcdFleetRunnerHandler) WithDeviceLookup(devices fleetExecutorDeviceLookup) *EtcdFleetRunnerHandler {
	h.devices = devices
	return h
}

type fleetApplyRunObserver interface {
	ObserveApplyRunAttempt(context.Context, string, string, bool, *githubapp.Dispatch, string, int64) (*githubapp.ApplyRunObservation, error)
}

func NewEtcdFleetRunnerHandler(cfg *config.Config, operations *etcdstore.V3OperationStore, githubClients ...fleetApplyRunObserver) *EtcdFleetRunnerHandler {
	var github fleetApplyRunObserver
	if len(githubClients) == 1 {
		github = githubClients[0]
	}
	return &EtcdFleetRunnerHandler{operations: operations, control: &Handler{cfg: cfg, operationStore: operations, pipeline: &pipeline.Pipeline{OperationStore: operations}}, github: github}
}

func (h *EtcdFleetRunnerHandler) plan(w http.ResponseWriter, r *http.Request) (*model.Operation, bool) {
	if h == nil || h.operations == nil || h.control == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_store_unavailable", "durable Fleet runner storage is unavailable")
		return nil, false
	}
	id := chi.URLParam(r, "planID")
	if _, err := uuid.Parse(id); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_id", "plan ID must be a UUID")
		return nil, false
	}
	plan, err := h.operations.GetOperation(r.Context(), id)
	if errors.Is(err, etcdstore.ErrNotFound) || (err == nil && plan.Kind != "fleet.capacity-plan") {
		WriteControlProblem(w, r, http.StatusNotFound, "fleet_plan_not_found", "fleet capacity plan not found")
		return nil, false
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_plan_read_failed", "fleet capacity plan could not be read")
		return nil, false
	}
	typed, err := typedCapacityPlan(plan)
	if err != nil || !h.control.verifyCapacityPlan(typed) || plan.Status != model.OperationSucceeded {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_plan_invalid", "fleet capacity plan failed portable integrity verification")
		return nil, false
	}
	return plan, true
}

func (h *EtcdFleetRunnerHandler) workload(w http.ResponseWriter, r *http.Request) (AccessPrincipal, bool) {
	principal, ok := requireFleetRunnerPrincipal(w, r)
	if !ok || principal.Source != AccessPrincipalSourceManagedToken || principal.TokenID == "" {
		if ok {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_oidc_required", "a durable GitHub Actions workload token is required")
		}
		return AccessPrincipal{}, false
	}
	return principal, true
}

func (h *EtcdFleetRunnerHandler) enqueue(r *http.Request, principal AccessPrincipal, key string, semantics map[string]interface{}) (pipeline.EnqueueRequest, error) {
	key = strings.TrimSpace(key)
	if key == "" || len(key) > 200 {
		return pipeline.EnqueueRequest{}, fmt.Errorf("a non-empty Idempotency-Key of at most 200 characters is required")
	}
	authority, err := h.operations.Authority(r.Context())
	if err != nil {
		return pipeline.EnqueueRequest{}, err
	}
	return pipeline.EnqueueRequest{Authority: authority, Actor: store.OperationActor{Issuer: "github-actions", Subject: canonicalRunnerAttemptID(principal.CI)}, Key: key, Audit: store.AcceptanceAuditContext{CredentialID: principal.TokenID, Source: "etcd-fleet-runner", Scopes: append([]string(nil), principal.Scopes...)}, Semantics: semantics}, nil
}

func (h *EtcdFleetRunnerHandler) Create(w http.ResponseWriter, r *http.Request) {
	// The lane is chosen by principal (and, for the executor lane, the live
	// device's platform) before anything else is read. The executor lane never
	// reaches the GitHub-lane code below, and skips its dispatch preparation
	// read (final-review m1).
	if executorPrincipal, ok := AccessPrincipalFromRequest(r); ok && IsFleetExecutorPrincipal(executorPrincipal) {
		h.startExecutorAttempt(w, r, executorPrincipal)
		return
	}
	principal, ok := h.workload(w, r)
	if !ok {
		return
	}
	plan, ok := h.plan(w, r)
	if !ok {
		return
	}
	var request fleet.RunnerAttemptCreateRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_attempt", err.Error())
		return
	}
	if err := validateRunnerAttemptCreate(request); err != nil || request.WorkflowURL != canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID) || request.RunnerAttemptID != canonicalRunnerAttemptID(principal.CI) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_identity_mismatch", "runner request does not match the verified workflow identity")
		return
	}
	admission := &store.FleetRunnerAttemptAdmission{PlanID: plan.ID, AttemptID: uuid.NewString(), RunnerAttemptID: request.RunnerAttemptID, CommitSHA: request.CommitSHA, PlanSHA256: request.PlanSHA256, WorkflowURL: request.WorkflowURL, DispatchNonceSHA256: hashFleetDispatchNonce(request.DispatchNonce), SourceDispatchRunID: request.SourceDispatchRunID, Resume: request.Resume, HeartbeatTimeoutSeconds: request.HeartbeatTimeoutSeconds, WorkloadIntent: principal.CI.Intent, WorkloadRunID: principal.CI.RunID, WorkloadSHA: principal.CI.SHA}
	attempts, err := h.operations.ListFleetRunnerAttempts(r.Context(), plan.ID)
	if err != nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_read_failed", "existing runner attempts could not be read")
		return
	}
	for index := range attempts {
		item := &attempts[index]
		if item.RunnerAttemptID == request.RunnerAttemptID && item.CommitSHA == request.CommitSHA && item.PlanSHA256 == request.PlanSHA256 && item.WorkflowURL == request.WorkflowURL {
			// An exact runner identity is necessary but not sufficient for a
			// replay: keep the one-time dispatch proof, source run, and recovery
			// shape bound to the immutable server records as well.
			binding, bindingErr := h.operations.GetFleetRunnerDispatch(r.Context(), plan.ID)
			preparation, preparationErr := h.operations.GetFleetGitHubDispatchPreparation(r.Context(), plan.ID)
			expectedIntent := "apply"
			if item.Attempt > 1 {
				expectedIntent = "recover"
			}
			workloadSHA := fleetReplayWorkloadSHA(item)
			if bindingErr != nil || preparationErr != nil || admission.DispatchNonceSHA256 != preparation.DispatchNonceSHA256 || admission.SourceDispatchRunID != strconv.FormatInt(binding.RunID, 10) || request.Resume != (item.Attempt > 1) || principal.CI.Intent != expectedIntent || workloadSHA == "" || principal.CI.SHA != workloadSHA {
				WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_binding_conflict", "runner attempt identity is already bound to different protected dispatch input")
				return
			}
			writeJSON(w, item)
			return
		}
	}
	if len(attempts) > 0 && request.Resume {
		admission.ExpectedPredecessorID = attempts[0].ID
		if len(attempts) != 1 || !request.Resume || principal.CI.Intent != "recover" || h.github == nil {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_external_stop_unproven", "a single verified protected recovery successor is required")
			return
		}
		preparation, prepErr := h.operations.GetFleetGitHubDispatchPreparation(r.Context(), plan.ID)
		binding, bindingErr := h.operations.GetFleetRunnerDispatch(r.Context(), plan.ID)
		predecessorAttempt := fleetRunAttemptFromRunnerID(attempts[0].RunnerAttemptID, admission.SourceDispatchRunID)
		if prepErr != nil || bindingErr != nil || preparation.DispatchNonceSHA256 != admission.DispatchNonceSHA256 || predecessorAttempt == 0 {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_dispatch_mismatch", "recovery dispatch preparation is unavailable or mismatched")
			return
		}
		bound := &githubapp.Dispatch{RunID: binding.RunID, URL: binding.WorkflowURL, PlanRunID: preparation.PlanRunID, PlanSHA: preparation.PlanSHA256, ApprovedHeadSHA: preparation.ApprovedHeadSHA, PilotRunID: h.control.cfg.FleetGitHubPilotRunID}
		observed, observeErr := h.github.ObserveApplyRunAttempt(r.Context(), plan.ID, preparation.FleetEnvironment, preparation.AllowDestructive, bound, preparation.DispatchNonce, predecessorAttempt)
		if observeErr != nil || observed == nil || observed.RunID != binding.RunID || observed.RunAttempt != predecessorAttempt || observed.Status != "completed" || (observed.Conclusion != "failure" && observed.Conclusion != "cancelled" && observed.Conclusion != "timed_out") || observed.ObservedAt.IsZero() || observed.ObservedAt.After(time.Now().UTC().Add(time.Minute)) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_external_stop_unproven", "GitHub has not proved the exact predecessor workflow terminal")
			return
		}
		admission.PredecessorStop = &store.FleetRunnerPredecessorStopEvidence{PredecessorID: attempts[0].ID, SourceDispatchRunID: admission.SourceDispatchRunID, RunAttempt: observed.RunAttempt, WorkflowURL: binding.WorkflowURL, Status: observed.Status, Conclusion: observed.Conclusion, ObservedAt: observed.ObservedAt}
	}
	semantics := map[string]interface{}{"action": "fleet.runner-attempt", "planId": plan.ID, "runnerAttemptId": request.RunnerAttemptID, "commitSha": request.CommitSHA, "planSha256": request.PlanSHA256, "workflowUrl": request.WorkflowURL, "dispatchNonceSha256": admission.DispatchNonceSHA256, "sourceDispatchRunId": request.SourceDispatchRunID, "resume": request.Resume, "heartbeatTimeoutSeconds": request.HeartbeatTimeoutSeconds, "workload": map[string]interface{}{"intent": principal.CI.Intent, "runId": principal.CI.RunID, "sha": principal.CI.SHA}}
	if admission.PredecessorStop != nil {
		semantics["predecessorStop"] = admission.PredecessorStop
	}
	enqueue, err := h.enqueue(r, principal, r.Header.Get("Idempotency-Key"), semantics)
	if err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_idempotency_key", err.Error())
		return
	}
	enqueue.FleetRunnerAttempt = admission
	if replay, err := h.control.pipeline.ResolveEnqueue(r.Context(), enqueue, "fleet.runner-attempt", plan.ID); err == nil {
		if !acceptedRequestMatches(replay, enqueue) || replay.FleetRunnerAttempt == nil {
			WriteControlProblem(w, r, http.StatusConflict, "idempotency_key_reused", "Idempotency-Key was already used for another runner request")
			return
		}
		writeJSON(w, replay.FleetRunnerAttempt)
		return
	} else if !errors.Is(err, store.ErrAcceptanceNotFound) {
		writeOperationAcceptanceError(w, r, err)
		return
	}
	now := time.Now().UTC()
	finished := now
	payload := map[string]interface{}{"attemptId": admission.AttemptID, "planId": plan.ID, "runnerAttemptId": request.RunnerAttemptID, "commitSha": request.CommitSHA, "planSha256": request.PlanSHA256, "workflowUrl": request.WorkflowURL, "dispatchNonceSha256": admission.DispatchNonceSHA256, "sourceDispatchRunId": request.SourceDispatchRunID, "resume": request.Resume, "heartbeatTimeoutSeconds": request.HeartbeatTimeoutSeconds}
	if admission.PredecessorStop != nil {
		payload["predecessorStop"] = admission.PredecessorStop
	}
	op := model.Operation{ID: uuid.NewString(), Kind: "fleet.runner-attempt", Ref: plan.ID, Status: model.OperationSucceeded, Risk: "protected runner lease; external termination requires independent proof", Source: "fleet-runner", Message: "protected fleet runner attempt accepted", Payload: payload, Metadata: map[string]interface{}{}, StartedAt: now, UpdatedAt: now, FinishedAt: &finished, MaxAttempts: 1}
	accepted, err := h.control.pipeline.QueueOperation(r.Context(), op, enqueue)
	if err != nil {
		if replay, resolveErr := h.control.pipeline.ResolveEnqueue(r.Context(), enqueue, "fleet.runner-attempt", plan.ID); resolveErr == nil && acceptedRequestMatches(replay, enqueue) && replay.FleetRunnerAttempt != nil {
			writeJSON(w, replay.FleetRunnerAttempt)
			return
		}
		writeOperationAcceptanceError(w, r, err)
		return
	}
	if accepted.FleetRunnerAttempt == nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_store_failed", "accepted runner attempt is unavailable")
		return
	}
	w.Header().Set("Location", "/api/v1/fleet/plans/"+plan.ID+"/attempts/"+accepted.FleetRunnerAttempt.ID)
	if accepted.Replayed {
		writeJSON(w, accepted.FleetRunnerAttempt)
		return
	}
	writeJSONStatus(w, http.StatusCreated, accepted.FleetRunnerAttempt)
}

func fleetReplayWorkloadSHA(item *fleet.RunnerAttempt) string {
	if item == nil {
		return ""
	}
	if item.WorkloadSHA != "" {
		return item.WorkloadSHA
	}
	// Pre-gate v3 root attempts did not persist workload SHA and could never
	// have a successor; their exact apply identity used CommitSHA.
	if item.Attempt == 1 {
		return item.CommitSHA
	}
	return ""
}

func fleetRunAttemptFromRunnerID(runnerID, sourceRunID string) int64 {
	parts := strings.Split(strings.TrimSpace(runnerID), ":")
	if len(parts) < 2 || parts[len(parts)-2] != sourceRunID {
		return 0
	}
	attempt, err := strconv.ParseInt(parts[len(parts)-1], 10, 64)
	if err != nil || attempt <= 0 {
		return 0
	}
	return attempt
}

func (h *EtcdFleetRunnerHandler) ownAttempt(w http.ResponseWriter, r *http.Request) (*fleet.RunnerAttempt, bool) {
	return h.ownAttemptAs(w, r, true, true)
}

// ownAttemptAs resolves the attempt a route names for the caller's lane. The
// executor principal and the attempt-bound credential (plan-5-7 E6) take the
// executor lane, which checks the sibling executor metadata instead of a
// GitHub workload token; allowCredential and live are described there.
func (h *EtcdFleetRunnerHandler) ownAttemptAs(w http.ResponseWriter, r *http.Request, allowCredential, live bool) (*fleet.RunnerAttempt, bool) {
	if executorPrincipal, ok := h.executorLane(r); ok {
		plan, ok := h.executorPlan(w, r)
		if !ok {
			return nil, false
		}
		return h.ownExecutorAttempt(w, r, executorPrincipal, plan, chi.URLParam(r, "attemptID"), allowCredential, live)
	}
	principal, ok := h.workload(w, r)
	if !ok {
		return nil, false
	}
	plan, ok := h.plan(w, r)
	if !ok {
		return nil, false
	}
	id := chi.URLParam(r, "attemptID")
	if _, err := uuid.Parse(id); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_attempt_id", "runner attempt ID must be a UUID")
		return nil, false
	}
	item, err := h.operations.GetFleetRunnerAttempt(r.Context(), plan.ID, id)
	if errors.Is(err, etcdstore.ErrNotFound) {
		WriteControlProblem(w, r, http.StatusNotFound, "fleet_runner_attempt_not_found", "runner attempt not found")
		return nil, false
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_read_failed", "runner attempt could not be read")
		return nil, false
	}
	if item.RunnerAttemptID != canonicalRunnerAttemptID(principal.CI) || item.WorkflowURL != canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_identity_mismatch", "workload token may access only its own attempt")
		return nil, false
	}
	return item, true
}

func (h *EtcdFleetRunnerHandler) readablePlan(w http.ResponseWriter, r *http.Request) (*model.Operation, AccessPrincipal, bool) {
	principal, ok := h.workload(w, r)
	if !ok {
		return nil, AccessPrincipal{}, false
	}
	plan, ok := h.plan(w, r)
	if !ok {
		return nil, AccessPrincipal{}, false
	}
	if principal.CI.Intent == "apply" {
		binding, err := h.operations.GetFleetRunnerDispatch(r.Context(), plan.ID)
		if err == nil && strconv.FormatInt(binding.RunID, 10) == principal.CI.RunID && binding.ApprovedHeadSHA == principal.CI.SHA {
			return plan, principal, true
		}
	} else if principal.CI.Intent == "recover" {
		attempts, err := h.operations.ListFleetRunnerAttempts(r.Context(), plan.ID)
		if err == nil {
			for _, item := range attempts {
				if item.RunnerAttemptID == canonicalRunnerAttemptID(principal.CI) && item.WorkflowURL == canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID) {
					return plan, principal, true
				}
			}
		}
	}
	WriteControlProblem(w, r, http.StatusForbidden, "fleet_plan_read_forbidden", "workload token is not bound to this plan")
	return nil, AccessPrincipal{}, false
}

func (h *EtcdFleetRunnerHandler) List(w http.ResponseWriter, r *http.Request) {
	plan, principal, ok := h.readablePlan(w, r)
	if !ok {
		return
	}
	items, err := h.operations.ListFleetRunnerAttempts(r.Context(), plan.ID)
	if err != nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_read_failed", "runner attempts could not be read")
		return
	}
	owned := make([]fleet.RunnerAttempt, 0, 1)
	for _, item := range items {
		if item.RunnerAttemptID == canonicalRunnerAttemptID(principal.CI) && item.WorkflowURL == canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID) {
			owned = append(owned, item)
		}
	}
	writeJSON(w, map[string]interface{}{"schemaVersion": fleet.RunnerAttemptSchemaVersion, "planId": plan.ID, "attempts": owned, "count": len(owned), "serverTime": time.Now().UTC()})
}

func (h *EtcdFleetRunnerHandler) Get(w http.ResponseWriter, r *http.Request) {
	item, ok := h.ownAttemptAs(w, r, true, false)
	if ok {
		writeJSON(w, item)
	}
}

// TerminalReceipt exposes only Norn's stored signed reconciliation receipt
// that authorized the final advance into complete. It accepts no body and is
// limited to the exact protected GitHub Actions attempt named by the route.
func (h *EtcdFleetRunnerHandler) TerminalReceipt(w http.ResponseWriter, r *http.Request) {
	item, ok := h.ownAttemptAs(w, r, false, false)
	if !ok {
		return
	}
	receipt, err := h.operations.GetFleetRunnerTerminalReceipt(r.Context(), item.PlanID, item.ID)
	if errors.Is(err, etcdstore.ErrNotFound) {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_terminal_unproven", "the exact protected attempt has no terminal reconciliation receipt")
		return
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_terminal_unavailable", "terminal reconciliation receipt could not be verified")
		return
	}
	preventSensitiveResponseCaching(w)
	writeJSON(w, receipt)
}

// ApprovedFleetTerminal gives the bound GitHub runner only the immutable
// whole-fleet observation contract it needs after provider apply. It does not
// expose the rest of the capacity plan or grant a general operation read.
func (h *EtcdFleetRunnerHandler) ApprovedFleetTerminal(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.workload(w, r); !ok {
		return
	}
	item, ok := h.ownAttemptAs(w, r, false, false)
	if !ok {
		return
	}
	plan, ok := h.plan(w, r)
	if !ok {
		return
	}
	typed, err := typedCapacityPlan(plan)
	if err != nil || typed.ProtectedFleetApplyPrestate == nil || typed.ProtectedFleetApplyRule == nil {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_terminal_plan_unavailable", "approved whole-fleet terminal contract is absent")
		return
	}
	if form, err := typed.ProtectedTerminalForm(); err != nil || form != "whole-fleet" {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_terminal_plan_invalid", "approved whole-fleet terminal contract is invalid")
		return
	}
	preventSensitiveResponseCaching(w)
	writeJSON(w, map[string]interface{}{
		"schemaVersion": "norn.fleet-approved-terminal-observation/v1",
		"planId":        item.PlanID, "attemptId": item.ID,
		"planDigest":             typed.Digest,
		"approvedPrestate":       typed.ProtectedFleetApplyPrestate,
		"approvedTransitionRule": typed.ProtectedFleetApplyRule,
	})
}

func (h *EtcdFleetRunnerHandler) ValidateFenceBinding(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.workload(w, r); !ok {
		return
	}
	preventSensitiveResponseCaching(w)
	item, ok := h.ownAttempt(w, r)
	if !ok {
		return
	}
	binding, err := h.operations.ValidateFleetRunnerFenceBinding(r.Context(), item.PlanID, item.ID, item.FenceBinding)
	if err != nil {
		if !writeFleetFenceError(w, r, err) {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_read_failed", "runner fence could not be validated")
		}
		return
	}
	writeJSON(w, map[string]interface{}{"planId": item.PlanID, "attemptId": item.ID, "fenceBinding": binding, "validatedAt": time.Now().UTC()})
}

func (h *EtcdFleetRunnerHandler) Heartbeat(w http.ResponseWriter, r *http.Request) {
	item, ok := h.ownAttempt(w, r)
	if !ok {
		return
	}
	var request fleet.RunnerAttemptHeartbeatRequest
	if err := decodeControlJSON(w, r, &request); err != nil || request.SchemaVersion != fleet.RunnerAttemptSchemaVersion || request.Phase != item.CurrentPhase || request.Sequence != item.HeartbeatSequence+1 || request.Revision != item.Revision || len(request.Message) > 500 {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_stale", "heartbeat must use the current phase, next sequence, and revision")
		return
	}
	updated, err := h.operations.UpdateFleetRunnerAttempt(r.Context(), item.PlanID, item.ID, item.Revision, "heartbeat", request.Sequence, strings.TrimSpace(request.Message))
	h.writeUpdate(w, r, updated, err)
}

func (h *EtcdFleetRunnerHandler) Advance(w http.ResponseWriter, r *http.Request) {
	item, ok := h.ownAttempt(w, r)
	if !ok {
		return
	}
	var request fleet.RunnerAttemptAdvanceRequest
	if err := decodeControlJSON(w, r, &request); err != nil || request.SchemaVersion != fleet.RunnerAttemptSchemaVersion || request.ExpectedPhase != item.CurrentPhase || request.Revision != item.Revision {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_stale", "advance must use the current phase and revision")
		return
	}
	plan, err := h.operations.GetOperation(r.Context(), item.PlanID)
	if err != nil || plan == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_plan_read_failed", "fleet capacity plan could not be read")
		return
	}
	phases := etcdFleetReconciliationPhasesForPlan(plan)
	next := "complete"
	for index, phase := range phases {
		if phase == item.CurrentPhase && index+1 < len(phases) {
			next = phases[index+1]
			break
		}
	}
	updated, err := h.operations.UpdateFleetRunnerAttempt(r.Context(), item.PlanID, item.ID, item.Revision, "advance", next)
	h.writeUpdate(w, r, updated, err)
}

func etcdFleetReconciliationPhasesForPlan(plan *model.Operation) []string {
	poststate := false
	if plan != nil {
		if encoded, err := json.Marshal(plan.Payload); err == nil {
			var typed fleet.CapacityPlan
			poststate = json.Unmarshal(encoded, &typed) == nil &&
				((typed.ProtectedApplyPrestate != nil && typed.ProtectedApplyTransitionRule != nil) ||
					(typed.ProtectedFleetApplyPrestate != nil && typed.ProtectedFleetApplyRule != nil))
		}
	}
	return lifecycle.PhasesWithProtectedPoststate(lifecycle.V3, true, poststate)
}

func (h *EtcdFleetRunnerHandler) Cancel(w http.ResponseWriter, r *http.Request) {
	item, ok := h.ownAttemptAs(w, r, false, true)
	if !ok {
		return
	}
	var request fleet.RunnerAttemptCancelRequest
	if err := decodeControlJSON(w, r, &request); err != nil || request.SchemaVersion != fleet.RunnerAttemptSchemaVersion || request.Revision != item.Revision || len(request.Reason) > 1000 {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_stale", "cancel must use the current revision")
		return
	}
	updated, err := h.operations.UpdateFleetRunnerAttempt(r.Context(), item.PlanID, item.ID, item.Revision, "cancel", strings.TrimSpace(request.Reason))
	h.writeUpdate(w, r, updated, err)
}

func (h *EtcdFleetRunnerHandler) writeUpdate(w http.ResponseWriter, r *http.Request, item *fleet.RunnerAttempt, err error) {
	if err == nil {
		writeJSON(w, item)
		return
	}
	// WP8b: the per-target mutation fence's own refusals (epoch superseded,
	// occupied, abandoned, ...) carry their own stable code from
	// fleet/lifecycle/fence.go and must not collapse into the generic
	// staleness code below.
	var fenceErr *lifecycle.FenceError
	if errors.As(err, &fenceErr) {
		WriteControlProblem(w, r, http.StatusConflict, fenceErr.Code, fenceErr.Error())
		return
	}
	if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, store.ErrFleetRunnerAttemptAdmission) || errors.Is(err, store.ErrFleetReconciliationAdmission) {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_stale", "attempt changed, expired, or lacks matching evidence")
		return
	}
	WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_store_failed", "runner attempt could not be updated")
}

func fleetReconciliationPayload(request fleet.ReconciliationRequest) map[string]interface{} {
	encoded, _ := json.Marshal(request)
	var payload map[string]interface{}
	_ = json.Unmarshal(encoded, &payload)
	return payload
}

func (h *EtcdFleetRunnerHandler) Reconcile(w http.ResponseWriter, r *http.Request) {
	if executorPrincipal, ok := h.executorLane(r); ok {
		h.reconcileExecutor(w, r, executorPrincipal)
		return
	}
	principal, ok := h.workload(w, r)
	if !ok {
		return
	}
	plan, ok := h.plan(w, r)
	if !ok {
		return
	}
	var request fleet.ReconciliationRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_reconciliation", err.Error())
		return
	}
	request.Message = strings.TrimSpace(request.Message)
	if err := validateFleetReconciliationRequest(request); err != nil || request.AttemptID == "" {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_reconciliation", "reconciliation requires a valid attempt-bound checkpoint")
		return
	}
	item, err := h.operations.GetFleetRunnerAttempt(r.Context(), plan.ID, request.AttemptID)
	if err != nil || item.RunnerAttemptID != canonicalRunnerAttemptID(principal.CI) || item.WorkflowURL != canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_identity_mismatch", "checkpoint must belong to this workflow attempt")
		return
	}
	semantics := map[string]interface{}{"action": "fleet.reconciliation", "planId": plan.ID, "request": request}
	enqueue, err := h.enqueue(r, principal, r.Header.Get("Idempotency-Key"), semantics)
	if err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_idempotency_key", err.Error())
		return
	}
	enqueue.FleetReconciliation = &store.FleetReconciliationAdmission{PlanID: plan.ID, AttemptID: request.AttemptID, RequireActiveAttempt: true, RunnerAttemptID: canonicalRunnerAttemptID(principal.CI), WorkflowURL: canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID)}
	h.finishReconcile(w, r, plan, request, enqueue)
}

// finishReconcile records one admitted checkpoint (both lanes).
func (h *EtcdFleetRunnerHandler) finishReconcile(w http.ResponseWriter, r *http.Request, plan *model.Operation, request fleet.ReconciliationRequest, enqueue pipeline.EnqueueRequest) {
	if replay, err := h.control.pipeline.ResolveEnqueue(r.Context(), enqueue, "fleet.reconciliation", plan.ID); err == nil {
		if !acceptedRequestMatches(replay, enqueue) {
			WriteControlProblem(w, r, http.StatusConflict, "idempotency_key_reused", "Idempotency-Key was already used for another checkpoint")
			return
		}
		replay.Operation.AttachReceipt()
		writeJSON(w, replay.Operation)
		return
	} else if !errors.Is(err, store.ErrAcceptanceNotFound) {
		writeOperationAcceptanceError(w, r, err)
		return
	}
	now := time.Now().UTC()
	finished := now
	status := model.OperationSucceeded
	if request.Status == "failed" {
		status = model.OperationFailed
	}
	message := request.Message
	if message == "" {
		message = request.Phase + " " + request.Status
	}
	op := model.Operation{ID: uuid.NewString(), Kind: "fleet.reconciliation", Ref: plan.ID, Status: status, Risk: "append-only infrastructure reconciliation evidence", Source: "fleet-runner", Message: message, Payload: fleetReconciliationPayload(request), Metadata: map[string]interface{}{}, StartedAt: now, UpdatedAt: now, FinishedAt: &finished, MaxAttempts: 1}
	accepted, err := h.control.pipeline.QueueOperation(r.Context(), op, enqueue)
	if err != nil {
		if replay, resolveErr := h.control.pipeline.ResolveEnqueue(r.Context(), enqueue, "fleet.reconciliation", plan.ID); resolveErr == nil && acceptedRequestMatches(replay, enqueue) {
			replay.Operation.AttachReceipt()
			writeJSON(w, replay.Operation)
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

func (h *EtcdFleetRunnerHandler) ListReconciliations(w http.ResponseWriter, r *http.Request) {
	if executorPrincipal, ok := h.executorLane(r); ok {
		h.listReconciliationsExecutor(w, r, executorPrincipal)
		return
	}
	plan, principal, ok := h.readablePlan(w, r)
	if !ok {
		return
	}
	items, err := h.operations.ListFleetReconciliations(r.Context(), plan.ID)
	if err != nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_reconciliation_read_failed", "reconciliation checkpoints could not be read")
		return
	}
	owned := make([]model.Operation, 0, len(items))
	for _, item := range items {
		attemptID, _ := item.Payload["attemptId"].(string)
		if attemptID == "" {
			continue
		}
		attempt, err := h.operations.GetFleetRunnerAttempt(r.Context(), plan.ID, attemptID)
		if err == nil && attempt.RunnerAttemptID == canonicalRunnerAttemptID(principal.CI) && attempt.WorkflowURL == canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID) {
			item.AttachReceipt()
			owned = append(owned, item)
		}
	}
	preventSensitiveResponseCaching(w)
	writeJSON(w, map[string]interface{}{"schemaVersion": fleet.ReconciliationSchemaVersion, "planId": plan.ID, "reconciliations": owned, "count": len(owned)})
}

// startExecutorAttempt is the executor lane of Create: decode
// (DisallowUnknownFields), validate, verify the converge plan, then one etcd
// Txn acquires the fence, binds it and puts the attempt (or admits one
// recovery with resume).
func (h *EtcdFleetRunnerHandler) startExecutorAttempt(w http.ResponseWriter, r *http.Request, principal AccessPrincipal) {
	preventSensitiveResponseCaching(w)
	if h == nil || h.operations == nil || h.control == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_store_unavailable", "durable Fleet runner storage is unavailable")
		return
	}
	if !h.requireExecutorDevice(w, r, principal) {
		return
	}
	planID := chi.URLParam(r, "planID")
	if _, err := uuid.Parse(planID); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_id", "plan ID must be a UUID")
		return
	}
	plan, err := h.operations.GetOperation(r.Context(), planID)
	if errors.Is(err, etcdstore.ErrNotFound) || (err == nil && plan.Kind != "fleet.capacity-plan") {
		WriteControlProblem(w, r, http.StatusNotFound, "fleet_plan_not_found", "fleet capacity plan not found")
		return
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_plan_read_failed", "fleet capacity plan could not be read")
		return
	}
	var request executor.AttemptStartRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, executor.CodeInvalidFleetExecutorRequest, err.Error())
		return
	}
	if _, err := validateFleetExecutorStart(plan.ID, request); err != nil {
		writeFleetExecutorError(w, r, err)
		return
	}
	convergePlan, decoded := decodeConvergePlan(plan)
	if !decoded {
		WriteControlProblem(w, r, http.StatusConflict, executor.CodeFleetPlanNotConverge, "the plan is not a converge plan")
		return
	}
	if !h.control.fleetConvergePlanVerified(plan) {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_plan_invalid", "converge plan failed integrity verification")
		return
	}
	if h.startVerifier != nil && !request.Resume {
		existing, listErr := h.operations.ListFleetRunnerAttempts(r.Context(), plan.ID)
		if listErr != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_read_failed", "existing runner attempts could not be read")
			return
		}
		replay := false
		for _, item := range existing {
			replay = replay || item.RunnerAttemptID == request.RunnerAttemptID
		}
		if !verifyFleetExecutorStart(w, r, h.startVerifier, *convergePlan.Converge, request, replay) {
			return
		}
	}
	request.HeartbeatTimeoutSeconds = normalizedFleetHeartbeatTimeout(request.HeartbeatTimeoutSeconds)
	result, err := h.operations.CreateFleetExecutorAttempt(r.Context(), store.FleetExecutorStart{
		PlanID: plan.ID, Request: request, PrincipalSubject: executor.PrincipalSubject(principal.DeviceID),
	})
	if err != nil {
		if writeFleetExecutorError(w, r, err) {
			return
		}
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_store_failed", "failed to durably start executor runner attempt")
		return
	}
	if result.Replayed {
		writeJSON(w, result.Attempt)
		return
	}
	w.Header().Set("Location", "/api/v1/fleet/plans/"+plan.ID+"/attempts/"+result.Attempt.ID)
	writeJSONStatus(w, http.StatusCreated, result.Attempt)
}
