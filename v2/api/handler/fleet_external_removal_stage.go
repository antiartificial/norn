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

type ExternalRemovalStageStore interface {
	RequestExternalRemovalStage(context.Context, string, string, string) (etcdstore.ExternalRemovalStageView, bool, error)
	ReadExternalRemovalStage(context.Context, string, string) (etcdstore.ExternalRemovalStageView, error)
	ClaimExternalRemovalStage(context.Context, string, string, string) (etcdstore.ExternalRemovalStageView, error)
	RecordExternalRemovalStageObservation(context.Context, string, string, string, string) (etcdstore.ExternalRemovalStageView, error)
	RecordExternalRemovalStageWait(context.Context, string, string, string, string) (etcdstore.ExternalRemovalStageView, error)
	RecordExternalRemovalStageProgress(context.Context, string, string, string) (etcdstore.ExternalRemovalStageView, error)
	ListExternalRemovalStages(context.Context, string) ([]etcdstore.ExternalRemovalStageView, string, error)
}

func ExternalRemovalStageWait(state ExternalRemovalStageStore, allowRefresh ...bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id, stage := chi.URLParam(r, "operationID"), chi.URLParam(r, "stage")
		if stage == "refresh-inputs" && (len(allowRefresh) != 1 || !allowRefresh[0]) {
			WriteControlProblem(w, r, http.StatusNotFound, "refresh_inputs_unavailable", "refresh input preparation is unavailable")
			return
		}
		if uuid.Validate(id) != nil || (stage != "admit" && stage != "refresh-inputs" && stage != "plan") || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_wait", "an exact stage request is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "stage authority unavailable")
			return
		}
		var input struct {
			Code string `json:"code"`
		}
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_wait", "a bounded wait code is required")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		view, err := state.RecordExternalRemovalStageWait(r.Context(), id, stage, principal.TokenID, input.Code)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_wait", "wait code is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_stage_conflict", "stage was claimed or changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_wait_unconfirmed", "wait observation may be recorded; inspect the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, view)
	}
}

// ExternalRemovalStageProgress records a non-authorizing controller heartbeat.
func ExternalRemovalStageProgress(state ExternalRemovalStageStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id, stage := chi.URLParam(r, "operationID"), chi.URLParam(r, "stage")
		if uuid.Validate(id) != nil || stage != "plan" || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_progress", "an exact plan stage and empty body are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "stage authority unavailable")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		view, err := state.RecordExternalRemovalStageProgress(r.Context(), id, stage, principal.TokenID)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_progress", "stage is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_stage_conflict", "claim or stage changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_progress_unconfirmed", "progress may be recorded; inspect the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, view)
	}
}

func ExternalRemovalStageObservation(state ExternalRemovalStageStore, allowRefresh ...bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id, stage := chi.URLParam(r, "operationID"), chi.URLParam(r, "stage")
		if stage == "refresh-inputs" && (len(allowRefresh) != 1 || !allowRefresh[0]) {
			WriteControlProblem(w, r, http.StatusNotFound, "refresh_inputs_unavailable", "refresh input preparation is unavailable")
			return
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_observation", "an exact operation and stage are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "stage authority unavailable")
			return
		}
		var input struct {
			Code string `json:"code"`
		}
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_observation", "a bounded diagnostic code is required")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		view, err := state.RecordExternalRemovalStageObservation(r.Context(), id, stage, principal.TokenID, input.Code)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_observation", "diagnostic code is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_stage_conflict", "claim or observation differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_stage_unconfirmed", "observation may be recorded; inspect the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, view)
	}
}

func ExternalRemovalStageRequest(state ExternalRemovalStageStore, allowRefresh ...bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		if principal.Source != AccessPrincipalSourceManagedToken || principal.TokenID == "" || principal.CI != nil {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		id, stage := chi.URLParam(r, "operationID"), chi.URLParam(r, "stage")
		if stage == "refresh-inputs" && (len(allowRefresh) != 1 || !allowRefresh[0]) {
			WriteControlProblem(w, r, http.StatusNotFound, "refresh_inputs_unavailable", "refresh input preparation is unavailable")
			return
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_stage", "an operation, stage and empty body are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "stage authority unavailable")
			return
		}
		actor := principal.TokenID
		if principal.DeviceID != "" {
			actor = principal.DeviceID
		}
		view, replayed, err := state.RequestExternalRemovalStage(r.Context(), id, stage, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_stage", "operation or stage is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_stage_conflict", "stage prerequisites differ; inspect the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_stage_unconfirmed", "stage may be recorded; inspect the operation before retrying")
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

func ExternalRemovalStageClaim(state ExternalRemovalStageStore, allowRefresh ...bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id, stage := chi.URLParam(r, "operationID"), chi.URLParam(r, "stage")
		if stage == "refresh-inputs" && (len(allowRefresh) != 1 || !allowRefresh[0]) {
			WriteControlProblem(w, r, http.StatusNotFound, "refresh_inputs_unavailable", "refresh input preparation is unavailable")
			return
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_stage", "an operation, stage and empty body are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "stage authority unavailable")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		view, err := state.ClaimExternalRemovalStage(r.Context(), id, stage, principal.TokenID)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_stage", "operation or stage is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_stage_conflict", "stage is claimed or prerequisites differ")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_stage_unconfirmed", "claim may be recorded; do not dispatch without a confirmed response")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, view)
	}
}

func ExternalRemovalStageQueue(state ExternalRemovalStageStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "stage authority unavailable")
			return
		}
		query := r.URL.Query()
		if r.ContentLength != 0 || len(query) > 1 || (len(query) == 1 && len(query["cursor"]) != 1) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_stage_cursor", "one cursor is permitted")
			return
		}
		items, next, err := state.ListExternalRemovalStages(r.Context(), r.URL.Query().Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_stage_cursor", "cursor is invalid")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "stage queue could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]interface{}{"schemaVersion": "norn.external-removal-stage-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false})
	}
}
