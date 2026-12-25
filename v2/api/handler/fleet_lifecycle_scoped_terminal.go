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

type ReviewedLifecycleTerminalStore interface {
	RecordReviewedLifecycleTerminal(context.Context, string, etcdstore.ReviewedLifecycleTerminalEvidence) (etcdstore.ReviewedLifecycleTerminalReceipt, error)
	ReadReviewedLifecycleTerminal(context.Context, string) (etcdstore.ReviewedLifecycleTerminalReceipt, error)
	ReadReviewedLifecycleEffectStart(context.Context, string) (etcdstore.ReviewedLifecycleEffectStart, error)
}

func lifecycleTerminalVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-lifecycle-terminal-verifier:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetLifecycleTerminalVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}
func FleetLifecycleTerminalStartRead(state ReviewedLifecycleTerminalStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleTerminalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_terminal_verifier_required", "a dedicated lifecycle terminal verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal", "exact operation and empty read required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_unavailable", "terminal authority unavailable")
			return
		}
		result, err := state.ReadReviewedLifecycleEffectStart(r.Context(), id)
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "lifecycle_start_not_found", "start not found")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_unavailable", "start evidence could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"start": result, "authorizesApply": false})
	}
}
func FleetLifecycleScopedTerminal(state ReviewedLifecycleTerminalStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleTerminalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_terminal_verifier_required", "a dedicated lifecycle terminal verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal", "exact operation required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_unavailable", "terminal authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal", "readback has no body")
				return
			}
			result, err := state.ReadReviewedLifecycleTerminal(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "lifecycle_terminal_not_found", "terminal observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_unavailable", "terminal evidence could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		var body etcdstore.ReviewedLifecycleTerminalEvidence
		if decodeControlJSON(w, r, &body) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal", "exact independently verified evidence required")
			return
		}
		result, err := state.RecordReviewedLifecycleTerminal(r.Context(), id, body)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal", "invalid or stale terminal evidence")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_terminal_conflict", "start, fence or terminal evidence differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_unconfirmed", "terminal observation may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
