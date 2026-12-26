package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type lifecycleDenialReader interface {
	ReadLifecycleApprovalDenial(context.Context, string) (etcdstore.LifecycleApprovalDenialObservation, error)
}
type LifecycleApprovalDenialStore interface {
	lifecycleDenialReader
	RecordLifecycleApprovalDenial(context.Context, string, etcdstore.LifecycleApprovalDenialEvidence) (etcdstore.LifecycleApprovalDenialObservation, error)
}

func FleetLifecycleApprovalDenial(state LifecycleApprovalDenialStore) http.HandlerFunc {
	return lifecycleApprovalDenial(state, providerReviewAccess)
}
func lifecycleApprovalDenial(state LifecycleApprovalDenialStore, access reviewAccess) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		preventSensitiveResponseCaching(w)
		if !access.verify(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_review_verifier_required", "dedicated review verifier required")
			return
		}
		id := chi.URLParam(r, "operationID")
		parsed, err := uuid.Parse(id)
		if err != nil || id != parsed.String() || r.URL.RawQuery != "" {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_denial", "exact operation required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_denial_unavailable", "denial authority unavailable")
			return
		}
		if !access.target(w, r, state, id) {
			return
		}
		switch r.Method {
		case http.MethodGet:
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_denial", "readback requires an empty body")
				return
			}
			result, err := state.ReadLifecycleApprovalDenial(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "lifecycle_denial_not_found", "denial not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_denial_unavailable", "denial could not be verified")
				return
			}
			writeJSON(w, result)
		case http.MethodPost:
			fields, err := decodeLifecycleEvidenceFields(w, r, map[string]bool{
				"decision": false, "challengeSha256": false, "reviewRunId": false, "requestRunId": false,
				"repositoryId": false, "environmentId": false, "reviewerId": false, "workflowSha256": false,
				"transcriptSha256": false, "sourceCommit": false, "observedAt": false,
			})
			var evidence etcdstore.LifecycleApprovalDenialEvidence
			data, encodeErr := json.Marshal(fields)
			if err != nil || encodeErr != nil || json.Unmarshal(data, &evidence) != nil || evidence.Decision != "deny" || evidence.RequestRunID == evidence.ReviewRunID {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_denial", "exact human denial evidence required")
				return
			}
			result, err := state.RecordLifecycleApprovalDenial(r.Context(), id, evidence)
			switch {
			case errors.Is(err, operator.ErrInvalid):
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_denial", "denial evidence is invalid or stale")
			case errors.Is(err, etcdstore.ErrNotFound), errors.Is(err, etcdstore.ErrLifecycleIntentConflict), errors.Is(err, etcdstore.ErrLifecycleReservationConflict):
				WriteControlProblem(w, r, http.StatusConflict, "lifecycle_denial_conflict", "review or operation changed")
			case err != nil:
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_denial_unconfirmed", "denial may be recorded. Use readback only.")
			default:
				writeJSONStatus(w, http.StatusCreated, result)
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}
}
