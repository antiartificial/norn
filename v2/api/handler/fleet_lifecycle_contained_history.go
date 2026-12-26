package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
)

type containedHistoryReader interface {
	ReadContainedHistory(context.Context, string) (etcdstore.ContainedHistory, error)
}

type containedHistoryTargetCheck func(http.ResponseWriter, *http.Request, any, string) bool

// FleetContainedStartHistory returns non-authorizing evidence for one
// contained attempt. Target validation remains separate from authentication so
// neither a generic verifier nor a reader for another lifecycle lane can use it.
func FleetContainedStartHistory(state *etcdstore.V3OperationStore) http.HandlerFunc {
	return fleetContainedStartHistory(state, requireContainedTarget)
}

func fleetContainedStartHistory(state containedHistoryReader, target containedHistoryTargetCheck) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := requireControlScope(w, r, ScopeAPIRead)
		if !ok {
			return
		}
		if principal.Source != AccessPrincipalSourceManagedToken || principal.Legacy || principal.TokenID == "" || principal.CI != nil ||
			principal.Subject == "fleet-contained-review-verifier:qualification" || containsScope(principal.Scopes, ScopeFleetContainedReviewVerify) {
			WriteControlProblem(w, r, http.StatusForbidden, "contained_history_operator_required", "a non-CI managed read credential is required")
			return
		}
		if r.Method != http.MethodGet {
			WriteControlProblem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not supported")
			return
		}

		id := chi.URLParam(r, "operationID")
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 || r.URL.ForceQuery || r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_contained_history", "exact canonical operation and empty read required")
			return
		}
		if state == nil || target == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "contained_history_unavailable", "contained history is unavailable")
			return
		}
		if !target(w, r, state, id) {
			return
		}

		history, err := state.ReadContainedHistory(r.Context(), id)
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "contained_history_not_found", "contained history not found")
			return
		}
		if err != nil || history.OperationID != id || history.SchemaVersion != "norn.contained-lifecycle-start-history/v1" || history.AuthorizesApply || history.ReleasesFence {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "contained_history_unavailable", "contained history could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, history)
	}
}
