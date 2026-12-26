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

type ExternalRemovalBackendStore interface {
	RecordExternalRemovalBackend(context.Context, string, etcdstore.ExternalRemovalBackendEvidence) (etcdstore.ExternalRemovalBackendObservation, error)
	ReadExternalRemovalBackend(context.Context, string) (etcdstore.ExternalRemovalBackendObservation, error)
}

// ExternalRemovalBackend reports a historical completion observation only.
// A dedicated independent verifier reads the PostgreSQL journal; this endpoint
// cannot release either fence or authorize a provider action.
func ExternalRemovalBackend(state ExternalRemovalBackendStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalTerminalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_terminal_verifier_required", "a dedicated external-removal terminal verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_backend", "an exact lifecycle operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_backend_unavailable", "backend observation authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_backend", "readback has no request body")
				return
			}
			receipt, err := state.ReadExternalRemovalBackend(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_backend_not_found", "backend observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_backend_unavailable", "backend observation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, receipt)
			return
		}
		var input etcdstore.ExternalRemovalBackendEvidence
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_backend", "exact backend observation is required")
			return
		}
		receipt, err := state.RecordExternalRemovalBackend(r.Context(), id, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_backend", "backend observation is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_backend_conflict", "terminal, fence or backend evidence differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_backend_unconfirmed", "backend observation may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, receipt)
	}
}
