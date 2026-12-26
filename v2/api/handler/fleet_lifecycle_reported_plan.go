package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type LifecycleReportedPlanStore interface {
	ReadLifecyclePlanLaunch(context.Context, string) (etcdstore.LifecyclePlanLaunchView, error)
	ListLifecycleReportedPlanLaunches(context.Context, string) ([]etcdstore.LifecyclePlanLaunchView, string, error)
	SelectLifecyclePlanRun(context.Context, string, uint64, string) (etcdstore.LifecyclePlanSelection, bool, error)
	RequestLifecyclePlanVerification(context.Context, string, string) (etcdstore.LifecyclePlanVerificationView, bool, error)
}

// The dedicated verifier must independently check the reported run and its
// protected artifact before invoking this non-authorizing handoff. The
// authority binds the selector to its signed launch report and claim.
func FleetLifecycleReportedPlanSelection(state LifecycleReportedPlanStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecyclePlanVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_verifier_required", "a dedicated lifecycle plan verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		var input struct {
			AttemptID string `json:"attemptId"`
			PlanRunID uint64 `json:"planRunId"`
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || decodeControlJSON(w, r, &input) != nil || uuid.Validate(input.AttemptID) != nil || input.PlanRunID == 0 || input.PlanRunID > 1<<53-1 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_reported_plan", "exact operation, attempt and run are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "reported plan authority unavailable")
			return
		}
		launch, err := state.ReadLifecyclePlanLaunch(r.Context(), id)
		if err != nil || launch.Claim == nil || launch.Report == nil || launch.Claim.AttemptID != input.AttemptID || launch.Report.AttemptID != input.AttemptID || launch.Report.RunID != input.PlanRunID || launch.Report.IndependentlyVerified || launch.Report.AuthorizesApply {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_reported_plan_conflict", "launch report does not match; reopen the operation")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		selection, _, err := state.SelectLifecyclePlanRun(r.Context(), id, input.PlanRunID, principal.TokenID)
		if errors.Is(err, operator.ErrInvalid) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_reported_plan_conflict", "another plan is selected or operation is no longer eligible")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_reported_plan_unconfirmed", "selection may be recorded; reopen the operation before retrying")
			return
		}
		verification, _, err := state.RequestLifecyclePlanVerification(r.Context(), id, principal.TokenID)
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_reported_plan_unconfirmed", "selection is recorded; verification request may be recorded; reopen the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-reported-plan-handoff/v1", "selection": selection, "verification": verification, "authorizesApply": false})
	}
}

func FleetLifecycleReportedPlanQueue(state LifecycleReportedPlanStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecyclePlanVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_verifier_required", "a dedicated lifecycle plan verifier credential is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "reported plan authority unavailable")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_cursor", "invalid queue cursor")
			return
		}
		items, next, err := state.ListLifecycleReportedPlanLaunches(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "reported plan queue unavailable")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-reported-plan-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false})
	}
}
