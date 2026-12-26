package handler

import (
	"context"
	"errors"
	"net/http"

	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type FleetLifecycleDirectory interface {
	ListFleetLifecycleIntents(context.Context, string) ([]etcdstore.LifecycleDirectoryEntry, string, error)
}

// FleetLifecycleList returns signed request locators, never current progress.
func FleetLifecycleList(directory FleetLifecycleDirectory) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
			return
		}
		query := r.URL.Query()
		if len(query) > 1 || (len(query) == 1 && (len(query["cursor"]) != 1 || query.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_cursor", "an optional single cursor is required")
			return
		}
		if directory == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "lifecycle directory is unavailable")
			return
		}
		items, next, err := directory.ListFleetLifecycleIntents(r.Context(), query.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_cursor", "lifecycle cursor is invalid")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_read_failed", "lifecycle directory could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-lifecycle-directory/v1", "items": items, "nextCursor": next})
	}
}
