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

type LifecycleExecutionDispatchStore interface {
	RecordLifecycleExecutionDispatch(context.Context, string, string) (etcdstore.LifecycleExecutionDispatch, error)
}

func FleetLifecycleExecutionDispatch(state LifecycleExecutionDispatchStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleExecutionVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_execution_verifier_required", "a dedicated lifecycle execution verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_dispatch", "exact operation and empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution authority unavailable")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		result, err := state.RecordLifecycleExecutionDispatch(r.Context(), id, principal.TokenID)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_dispatch", "invalid dispatch selector")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_execution_dispatch_conflict", "claim, admission, reservation, or dispatch changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_dispatch_unconfirmed", "marker may be recorded; reopen the operation and do not dispatch")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
