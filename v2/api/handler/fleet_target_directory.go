package handler

import (
	"context"
	"errors"
	"net/http"

	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type FleetTargetDirectory interface {
	ListFleetTargets(context.Context, string) ([]etcdstore.FleetTargetDirectoryEntry, string, error)
}

func FleetTargetList(directory FleetTargetDirectory) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
			return
		}
		query := r.URL.Query()
		if len(query) > 1 || (len(query) == 1 && (len(query["cursor"]) != 1 || query.Get("cursor") == "")) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_target_cursor", "an optional single cursor is required")
			return
		}
		if directory == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_target_unavailable", "target directory is unavailable")
			return
		}
		items, next, err := directory.ListFleetTargets(r.Context(), query.Get("cursor"))
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_target_cursor", "target cursor is invalid")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_target_read_failed", "target directory could not be read; restart listing if its snapshot expired")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]any{"schemaVersion": "norn.fleet-target-directory/v1", "items": items, "nextCursor": next})
	}
}
