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

type LifecycleTopologyDirectoryStore interface {
	ListLifecycleTopologyRequestsForOperation(context.Context, string, string) ([]etcdstore.LifecycleTopologyDraftRequest, string, error)
}

// The directory is a historical locator and does not assert processing or readiness.
func LifecycleTopologyDirectory(state LifecycleTopologyDirectoryStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := AccessPrincipalFromRequest(r)
		if !ok || (!principal.Allows(ScopeAPIRead) && !lifecycleTopologyDraftVerifier(r)) {
			WriteControlProblem(w, r, http.StatusForbidden, "topology_directory_forbidden", "reader or dedicated verifier required")
			return
		}
		operationID := chi.URLParam(r, "operationID")
		parsed, err := uuid.Parse(operationID)
		q := r.URL.Query()
		if err != nil || parsed.String() != operationID || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_directory", "canonical operation and optional exact cursor required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_directory_unavailable", "request directory unavailable")
			return
		}
		items, next, err := state.ListLifecycleTopologyRequestsForOperation(r.Context(), operationID, q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_directory", "invalid operation or cursor")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "topology_directory_not_found", "operation not found")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_directory_unavailable", "request directory could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-topology-draft-directory/v1", "operationId": operationID, "items": items, "nextCursor": next, "authorizesPlan": false, "authorizesApply": false, "releasesFence": false})
	}
}
