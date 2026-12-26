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

type LifecycleExecutionRequestStore interface {
	RequestLifecycleExecution(context.Context, string, string) (etcdstore.LifecycleExecutionRequestView, bool, error)
	ClaimLifecycleExecution(context.Context, string, string) (etcdstore.LifecycleExecutionRequestView, error)
	ListLifecycleExecutionRequests(context.Context, string) ([]etcdstore.LifecycleExecutionRequestView, string, error)
}

type LifecycleExecutionWithdrawalStore interface {
	WithdrawLifecycleExecution(context.Context, string, string) (etcdstore.LifecycleExecutionRequestView, bool, error)
}

func FleetLifecycleExecutionWithdrawal(state LifecycleExecutionWithdrawalStore) http.HandlerFunc {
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
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_withdrawal", "exact operation and empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution request authority unavailable")
			return
		}
		actor := p.TokenID
		if p.DeviceID != "" {
			actor = p.DeviceID
		}
		value, replay, err := state.WithdrawLifecycleExecution(r.Context(), id, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_withdrawal", "invalid execution withdrawal")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_execution_withdrawal_conflict", "the request may have been claimed; reopen the operation and inspect its evidence")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_withdrawal_unconfirmed", "withdrawal may be recorded; reopen the operation before any action")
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

func FleetLifecycleExecutionRequest(state LifecycleExecutionRequestStore, claim bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var actor string
		if claim {
			if !lifecycleExecutionVerifier(r) {
				WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_execution_verifier_required", "a dedicated lifecycle execution verifier is required")
				return
			}
			p, _ := AccessPrincipalFromRequest(r)
			actor = p.TokenID
		} else {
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
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_request", "exact operation and empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution request authority unavailable")
			return
		}
		var value etcdstore.LifecycleExecutionRequestView
		var replay bool
		var err error
		if claim {
			value, err = state.ClaimLifecycleExecution(r.Context(), id, actor)
		} else {
			value, replay, err = state.RequestLifecycleExecution(r.Context(), id, actor)
		}
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_request", "invalid execution request")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_execution_request_conflict", "verified review or request differs; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_request_unconfirmed", "request or claim may be recorded; reopen the operation before retrying")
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

func FleetLifecycleExecutionQueue(state LifecycleExecutionRequestStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleExecutionVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_execution_verifier_required", "a dedicated lifecycle execution verifier is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution request authority unavailable")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_cursor", "invalid queue cursor")
			return
		}
		items, next, err := state.ListLifecycleExecutionRequests(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution request queue unavailable")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-execution-request-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false})
	}
}
