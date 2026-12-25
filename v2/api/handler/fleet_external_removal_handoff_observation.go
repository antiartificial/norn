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

type ExternalRemovalHandoffObservationStore interface {
	RecordExternalRemovalHandoffObservation(context.Context, string, string, etcdstore.ExternalRemovalHandoffEvidence) (etcdstore.ExternalRemovalHandoffObservation, error)
	ReadExternalRemovalHandoffObservation(context.Context, string) (etcdstore.ExternalRemovalHandoffObservation, error)
}

// This separately gated inspector route records historical evidence only.
// It cannot release a fence or authorize an effect.
func ExternalRemovalHandoffObservation(state ExternalRemovalHandoffObservationStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_inspector_required", "a dedicated external-removal inspector credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_handoff_observation", "an exact operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "handoff_observation_unavailable", "handoff observation authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_handoff_observation", "readback has no request body")
				return
			}
			observation, err := state.ReadExternalRemovalHandoffObservation(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "handoff_observation_not_found", "handoff observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "handoff_observation_unavailable", "observation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, observation)
			return
		}
		var input etcdstore.ExternalRemovalHandoffEvidence
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_handoff_observation", "exact observation is required")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		observation, err := state.RecordExternalRemovalHandoffObservation(r.Context(), id, principal.TokenID, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_handoff_observation", "observation is invalid or stale")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "handoff_observation_conflict", "observation differs from the signed operation or held reservation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "handoff_observation_unconfirmed", "observation may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, observation)
	}
}
