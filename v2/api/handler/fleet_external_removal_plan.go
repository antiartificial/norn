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

type ExternalRemovalPlanStore interface {
	RecordVerifiedExternalRemovalPlan(context.Context, string, uint64, operator.Plan, operator.PlanReview) (operator.Operation, error)
	GetFleetLifecycleIntent(context.Context, string) (operator.Operation, error)
	ReadFleetLifecyclePlanReview(context.Context, string) (operator.PlanReview, error)
}

// ExternalRemovalPlan accepts a plan only from the independent verifier. It
// records a review input; it does not attest approval or authorize execution.
func ExternalRemovalPlan(state ExternalRemovalPlanStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_plan", "an exact lifecycle operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "plan authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_plan", "readback has no request body")
				return
			}
			op, err := state.GetFleetLifecycleIntent(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_plan_not_found", "operation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "plan readback could not be verified")
				return
			}
			if op.Action != operator.ReconcileExternal || op.Phase != operator.Planned || op.Plan == nil {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_plan_not_found", "no external-removal plan is recorded")
				return
			}
			review, err := state.ReadFleetLifecyclePlanReview(r.Context(), id)
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "plan review could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, map[string]any{"operation": op, "review": review, "authorizesApply": false, "independentApprovalRequired": true})
			return
		}
		var input struct {
			ExpectedRevision uint64               `json:"expectedRevision"`
			Plan             operator.Plan        `json:"plan"`
			Review           *operator.PlanReview `json:"review"`
		}
		if err := decodeControlJSON(w, r, &input); err != nil || input.ExpectedRevision == 0 || input.Review == nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_plan", "exact plan and operation revision are required")
			return
		}
		op, err := state.RecordVerifiedExternalRemovalPlan(r.Context(), id, input.ExpectedRevision, input.Plan, *input.Review)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_plan", "plan binding is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "external_removal_plan_not_found", "operation not found")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_plan_conflict", "operation, revision, account or plan conflicts")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_plan_unconfirmed", "plan may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, map[string]any{"operation": op, "review": *input.Review, "authorizesApply": false, "independentApprovalRequired": true})
	}
}
