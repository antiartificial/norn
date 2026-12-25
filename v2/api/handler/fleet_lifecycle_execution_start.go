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

type ReviewedLifecycleStartStore interface {
	RecordReviewedLifecycleEffectStart(context.Context, string, etcdstore.ReviewedLifecycleExecutionBinding, string, time.Time) (etcdstore.ReviewedLifecycleEffectStart, error)
	ReadReviewedLifecycleEffectStart(context.Context, string) (etcdstore.ReviewedLifecycleEffectStart, error)
}

func lifecycleExecutionVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-lifecycle-execution-verifier:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetLifecycleExecutionVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

// A verifier must independently validate backend preflight and current state
// before POST. Readback is historical and never permits effect replay.
func FleetLifecycleExecutionStart(state ReviewedLifecycleStartStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleExecutionVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_execution_verifier_required", "a dedicated lifecycle execution verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_start", "an exact operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_unavailable", "lifecycle authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_start", "readback has no body")
				return
			}
			marker, err := state.ReadReviewedLifecycleEffectStart(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "lifecycle_execution_start_not_found", "no start recorded")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_unavailable", "start evidence could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, map[string]any{"start": marker, "authorizesApply": false})
			return
		}
		var body struct {
			Binding         etcdstore.ReviewedLifecycleExecutionBinding `json:"binding"`
			PreflightSHA256 string                                      `json:"preflightSha256"`
			ExpiresAt       time.Time                                   `json:"expiresAt"`
		}
		if decodeControlJSON(w, r, &body) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_start", "exact binding, preflight and expiry are required")
			return
		}
		marker, err := state.RecordReviewedLifecycleEffectStart(r.Context(), id, body.Binding, body.PreflightSHA256, body.ExpiresAt)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_execution_start", "invalid binding, preflight or expiry")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_execution_start_conflict", "reservation changed or start already recorded; inspect and do not replay")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_execution_start_unconfirmed", "start may be recorded; inspect and do not replay")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, marker)
	}
}
