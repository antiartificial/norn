package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/etcdstore"
)

type containedPublicationStore interface {
	PublishContainedDecision(context.Context, string, string, any) (etcdstore.LifecycleApprovalReviewSelection, error)
}

// The publisher supplies only evidence. The request, operator and target are
// resolved by the authority, and the publisher identity comes from middleware.
func FleetContainedPublication(s containedPublicationStore, denial bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		preventSensitiveResponseCaching(w)
		if !containedReviewVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "contained_publisher_required", "dedicated contained review publisher required")
			return
		}
		p, _ := AccessPrincipalFromRequest(r)
		id := chi.URLParam(r, "operationID")
		receipt := r.Header.Values("X-Norn-Contained-Review")
		if r.Method != http.MethodPost || !canonicalReviewOperation(id) || r.URL.RawQuery != "" || r.URL.ForceQuery || len(receipt) != 1 || len(receipt[0]) == 0 || len(receipt[0]) > 220 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_contained_publication", "exact operation and one collector receipt required")
			return
		}
		required := map[string]bool{"challengeSha256": false, "reviewRunId": false, "repositoryId": false, "environmentId": false, "reviewerId": false, "workflowSha256": false, "transcriptSha256": false, "sourceCommit": false, "observedAt": false}
		if denial {
			required["decision"] = false
			required["requestRunId"] = false
		}
		fields, err := decodeLifecycleEvidenceFields(w, r, required)
		raw, encodeErr := json.Marshal(fields)
		var evidence any
		if err == nil && encodeErr == nil {
			if denial {
				var d etcdstore.LifecycleApprovalDenialEvidence
				if json.Unmarshal(raw, &d) == nil && d.Decision == "deny" {
					evidence = d
				}
			} else {
				var a etcdstore.LifecycleApprovalReviewEvidence
				if json.Unmarshal(raw, &a) == nil {
					evidence = a
				}
			}
		}
		if evidence == nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_contained_publication", "exact decision evidence required")
			return
		}
		if s == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "contained_publication_unavailable", "review authority unavailable")
			return
		}
		selection, err := s.PublishContainedDecision(etcdstore.WithContainedReviewAttestation(r.Context(), receipt[0]), id, p.TokenID, evidence)
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "contained_publication_conflict", "request or evidence differs, inspect the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "contained_publication_unconfirmed", "decision may be recorded, inspect readback before proceeding")
			return
		}
		writeJSONStatus(w, http.StatusCreated, selection)
	}
}
