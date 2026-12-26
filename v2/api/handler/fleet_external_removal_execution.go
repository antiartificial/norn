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

type ExternalRemovalExecutionStore interface {
	RequestExternalRemovalExecution(context.Context, string, string) (etcdstore.ExternalRemovalExecutionRequest, error)
	ReadExternalRemovalExecutionRequest(context.Context, string) (etcdstore.ExternalRemovalExecutionRequest, error)
	RecordExternalRemovalExecutionDispatch(context.Context, string, string) (etcdstore.ExternalRemovalExecutionDispatch, error)
	ReadExternalRemovalExecutionDispatch(context.Context, string) (etcdstore.ExternalRemovalExecutionDispatch, error)
	ListExternalRemovalExecutionRequests(context.Context, string) ([]etcdstore.ExternalRemovalExecutionRequest, string, error)
	RecordExternalRemovalExecutionPreflight(context.Context, string, string, string) (etcdstore.ExternalRemovalExecutionPreflight, error)
}

type ExternalRemovalExecutionWithdrawalStore interface {
	WithdrawExternalRemovalExecution(context.Context, string, string) (etcdstore.ExternalRemovalExecutionWithdrawal, bool, error)
}

func ExternalRemovalExecutionWithdrawal(state ExternalRemovalExecutionWithdrawalStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil || p.Legacy {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_withdrawal", "exact operation and empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution authority unavailable")
			return
		}
		actor := p.TokenID
		if p.DeviceID != "" {
			actor = p.DeviceID
		}
		value, replay, err := state.WithdrawExternalRemovalExecution(r.Context(), id, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_withdrawal", "invalid withdrawal")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_withdrawal_conflict", "dispatch or start may be recorded; reopen the operation and inspect both fences")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_withdrawal_unconfirmed", "withdrawal may be recorded; reopen the operation and inspect both fences")
			return
		}
		preventSensitiveResponseCaching(w)
		if replay {
			writeJSON(w, value)
		} else {
			writeJSONStatus(w, http.StatusCreated, value)
		}
	}
}

func ExternalRemovalExecutionPreflight(state ExternalRemovalExecutionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_preflight", "exact operation required")
			return
		}
		var input struct {
			Code string `json:"code"`
		}
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_preflight", "bounded diagnostic required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution authority unavailable")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		value, err := state.RecordExternalRemovalExecutionPreflight(r.Context(), id, principal.TokenID, input.Code)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_preflight", "diagnostic code is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_preflight_conflict", "request, dispatch, or start changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_preflight_unconfirmed", "diagnostic may be recorded; reopen the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, value)
	}
}

func ExternalRemovalExecutionQueue(state ExternalRemovalExecutionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier is required")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_execution_cursor", "invalid queue cursor")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution authority unavailable")
			return
		}
		items, next, err := state.ListExternalRemovalExecutionRequests(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_execution_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution queue could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.external-removal-execution-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false})
	}
}

func ExternalRemovalExecution(state ExternalRemovalExecutionStore, dispatch bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_execution", "exact operation and empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution authority unavailable")
			return
		}
		var value any
		var err error
		if r.Method == http.MethodGet {
			if dispatch {
				value, err = state.ReadExternalRemovalExecutionDispatch(r.Context(), id)
			} else {
				value, err = state.ReadExternalRemovalExecutionRequest(r.Context(), id)
			}
		} else {
			var actor string
			if dispatch {
				if !externalRemovalVerifier(r) {
					WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier is required")
					return
				}
				p, _ := AccessPrincipalFromRequest(r)
				actor = p.TokenID
			} else {
				p, ok := requireControlScope(w, r, ScopePlatformOperate)
				if !ok {
					return
				}
				if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil || p.Legacy {
					WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
					return
				}
				actor = p.TokenID
				if p.DeviceID != "" {
					actor = p.DeviceID
				}
			}
			if dispatch {
				value, err = state.RecordExternalRemovalExecutionDispatch(r.Context(), id, actor)
			} else {
				value, err = state.RequestExternalRemovalExecution(r.Context(), id, actor)
			}
		}
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_execution", "invalid execution selector")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) && r.Method == http.MethodGet {
			WriteControlProblem(w, r, http.StatusNotFound, "external_removal_execution_not_found", "no execution record exists")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_execution_conflict", "admission, reservation, or execution record changed; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_execution_unconfirmed", "the record may have been written; read it back before taking another action")
			return
		}
		preventSensitiveResponseCaching(w)
		if r.Method == http.MethodGet {
			writeJSON(w, value)
		} else {
			writeJSONStatus(w, http.StatusCreated, value)
		}
	}
}
