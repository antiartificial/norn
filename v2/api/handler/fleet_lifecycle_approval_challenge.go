package handler

import (
	"context"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type LifecycleApprovalChallengeStore interface {
	RequestLifecycleApprovalChallenge(context.Context, string, string) (etcdstore.LifecycleApprovalChallenge, bool, error)
}

func FleetLifecycleApprovalChallenge(state LifecycleApprovalChallengeStore) http.HandlerFunc {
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
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_approval_challenge", "an exact operation and empty body are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "approval challenge authority unavailable")
			return
		}
		actor := principal.TokenID
		if principal.DeviceID != "" {
			actor = principal.DeviceID
		}
		challenge, replay, err := state.RequestLifecycleApprovalChallenge(r.Context(), id, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_approval_challenge", "invalid request")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_approval_challenge_conflict", "a reviewed plan with known resource actions and a matching target is required")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_approval_challenge_unconfirmed", "challenge may be recorded; reopen the operation")
			return
		}
		preventSensitiveResponseCaching(w)
		if replay {
			writeJSON(w, challenge)
		} else {
			writeJSONStatus(w, http.StatusCreated, challenge)
		}
	}
}
