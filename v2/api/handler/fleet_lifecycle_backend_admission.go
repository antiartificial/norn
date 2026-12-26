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

type ReviewedLifecycleAdmissionStore interface {
	RecordReviewedLifecycleAdmission(context.Context, string, etcdstore.ReviewedLifecycleAdmissionEvidence) (etcdstore.ReviewedLifecycleAdmissionObservation, error)
	ReadReviewedLifecycleAdmission(context.Context, string) (etcdstore.ReviewedLifecycleAdmissionObservation, error)
}

func FleetLifecycleBackendAdmission(state ReviewedLifecycleAdmissionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleExecutionVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_execution_verifier_required", "a dedicated lifecycle execution verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_admission", "exact operation required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_admission_unavailable", "admission authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_admission", "readback has no body")
				return
			}
			result, err := state.ReadReviewedLifecycleAdmission(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "lifecycle_admission_not_found", "admission observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_admission_unavailable", "admission evidence could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var body etcdstore.ReviewedLifecycleAdmissionEvidence
		if decodeControlJSON(w, r, &body) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_admission", "exact journal observation required")
			return
		}
		result, err := state.RecordReviewedLifecycleAdmission(r.Context(), id, body)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_admission", "invalid or stale journal observation")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_admission_conflict", "reservation or admission differs; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_admission_unconfirmed", "observation may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
