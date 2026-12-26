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

type ExternalRemovalApprovalStore interface {
	RecordExternalRemovalApproval(context.Context, string, etcdstore.ExternalRemovalApprovalEvidence) (etcdstore.ExternalRemovalApprovalObservation, error)
	ReadExternalRemovalApproval(context.Context, string) (etcdstore.ExternalRemovalApprovalObservation, error)
}

// ExternalRemovalApproval records the verifier's exact owner and GitHub review
// observation. It is not a capability to apply or release a fence.
func ExternalRemovalApproval(state ExternalRemovalApprovalStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_approval", "an exact lifecycle operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "approval authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_approval", "readback has no request body")
				return
			}
			result, err := state.ReadExternalRemovalApproval(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_approval_not_found", "approval observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "approval observation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var input etcdstore.ExternalRemovalApprovalEvidence
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_approval", "exact verified approval evidence is required")
			return
		}
		result, err := state.RecordExternalRemovalApproval(r.Context(), id, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_approval", "approval observation is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_approval_conflict", "plan, reservation or approval differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_approval_unconfirmed", "approval may be recorded; inspect readback and do not start")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
