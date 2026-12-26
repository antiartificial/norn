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

type LifecyclePlanSelectionStore interface {
	SelectLifecyclePlanRun(context.Context, string, uint64, string) (etcdstore.LifecyclePlanSelection, bool, error)
}

// FleetLifecyclePlanSelection records a non-authorizing, immutable selector.
// It does not run a plan or make any claim about the selected GitHub run.
func FleetLifecyclePlanSelection(state LifecyclePlanSelectionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		if principal.Source != AccessPrincipalSourceManagedToken || principal.TokenID == "" || principal.CI != nil {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_selection", "an exact operation is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "plan selection authority unavailable")
			return
		}
		var input struct {
			PlanRunID uint64 `json:"planRunId"`
		}
		if err := decodeControlJSON(w, r, &input); err != nil || input.PlanRunID == 0 || input.PlanRunID > 1<<53-1 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_selection", "an exact protected run ID is required")
			return
		}
		actor := principal.TokenID
		if principal.DeviceID != "" {
			actor = principal.DeviceID
		}
		selection, replayed, err := state.SelectLifecyclePlanRun(r.Context(), id, input.PlanRunID, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_selection", "operation or run ID is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "fleet_lifecycle_not_found", "lifecycle operation not found")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_plan_selection_conflict", "a different run is selected or the operation is no longer eligible")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_plan_selection_unconfirmed", "selection may be recorded; reopen the operation before retrying")
			return
		}
		preventSensitiveResponseCaching(w)
		if replayed {
			writeJSON(w, selection)
		} else {
			writeJSONStatus(w, http.StatusCreated, selection)
		}
	}
}
