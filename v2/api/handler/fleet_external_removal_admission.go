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

type ExternalRemovalAdmissionStore interface {
	RecordExternalRemovalAdmission(context.Context, string, etcdstore.ExternalRemovalAdmissionEvidence) (etcdstore.ExternalRemovalAdmissionObservation, error)
	ReadExternalRemovalAdmission(context.Context, string) (etcdstore.ExternalRemovalAdmissionObservation, error)
}

func ExternalRemovalAdmission(state ExternalRemovalAdmissionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_admission", "an exact lifecycle operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "admission observation authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_admission", "readback has no request body")
				return
			}
			result, err := state.ReadExternalRemovalAdmission(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_admission_not_found", "admission observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "admission observation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var input etcdstore.ExternalRemovalAdmissionEvidence
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_admission", "exact admission evidence is required")
			return
		}
		result, err := state.RecordExternalRemovalAdmission(r.Context(), id, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_admission", "admission observation is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_admission_conflict", "request, binding or reservation differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_admission_unconfirmed", "admission observation may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
