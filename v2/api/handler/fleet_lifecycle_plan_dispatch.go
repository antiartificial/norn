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

type LifecyclePlanVerificationStore interface {
	RequestLifecyclePlanVerification(context.Context, string, string) (etcdstore.LifecyclePlanVerificationView, bool, error)
	ClaimLifecyclePlanVerification(context.Context, string, string) (etcdstore.LifecyclePlanVerificationView, error)
	ListLifecyclePlanVerifications(context.Context, string) ([]etcdstore.LifecyclePlanVerificationView, string, error)
	RetryLifecyclePlanVerification(context.Context, string, string, string) (etcdstore.LifecyclePlanVerificationView, bool, error)
	RecordLifecyclePlanVerificationDiagnostic(context.Context, string, string, string, string) (etcdstore.LifecyclePlanVerificationView, error)
}

func FleetLifecyclePlanVerificationDiagnostic(state LifecyclePlanVerificationStore, diagnosticGates ...bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecyclePlanVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_verifier_required", "a dedicated lifecycle plan verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		var input struct {
			AttemptID string `json:"attemptId"`
			Code      string `json:"code"`
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || decodeControlJSON(w, r, &input) != nil || uuid.Validate(input.AttemptID) != nil || (input.Code != "plan_checks_unqualified" && !(input.Code == "plan_state_review_required" && len(diagnosticGates) >= 1 && diagnosticGates[0]) && !(input.Code == "plan_inputs_changed" && len(diagnosticGates) >= 2 && diagnosticGates[1])) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_diagnostic", "an exact attempt and bounded code are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "verification authority unavailable")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		view, err := state.RecordLifecyclePlanVerificationDiagnostic(r.Context(), id, input.AttemptID, principal.TokenID, input.Code)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_diagnostic", "invalid diagnostic")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_plan_verification_conflict", "attempt changed or review was recorded")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_plan_diagnostic_unconfirmed", "diagnostic may be recorded; inspect the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, view)
	}
}

func FleetLifecyclePlanVerificationRetry(state LifecyclePlanVerificationStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		if principal.Source != AccessPrincipalSourceManagedToken || principal.TokenID == "" || principal.CI != nil {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		var input struct {
			AttemptID string `json:"attemptId"`
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || decodeControlJSON(w, r, &input) != nil || uuid.Validate(input.AttemptID) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_verification", "exact operation and attempt required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "verification authority unavailable")
			return
		}
		actor := principal.TokenID
		if principal.DeviceID != "" {
			actor = principal.DeviceID
		}
		view, replayed, err := state.RetryLifecyclePlanVerification(r.Context(), id, input.AttemptID, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_verification", "invalid retry request")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_plan_verification_conflict", "verification is not eligible for retry; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_plan_verification_unconfirmed", "retry may be recorded; inspect the operation before retrying")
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

func FleetLifecyclePlanVerification(state LifecyclePlanVerificationStore, claim bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var actor string
		if claim {
			if !lifecyclePlanVerifier(r) {
				WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_verifier_required", "a dedicated lifecycle plan verifier credential is required")
				return
			}
			principal, _ := AccessPrincipalFromRequest(r)
			actor = principal.TokenID
		} else {
			principal, ok := requireControlScope(w, r, ScopePlatformOperate)
			if !ok {
				return
			}
			if principal.Source != AccessPrincipalSourceManagedToken || principal.TokenID == "" || principal.CI != nil {
				WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
				return
			}
			actor = principal.TokenID
			if principal.DeviceID != "" {
				actor = principal.DeviceID
			}
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_verification", "exact operation and empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "verification authority unavailable")
			return
		}
		var view etcdstore.LifecyclePlanVerificationView
		var replay bool
		var err error
		if claim {
			view, err = state.ClaimLifecyclePlanVerification(r.Context(), id, actor)
		} else {
			view, replay, err = state.RequestLifecyclePlanVerification(r.Context(), id, actor)
		}
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_verification", "invalid verification request")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_plan_verification_conflict", "selection, phase or claim differs; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_plan_verification_unconfirmed", "request or claim may be recorded; inspect the operation before retrying")
			return
		}
		preventSensitiveResponseCaching(w)
		if replay {
			writeJSON(w, view)
		} else {
			writeJSONStatus(w, http.StatusCreated, view)
		}
	}
}

func FleetLifecyclePlanVerificationQueue(state LifecyclePlanVerificationStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecyclePlanVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_verifier_required", "a dedicated lifecycle plan verifier credential is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "verification authority unavailable")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_cursor", "invalid queue cursor")
			return
		}
		items, next, err := state.ListLifecyclePlanVerifications(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "verification queue unavailable")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-plan-verification-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false})
	}
}
