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

type ExternalRemovalApprovalRequestStore interface {
	RecordExternalRemovalApprovalRequest(context.Context, string, etcdstore.ExternalRemovalReviewBinding) (etcdstore.ExternalRemovalApprovalRequest, error)
	ReadExternalRemovalApprovalRequest(context.Context, string) (etcdstore.ExternalRemovalApprovalRequest, error)
}

// Only the dedicated verifier can publish review material; neither method
// records an approval or grants permission to start an effect.
func ExternalRemovalApprovalRequest(state ExternalRemovalApprovalRequestStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_request", "an exact lifecycle operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "review authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_request", "readback has no request body")
				return
			}
			result, err := state.ReadExternalRemovalApprovalRequest(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_request_not_found", "approval request not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "approval request could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var binding etcdstore.ExternalRemovalReviewBinding
		if err := decodeControlJSON(w, r, &binding); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_request", "exact review binding is required")
			return
		}
		result, err := state.RecordExternalRemovalApprovalRequest(r.Context(), id, binding)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_request", "review binding is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_request_conflict", "plan, reservation or review binding differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_request_unconfirmed", "approval request may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
