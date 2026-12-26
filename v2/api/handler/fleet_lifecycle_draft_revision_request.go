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

type LifecycleDraftRevisionRequestStore interface {
	RequestLifecycleDraftRevision(context.Context, string, string, string, string) (etcdstore.LifecycleDraftRevisionRequest, bool, error)
	ReadLifecycleDraftRevisionRequest(context.Context, string, string, string) (etcdstore.LifecycleDraftRevisionRequest, error)
	ListLifecycleDraftRevisionRequests(context.Context, string) ([]etcdstore.LifecycleDraftRevisionRequest, string, error)
}

func LifecycleDraftRevisionRequest(state LifecycleDraftRevisionRequestStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := AccessPrincipalFromRequest(r)
		if !ok {
			WriteControlProblem(w, r, http.StatusForbidden, "draft_revision_request_forbidden", "managed reader or operator required")
			return
		}
		actor := ""
		if r.Method == http.MethodPost {
			p, allowed := requireControlScope(w, r, ScopePlatformOperate)
			if !allowed {
				return
			}
			if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil {
				WriteControlProblem(w, r, http.StatusForbidden, "draft_revision_request_forbidden", "non-CI managed operator required")
				return
			}
			binding, valid := lifecycleRequestActor(p)
			if !valid || !lifecycleRequestActorMatches(r, binding) {
				WriteControlProblem(w, r, http.StatusConflict, "draft_revision_actor_changed", "operator identity changed; reopen the request")
				return
			}
			actor = p.TokenID
			if p.DeviceID != "" {
				actor = p.DeviceID
			}
		} else if r.Method == http.MethodGet {
			if !principal.Allows(ScopeAPIRead) && !lifecycleDraftRevisionVerifier(r) {
				WriteControlProblem(w, r, http.StatusForbidden, "draft_revision_request_forbidden", "reader or revision verifier required")
				return
			}
		} else {
			WriteControlProblem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not supported")
			return
		}
		old, draft, next := chi.URLParam(r, "operationID"), chi.URLParam(r, "draftID"), chi.URLParam(r, "successorID")
		for _, value := range []string{old, draft, next} {
			id, err := uuid.Parse(value)
			if err != nil || id.String() != value {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision_request", "canonical IDs required")
				return
			}
		}
		if old == next || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision_request", "distinct operations and an empty body required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "draft_revision_request_unavailable", "request authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			value, err := state.ReadLifecycleDraftRevisionRequest(r.Context(), old, draft, next)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "draft_revision_request_not_found", "request not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "draft_revision_request_unavailable", "request could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, value)
			return
		}
		value, replayed, err := state.RequestLifecycleDraftRevision(r.Context(), old, draft, next, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision_request", "invalid request")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "draft_revision_request_conflict", "operation, draft or existing request differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "draft_revision_request_unconfirmed", "request may be recorded; reopen exact readback")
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
func LifecycleDraftRevisionQueue(state LifecycleDraftRevisionRequestStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleDraftRevisionVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "draft_revision_verifier_required", "dedicated revision verifier required")
			return
		}
		q := r.URL.Query()
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision_queue", "exact queue cursor required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "draft_revision_queue_unavailable", "request queue unavailable")
			return
		}
		items, next, err := state.ListLifecycleDraftRevisionRequests(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision_queue", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "draft_revision_queue_unavailable", "request queue could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-draft-revision-queue/v1", "items": items, "nextCursor": next, "authorizesPlan": false, "authorizesApply": false, "releasesFence": false})
	}
}
