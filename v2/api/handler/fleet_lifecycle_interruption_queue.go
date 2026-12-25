package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

func lifecycleInterruptionInspector(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-lifecycle-interruption-inspector:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetLifecycleInterruptionInspect && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

type ReviewedLifecycleInterruptionInspectionStore interface {
	RequestReviewedLifecycleInterruptionInspection(context.Context, string, string, string, string) (etcdstore.ReviewedLifecycleInterruptionInspectionView, bool, error)
	ClaimReviewedLifecycleInterruptionInspection(context.Context, string, string, string) (etcdstore.ReviewedLifecycleInterruptionInspectionView, error)
	ListReviewedLifecycleInterruptionInspections(context.Context, string) ([]etcdstore.ReviewedLifecycleInterruptionInspectionView, string, error)
	RecordReviewedLifecycleInterruptionInspectionFailure(context.Context, string, string, string, string) (etcdstore.ReviewedLifecycleInterruptionInspectionView, error)
}

func ReviewedLifecycleInterruptionInspectionRequest(state ReviewedLifecycleInterruptionInspectionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		id, attempt := chi.URLParam(r, "operationID"), r.Header.Get("Idempotency-Key")
		var input struct {
			ReplacesAttemptID string `json:"replacesAttemptId"`
		}
		if uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || len(r.URL.Query()) != 0 || decodeControlJSON(w, r, &input) != nil || (input.ReplacesAttemptID != "" && uuid.Validate(input.ReplacesAttemptID) != nil) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_request", "an operation, UUID idempotency key and exact prior attempt are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unavailable", "inspection authority unavailable")
			return
		}
		actor := p.TokenID
		if p.DeviceID != "" {
			actor = p.DeviceID
		}
		view, replayed, err := state.RequestReviewedLifecycleInterruptionInspection(r.Context(), id, attempt, input.ReplacesAttemptID, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_request", "invalid inspection request")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "inspection_conflict", "admission evidence or target reservation differs; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unconfirmed", "request may be recorded; reopen the operation with the same idempotency key")
			return
		}
		preventSensitiveResponseCaching(w)
		if replayed {
			writeJSON(w, view)
		} else {
			writeJSONStatus(w, http.StatusCreated, view)
		}
	}
}
func ReviewedLifecycleInterruptionInspectionClaim(state ReviewedLifecycleInterruptionInspectionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleInterruptionInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_interruption_inspector_required", "a dedicated lifecycle interruption inspector credential is required")
			return
		}
		id, attempt := chi.URLParam(r, "operationID"), chi.URLParam(r, "attemptID")
		if uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_claim", "exact operation and attempt with an empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unavailable", "inspection authority unavailable")
			return
		}
		p, _ := AccessPrincipalFromRequest(r)
		view, err := state.ClaimReviewedLifecycleInterruptionInspection(r.Context(), id, attempt, p.TokenID)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_claim", "invalid inspection claim")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "inspection_conflict", "attempt was claimed, superseded, or its reservation changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unconfirmed", "claim may be recorded; reopen the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, view)
	}
}
func ReviewedLifecycleInterruptionInspectionQueue(state ReviewedLifecycleInterruptionInspectionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleInterruptionInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_interruption_inspector_required", "a dedicated lifecycle interruption inspector credential is required")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_cursor", "invalid queue cursor")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unavailable", "inspection queue unavailable")
			return
		}
		items, next, err := state.ListReviewedLifecycleInterruptionInspections(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unavailable", "inspection queue unavailable")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.reviewed-lifecycle-interruption-inspection-queue/v1", "items": items, "nextCursor": next, "authorizesRelease": false})
	}
}

func ReviewedLifecycleInterruptionInspectionFailure(state ReviewedLifecycleInterruptionInspectionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleInterruptionInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_interruption_inspector_required", "a dedicated lifecycle interruption inspector credential is required")
			return
		}
		id, attempt := chi.URLParam(r, "operationID"), chi.URLParam(r, "attemptID")
		var input struct {
			Code string `json:"code"`
		}
		if uuid.Validate(id) != nil || uuid.Validate(attempt) != nil || len(r.URL.Query()) != 0 || decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_failure", "exact operation, attempt and diagnostic required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unavailable", "inspection authority unavailable")
			return
		}
		p, _ := AccessPrincipalFromRequest(r)
		view, err := state.RecordReviewedLifecycleInterruptionInspectionFailure(r.Context(), id, attempt, p.TokenID, input.Code)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_failure", "diagnostic is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "inspection_conflict", "attempt changed or observation already recorded")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unconfirmed", "diagnostic may be recorded; reopen the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, view)
	}
}
