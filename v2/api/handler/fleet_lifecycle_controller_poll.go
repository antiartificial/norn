package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type LifecycleControllerPollStore interface {
	ReadLifecycleControllerPoll(context.Context) (etcdstore.LifecycleControllerPoll, error)
	RecordLifecycleControllerPoll(context.Context, string, string) (etcdstore.LifecycleControllerPoll, error)
}

// FleetLifecycleControllerPoll reports the last sweep result from a controller.
// RecordedAt is authority receipt time, not when the sweep ran. Recency is
// only report age, not an assertion of readiness or liveness.
func FleetLifecycleControllerPoll(state LifecycleControllerPollStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_controller_poll", "exact controller poll request required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "controller_poll_unavailable", "controller poll authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
				return
			}
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_controller_poll", "readback has no request body")
				return
			}
			report, err := state.ReadLifecycleControllerPoll(r.Context())
			if errors.Is(err, etcdstore.ErrNotFound) {
				preventSensitiveResponseCaching(w)
				writeJSON(w, map[string]any{"report": nil, "recency": "never_recorded", "readiness": "not_checked", "authorizesApply": false})
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "controller_poll_unavailable", "controller poll evidence could not be verified")
				return
			}
			age := time.Since(report.RecordedAt)
			recency := "stale"
			if age < 0 {
				recency = "clock_unconfirmed"
			} else if age <= time.Minute {
				recency = "recent"
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, map[string]any{"report": report, "recency": recency, "readiness": "not_checked", "authorizesApply": false})
			return
		}
		if !lifecycleExecutionVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_execution_verifier_required", "a dedicated lifecycle execution verifier is required")
			return
		}
		var input struct {
			Status string `json:"status"`
		}
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_controller_poll", "bounded poll status required")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		report, err := state.RecordLifecycleControllerPoll(r.Context(), principal.TokenID, input.Status)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_controller_poll", "bounded poll status required")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "controller_poll_conflict", "controller report changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "controller_poll_unconfirmed", "controller poll may be recorded; reopen readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, report)
	}
}
