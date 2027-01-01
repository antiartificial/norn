package handler

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"norn/v2/api/config"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/controller"
	"norn/v2/api/fleet/executor"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/githubapp"
	"norn/v2/api/model"
	"norn/v2/api/store"
)

const (
	defaultFleetHeartbeatTimeout = 120
	minFleetHeartbeatTimeout     = 30
	maxFleetHeartbeatTimeout     = 900
)

// writeFleetFenceError maps a *lifecycle.FenceError (any mutation fence or
// authority-epoch refusal, plan.md §2.2) to its HTTP response: all of this
// family are 409 (plan.md §2.5, "New error codes on existing routes"). It
// reports false for any other error so callers fall back to their existing
// mapping unchanged — when the registry is empty no fence path ever returns
// a *lifecycle.FenceError, so legacy behavior is byte-identical (Q1).
func writeFleetFenceError(w http.ResponseWriter, r *http.Request, err error) bool {
	var fenceErr *lifecycle.FenceError
	if !errors.As(err, &fenceErr) {
		return false
	}
	reason := fenceErr.Reason
	if reason == "" {
		reason = fenceErr.Code
	}
	WriteControlProblem(w, r, http.StatusConflict, fenceErr.Code, reason)
	return true
}

// parseFleetRunnerAttemptID splits the canonical
// "github-actions:<repo>:<runId>:<runAttempt>" identity
// canonicalFleetRunnerAttemptID produces, so Q11's stop check can observe
// the exact GitHub run a recorded attempt names.
func parseFleetRunnerAttemptID(id string) (repository string, runID, runAttempt int64, ok bool) {
	parts := strings.Split(id, ":")
	if len(parts) != 4 || parts[0] != "github-actions" {
		return "", 0, 0, false
	}
	runID, err1 := strconv.ParseInt(parts[2], 10, 64)
	runAttempt, err2 := strconv.ParseInt(parts[3], 10, 64)
	if err1 != nil || err2 != nil || runID <= 0 || runAttempt <= 0 {
		return "", 0, 0, false
	}
	return parts[1], runID, runAttempt, true
}

// fleetRunnerSourceProvenStopped is Q11's stop check (plan.md §5, accepted
// 2026-10-04): once a plan's target is registered, legacy recovery of a
// source whose GitHub run is not proven completed is refused. previous's
// own recorded run identity (not the dispatch's current binding) is what
// gets observed, so a chained recovery checks the exact run that attempt
// ran on. Any failure to observe is reported as not-stopped (fail closed).
func (h *Handler) fleetRunnerSourceProvenStopped(ctx context.Context, previous *model.FleetRunnerAttempt, binding *store.FleetGitHubDispatch) bool {
	if h.fleetGitHub == nil || previous == nil || binding == nil {
		return false
	}
	_, runID, runAttempt, ok := parseFleetRunnerAttemptID(previous.RunnerAttemptID)
	if !ok {
		return false
	}
	if !previous.Recovery {
		approved := &githubapp.Dispatch{RunID: binding.RunID, PlanRunID: binding.PlanRunID, PlanSHA: binding.PlanSHA256, ApprovedHeadSHA: binding.ApprovedHeadSHA, PilotRunID: binding.PilotRunID}
		observation, err := h.fleetGitHub.ObserveApplyRunByNonceHash(ctx, previous.PlanID, binding.FleetEnvironment, approved, binding.DispatchNonceSHA256, runAttempt)
		return err == nil && observation != nil && observation.Status == "completed"
	}
	// CommitSHA remains the reviewed plan commit across recovery runs. The
	// recovery workflow itself may run at a newer protected default-branch
	// commit, so its head is recorded separately from the OIDC identity.
	// Attempts admitted before that field existed require an exact audited
	// incident binding. Missing or malformed bindings remain unobserved.
	recordedHead, _ := previous.Metadata["recoveryWorkflowHeadSHA"].(string)
	recoveryHeadSHA := recoveryWorkflowHeadSHA(previous.PlanID, previous.RunnerAttemptID, previous.CommitSHA, recordedHead, h.cfg.FleetLegacyRecoveryHeadBinding)
	if recoveryHeadSHA == "" {
		return false
	}
	observation, err := h.fleetGitHub.ObserveRecoverRun(ctx, binding.RunID, binding.DispatchNonceSHA256, runID, runAttempt, recoveryHeadSHA)
	return err == nil && observation != nil && observation.Status == "completed"
}

func (h *Handler) ListFleetRunnerAttempts(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
		return
	}
	plan, ok := h.requireFleetPlan(w, r, chi.URLParam(r, "planID"))
	if !ok {
		return
	}
	attempts, err := h.db.ListFleetRunnerAttempts(r.Context(), plan.ID, 50)
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to read fleet runner attempts")
		return
	}
	for index := range attempts {
		h.attachFleetRunnerTiming(&attempts[index])
	}
	preventSensitiveResponseCaching(w)
	writeJSON(w, map[string]interface{}{
		"schemaVersion": model.FleetRunnerAttemptSchemaVersion,
		"planId":        plan.ID, "attempts": attempts, "count": len(attempts), "serverTime": time.Now().UTC(),
	})
}

func (h *Handler) StartFleetRunnerAttempt(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireFleetRunnerPrincipal(w, r)
	if !ok {
		return
	}
	preventSensitiveResponseCaching(w)
	plan, ok := h.requireFleetPlan(w, r, chi.URLParam(r, "planID"))
	if !ok {
		return
	}
	// The lane is chosen by the principal before any body is decoded. The
	// executor lane never reaches the GitHub-lane code below.
	if IsFleetExecutorPrincipal(principal) {
		h.startFleetExecutorAttempt(w, r, principal, plan)
		return
	}
	// Serialize attempt creation with the same per-plan lock used by the
	// GitHub rerun fence. Without this, a runner could adopt consumed authority
	// between the rerun's history check and its POST.
	lock, locked, lockErr := h.db.AcquireAppOperationLock(r.Context(), "fleet-github-dispatch:"+plan.ID)
	if lockErr != nil || !locked {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_github_dispatch_in_progress", "another protected dispatch or same-run retry is resolving this fleet plan")
		return
	}
	defer lock.Release()
	var request fleet.RunnerAttemptStartRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_attempt", err.Error())
		return
	}
	if err := validateFleetRunnerStart(request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_attempt", err.Error())
		return
	}
	classification, err := fleetTimingClassificationFromRequest(request)
	if err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_timing_classification", err.Error())
		return
	}
	request.RunnerAttemptID = strings.TrimSpace(request.RunnerAttemptID)
	request.WorkflowURL = strings.TrimSpace(request.WorkflowURL)
	binding, err := h.db.GetFleetGitHubDispatch(r.Context(), plan.ID)
	if err == pgx.ErrNoRows {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_dispatch_required", "a protected Fleet dispatch binding is required to start a runner")
		return
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_dispatch_read_failed", "failed to read the protected Fleet dispatch binding")
		return
	}
	if !request.Resume && binding.RunID == 0 {
		binding, err = h.awaitFleetGitHubDispatchRun(r.Context(), plan.ID, request.SourceDispatchRunID)
		if err != nil {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_dispatch_pending", "the protected apply dispatch has not durably recorded its exact run; retry shortly")
			return
		}
	}
	if err := validateFleetRunnerDispatchBinding(h.cfg, principal, plan.ID, request, *binding); err != nil {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_dispatch_binding_mismatch", err.Error())
		return
	}
	existing, err := h.db.ListFleetRunnerAttempts(r.Context(), plan.ID, 100)
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to inspect prior runner attempts")
		return
	}
	for index := range existing {
		attempt := &existing[index]
		if attempt.RunnerAttemptID != request.RunnerAttemptID {
			continue
		}
		if classification.OperationClass == "" {
			// A timeout/retry of the same protected workflow may omit optional
			// timing fields; preserve its already-bound classification rather
			// than silently downgrading the attempt to an unknown estimate.
			classification = fleetTimingClassificationForAttempt(attempt)
		}
		if !fleetRunnerAttemptMatchesStartRequest(attempt, request, classification) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_binding_conflict", "runnerAttemptId is already bound to different reviewed input")
			return
		}
		h.attachFleetRunnerTiming(attempt)
		writeJSON(w, attempt)
		return
	}
	if request.Resume {
		if len(existing) == 0 {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_retry_required", "a durable source runner attempt is required before recovery")
			return
		}
		previous := &existing[0]
		if previous.SourceDispatchRunID != request.SourceDispatchRunID || previous.PilotRunID != request.PilotRunID || previous.CommitSHA != request.CommitSHA || previous.PlanSHA256 != request.PlanSHA256 {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_binding_conflict", "recovery does not match the durable source runner attempt")
			return
		}
		// A recovery must adopt the original authority-consumption tuple exactly.
		// In particular it cannot replace a consumed owner approval or receipt
		// while retaining the same plan and source dispatch.
		if !authorityMetadataMatches(previous, request) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_binding_conflict", "recovery authority consumption does not match the durable source attempt")
			return
		}
		previousClassification := fleetTimingClassificationForAttempt(previous)
		if classification.OperationClass == "" {
			classification = previousClassification
		} else if !fleetTimingClassificationEqual(previousClassification, classification) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_binding_conflict", "recovery timing classification differs from the durable source attempt")
			return
		}
		// Q11 (plan.md §5): once this plan's target is registered, legacy
		// recovery of a source whose GitHub run is not proven completed is
		// refused. An unregistered cluster keeps today's unchecked behavior
		// (the documented gap, lifecycle-contract.md §6).
		// The observation is made before the store transaction; that is
		// sound because "completed" is terminal for one exact (run ID, run
		// attempt), and RecoverFleetRunnerAttempt re-checks the source
		// attempt's revision under its lock, so a source that changed after
		// this observation is refused as a conflict. An unregistered cluster
		// in a non-empty registry is refused by the store's strict bind.
		recoveryCluster, _ := plan.Payload["cluster"].(string)
		_, registryEmpty, resolveErr := h.db.ResolveFleetTargetForCluster(r.Context(), recoveryCluster, binding.FleetEnvironment)
		if resolveErr != nil {
			if !writeFleetFenceError(w, r, resolveErr) {
				WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to resolve the fleet target for recovery")
			}
			return
		}
		if !registryEmpty && !h.fleetRunnerSourceProvenStopped(r.Context(), previous, binding) {
			WriteControlProblem(w, r, http.StatusConflict, lifecycle.CodeFleetTargetRecoveryRequiresStoppedSource, "the source attempt's GitHub run must be proven completed before recovery")
			return
		}
		now := time.Now().UTC()
		recovery := &model.FleetRunnerAttempt{
			ID: uuid.NewString(), PlanID: previous.PlanID, RunnerAttemptID: request.RunnerAttemptID,
			Status: model.FleetRunnerAttemptRunning, CurrentPhase: previous.CurrentPhase,
			CommitSHA: previous.CommitSHA, PlanSHA256: previous.PlanSHA256, WorkflowURL: request.WorkflowURL,
			SourceDispatchRunID: previous.SourceDispatchRunID, PilotRunID: previous.PilotRunID, Recovery: true,
			PrincipalSubject: principalIdentity(principal), RetryOf: previous.ID,
			HeartbeatTimeoutSeconds: previous.HeartbeatTimeoutSeconds, Revision: 1,
			StartedAt: now, HeartbeatAt: now, UpdatedAt: now,
			Metadata: mergeFleetRunnerMetadata(fleetRunnerTimingMetadata(classification), map[string]interface{}{"authorityConsumption": fleetRunnerAuthorityMetadata(request), "recoveryWorkflowHeadSHA": principal.CI.SHA}),
		}
		recovery.Metadata["recoveryReason"] = "verified GitHub Actions recovery workflow"
		if err := h.db.RecoverFleetRunnerAttempt(r.Context(), previous, recovery); writeFleetFenceError(w, r, err) {
			return
		} else if errors.Is(err, store.ErrFleetRunnerAttemptConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_resume_conflict", "the durable source runner attempt changed before recovery could create its retry lineage")
			return
		} else if pgErr, duplicate := err.(*pgconn.PgError); duplicate && pgErr.Code == "23505" {
			if concurrent, lookupErr := h.db.ListFleetRunnerAttempts(r.Context(), previous.PlanID, 100); lookupErr == nil {
				for index := range concurrent {
					candidate := &concurrent[index]
					if fleetRunnerRecoveryCandidateMatchesStartRequest(candidate, previous.ID, request, classification) {
						h.attachFleetRunnerTiming(candidate)
						writeJSON(w, candidate)
						return
					}
				}
			}
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_exists", "a runner attempt with this recovery identity already exists")
			return
		} else if err != nil {
			WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_store_failed", "failed to durably create recovery retry attempt")
			return
		}
		w.Header().Set("Location", "/api/v1/fleet/plans/"+previous.PlanID+"/attempts/"+recovery.ID)
		h.attachFleetRunnerTiming(recovery)
		writeJSONStatus(w, http.StatusCreated, recovery)
		return
	}
	if len(existing) > 0 {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_retry_required", "this plan already has runner history; retry the latest failed, canceled, or abandoned attempt")
		return
	}
	// A first protected attempt cannot inherit completion from compatibility-era
	// reconciliation records, which have no bound durable attempt identity.
	currentPhase, complete := firstIncompleteFleetRunnerPhase(plan, nil, "")
	if complete {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_plan_already_complete", "all required reconciliation phases already have successful evidence")
		return
	}
	now := time.Now().UTC()
	attempt := &model.FleetRunnerAttempt{
		ID: uuid.NewString(), PlanID: plan.ID, RunnerAttemptID: strings.TrimSpace(request.RunnerAttemptID),
		Status: model.FleetRunnerAttemptRunning, CurrentPhase: currentPhase,
		CommitSHA: request.CommitSHA, PlanSHA256: request.PlanSHA256, WorkflowURL: strings.TrimSpace(request.WorkflowURL),
		SourceDispatchRunID: request.SourceDispatchRunID, PilotRunID: request.PilotRunID, Recovery: request.Resume,
		PrincipalSubject: principalIdentity(principal), HeartbeatTimeoutSeconds: normalizedFleetHeartbeatTimeout(request.HeartbeatTimeoutSeconds),
		Revision: 1, StartedAt: now, PhaseStartedAt: now, HeartbeatAt: now, UpdatedAt: now,
		Metadata: mergeFleetRunnerMetadata(fleetRunnerTimingMetadata(classification), map[string]interface{}{"authorityConsumption": fleetRunnerAuthorityMetadata(request)}),
	}
	if err := h.db.CreateFleetRunnerAttempt(r.Context(), attempt); err != nil {
		if writeFleetFenceError(w, r, err) {
			return
		}
		if pgErr, ok := err.(*pgconn.PgError); ok && pgErr.Code == "23505" {
			if concurrent, lookupErr := h.db.ListFleetRunnerAttempts(r.Context(), plan.ID, 100); lookupErr == nil {
				for index := range concurrent {
					candidate := &concurrent[index]
					if fleetRunnerAttemptMatchesStartRequest(candidate, request, classification) {
						h.attachFleetRunnerTiming(candidate)
						writeJSON(w, candidate)
						return
					}
				}
			}
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_exists", "a runner attempt with this identity already exists")
			return
		}
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_store_failed", "failed to durably start runner attempt")
		return
	}
	w.Header().Set("Location", "/api/v1/fleet/plans/"+plan.ID+"/attempts/"+attempt.ID)
	h.attachFleetRunnerTiming(attempt)
	writeJSONStatus(w, http.StatusCreated, attempt)
}

func (h *Handler) GetFleetRunnerAttempt(w http.ResponseWriter, r *http.Request) {
	principal, authenticated := AccessPrincipalFromRequest(r)
	if !authenticated {
		WriteControlProblem(w, r, http.StatusUnauthorized, "authenticated_principal_required", "an explicitly authenticated control principal is required")
		return
	}
	preventSensitiveResponseCaching(w)
	attempt, ok := h.requireFleetAttempt(w, r)
	if !ok {
		return
	}
	if IsFleetExecutorPrincipal(principal) && !h.fleetExecutorDeviceHasPlatform(r.Context(), principal) {
		WriteControlProblem(w, r, http.StatusForbidden, "insufficient_scope", "the executor lane requires a "+FleetExecutorPlatform+" device")
		return
	}
	if !fleetRunnerCanReadAttempt(principal, attempt) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "only the bound GitHub Actions runner may read this attempt")
		return
	}
	h.attachFleetRunnerTiming(attempt)
	writeJSON(w, attempt)
}

// GetApprovedFleetTerminal exposes only the immutable whole-fleet observation
// contract to the workload identity bound to this exact attempt.
func (h *Handler) GetApprovedFleetTerminal(w http.ResponseWriter, r *http.Request) {
	principal, ok := requireFleetRunnerPrincipal(w, r)
	if !ok {
		return
	}
	attempt, ok := h.requireFleetAttempt(w, r)
	if !ok {
		return
	}
	if !fleetRunnerPrincipalOwnsAttempt(principal, attempt) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "only the bound GitHub Actions runner may read this attempt")
		return
	}
	plan, ok := h.requireFleetPlan(w, r, attempt.PlanID)
	if !ok {
		return
	}
	typed, err := typedCapacityPlan(plan)
	if err != nil || !h.verifyCapacityPlan(typed) || plan.Status != model.OperationSucceeded {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_plan_invalid", "fleet capacity plan failed portable integrity verification")
		return
	}
	if typed.ProtectedFleetApplyPrestate == nil || typed.ProtectedFleetApplyRule == nil {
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
		"planId":        attempt.PlanID, "attemptId": attempt.ID,
		"planDigest":             typed.Digest,
		"approvedPrestate":       typed.ProtectedFleetApplyPrestate,
		"approvedTransitionRule": typed.ProtectedFleetApplyRule,
	})
}

// ValidateFleetRunnerFenceBinding is an exact-attempt, workload-bound check
// immediately before a protected runner reads its provider backend.
func (h *Handler) ValidateFleetRunnerFenceBinding(w http.ResponseWriter, r *http.Request) {
	principal, ok := requireFleetRunnerPrincipal(w, r)
	if !ok {
		return
	}
	preventSensitiveResponseCaching(w)
	attempt, ok := h.requireFleetAttempt(w, r)
	if !ok {
		return
	}
	if !fleetRunnerPrincipalOwnsAttempt(principal, attempt) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "only the bound GitHub Actions runner may validate this fence")
		return
	}
	binding, err := h.db.ValidateFleetRunnerFenceBinding(r.Context(), attempt.PlanID, attempt.ID)
	if err != nil {
		if !writeFleetFenceError(w, r, err) {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_read_failed", "runner fence could not be validated")
		}
		return
	}
	writeJSON(w, map[string]interface{}{"planId": attempt.PlanID, "attemptId": attempt.ID, "fenceBinding": binding, "validatedAt": time.Now().UTC()})
}

func (h *Handler) HeartbeatFleetRunnerAttempt(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireFleetRunnerOrAttemptPrincipal(w, r)
	if !ok {
		return
	}
	preventSensitiveResponseCaching(w)
	attempt, ok := h.requireFleetAttempt(w, r)
	if !ok {
		return
	}
	if !fleetRunnerPrincipalOwnsAttempt(principal, attempt) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "only the bound GitHub Actions runner may heartbeat this attempt")
		return
	}
	var request fleet.RunnerHeartbeatRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_heartbeat", err.Error())
		return
	}
	if request.SchemaVersion != model.FleetRunnerAttemptSchemaVersion || request.Sequence <= 0 || request.Revision <= 0 || request.Phase != attempt.CurrentPhase || len(request.Message) > 500 {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_heartbeat", "schemaVersion, current phase, positive sequence/revision, and a message of at most 500 characters are required")
		return
	}
	if request.Sequence == attempt.HeartbeatSequence {
		if request.Revision != attempt.Revision-1 {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_revision_conflict", "heartbeat replay does not match the revision that recorded it")
			return
		}
		h.attachFleetRunnerTiming(attempt)
		writeJSON(w, attempt)
		return
	}
	if request.Sequence < attempt.HeartbeatSequence {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_heartbeat_out_of_order", "heartbeat sequence is older than the durable runner state")
		return
	}
	updated, err := h.db.HeartbeatFleetRunnerAttempt(r.Context(), attempt.ID, request.Phase, request.Sequence, request.Revision, strings.TrimSpace(request.Message))
	if errors.Is(err, store.ErrFleetRunnerAttemptConflict) {
		// Q10: the epoch predicate inside that single UPDATE (store/fleet_runner_attempts.go)
		// refuses the same way an ordinary revision conflict does; a diagnostic
		// read distinguishes which refusal this was, without adding a lock.
		if superseded, supersededErr := h.db.FleetTargetEpochSupersededForPlan(r.Context(), attempt.PlanID); supersededErr != nil {
			WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to read the fleet target authority epoch")
			return
		} else if superseded {
			WriteControlProblem(w, r, http.StatusConflict, lifecycle.CodeFleetTargetAuthoritySuperseded, "fleet target authority epoch has advanced past this attempt's fence")
			return
		}
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_revision_conflict", "runner attempt changed; refresh it before heartbeating")
		return
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_update_failed", "failed to record runner heartbeat")
		return
	}
	h.attachFleetRunnerTiming(updated)
	writeJSON(w, updated)
}

func (h *Handler) AdvanceFleetRunnerAttempt(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireFleetRunnerOrAttemptPrincipal(w, r)
	if !ok {
		return
	}
	preventSensitiveResponseCaching(w)
	attempt, ok := h.requireFleetAttempt(w, r)
	if !ok {
		return
	}
	if !fleetRunnerPrincipalOwnsAttempt(principal, attempt) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "only the bound GitHub Actions runner may advance this attempt")
		return
	}
	var request fleet.RunnerAdvanceRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_advance", err.Error())
		return
	}
	if request.SchemaVersion != model.FleetRunnerAttemptSchemaVersion || request.Revision <= 0 || request.ExpectedPhase == "" {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_advance", "schemaVersion, expectedPhase, and positive revision are required")
		return
	}
	if attempt.Status == model.FleetRunnerAttemptSucceeded && request.ExpectedPhase == "complete" && request.Revision == attempt.Revision-1 {
		h.attachFleetRunnerTiming(attempt)
		writeJSON(w, attempt)
		return
	}
	if attempt.CurrentPhase != request.ExpectedPhase {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_phase_conflict", "expectedPhase does not match the durable current phase")
		return
	}
	plan, err := h.db.GetOperation(r.Context(), attempt.PlanID)
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_plan_read_failed", "failed to read runner attempt plan")
		return
	}
	next, terminal, err := nextFleetRunnerPhaseForPlan(attempt.CurrentPhase, plan)
	if err != nil {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_phase_conflict", err.Error())
		return
	}
	updated, err := h.db.AdvanceFleetRunnerAttempt(r.Context(), attempt.ID, attempt.CurrentPhase, next, request.Revision, terminal)
	if errors.Is(err, store.ErrFleetRunnerAttemptConflict) {
		// Q10, same diagnostic as Heartbeat above.
		if superseded, supersededErr := h.db.FleetTargetEpochSupersededForPlan(r.Context(), attempt.PlanID); supersededErr != nil {
			WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to read the fleet target authority epoch")
			return
		} else if superseded {
			WriteControlProblem(w, r, http.StatusConflict, lifecycle.CodeFleetTargetAuthoritySuperseded, "fleet target authority epoch has advanced past this attempt's fence")
			return
		}
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_advance_unproven", "record successful reconciliation evidence for the current attempt and phase, then refresh before advancing")
		return
	}
	if err != nil {
		if writeFleetFenceError(w, r, err) {
			return
		}
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_update_failed", "failed to advance runner attempt")
		return
	}
	// Release: succeeded (plan.md §2.2) is committed atomically with this
	// terminal transition inside AdvanceFleetRunnerAttempt itself
	// (store/fleet_runner_attempts.go) when terminal is true, never as a
	// separate best-effort call.
	h.attachFleetRunnerTiming(updated)
	writeJSON(w, updated)
}

func (h *Handler) CancelFleetRunnerAttempt(w http.ResponseWriter, r *http.Request) {
	principal, ok := h.requireFleetRunnerPrincipal(w, r)
	if !ok {
		return
	}
	preventSensitiveResponseCaching(w)
	attempt, ok := h.requireFleetAttempt(w, r)
	if !ok {
		return
	}
	// This endpoint is runner self-cancel only. A human/operator cancellation
	// requires a separate audited administrative operation rather than the
	// protected runner mutation path.
	if !fleetRunnerPrincipalOwnsAttempt(principal, attempt) {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_attempt_binding_conflict", "only the bound GitHub Actions runner may cancel this attempt")
		return
	}
	var request fleet.RunnerCancelRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_cancel", err.Error())
		return
	}
	if request.SchemaVersion != model.FleetRunnerAttemptSchemaVersion || request.Revision <= 0 || strings.TrimSpace(request.Reason) == "" || len(request.Reason) > 1000 {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_cancel", "schemaVersion, positive revision, and a bounded reason are required")
		return
	}
	if attempt.Status == model.FleetRunnerAttemptCanceled && request.Revision == attempt.Revision-1 && strings.TrimSpace(request.Reason) == attempt.LastError {
		h.attachFleetRunnerTiming(attempt)
		writeJSON(w, attempt)
		return
	}
	updated, err := h.db.CancelFleetRunnerAttempt(r.Context(), attempt.ID, request.Revision, strings.TrimSpace(request.Reason))
	if errors.Is(err, store.ErrFleetRunnerAttemptConflict) {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_cancel_not_allowed", "only the current revision of a running attempt can be canceled")
		return
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_update_failed", "failed to cancel runner attempt")
		return
	}
	h.attachFleetRunnerTiming(updated)
	writeJSON(w, updated)
}

func (h *Handler) requireFleetPlan(w http.ResponseWriter, r *http.Request, planID string) (*model.Operation, bool) {
	if h.db == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_runner_attempt_store_unavailable", "durable runner storage is unavailable")
		return nil, false
	}
	if _, err := uuid.Parse(planID); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_plan_id", "plan ID must be a UUID")
		return nil, false
	}
	plan, err := h.db.GetOperation(r.Context(), planID)
	if err == pgx.ErrNoRows || (err == nil && plan.Kind != "fleet.capacity-plan") {
		WriteControlProblem(w, r, http.StatusNotFound, "fleet_plan_not_found", "fleet capacity plan not found")
		return nil, false
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_plan_read_failed", "failed to read fleet capacity plan")
		return nil, false
	}
	return plan, true
}

func (h *Handler) requireFleetAttempt(w http.ResponseWriter, r *http.Request) (*model.FleetRunnerAttempt, bool) {
	plan, ok := h.requireFleetPlan(w, r, chi.URLParam(r, "planID"))
	if !ok {
		return nil, false
	}
	attemptID := chi.URLParam(r, "attemptID")
	if _, err := uuid.Parse(attemptID); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_runner_attempt_id", "attempt ID must be a UUID")
		return nil, false
	}
	attempt, err := h.db.GetFleetRunnerAttempt(r.Context(), attemptID)
	if err == pgx.ErrNoRows || (err == nil && attempt.PlanID != plan.ID) {
		WriteControlProblem(w, r, http.StatusNotFound, "fleet_runner_attempt_not_found", "fleet runner attempt not found for this plan")
		return nil, false
	}
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to read fleet runner attempt")
		return nil, false
	}
	return attempt, true
}

func validateFleetRunnerStart(request fleet.RunnerAttemptStartRequest) error {
	if request.SchemaVersion != model.FleetRunnerAttemptSchemaVersion {
		return fmt.Errorf("schemaVersion must be %q", model.FleetRunnerAttemptSchemaVersion)
	}
	if strings.TrimSpace(request.RunnerAttemptID) == "" || len(request.RunnerAttemptID) > 200 {
		return fmt.Errorf("runnerAttemptId is required and must not exceed 200 characters")
	}
	if !fleetCommitSHARe.MatchString(request.CommitSHA) || !fleetPlanSHARe.MatchString(request.PlanSHA256) {
		return fmt.Errorf("commitSha and planSha256 must be lowercase Git/SHA-256 values")
	}
	if !fleetDispatchNonceRe.MatchString(request.DispatchNonce) || request.SourceDispatchRunID <= 0 {
		return fmt.Errorf("dispatchNonce and a positive sourceDispatchRunId are required")
	}
	if request.ApprovalEnvelopeSHA256 != "" && !fleetPlanSHARe.MatchString(request.ApprovalEnvelopeSHA256) || request.ConsumptionReceiptSHA256 != "" && !fleetPlanSHARe.MatchString(request.ConsumptionReceiptSHA256) {
		return fmt.Errorf("authority consumption digests must be lowercase SHA-256 values")
	}
	if strings.TrimSpace(request.PilotRunID) != request.PilotRunID {
		return fmt.Errorf("pilotRunId must be exact without surrounding whitespace")
	}
	if request.HeartbeatTimeoutSeconds != 0 && (request.HeartbeatTimeoutSeconds < minFleetHeartbeatTimeout || request.HeartbeatTimeoutSeconds > maxFleetHeartbeatTimeout) {
		return fmt.Errorf("heartbeatTimeoutSeconds must be between %d and %d", minFleetHeartbeatTimeout, maxFleetHeartbeatTimeout)
	}
	if !validOptionalFleetWorkflowURL(request.WorkflowURL) || strings.TrimSpace(request.WorkflowURL) == "" {
		return fmt.Errorf("workflowUrl must be an absolute credential-free HTTPS URL")
	}
	return nil
}

func fleetTimingClassificationFromRequest(request fleet.RunnerAttemptStartRequest) (model.FleetTimingClassification, error) {
	classification := model.FleetTimingClassification{OperationClass: strings.TrimSpace(request.OperationClass), CreatedNodeCount: request.CreatedNodeCount}
	if classification.OperationClass == "" && classification.CreatedNodeCount == 0 {
		return classification, nil
	}
	switch classification.OperationClass {
	case model.FleetTimingColdStart:
		if classification.CreatedNodeCount == 5 || classification.CreatedNodeCount == 7 {
			return classification, nil
		}
	case model.FleetTimingUnclassified:
		if classification.CreatedNodeCount >= 0 && classification.CreatedNodeCount <= 1000 {
			return classification, nil
		}
	}
	return model.FleetTimingClassification{}, fmt.Errorf("operationClass must be cold_start with createdNodeCount exactly 5 or 7, unknown with createdNodeCount 0 through 1000, or both fields must be omitted")
}

func fleetRunnerTimingMetadata(classification model.FleetTimingClassification) map[string]interface{} {
	return map[string]interface{}{"timingClassification": map[string]interface{}{
		"operationClass": classification.OperationClass, "createdNodeCount": classification.CreatedNodeCount,
	}}
}

func fleetRunnerAuthorityMetadata(request fleet.RunnerAttemptStartRequest) map[string]interface{} {
	return map[string]interface{}{"approvalEnvelopeSHA256": request.ApprovalEnvelopeSHA256, "consumptionReceiptSHA256": request.ConsumptionReceiptSHA256}
}

func mergeFleetRunnerMetadata(parts ...map[string]interface{}) map[string]interface{} {
	merged := map[string]interface{}{}
	for _, part := range parts {
		for key, value := range part {
			merged[key] = value
		}
	}
	return merged
}

func fleetTimingClassificationForAttempt(attempt *model.FleetRunnerAttempt) model.FleetTimingClassification {
	if attempt == nil || attempt.Metadata == nil {
		return model.FleetTimingClassification{}
	}
	raw, _ := attempt.Metadata["timingClassification"].(map[string]interface{})
	classification, _ := raw["operationClass"].(string)
	return model.FleetTimingClassification{OperationClass: classification, CreatedNodeCount: int(numberAsFloat64(raw["createdNodeCount"]))}
}

func fleetTimingClassificationEqual(left, right model.FleetTimingClassification) bool {
	return left.OperationClass == right.OperationClass && left.CreatedNodeCount == right.CreatedNodeCount
}

// fleetRunnerAttemptMatchesStartRequest is the one replay predicate for both
// ordinary idempotency and a concurrent insert's unique-violation recovery.
// Every item here is an immutable value durably bound to the protected runner
// request; candidate lookup must not weaken that binding.
func fleetRunnerAttemptMatchesStartRequest(attempt *model.FleetRunnerAttempt, request fleet.RunnerAttemptStartRequest, classification model.FleetTimingClassification) bool {
	if attempt == nil {
		return false
	}
	return attempt.RunnerAttemptID == strings.TrimSpace(request.RunnerAttemptID) &&
		attempt.CommitSHA == request.CommitSHA &&
		attempt.PlanSHA256 == request.PlanSHA256 &&
		attempt.SourceDispatchRunID == request.SourceDispatchRunID &&
		attempt.PilotRunID == request.PilotRunID &&
		attempt.Recovery == request.Resume &&
		attempt.WorkflowURL == strings.TrimSpace(request.WorkflowURL) &&
		attempt.HeartbeatTimeoutSeconds == normalizedFleetHeartbeatTimeout(request.HeartbeatTimeoutSeconds) &&
		fleetTimingClassificationEqual(fleetTimingClassificationForAttempt(attempt), classification) &&
		authorityMetadataMatches(attempt, request)
}

func authorityMetadataMatches(attempt *model.FleetRunnerAttempt, request fleet.RunnerAttemptStartRequest) bool {
	if attempt == nil || attempt.Metadata == nil {
		return request.ApprovalEnvelopeSHA256 == "" && request.ConsumptionReceiptSHA256 == ""
	}
	value, ok := attempt.Metadata["authorityConsumption"].(map[string]interface{})
	if !ok {
		return request.ApprovalEnvelopeSHA256 == "" && request.ConsumptionReceiptSHA256 == ""
	}
	return value["approvalEnvelopeSHA256"] == request.ApprovalEnvelopeSHA256 && value["consumptionReceiptSHA256"] == request.ConsumptionReceiptSHA256
}

func fleetRunnerRecoveryCandidateMatchesStartRequest(candidate *model.FleetRunnerAttempt, retryOf string, request fleet.RunnerAttemptStartRequest, classification model.FleetTimingClassification) bool {
	return fleetRunnerAttemptMatchesStartRequest(candidate, request, classification) && candidate.RetryOf == retryOf
}

// attachFleetRunnerTiming is presentation-only. The object is recomputed for
// every response and is deliberately not included in revision or transition
// checks; heartbeats remain liveness-only evidence.
func (h *Handler) attachFleetRunnerTiming(attempt *model.FleetRunnerAttempt) {
	if attempt == nil {
		return
	}
	attempt.Timing = model.NewFleetRunnerTiming(attempt, fleetTimingClassificationForAttempt(attempt), time.Now().UTC())
}

var fleetDispatchNonceRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

func fleetDispatchNonceHash(nonce string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(nonce)))
	return fmt.Sprintf("%x", sum[:])
}

func validateFleetRunnerDispatchBinding(cfg *config.Config, principal AccessPrincipal, planID string, request fleet.RunnerAttemptStartRequest, binding store.FleetGitHubDispatch) error {
	ci := principal.CI
	if cfg == nil || ci == nil || ci.Provider != "github-actions" || !principal.Allows(ScopeFleetOperate) {
		return fmt.Errorf("fleet runner start requires a bound GitHub Actions fleet:operate token")
	}
	if strings.TrimSpace(binding.PlanID) == "" || binding.PlanID != planID {
		return fmt.Errorf("sourceDispatchRunId does not match the protected dispatch")
	}
	if len(binding.DispatchNonceSHA256) != 64 || subtle.ConstantTimeCompare([]byte(fleetDispatchNonceHash(request.DispatchNonce)), []byte(binding.DispatchNonceSHA256)) != 1 {
		return fmt.Errorf("dispatchNonce does not match the protected dispatch")
	}
	if binding.FleetEnvironment == "disposable/external-mac/nyc3" {
		if binding.ApprovalEnvelopeSHA256 == "" || request.ApprovalEnvelopeSHA256 == "" || request.ConsumptionReceiptSHA256 == "" || subtle.ConstantTimeCompare([]byte(binding.ApprovalEnvelopeSHA256), []byte(request.ApprovalEnvelopeSHA256)) != 1 {
			return fmt.Errorf("external-Mac runner requires exact dispatch-bound approval and consumption receipt digests")
		}
	} else if request.ApprovalEnvelopeSHA256 != "" || request.ConsumptionReceiptSHA256 != "" {
		return fmt.Errorf("ordinary Fleet runner lanes require empty authority-consumption digests")
	}
	if request.PlanSHA256 != binding.PlanSHA256 || request.CommitSHA != binding.ApprovedHeadSHA || (!request.Resume && ci.SHA != binding.ApprovedHeadSHA) {
		return fmt.Errorf("runner commit or plan does not match the protected dispatch")
	}
	// Environment "staging" is intentionally not sufficient authority for a
	// disposable lane.  The exact run travels from the workflow request through
	// the durable dispatch and must still be the authority's current run.  A
	// non-disposable lane has no pilot capability at all, so every copy is empty.
	if binding.FleetEnvironment == "disposable/fleet/nyc3" || binding.FleetEnvironment == "disposable/external-mac/nyc3" {
		current := configuredPilotRunID(cfg)
		if current == "" || request.PilotRunID == "" || request.PilotRunID != binding.PilotRunID || binding.PilotRunID != current {
			return fmt.Errorf("disposable runner pilotRunId does not match dispatch and current authority")
		}
	} else if request.PilotRunID != "" || binding.PilotRunID != "" || configuredPilotRunID(cfg) != "" {
		return fmt.Errorf("ordinary Fleet runner lanes require an empty pilotRunId")
	}
	if ci.Repository != fleetRepositoryFromBinding(cfg.GitHubActionsFleetAllowedRepository) || ci.Environment != fleetControlEnvironment(binding.FleetEnvironment) || !ci.RefProtected || ci.RunID == "" || ci.RunAttempt == "" {
		return fmt.Errorf("runner GitHub identity does not match the protected Fleet environment")
	}
	if request.WorkflowURL != canonicalFleetWorkflowURL(ci) || request.RunnerAttemptID != canonicalFleetRunnerAttemptID(ci) {
		return fmt.Errorf("runner workflow identity is not canonical")
	}
	currentRun, err := strconv.ParseInt(ci.RunID, 10, 64)
	if err != nil || currentRun <= 0 {
		return fmt.Errorf("runner GitHub run identity is invalid")
	}
	currentAttempt, err := strconv.ParseInt(ci.RunAttempt, 10, 32)
	if err != nil || currentAttempt <= 0 {
		return fmt.Errorf("runner GitHub run attempt is invalid")
	}
	if request.Resume {
		if ci.Intent != "recover" || binding.RunID <= 0 || request.SourceDispatchRunID != binding.RunID || currentRun == binding.RunID {
			return fmt.Errorf("recovery must resume a bound source dispatch from a distinct recover workflow run")
		}
		return nil
	}
	if ci.Intent != "apply" || currentRun != request.SourceDispatchRunID || binding.RunID != request.SourceDispatchRunID {
		return fmt.Errorf("apply runner does not match the protected source dispatch")
	}
	if binding.RunAttempt <= 0 || currentAttempt != int64(binding.RunAttempt) {
		return fmt.Errorf("apply runner GitHub run attempt does not match the protected source dispatch")
	}
	return nil
}

func (h *Handler) awaitFleetGitHubDispatchRun(ctx context.Context, planID string, runID int64) (*store.FleetGitHubDispatch, error) {
	for attempt := 0; attempt < 3; attempt++ {
		binding, err := h.db.GetFleetGitHubDispatch(ctx, planID)
		if err != nil {
			return nil, err
		}
		if binding.RunID == runID {
			return binding, nil
		}
		if binding.RunID != 0 {
			return nil, fmt.Errorf("protected dispatch is bound to a different run")
		}
		if attempt < 2 {
			time.Sleep(25 * time.Millisecond)
		}
	}
	return nil, fmt.Errorf("protected dispatch run is pending")
}

func fleetRepositoryFromBinding(value string) string {
	repository, _, _ := strings.Cut(strings.TrimSpace(value), "@")
	return repository
}

func fleetControlEnvironment(value string) string {
	// Disposable runs intentionally use the staging GitHub Environment for
	// secret access. The exact pilotRunId binding is what separates those runs;
	// deriving "disposable" here would reject the checked-in protected lane.
	if value == "disposable/fleet/nyc3" || value == "disposable/external-mac/nyc3" {
		return "staging"
	}
	environment, _, _ := strings.Cut(strings.TrimSpace(value), "/")
	return environment
}

func canonicalFleetWorkflowURL(ci *CIIdentity) string {
	if ci == nil {
		return ""
	}
	return "https://github.com/" + ci.Repository + "/actions/runs/" + ci.RunID
}

func canonicalFleetRunnerAttemptID(ci *CIIdentity) string {
	if ci == nil {
		return ""
	}
	return "github-actions:" + ci.Repository + ":" + ci.RunID + ":" + ci.RunAttempt
}

func validOptionalFleetWorkflowURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return true
	}
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil && parsed.RawQuery == "" && parsed.Fragment == ""
}

func normalizedFleetHeartbeatTimeout(value int) int {
	if value == 0 {
		return defaultFleetHeartbeatTimeout
	}
	return value
}

func principalIdentity(principal AccessPrincipal) string {
	if value := strings.TrimSpace(principal.Subject); value != "" {
		return value
	}
	return strings.TrimSpace(principal.DeviceID)
}

func fleetRunnerPrincipalOwnsAttempt(principal AccessPrincipal, attempt *model.FleetRunnerAttempt) bool {
	// Executor lane: a separate branch. IsFleetExecutorPrincipal requires
	// CI == nil, so a CI principal never reaches it and the CI branch below is
	// unchanged.
	if IsFleetExecutorPrincipal(principal) {
		return fleetExecutorPrincipalOwnsAttempt(principal, attempt)
	}
	// Attempt-bound credential (plan-5-7 E5/E6): its own live attempt only.
	if isFleetAttemptCredential(principal) {
		return fleetAttemptCredentialOwnsAttempt(principal, attempt, true)
	}
	if attempt == nil || principal.CI == nil || principal.CI.Provider != "github-actions" || !principalHasExactScope(principal, ScopeFleetOperate) {
		return false
	}
	// Older attempts persist the token display subject. Signed V3 acceptance
	// persists the stable GitHub Actions actor derived from verified claims.
	stableIdentity := ""
	if principal.CI.RepositoryOwnerID != "" && principal.CI.RepositoryID != "" && principal.CI.RunID != "" && principal.CI.RunAttempt != "" {
		stableIdentity = strings.Join([]string{principal.CI.RepositoryOwnerID, principal.CI.RepositoryID, principal.CI.RunID, principal.CI.RunAttempt}, ":")
	}
	legacyIdentity := principalIdentity(principal)
	if attempt.PrincipalSubject == "" || (attempt.PrincipalSubject != legacyIdentity && (stableIdentity == "" || attempt.PrincipalSubject != stableIdentity)) {
		return false
	}
	return attempt.RunnerAttemptID == canonicalFleetRunnerAttemptID(principal.CI) && attempt.WorkflowURL == canonicalFleetWorkflowURL(principal.CI)
}

func fleetRunnerCanReadAttempt(principal AccessPrincipal, attempt *model.FleetRunnerAttempt) bool {
	if isFleetAttemptCredential(principal) {
		return fleetAttemptCredentialOwnsAttempt(principal, attempt, false)
	}
	return principal.Allows(ScopeAPIRead) || fleetRunnerPrincipalOwnsAttempt(principal, attempt)
}

func principalHasExactScope(principal AccessPrincipal, scope string) bool {
	for _, candidate := range principal.Scopes {
		if candidate == scope {
			return true
		}
	}
	return false
}

func nextFleetRunnerPhase(current string, requiresDrain bool) (string, bool, error) {
	return lifecycle.NextPhase(lifecycle.PostgresLegacy, current, requiresDrain)
}

func nextFleetRunnerPhaseForPlan(current string, plan *model.Operation) (string, bool, error) {
	if plan == nil {
		return "", false, fmt.Errorf("fleet plan is unavailable")
	}
	data, err := json.Marshal(plan.Payload)
	if err != nil {
		return "", false, fmt.Errorf("fleet plan payload is invalid")
	}
	var typed fleet.CapacityPlan
	if err := json.Unmarshal(data, &typed); err != nil {
		return "", false, fmt.Errorf("fleet plan payload is invalid")
	}
	form, err := typed.ProtectedTerminalForm()
	if err != nil {
		return "", false, err
	}
	requiresDrain := fleetPlanRequiresDrain(plan)
	if form == "" {
		return nextFleetRunnerPhase(current, requiresDrain)
	}
	phases := lifecycle.PhasesWithProtectedPoststate(lifecycle.PostgresLegacy, requiresDrain, true)
	for i, phase := range phases {
		if phase == current {
			if i == len(phases)-1 {
				return phase, true, nil
			}
			return phases[i+1], false, nil
		}
	}
	return "", false, fmt.Errorf("current phase is not supported")
}

func fleetRunnerPhases(requiresDrain bool) []string {
	return lifecycle.Phases(lifecycle.PostgresLegacy, requiresDrain)
}

// firstIncompleteFleetRunnerPhase makes workflow restarts resumable only from
// successful evidence bound to the exact durable attempt. Compatibility-era
// records without attemptId never advance protected runner state.
func firstIncompleteFleetRunnerPhase(plan *model.Operation, checkpoints []model.Operation, attemptID string) (string, bool) {
	succeeded := make(map[string]bool, len(checkpoints))
	for _, checkpoint := range checkpoints {
		boundID, _ := checkpoint.Payload["attemptId"].(string)
		if attemptID == "" || boundID != attemptID {
			continue
		}
		if _, err := uuid.Parse(boundID); err != nil || checkpoint.Status != model.OperationSucceeded {
			continue
		}
		phase, _ := checkpoint.Payload["phase"].(string)
		succeeded[phase] = true
	}
	for _, phase := range fleetRunnerPhases(fleetPlanRequiresDrain(plan)) {
		if !succeeded[phase] {
			return phase, false
		}
	}
	return "complete", true
}

// requireFleetRunnerPrincipal selects the lane by principal. An executor
// principal (managed token, exact fleet:execute, CI == nil) on a
// fleet-executor device takes the executor lane; every other principal gets
// exactly the GitHub lane's requireFleetOperateScope.
func (h *Handler) requireFleetRunnerPrincipal(w http.ResponseWriter, r *http.Request) (AccessPrincipal, bool) {
	if principal, ok := AccessPrincipalFromRequest(r); ok && IsFleetExecutorPrincipal(principal) {
		if !h.fleetExecutorDeviceHasPlatform(r.Context(), principal) {
			WriteControlProblem(w, r, http.StatusForbidden, "insufficient_scope", "the executor lane requires a "+FleetExecutorPlatform+" device")
			return AccessPrincipal{}, false
		}
		return principal, true
	}
	return requireFleetOperateScope(w, r)
}

// fleetExecutorDeviceHasPlatform is the defence-in-depth platform check: the
// principal's live, unrevoked device must be a fleet-executor device.
func (h *Handler) fleetExecutorDeviceHasPlatform(ctx context.Context, principal AccessPrincipal) bool {
	if h.db == nil {
		return false
	}
	device, err := h.db.ActiveAccessDevice(ctx, principal.DeviceID)
	return err == nil && device != nil && isFleetExecutorPlatform(device.Platform)
}

// fleetExecutorPrincipalOwnsAttempt is the executor branch of
// fleetRunnerPrincipalOwnsAttempt: the attempt is an executor-lane attempt
// owned by this device (principal_subject managed-device:<deviceId>) whose
// identifiers are internally consistent.
func fleetExecutorPrincipalOwnsAttempt(principal AccessPrincipal, attempt *model.FleetRunnerAttempt) bool {
	return fleetExecutorAttemptConsistent(attempt) && attempt.PrincipalSubject == executor.PrincipalSubject(principal.DeviceID)
}

// fleetExecutorAttemptConsistent reports an executor-lane attempt whose
// identifiers agree with each other (no owner check).
func fleetExecutorAttemptConsistent(attempt *model.FleetRunnerAttempt) bool {
	if attempt == nil || attempt.SourceDispatchRunID != 0 {
		return false
	}
	metadata, ok := store.FleetExecutorAttemptMetadata(attempt)
	droplet, invocation, planID, idOK := executor.ParseRunnerAttemptID(attempt.RunnerAttemptID)
	return ok && idOK && attempt.PlanID == planID && attempt.WorkflowURL == executor.WorkflowURL(droplet, invocation) &&
		metadata.DropletID == droplet && metadata.InvocationID == invocation
}

func isFleetAttemptCredential(p AccessPrincipal) bool {
	_, ok := FleetAttemptCredentialAttemptID(p)
	return ok
}

// fleetAttemptCredentialOwnsAttempt admits the attempt-bound credential for
// exactly its bound attempt: an executor-lane attempt of the path plan (the
// caller resolved the attempt under that plan). live additionally requires a
// queued or running attempt, so a finished attempt's credential, which stays
// valid until its grant expires, can no longer write.
func fleetAttemptCredentialOwnsAttempt(principal AccessPrincipal, attempt *model.FleetRunnerAttempt, live bool) bool {
	if attempt == nil || !FleetAttemptCredentialMayActOn(principal, attempt.ID) || !fleetExecutorAttemptConsistent(attempt) {
		return false
	}
	return !live || attempt.Status == model.FleetRunnerAttemptQueued || attempt.Status == model.FleetRunnerAttemptRunning
}

// requireFleetRunnerOrAttemptPrincipal is requireFleetRunnerPrincipal plus the
// attempt-bound credential as a third lane. Attempt start and cancel keep
// requireFleetRunnerPrincipal, which refuses the credential.
func (h *Handler) requireFleetRunnerOrAttemptPrincipal(w http.ResponseWriter, r *http.Request) (AccessPrincipal, bool) {
	if principal, ok := AccessPrincipalFromRequest(r); ok && isFleetAttemptCredential(principal) {
		return principal, true
	}
	return h.requireFleetRunnerPrincipal(w, r)
}

// fleetRunnerCanReadAttemptEvidence is the reconciliation-read ownership
// check: the attempt-bound credential may read its own attempt's evidence
// whatever the attempt's status.
func fleetRunnerCanReadAttemptEvidence(principal AccessPrincipal, attempt *model.FleetRunnerAttempt) bool {
	if isFleetAttemptCredential(principal) {
		return fleetAttemptCredentialOwnsAttempt(principal, attempt, false)
	}
	return fleetRunnerPrincipalOwnsAttempt(principal, attempt)
}

// fleetConvergePlanVerified reports whether plan is a converge plan whose
// digest and signature verify under the current or a previous audit key.
func (h *Handler) fleetConvergePlanVerified(plan *model.Operation) bool {
	keys := []string{}
	if h.cfg != nil {
		keys = append(keys, h.cfg.AuditSigningKey)
		keys = append(keys, h.cfg.AuditPreviousSigningKeys...)
	}
	converge, decoded := decodeConvergePlan(plan)
	return decoded && controller.VerifyConvergePlan(converge, keys)
}

// validateFleetExecutorStart is the executor lane's own start validator. The
// GitHub-lane validators are never called for an executor principal.
func validateFleetExecutorStart(planID string, request executor.AttemptStartRequest) (model.FleetTimingClassification, error) {
	if err := request.Validate(planID); err != nil {
		return model.FleetTimingClassification{}, err
	}
	classification, err := fleetTimingClassificationFromRequest(fleet.RunnerAttemptStartRequest{OperationClass: request.OperationClass, CreatedNodeCount: request.CreatedNodeCount})
	if err != nil {
		return model.FleetTimingClassification{}, &executor.Error{Code: executor.CodeInvalidFleetExecutorRequest, Reason: err.Error()}
	}
	return classification, nil
}

// writeFleetExecutorError maps an executor-lane store refusal: a fence or
// epoch refusal (409), or an *executor.Error with its pinned HTTP status.
func writeFleetExecutorError(w http.ResponseWriter, r *http.Request, err error) bool {
	if writeFleetFenceError(w, r, err) {
		return true
	}
	var refusal *executor.Error
	if !errors.As(err, &refusal) {
		return false
	}
	status, ok := executor.CodeStatus[refusal.Code]
	if !ok {
		status = http.StatusConflict
	}
	WriteControlProblem(w, r, status, refusal.Code, refusal.Error())
	return true
}

// startFleetExecutorAttempt is the executor lane of StartFleetRunnerAttempt:
// decode (DisallowUnknownFields, so GitHub-lane fields are refused), validate,
// then one store transaction acquires the fence, binds it and inserts the
// attempt (or, with resume, admits one recovery).
func (h *Handler) startFleetExecutorAttempt(w http.ResponseWriter, r *http.Request, principal AccessPrincipal, plan *model.Operation) {
	var request executor.AttemptStartRequest
	if err := decodeControlJSON(w, r, &request); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, executor.CodeInvalidFleetExecutorRequest, err.Error())
		return
	}
	if _, err := validateFleetExecutorStart(plan.ID, request); err != nil {
		writeFleetExecutorError(w, r, err)
		return
	}
	// The plan must be a converge plan whose digest and signature verify under
	// the converge-aware verifier (the GitHub-lane verifier rejects it).
	// Replays of an already admitted attempt skip nothing: the plan is immutable.
	convergePlan, decoded := decodeConvergePlan(plan)
	if !decoded {
		WriteControlProblem(w, r, http.StatusConflict, executor.CodeFleetPlanNotConverge, "the plan is not a converge plan")
		return
	}
	if !h.fleetConvergePlanVerified(plan) {
		WriteControlProblem(w, r, http.StatusConflict, "fleet_plan_invalid", "converge plan failed integrity verification")
		return
	}
	if h.executorStartVerifier != nil && !request.Resume {
		existing, listErr := h.db.ListFleetRunnerAttempts(r.Context(), plan.ID, 100)
		if listErr != nil {
			WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_read_failed", "failed to inspect prior runner attempts")
			return
		}
		replay := false
		for index := range existing {
			replay = replay || existing[index].RunnerAttemptID == request.RunnerAttemptID
		}
		if !verifyFleetExecutorStart(w, r, h.executorStartVerifier, *convergePlan.Converge, request, replay) {
			return
		}
	}
	request.HeartbeatTimeoutSeconds = normalizedFleetHeartbeatTimeout(request.HeartbeatTimeoutSeconds)
	result, err := h.db.CreateFleetExecutorAttempt(r.Context(), store.FleetExecutorStart{
		PlanID: plan.ID, Request: request, PrincipalSubject: executor.PrincipalSubject(principal.DeviceID),
	})
	if err != nil {
		if writeFleetExecutorError(w, r, err) {
			return
		}
		if pgErr, duplicate := err.(*pgconn.PgError); duplicate && pgErr.Code == "23505" {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_runner_attempt_exists", "a runner attempt with this identity already exists")
			return
		}
		WriteControlProblem(w, r, http.StatusInternalServerError, "fleet_runner_attempt_store_failed", "failed to durably start executor runner attempt")
		return
	}
	h.attachFleetRunnerTiming(result.Attempt)
	if result.Replayed {
		writeJSON(w, result.Attempt)
		return
	}
	w.Header().Set("Location", "/api/v1/fleet/plans/"+plan.ID+"/attempts/"+result.Attempt.ID)
	writeJSONStatus(w, http.StatusCreated, result.Attempt)
}

func requireFleetReadScope(w http.ResponseWriter, r *http.Request) (AccessPrincipal, bool) {
	if principal, exists := AccessPrincipalFromRequest(r); exists && (principal.Allows(ScopeAPIRead) || principal.Allows(ScopeFleetOperate)) {
		return principal, true
	}
	return requireControlScope(w, r, ScopeAPIRead)
}

func requireFleetRunnerPrincipal(w http.ResponseWriter, r *http.Request) (AccessPrincipal, bool) {
	principal, ok := requireControlScope(w, r, ScopeFleetOperate)
	if !ok {
		return AccessPrincipal{}, false
	}
	if principal.CI == nil {
		WriteControlProblem(w, r, http.StatusForbidden, "fleet_runner_oidc_required", "runner attempt lifecycle requires a verified GitHub Actions workload identity")
		return AccessPrincipal{}, false
	}
	return principal, true
}

func validateRunnerAttemptCreate(request fleet.RunnerAttemptCreateRequest) error {
	if request.SchemaVersion != fleet.RunnerAttemptSchemaVersion {
		return fmt.Errorf("schemaVersion must be %q", fleet.RunnerAttemptSchemaVersion)
	}
	if !validRunnerAttemptID(request.RunnerAttemptID) || !fleetCommitSHARe.MatchString(request.CommitSHA) || !fleetPlanSHARe.MatchString(request.PlanSHA256) || !fleetPlanSHARe.MatchString(request.DispatchNonce) || !validGitHubRunID(request.SourceDispatchRunID) || !safeFleetWorkflowURL(request.WorkflowURL) || request.HeartbeatTimeoutSeconds < 30 || request.HeartbeatTimeoutSeconds > 900 {
		return fmt.Errorf("runner attempt fields are invalid")
	}
	return nil
}

func validRunnerAttemptID(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" && len(value) <= 200
}

func safeFleetWorkflowURL(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
}

func canonicalWorkflowRunURL(repository, runID string) string {
	return "https://github.com/" + repository + "/actions/runs/" + runID
}

func canonicalRunnerAttemptID(ci *CIIdentity) string {
	if ci == nil {
		return ""
	}
	return "github-actions:" + ci.Repository + ":" + ci.RunID + ":" + ci.RunAttempt
}

func validGitHubRunID(value string) bool {
	return len(value) <= 20 && strings.TrimSpace(value) != "" && strings.TrimLeft(value, "0123456789") == "" && value[0] != '0'
}

func hashFleetDispatchNonce(nonce string) string {
	sum := sha256.Sum256([]byte(nonce))
	return hex.EncodeToString(sum[:])
}

func (h *Handler) fleetPlanReadable(r *http.Request, plan *model.Operation) bool {
	principal, present := AccessPrincipalFromRequest(r)
	if !present || principal.Legacy || principal.Allows(ScopeAdmin) || principal.Allows(ScopeAPIRead) || principal.Allows(ScopeAPIWrite) {
		return true
	}
	if plan == nil || !principal.Allows(ScopeFleetOperate) || principal.CI == nil {
		return false
	}
	if principal.CI.Intent == "apply" {
		binding, err := h.db.GetFleetGitHubDispatch(r.Context(), plan.ID)
		return err == nil && binding.RunID > 0 && principal.CI.RunID == fmt.Sprintf("%d", binding.RunID) && principal.CI.SHA == binding.ApprovedHeadSHA
	}
	if principal.CI.Intent != "recover" {
		return false
	}
	attempts, err := h.db.ListV3FleetRunnerAttempts(r.Context(), plan.ID)
	if err != nil {
		return false
	}
	for _, attempt := range attempts {
		if attempt.RunnerAttemptID == canonicalRunnerAttemptID(principal.CI) && attempt.WorkflowURL == canonicalWorkflowRunURL(principal.CI.Repository, principal.CI.RunID) {
			return true
		}
	}
	return false
}
