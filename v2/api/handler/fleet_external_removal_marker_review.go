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

type ExternalRemovalMarkerReviewStore interface {
	RecordExternalRemovalMarkerReview(context.Context, string, string, string, etcdstore.ExternalRemovalMarkerReviewEvidence) (etcdstore.ExternalRemovalMarkerReview, bool, error)
	ReadExternalRemovalMarkerReview(context.Context, string, string) (etcdstore.ExternalRemovalMarkerReview, error)
}

// ExternalRemovalMarkerReview records historical verifier assertions only.
func ExternalRemovalMarkerReview(state ExternalRemovalMarkerReviewStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if !externalRemovalVerifier(r) {
				WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
				return
			}
		} else if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
			return
		}
		id, candidate := chi.URLParam(r, "operationID"), chi.URLParam(r, "candidateID")
		parsedID, idErr := uuid.Parse(id)
		parsedCandidate, candidateErr := uuid.Parse(candidate)
		if idErr != nil || parsedID.String() != id || candidateErr != nil || parsedCandidate.String() != candidate || id == candidate || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "exact distinct operation and candidate UUIDs are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unavailable", "marker review authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "readback has no request body")
				return
			}
			review, err := state.ReadExternalRemovalMarkerReview(r.Context(), id, candidate)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "marker_review_not_found", "marker review not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unavailable", "marker review could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, review)
			return
		}
		var input struct {
			PlanSHA256     string `json:"planSha256"`
			PlanJSONSHA256 string `json:"planJsonSha256"`
			MarkerIDSHA256 string `json:"markerIdSha256"`
			Outputs        *[]struct {
				Name      string `json:"name"`
				Sensitive *bool  `json:"sensitive"`
			} `json:"outputs"`
		}
		if err := decodeControlJSONLimit(w, r, &input, 32768); err != nil || input.Outputs == nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "exact plan digests and output scope are required")
			return
		}
		evidence := etcdstore.ExternalRemovalMarkerReviewEvidence{PlanSHA256: input.PlanSHA256, PlanJSONSHA256: input.PlanJSONSHA256,
			MarkerIDSHA256: input.MarkerIDSHA256, Outputs: make([]etcdstore.ExternalRemovalMarkerOutput, 0, len(*input.Outputs))}
		for _, output := range *input.Outputs {
			if output.Sensitive == nil {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "each output sensitivity must be explicit")
				return
			}
			evidence.Outputs = append(evidence.Outputs, etcdstore.ExternalRemovalMarkerOutput{Name: output.Name, Sensitive: *output.Sensitive})
		}
		principal, _ := AccessPrincipalFromRequest(r)
		review, replayed, err := state.RecordExternalRemovalMarkerReview(r.Context(), id, candidate, principal.TokenID, evidence)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "marker review is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "marker_review_conflict", "candidate, evidence or held reservation differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unconfirmed", "review may be recorded; reopen the candidate")
			return
		}
		preventSensitiveResponseCaching(w)
		if replayed {
			writeJSON(w, review)
		} else {
			writeJSONStatus(w, http.StatusCreated, review)
		}
	}
}
