package main

// A deliberately narrow server-verified snapshot for the independent
// protected-run verifier. It projects Norn's durable terminal state without
// providing a portable proof, admitting a runner, releasing a fence, or
// opening any gate.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"norn/v2/api/config"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet"
	"norn/v2/api/handler"
	"norn/v2/api/store"
)

const protectedTerminalVerifierSubject = "fleet-protected-terminal-verifier:work-staging"
const protectedTerminalVerifierRepository = "antiartificial/norn-fleet"

var protectedTerminalCommitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
var protectedTerminalPlanRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

type protectedTerminalReceiptStore interface {
	GetFleetRunnerTerminalReceipt(context.Context, string, string) (etcdstore.FleetRunnerTerminalReceipt, error)
}

type protectedTerminalReconciliationSnapshot struct {
	OperationID                       string                                      `json:"operationId"`
	OperationKind                     string                                      `json:"operationKind"`
	OperationRef                      string                                      `json:"operationRef"`
	AcceptanceIntentID                string                                      `json:"acceptanceIntentId"`
	AcceptedAt                        time.Time                                   `json:"acceptedAt"`
	CanonicalDigest                   string                                      `json:"canonicalDigest"`
	Phase                             string                                      `json:"phase"`
	Status                            string                                      `json:"status"`
	AttemptID                         string                                      `json:"attemptId"`
	CommitSHA                         string                                      `json:"commitSha"`
	PlanSHA256                        string                                      `json:"planSha256"`
	TerminalForm                      string                                      `json:"terminalForm,omitempty"`
	ApprovedPrestate                  *fleet.ProtectedApplyPrestate               `json:"approvedPrestate,omitempty"`
	ApprovedTransitionRule            *fleet.ProtectedApplyTransitionRule         `json:"approvedTransitionRule,omitempty"`
	ObservedPoststate                 *fleet.ObservedProtectedApplyPoststate      `json:"observedPoststate,omitempty"`
	ProtectedApplyTerminalDigest      string                                      `json:"protectedApplyTerminalDigest,omitempty"`
	ApprovedFleetPrestate             *fleet.ProtectedFleetApplyPrestate          `json:"approvedFleetPrestate,omitempty"`
	ApprovedFleetRule                 *fleet.ProtectedFleetApplyRule              `json:"approvedFleetRule,omitempty"`
	ObservedFleetPoststate            *fleet.ObservedProtectedFleetApplyPoststate `json:"observedFleetPoststate,omitempty"`
	ProtectedFleetApplyTerminalDigest string                                      `json:"protectedFleetApplyTerminalDigest,omitempty"`
}

func protectedTerminalFormMatches(receipt etcdstore.FleetRunnerTerminalReceipt,
	reconciliation fleet.ReconciliationRequest) bool {
	a := receipt.Attempt
	single, whole := receipt.ProtectedApplyTerminalIntent, receipt.ProtectedFleetApplyTerminalIntent
	if (single == nil) == (whole == nil) {
		return false
	}
	if single != nil {
		return single.Valid() && single.PlanID == a.PlanID && single.AttemptID == a.ID &&
			single.SourceCommit == a.CommitSHA && single.PlanSHA256 == a.PlanSHA256 &&
			reconciliation.ProtectedApplyTerminalDigest == single.CanonicalDigest &&
			reflect.DeepEqual(reconciliation.ObservedProtectedApplyPoststate, &single.ObservedPoststate) &&
			reconciliation.ObservedProtectedFleetApplyPoststate == nil &&
			reconciliation.ProtectedFleetApplyTerminalDigest == ""
	}
	return whole.Valid() && whole.PlanID == a.PlanID && whole.AttemptID == a.ID &&
		whole.SourceCommit == a.CommitSHA && whole.PlanSHA256 == a.PlanSHA256 &&
		reconciliation.ProtectedFleetApplyTerminalDigest == whole.CanonicalDigest &&
		reflect.DeepEqual(reconciliation.ObservedProtectedFleetApplyPoststate, &whole.ObservedPoststate) &&
		reconciliation.ObservedProtectedApplyPoststate == nil &&
		reconciliation.ProtectedApplyTerminalDigest == ""
}

func registerEtcdFleetProtectedTerminalVerifierRoute(router chi.Router, cfg *config.Config, identities *etcdstore.AuthStore, state protectedTerminalReceiptStore) {
	if cfg == nil || !cfg.FleetProtectedTerminalVerifierReadEnabled || cfg.FleetGitHubRepository != protectedTerminalVerifierRepository {
		return
	}
	auth := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetProtectedTerminalVerify)
	router.With(offlineEffectNoStore, auth).Get("/api/v1/fleet/verifier/plans/{planID}/attempts/{attemptID}/terminal-receipt", etcdProtectedTerminalVerifierRead(state, protectedTerminalVerifierRepository))
}

func protectedTerminalVerifierPrincipal(r *http.Request) bool {
	p, ok := handler.AccessPrincipalFromRequest(r)
	return ok && p.Source == handler.AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil &&
		p.DeviceID == "" && p.Subject == protectedTerminalVerifierSubject && p.TokenID != "" &&
		len(p.Scopes) == 1 && p.Scopes[0] == handler.ScopeFleetProtectedTerminalVerify &&
		!p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

func protectedTerminalRunMatches(runnerAttemptID, workflowURL, repository, runID, runAttempt string) bool {
	return repository != "" && runnerAttemptID == "github-actions:"+repository+":"+runID+":"+runAttempt &&
		workflowURL == "https://github.com/"+repository+"/actions/runs/"+runID
}

func etcdProtectedTerminalVerifierRead(state protectedTerminalReceiptStore, repository string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !protectedTerminalVerifierPrincipal(r) {
			handler.WriteControlProblem(w, r, http.StatusForbidden, "protected_terminal_verifier_required", "a dedicated protected terminal verifier token is required")
			return
		}
		planID, attemptID := chi.URLParam(r, "planID"), chi.URLParam(r, "attemptID")
		query := r.URL.Query()
		runID, runAttempt := query.Get("runId"), query.Get("runAttempt")
		sourceCommit, planSHA256 := query.Get("sourceCommit"), query.Get("planSha256")
		if r.ContentLength != 0 || uuid.Validate(planID) != nil || uuid.Validate(attemptID) != nil ||
			len(query) != 4 || len(query["runId"]) != 1 || len(query["runAttempt"]) != 1 ||
			len(query["sourceCommit"]) != 1 || len(query["planSha256"]) != 1 ||
			!githubRunSelector(runID) || !githubRunSelector(runAttempt) || !protectedTerminalCommitRE.MatchString(sourceCommit) || !protectedTerminalPlanRE.MatchString(planSHA256) {
			handler.WriteControlProblem(w, r, http.StatusBadRequest, "invalid_protected_terminal_verifier_request", "exact run, run attempt, source commit, plan digest, plan and attempt are required")
			return
		}
		if state == nil {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "protected_terminal_verifier_unavailable", "protected terminal receipt store is unavailable")
			return
		}
		receipt, err := state.GetFleetRunnerTerminalReceipt(r.Context(), planID, attemptID)
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, pgx.ErrNoRows) {
			handler.WriteControlProblem(w, r, http.StatusConflict, "protected_terminal_unproven", "the exact protected attempt has no terminal reconciliation receipt")
			return
		}
		if err != nil {
			handler.WriteControlProblem(w, r, http.StatusServiceUnavailable, "protected_terminal_verifier_unavailable", "terminal reconciliation receipt could not be verified")
			return
		}
		attempt, accepted := receipt.Attempt, receipt.Reconciliation
		reconciliation, reconciliationErr := store.FleetReconciliationRequestFromOperation(accepted.Operation)
		predecessor := "postchange_verified"
		if attempt.PlanID != planID || attempt.ID != attemptID || attempt.Status != "succeeded" || attempt.CurrentPhase != "complete" || attempt.FinishedAt == nil ||
			attempt.CommitSHA != sourceCommit || attempt.PlanSHA256 != planSHA256 ||
			!protectedTerminalRunMatches(attempt.RunnerAttemptID, attempt.WorkflowURL, repository, runID, runAttempt) || accepted.Operation.ID == "" ||
			accepted.Operation.Kind != "fleet.reconciliation" || accepted.Operation.Ref != planID || accepted.AcceptanceIntentID == "" ||
			accepted.Intent.ID != accepted.AcceptanceIntentID || accepted.Intent.OperationID != accepted.Operation.ID || accepted.Intent.AcceptedAt.IsZero() ||
			accepted.Intent.CanonicalDigest == "" || reconciliationErr != nil ||
			!protectedTerminalFormMatches(receipt, reconciliation) ||
			reconciliation.Status != "succeeded" || reconciliation.Phase != predecessor || reconciliation.AttemptID != attempt.ID ||
			reconciliation.CommitSHA != attempt.CommitSHA || reconciliation.PlanSHA256 != attempt.PlanSHA256 {
			handler.WriteControlProblem(w, r, http.StatusConflict, "protected_terminal_selector_mismatch", "stored terminal receipt does not match the exact protected runner selectors")
			return
		}
		terminal := protectedTerminalReconciliationSnapshot{
			OperationID: accepted.Operation.ID, OperationKind: accepted.Operation.Kind,
			OperationRef: accepted.Operation.Ref, AcceptanceIntentID: accepted.AcceptanceIntentID,
			AcceptedAt: accepted.Intent.AcceptedAt, CanonicalDigest: accepted.Intent.CanonicalDigest,
			Phase: reconciliation.Phase, Status: reconciliation.Status,
			AttemptID: reconciliation.AttemptID, CommitSHA: reconciliation.CommitSHA,
			PlanSHA256: reconciliation.PlanSHA256,
		}
		schema := "norn.fleet-protected-terminal-verifier-snapshot/v1"
		if single := receipt.ProtectedApplyTerminalIntent; single != nil {
			terminal.ApprovedPrestate = &single.ApprovedPrestate
			terminal.ApprovedTransitionRule = &single.ApprovedTransitionRule
			terminal.ObservedPoststate = &single.ObservedPoststate
			terminal.ProtectedApplyTerminalDigest = single.CanonicalDigest
		} else {
			whole := receipt.ProtectedFleetApplyTerminalIntent
			schema = "norn.fleet-protected-terminal-verifier-snapshot/v2"
			terminal.TerminalForm = "whole-fleet"
			terminal.ApprovedFleetPrestate = &whole.ApprovedPrestate
			terminal.ApprovedFleetRule = &whole.ApprovedTransitionRule
			terminal.ObservedFleetPoststate = &whole.ObservedPoststate
			terminal.ProtectedFleetApplyTerminalDigest = whole.CanonicalDigest
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			SchemaVersion          string                                  `json:"schemaVersion"`
			Verification           string                                  `json:"verification"`
			ObservedAt             time.Time                               `json:"observedAt"`
			PlanID                 string                                  `json:"planId"`
			AttemptID              string                                  `json:"attemptId"`
			GitHubRunID            string                                  `json:"githubRunId"`
			GitHubRunAttempt       string                                  `json:"githubRunAttempt"`
			SourceCommit           string                                  `json:"sourceCommit"`
			PlanSHA256             string                                  `json:"planSha256"`
			Status                 string                                  `json:"status"`
			CurrentPhase           string                                  `json:"currentPhase"`
			FinishedAt             *time.Time                              `json:"finishedAt"`
			TerminalReconciliation protectedTerminalReconciliationSnapshot `json:"terminalReconciliation"`
		}{
			SchemaVersion: schema, Verification: "norn-server-verified", ObservedAt: time.Now().UTC(), PlanID: attempt.PlanID, AttemptID: attempt.ID,
			GitHubRunID: runID, GitHubRunAttempt: runAttempt, SourceCommit: attempt.CommitSHA, PlanSHA256: attempt.PlanSHA256,
			Status: attempt.Status, CurrentPhase: attempt.CurrentPhase, FinishedAt: attempt.FinishedAt,
			TerminalReconciliation: terminal,
		})
	}
}

func githubRunSelector(value string) bool {
	return len(value) <= 20 && value != "" && strings.TrimLeft(value, "0123456789") == "" && value[0] != '0'
}
