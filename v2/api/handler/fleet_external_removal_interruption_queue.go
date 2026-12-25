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

type ExternalRemovalInterruptionInspectionStore interface {
	RequestExternalRemovalInterruptionInspection(context.Context, string, string, string, string) (etcdstore.ExternalRemovalInterruptionInspectionView, bool, error)
	ClaimExternalRemovalInterruptionInspection(context.Context, string, string, string) (etcdstore.ExternalRemovalInterruptionInspectionView, error)
	ListExternalRemovalInterruptionInspections(context.Context, string) ([]etcdstore.ExternalRemovalInterruptionInspectionView, string, error)
	RecordExternalRemovalInterruptionInspectionFailure(context.Context, string, string, string, string) (etcdstore.ExternalRemovalInterruptionInspectionView, error)
}

func ExternalRemovalInterruptionInspectionRequest(state ExternalRemovalInterruptionInspectionStore) http.HandlerFunc {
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
		view, replayed, err := state.RequestExternalRemovalInterruptionInspection(r.Context(), id, attempt, input.ReplacesAttemptID, actor)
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
func ExternalRemovalInterruptionInspectionClaim(state ExternalRemovalInterruptionInspectionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_inspector_required", "a dedicated external-removal inspector credential is required")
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
		view, err := state.ClaimExternalRemovalInterruptionInspection(r.Context(), id, attempt, p.TokenID)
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
func ExternalRemovalInterruptionInspectionQueue(state ExternalRemovalInterruptionInspectionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_inspector_required", "a dedicated external-removal inspector credential is required")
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
		items, next, err := state.ListExternalRemovalInterruptionInspections(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_inspection_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "inspection_unavailable", "inspection queue unavailable")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.external-removal-interruption-inspection-queue/v1", "items": items, "nextCursor": next, "authorizesRelease": false})
	}
}

func ExternalRemovalInterruptionInspectionFailure(state ExternalRemovalInterruptionInspectionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_inspector_required", "a dedicated external-removal inspector credential is required")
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
		view, err := state.RecordExternalRemovalInterruptionInspectionFailure(r.Context(), id, attempt, p.TokenID, input.Code)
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
