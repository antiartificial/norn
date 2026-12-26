package handler

import (
	"context"
	"errors"
	"net/http"

	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type LifecycleTerminalQueueStore interface {
	ListLifecycleTerminalCandidates(context.Context, string) ([]etcdstore.LifecycleExecutionReturned, string, error)
}

func FleetLifecycleTerminalQueue(state LifecycleTerminalQueueStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleTerminalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_terminal_verifier_required", "a dedicated lifecycle terminal verifier is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_unavailable", "terminal authority unavailable")
			return
		}
		q := r.URL.Query()
		if len(q) > 1 || (len(q) == 1 && (len(q["cursor"]) != 1 || q.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal_cursor", "invalid queue cursor")
			return
		}
		items, next, err := state.ListLifecycleTerminalCandidates(r.Context(), q.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_terminal_cursor", "invalid queue cursor")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_terminal_unavailable", "terminal queue unavailable")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-terminal-queue/v1", "items": items, "nextCursor": next, "authorizesApply": false})
	}
}
