package handler

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type ReviewedLifecycleInterruptionObservationStore interface {
	RecordReviewedLifecycleInterruptionObservation(context.Context, string, string, etcdstore.ReviewedLifecycleInterruptionEvidence) (etcdstore.ReviewedLifecycleInterruptionObservation, error)
	ReadReviewedLifecycleInterruptionObservationAttempt(context.Context, string, string) (etcdstore.ReviewedLifecycleInterruptionObservation, error)
}

func ReviewedLifecycleInterruptionObservation(state ReviewedLifecycleInterruptionObservationStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleInterruptionInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_interruption_inspector_required", "a dedicated lifecycle interruption inspector credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		attempt := chi.URLParam(r, "attemptID")
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "interruption_observation_unavailable", "inspection authority unavailable")
			return
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_interruption_observation", "exact operation required")
			return
		}
		if r.Method == http.MethodGet {
			if uuid.Validate(attempt) != nil || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_interruption_observation", "exact attempt and empty body required")
				return
			}
			result, err := state.ReadReviewedLifecycleInterruptionObservationAttempt(r.Context(), id, attempt)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "interruption_observation_not_found", "inspection observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "interruption_observation_unavailable", "inspection observation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var input etcdstore.ReviewedLifecycleInterruptionEvidence
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_interruption_observation", "exact observation required")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		result, err := state.RecordReviewedLifecycleInterruptionObservation(r.Context(), id, principal.TokenID, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_interruption_observation", "observation is invalid or stale")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "interruption_observation_conflict", "inspection, evidence, or reservation changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "interruption_observation_unconfirmed", "observation may be recorded; inspect exact attempt readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
