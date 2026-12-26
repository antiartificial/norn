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

type LifecycleTerminalDiagnosticStore interface {
	RecordLifecycleTerminalDiagnostic(context.Context, string, string) (etcdstore.LifecycleTerminalDiagnostic, error)
}

func FleetLifecycleTerminalDiagnostic(state LifecycleTerminalDiagnosticStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleTerminalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_terminal_verifier_required", "a dedicated lifecycle terminal verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal_diagnostic", "exact operation and empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_unavailable", "terminal authority unavailable")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		result, err := state.RecordLifecycleTerminalDiagnostic(r.Context(), id, principal.TokenID)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal_diagnostic", "invalid diagnostic selector")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_terminal_diagnostic_conflict", "candidate or terminal result changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_diagnostic_unconfirmed", "diagnostic may be recorded; reopen the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
