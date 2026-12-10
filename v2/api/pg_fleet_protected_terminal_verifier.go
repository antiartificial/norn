package main

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"norn/v2/api/config"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet"
	"norn/v2/api/handler"
	"norn/v2/api/model"
	"norn/v2/api/store"
)

type pgProtectedTerminalReceiptStore struct {
	db interface {
		ReadFleetRunnerAttempt(context.Context, string) (*model.FleetRunnerAttempt, error)
		GetOperation(context.Context, string) (*model.Operation, error)
		ReadFleetTerminalPredecessorID(context.Context, string, string) (string, error)
	}
	acceptance interface {
		VerifyAcceptedOperation(context.Context, string) (store.AcceptedOperation, error)
	}
}

func registerPGFleetProtectedTerminalVerifierRoute(router chi.Router, cfg *config.Config, h *handler.Handler, db *store.DB) {
	if cfg == nil || !cfg.FleetProtectedTerminalVerifierReadEnabled || cfg.FleetGitHubRepository != protectedTerminalVerifierRepository {
		return
	}
	verifier, _ := h.OperationStore().(interface {
		VerifyAcceptedOperation(context.Context, string) (store.AcceptedOperation, error)
	})
	state := pgProtectedTerminalReceiptStore{db: db, acceptance: verifier}
	router.With(offlineEffectNoStore).Get("/api/v1/fleet/verifier/plans/{planID}/attempts/{attemptID}/terminal-receipt", etcdProtectedTerminalVerifierRead(state, protectedTerminalVerifierRepository))
}

func (s pgProtectedTerminalReceiptStore) GetFleetRunnerTerminalReceipt(ctx context.Context, planID, attemptID string) (etcdstore.FleetRunnerTerminalReceipt, error) {
	var zero etcdstore.FleetRunnerTerminalReceipt
	if s.db == nil || s.acceptance == nil {
		return zero, fmt.Errorf("protected terminal acceptance verifier unavailable")
	}
	current, err := s.db.ReadFleetRunnerAttempt(ctx, attemptID)
	if err != nil {
		return zero, err
	}
	if current.PlanID != planID || current.Status != model.FleetRunnerAttemptSucceeded || current.CurrentPhase != "complete" || current.FinishedAt == nil {
		return zero, pgx.ErrNoRows
	}
	plan, err := s.db.GetOperation(ctx, planID)
	if err != nil {
		return zero, err
	}
	if plan.Kind != "fleet.capacity-plan" {
		return zero, pgx.ErrNoRows
	}
	encoded, err := json.Marshal(plan.Payload)
	if err != nil {
		return zero, err
	}
	var typedPlan fleet.CapacityPlan
	if err := json.Unmarshal(encoded, &typedPlan); err != nil {
		return zero, err
	}
	form, err := typedPlan.ProtectedTerminalForm()
	if err != nil || form == "" {
		return zero, pgx.ErrNoRows
	}
	id, err := s.db.ReadFleetTerminalPredecessorID(ctx, planID, attemptID)
	if err != nil {
		return zero, err
	}
	accepted, err := s.acceptance.VerifyAcceptedOperation(ctx, id)
	if err != nil {
		return zero, err
	}
	request, err := store.FleetReconciliationRequestFromOperation(accepted.Operation)
	if err != nil || accepted.Operation.ID != id || accepted.Operation.Kind != "fleet.reconciliation" || accepted.Operation.Ref != planID ||
		accepted.Operation.Status != model.OperationSucceeded || request.AttemptID != attemptID || request.Phase != "postchange_verified" ||
		request.Status != "succeeded" || request.CommitSHA != current.CommitSHA || request.PlanSHA256 != current.PlanSHA256 {
		return zero, pgx.ErrNoRows
	}
	attempt := fleet.RunnerAttempt{
		ID: current.ID, PlanID: current.PlanID, RunnerAttemptID: current.RunnerAttemptID,
		Status: string(current.Status), CurrentPhase: current.CurrentPhase, CommitSHA: current.CommitSHA,
		PlanSHA256: current.PlanSHA256, WorkflowURL: current.WorkflowURL, FinishedAt: current.FinishedAt,
	}
	receipt := etcdstore.FleetRunnerTerminalReceipt{Attempt: attempt, Reconciliation: accepted}
	switch form {
	case "single-target":
		intent, err := fleet.BuildProtectedApplyTerminalIntent(typedPlan.ProtectedApplyPrestate, typedPlan.ProtectedApplyTransitionRule, request.ObservedProtectedApplyPoststate, planID, attemptID, current.CommitSHA, current.PlanSHA256)
		if err != nil || request.ProtectedApplyTerminalDigest != intent.CanonicalDigest || request.ObservedProtectedFleetApplyPoststate != nil || request.ProtectedFleetApplyTerminalDigest != "" {
			return zero, pgx.ErrNoRows
		}
		receipt.ProtectedApplyTerminalIntent = &intent
	case "whole-fleet":
		intent, err := fleet.BuildProtectedFleetApplyTerminalIntent(typedPlan.ProtectedFleetApplyPrestate, typedPlan.ProtectedFleetApplyRule, request.ObservedProtectedFleetApplyPoststate, planID, attemptID, current.CommitSHA, current.PlanSHA256)
		if err != nil || request.ProtectedFleetApplyTerminalDigest != intent.CanonicalDigest || request.ObservedProtectedApplyPoststate != nil || request.ProtectedApplyTerminalDigest != "" {
			return zero, pgx.ErrNoRows
		}
		receipt.ProtectedFleetApplyTerminalIntent = &intent
	default:
		return zero, pgx.ErrNoRows
	}
	return receipt, nil
}
