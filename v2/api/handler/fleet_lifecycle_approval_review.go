package handler

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
	"strconv"
	"time"
)

type LifecycleApprovalReviewStore interface {
	SelectLifecycleApprovalReview(context.Context, string, uint64, uint64, string) (etcdstore.LifecycleApprovalReviewSelection, bool, error)
	RecordLifecycleApprovalReview(context.Context, string, etcdstore.LifecycleApprovalReviewEvidence) (etcdstore.LifecycleApprovalReviewObservation, error)
	ReadLifecycleApprovalReview(context.Context, string) (etcdstore.LifecycleApprovalReviewObservation, error)
	ReadLifecycleApprovalReviewRun(context.Context, string, uint64) (etcdstore.LifecycleApprovalReviewObservation, error)
	ListLifecycleApprovalReviewSelections(context.Context, string) ([]etcdstore.LifecycleApprovalReviewSelection, string, error)
}

func lifecycleApprovalReviewVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" && p.Subject == "fleet-lifecycle-approval-review-verifier:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 && p.Scopes[0] == ScopeFleetLifecycleApprovalReviewVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}
func FleetLifecycleApprovalReviewSelection(state LifecycleApprovalReviewStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		var input struct {
			ReviewRunID         uint64 `json:"reviewRunId"`
			ReplacesReviewRunID uint64 `json:"replacesReviewRunId"`
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || decodeControlJSON(w, r, &input) != nil || input.ReviewRunID < 1 || input.ReviewRunID > 1<<53-1 || input.ReplacesReviewRunID > 1<<53-1 || input.ReviewRunID == input.ReplacesReviewRunID {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review_selection", "an exact review run and prior selection are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_review_unavailable", "review authority unavailable")
			return
		}
		actor := p.TokenID
		if p.DeviceID != "" {
			actor = p.DeviceID
		}
		result, replayed, err := state.SelectLifecycleApprovalReview(r.Context(), id, input.ReviewRunID, input.ReplacesReviewRunID, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review_selection", "invalid review selection")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_review_selection_conflict", "challenge or prior review selection differs; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_review_selection_unconfirmed", "selection may be recorded; reopen the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		if replayed {
			writeJSON(w, result)
		} else {
			writeJSONStatus(w, http.StatusCreated, result)
		}
	}
}
func FleetLifecycleApprovalReview(state LifecycleApprovalReviewStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleApprovalReviewVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_review_verifier_required", "a dedicated lifecycle approval review verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review", "exact operation required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_review_unavailable", "review authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review", "readback has no body")
				return
			}
			var result etcdstore.LifecycleApprovalReviewObservation
			var err error
			rawRun := chi.URLParam(r, "runID")
			if rawRun == "" {
				result, err = state.ReadLifecycleApprovalReview(r.Context(), id)
			} else {
				run, parseErr := strconv.ParseUint(rawRun, 10, 53)
				if parseErr != nil || run < 1 || strconv.FormatUint(run, 10) != rawRun {
					WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review", "exact review run required")
					return
				}
				result, err = state.ReadLifecycleApprovalReviewRun(r.Context(), id, run)
			}
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "lifecycle_review_not_found", "review observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_review_unavailable", "review observation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var input etcdstore.LifecycleApprovalReviewEvidence
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review", "exact review evidence required")
			return
		}
		result, err := state.RecordLifecycleApprovalReview(r.Context(), id, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review", "review evidence is invalid or stale")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_review_conflict", "selected review or challenge differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_review_unconfirmed", "observation may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}

func FleetLifecycleApprovalReviewQueue(state LifecycleApprovalReviewStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleApprovalReviewVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_review_verifier_required", "a dedicated lifecycle approval review verifier credential is required")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review_cursor", "invalid queue cursor")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_review_unavailable", "review queue unavailable")
			return
		}
		items, next, err := state.ListLifecycleApprovalReviewSelections(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_review_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_review_unavailable", "review queue unavailable")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-approval-review-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false})
	}
}
