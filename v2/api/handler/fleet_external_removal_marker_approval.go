package handler

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type ExternalRemovalMarkerApprovalStore interface {
	SelectExternalRemovalMarkerReview(context.Context, string, string, uint64, uint64, string) (etcdstore.ExternalRemovalMarkerReviewSelection, bool, error)
	ReadExternalRemovalMarkerSelection(context.Context, string, string) (etcdstore.ExternalRemovalMarkerReviewSelection, error)
	RecordExternalRemovalMarkerApproval(context.Context, string, string, etcdstore.ExternalRemovalMarkerApprovalEvidence) (etcdstore.ExternalRemovalMarkerApprovalObservation, error)
	ReadExternalRemovalMarkerApproval(context.Context, string, string) (etcdstore.ExternalRemovalMarkerApprovalObservation, error)
	ReadExternalRemovalMarkerApprovalRun(context.Context, string, string, uint64) (etcdstore.ExternalRemovalMarkerApprovalObservation, error)
}

type ExternalRemovalMarkerApprovalQueueStore interface {
	ListExternalRemovalMarkerReviewSelections(context.Context, string) ([]etcdstore.ExternalRemovalMarkerReviewSelection, string, error)
}

func ExternalRemovalMarkerApprovalQueue(state ExternalRemovalMarkerApprovalQueueStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleApprovalReviewVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_review_verifier_required", "a dedicated lifecycle approval review verifier credential is required")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review_cursor", "an exact cursor and empty body are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unavailable", "marker review queue unavailable")
			return
		}
		items, next, err := state.ListExternalRemovalMarkerReviewSelections(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review_cursor", "invalid marker review cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unavailable", "marker review queue could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.external-removal-marker-approval-review-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false, "releasesFence": false})
	}
}

func markerApprovalIDs(r *http.Request) (string, string, bool) {
	id, candidate := chi.URLParam(r, "operationID"), chi.URLParam(r, "candidateID")
	a, errA := uuid.Parse(id)
	b, errB := uuid.Parse(candidate)
	return id, candidate, errA == nil && errB == nil && a.String() == id && b.String() == candidate && id != candidate && len(r.URL.Query()) == 0
}

func ExternalRemovalMarkerReviewSelection(state ExternalRemovalMarkerApprovalStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var actor string
		if r.Method == http.MethodPost {
			p, ok := requireControlScope(w, r, ScopePlatformOperate)
			if !ok {
				return
			}
			if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil {
				WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
				return
			}
			actor = p.TokenID
			if p.DeviceID != "" {
				actor = p.DeviceID
			}
		} else if !lifecycleApprovalReviewVerifier(r) {
			if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
				return
			}
		}
		id, candidate, valid := markerApprovalIDs(r)
		if !valid {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review_selection", "exact distinct operation and candidate UUIDs are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unavailable", "marker review authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review_selection", "readback has no body")
				return
			}
			result, err := state.ReadExternalRemovalMarkerSelection(r.Context(), id, candidate)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "marker_review_selection_not_found", "selection not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unavailable", "selection could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var input struct {
			ReviewRunID         *uint64 `json:"reviewRunId"`
			ReplacesReviewRunID *uint64 `json:"replacesReviewRunId"`
		}
		if decodeControlJSON(w, r, &input) != nil || input.ReviewRunID == nil || input.ReplacesReviewRunID == nil || *input.ReviewRunID < 1 || *input.ReviewRunID > 1<<53-1 || *input.ReplacesReviewRunID > 1<<53-1 || *input.ReviewRunID == *input.ReplacesReviewRunID {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review_selection", "exact review run and prior selection are required")
			return
		}
		result, replay, err := state.SelectExternalRemovalMarkerReview(r.Context(), id, candidate, *input.ReviewRunID, *input.ReplacesReviewRunID, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review_selection", "invalid selection")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "marker_review_selection_conflict", "challenge, reservation or prior selection differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_selection_unconfirmed", "selection may be recorded; reopen the candidate")
			return
		}
		preventSensitiveResponseCaching(w)
		if replay {
			writeJSON(w, result)
		} else {
			writeJSONStatus(w, http.StatusCreated, result)
		}
	}
}

func ExternalRemovalMarkerApproval(state ExternalRemovalMarkerApprovalStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if !lifecycleApprovalReviewVerifier(r) {
				WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_review_verifier_required", "a dedicated lifecycle approval review verifier credential is required")
				return
			}
		} else if !lifecycleApprovalReviewVerifier(r) {
			if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
				return
			}
		}
		id, candidate, valid := markerApprovalIDs(r)
		if !valid {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "exact distinct operation and candidate UUIDs are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unavailable", "marker review authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "readback has no body")
				return
			}
			var result etcdstore.ExternalRemovalMarkerApprovalObservation
			var err error
			rawRun := chi.URLParam(r, "runID")
			if rawRun == "" {
				result, err = state.ReadExternalRemovalMarkerApproval(r.Context(), id, candidate)
			} else {
				run, parseErr := strconv.ParseUint(rawRun, 10, 53)
				if parseErr != nil || run < 1 || strconv.FormatUint(run, 10) != rawRun {
					WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "exact review run required")
					return
				}
				result, err = state.ReadExternalRemovalMarkerApprovalRun(r.Context(), id, candidate, run)
			}
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "marker_review_not_found", "observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unavailable", "observation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var input etcdstore.ExternalRemovalMarkerApprovalEvidence
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "exact review evidence required")
			return
		}
		result, err := state.RecordExternalRemovalMarkerApproval(r.Context(), id, candidate, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_review", "evidence is invalid or stale")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "marker_review_conflict", "selected review or challenge differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_review_unconfirmed", "observation may be recorded; inspect exact run readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
