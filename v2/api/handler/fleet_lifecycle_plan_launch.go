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

type LifecyclePlanLaunchStore interface {
	RequestLifecyclePlanLaunch(context.Context, string, string) (etcdstore.LifecyclePlanLaunchView, bool, error)
	ClaimLifecyclePlanLaunch(context.Context, string, string) (etcdstore.LifecyclePlanLaunchView, error)
	RecordLifecyclePlanLaunchReport(context.Context, string, string, uint64, string) (etcdstore.LifecyclePlanLaunchView, bool, error)
	ListLifecyclePlanLaunches(context.Context, string) ([]etcdstore.LifecyclePlanLaunchView, string, error)
}

// This records what the launcher reported; independent verification is still required.
func FleetLifecyclePlanLaunchReport(state LifecyclePlanLaunchStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecyclePlanLauncher(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_launcher_required", "a dedicated lifecycle plan launcher credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		var input struct {
			AttemptID string `json:"attemptId"`
			RunID     uint64 `json:"runId"`
		}
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || decodeControlJSON(w, r, &input) != nil || uuid.Validate(input.AttemptID) != nil || input.RunID == 0 || input.RunID > 1<<53-1 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_launch_report", "exact operation, attempt and run are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "plan launch authority unavailable")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		view, replay, err := state.RecordLifecyclePlanLaunchReport(r.Context(), id, input.AttemptID, input.RunID, principal.TokenID)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_launch_report", "invalid launch report")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_plan_launch_report_conflict", "claim or report differs; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_plan_launch_report_unconfirmed", "report may be recorded; inspect the operation before retrying")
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

func lifecyclePlanLauncher(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-lifecycle-plan-launcher:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetLifecyclePlanLaunch && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

// A request or one-shot claim is inert and never establishes that GitHub ran.
func FleetLifecyclePlanLaunch(state LifecyclePlanLaunchStore, claim bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var actor string
		if claim {
			if !lifecyclePlanLauncher(r) {
				WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_launcher_required", "a dedicated lifecycle plan launcher credential is required")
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
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_launch", "exact operation and empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "plan launch authority unavailable")
			return
		}
		var view etcdstore.LifecyclePlanLaunchView
		var replay bool
		var err error
		if claim {
			view, err = state.ClaimLifecyclePlanLaunch(r.Context(), id, actor)
		} else {
			view, replay, err = state.RequestLifecyclePlanLaunch(r.Context(), id, actor)
		}
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_launch", "invalid plan launch request")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_plan_launch_conflict", "operation, selection or claim differs; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_plan_launch_unconfirmed", "request or claim may be recorded; inspect the operation before retrying")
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

func FleetLifecyclePlanLaunchQueue(state LifecyclePlanLaunchStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecyclePlanLauncher(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_plan_launcher_required", "a dedicated lifecycle plan launcher credential is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "plan launch authority unavailable")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_cursor", "invalid queue cursor")
			return
		}
		items, next, err := state.ListLifecyclePlanLaunches(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_plan_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "plan launch queue unavailable")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-plan-launch-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false})
	}
}
