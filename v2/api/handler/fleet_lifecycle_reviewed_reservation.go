package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
)

type ReviewedLifecycleReservationReader interface {
	ReadReviewedLifecycleReservation(context.Context, string) (etcdstore.ReviewedLifecycleReservation, error)
}

type ReviewedLifecycleReservationWriter interface {
	ReserveReviewedLifecycleFence(context.Context, string) (etcdstore.ReviewedLifecycleReservation, error)
}

// FleetLifecycleReviewedReservationAcquire is verifier-only. It holds the
// shared target fence but grants no effect; an ambiguous reply needs readback.
func FleetLifecycleReviewedReservationAcquire(writer ReviewedLifecycleReservationWriter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleExecutionVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_execution_verifier_required", "a dedicated lifecycle execution verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		var body struct{}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || decodeControlJSON(w, r, &body) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_reservation", "an exact operation and empty object are required")
			return
		}
		if writer == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_reservation_unavailable", "reservation authority unavailable")
			return
		}
		result, err := writer.ReserveReviewedLifecycleFence(r.Context(), id)
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_reservation_conflict", "review or target fence changed; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_reservation_unconfirmed", "reservation may be held; inspect readback before retrying")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}

// FleetLifecycleReviewedReservationRead verifies the current held fence. It is
// an observation, not permission to execute or release it.
func FleetLifecycleReviewedReservationRead(reader ReviewedLifecycleReservationReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_reservation", "an exact operation ID and empty read are required")
			return
		}
		if reader == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_reservation_unavailable", "reservation authority unavailable")
			return
		}
		result, err := reader.ReadReviewedLifecycleReservation(r.Context(), id)
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "lifecycle_reservation_not_found", "reservation not found")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_reservation_conflict", "reservation no longer matches the review, target or fence")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_reservation_unavailable", "reservation could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, result)
	}
}
