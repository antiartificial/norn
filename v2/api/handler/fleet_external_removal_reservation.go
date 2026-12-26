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

type ExternalRemovalReservationStore interface {
	ReserveExternalRemovalFence(context.Context, string) (etcdstore.LifecycleReservation, error)
	ReadLifecycleReservation(context.Context, string) (etcdstore.LifecycleReservation, error)
}

// ExternalRemovalReservation holds a target fence indefinitely, but does not
// authorize a provider or state effect. Its verified GET is point-in-time.
func ExternalRemovalReservation(state ExternalRemovalReservationStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_reservation", "an exact lifecycle operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "reservation authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_reservation", "readback has no request body")
				return
			}
			reservation, err := state.ReadLifecycleReservation(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_reservation_not_found", "reservation not found")
				return
			}
			if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
				WriteControlProblem(w, r, http.StatusConflict, "external_removal_reservation_conflict", "reservation no longer matches the current fence or authority")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "reservation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, map[string]any{"reservation": reservation, "authorizesApply": false})
			return
		}
		var input struct{}
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_reservation", "an empty object is required")
			return
		}
		reservation, err := state.ReserveExternalRemovalFence(r.Context(), id)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_reservation", "invalid operation")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_reservation_conflict", "plan, target or fence conflicts")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_reservation_unconfirmed", "reservation may be held; inspect readback and do not retry")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, map[string]any{"reservation": reservation, "authorizesApply": false})
	}
}
