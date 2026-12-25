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

type LifecycleExecutionPreflightStore interface {
	RecordLifecycleExecutionPreflight(context.Context, string, string, string) (etcdstore.LifecycleExecutionPreflightObservation, error)
}

func FleetLifecycleExecutionPreflight(state LifecycleExecutionPreflightStore, protectionDetails ...bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleExecutionVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_execution_verifier_required", "a dedicated lifecycle execution verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_preflight", "exact operation required")
			return
		}
		var input struct {
			Code string `json:"code"`
		}
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_preflight", "bounded diagnostic required")
			return
		}
		isProtectionDetail := input.Code == "load_balancer_vpc_unknown" || input.Code == "load_balancer_vpc_protected"
		if isProtectionDetail && (len(protectionDetails) != 1 || !protectionDetails[0]) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_preflight", "diagnostic code is unavailable")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution authority unavailable")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		result, err := state.RecordLifecycleExecutionPreflight(r.Context(), id, principal.TokenID, input.Code)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_preflight", "diagnostic code is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_execution_preflight_conflict", "request, review or claim changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_preflight_unconfirmed", "diagnostic may be recorded; reopen the operation")
			return
		}
		projected := projectLifecycleExecutionPreflight(result)
		if input.Code == "containment_unavailable" || input.Code == "containment_unconfirmed" || isProtectionDetail {
			detailReader, ok := state.(interface {
				ReadLifecycleExecutionPreflightDetail(context.Context, string, etcdstore.LifecycleExecutionPreflightObservation) (etcdstore.LifecycleExecutionPreflightDetail, error)
			})
			if !ok {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_preflight_unconfirmed", "diagnostic may be recorded; reopen the operation")
				return
			}
			detail, detailErr := detailReader.ReadLifecycleExecutionPreflightDetail(r.Context(), id, result)
			if detailErr != nil || detail.Code != input.Code {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_preflight_unconfirmed", "diagnostic may be recorded; reopen the operation")
				return
			}
			projected.Detail = detail.Code
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, projected)
	}
}
