package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/operator"
)

type LifecycleTopologyRequestStore interface {
	RequestLifecycleTopologyDraft(context.Context, string, string, string, fleet.PoolProposal) (etcdstore.LifecycleTopologyDraftRequest, bool, error)
	ReadLifecycleTopologyDraftRequest(context.Context, string, string) (etcdstore.LifecycleTopologyDraftRequest, error)
	ListLifecycleTopologyDraftRequests(context.Context, string) ([]etcdstore.LifecycleTopologyDraftRequest, string, error)
}

// The queue is a read-only eligibility view; it does not claim work.
func LifecycleTopologyRequestQueue(state LifecycleTopologyRequestStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleTopologyDraftVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "topology_verifier_required", "dedicated draft verifier required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_queue_unavailable", "draft request queue unavailable")
			return
		}
		q := r.URL.Query()
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_queue", "exact queue cursor required")
			return
		}
		items, next, err := state.ListLifecycleTopologyDraftRequests(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_queue", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_queue_unavailable", "draft queue could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft-queue/v1", "items": items, "nextCursor": next, "authorizesPlan": false, "authorizesApply": false, "releasesFence": false})
	}
}

// Request is inert operator intent, not a verifier claim, plan or effect.
func LifecycleTopologyRequest(state LifecycleTopologyRequestStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := AccessPrincipalFromRequest(r)
		if !ok {
			WriteControlProblem(w, r, http.StatusForbidden, "topology_request_forbidden", "managed reader or operator required")
			return
		}
		actor := ""
		if r.Method == http.MethodPost {
			p, allowed := requireControlScope(w, r, ScopePlatformOperate)
			if !allowed {
				return
			}
			if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil {
				WriteControlProblem(w, r, http.StatusForbidden, "topology_request_forbidden", "non-CI managed operator required")
				return
			}
			binding, valid := lifecycleRequestActor(p)
			if !valid || !lifecycleRequestActorMatches(r, binding) {
				WriteControlProblem(w, r, http.StatusConflict, "topology_request_actor_changed", "operator identity changed; reopen the request")
				return
			}
			actor = p.TokenID
			if p.DeviceID != "" {
				actor = p.DeviceID
			}
		} else if r.Method == http.MethodGet {
			if !principal.Allows(ScopeAPIRead) && !lifecycleTopologyDraftVerifier(r) {
				WriteControlProblem(w, r, http.StatusForbidden, "topology_request_forbidden", "reader or dedicated verifier required")
				return
			}
		} else {
			WriteControlProblem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not supported")
			return
		}
		operationID, draftID := chi.URLParam(r, "operationID"), chi.URLParam(r, "draftID")
		op, err := uuid.Parse(operationID)
		if err != nil || op.String() != operationID {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_request", "canonical operation required")
			return
		}
		id, err := uuid.Parse(draftID)
		if err != nil || id.String() != draftID || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_request", "canonical draft required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_request_unavailable", "request authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_request", "read has no body")
				return
			}
			value, err := state.ReadLifecycleTopologyDraftRequest(r.Context(), operationID, draftID)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "topology_request_not_found", "request not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_request_unavailable", "request could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, value)
			return
		}
		var input etcdstore.LifecycleTopologyDraftRequestInput
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_request", "exact pool change required")
			return
		}
		value, replayed, err := state.RequestLifecycleTopologyDraft(r.Context(), operationID, draftID, actor, input.Change)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_request", "invalid pool change")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "topology_request_conflict", "operation or existing request differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_request_unconfirmed", "request may be recorded; reopen the exact draft ID")
			return
		}
		preventSensitiveResponseCaching(w)
		status := http.StatusCreated
		if replayed {
			status = http.StatusOK
		}
		writeJSONStatus(w, status, map[string]any{"request": value, "replayed": replayed})
	}
}
