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

type ExternalRemovalMarkerRequestStore interface {
	RequestExternalRemovalMarkerPlan(context.Context, string, string, string) (etcdstore.ExternalRemovalMarkerRequest, bool, error)
	ReadExternalRemovalMarkerRequest(context.Context, string, string) (etcdstore.ExternalRemovalMarkerRequest, error)
}

// ExternalRemovalMarkerRequest records or reopens inert, signed candidate
// intent. It never requests a plan, approval, effect, or fence release.
func ExternalRemovalMarkerRequest(state ExternalRemovalMarkerRequestStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "operationID")
		candidate := chi.URLParam(r, "candidateID")
		var actor string
		if r.Method == http.MethodPost {
			p, ok := requireControlScope(w, r, ScopePlatformOperate)
			if !ok {
				return
			}
			if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil {
				WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
				return
			}
			keys := r.Header.Values("Idempotency-Key")
			if len(keys) != 1 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_request", "one candidate UUID is required")
				return
			}
			candidate = keys[0]
			actor = p.TokenID
			if p.DeviceID != "" {
				actor = p.DeviceID
			}
		} else if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
			return
		}
		parsedID, idErr := uuid.Parse(id)
		parsedCandidate, candidateErr := uuid.Parse(candidate)
		if idErr != nil || parsedID.String() != id || candidateErr != nil || parsedCandidate.String() != candidate ||
			candidate == id || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_request", "exact operation and candidate UUIDs with an empty body are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_request_unavailable", "marker request authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			record, err := state.ReadExternalRemovalMarkerRequest(r.Context(), id, candidate)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "marker_request_not_found", "marker request not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_request_unavailable", "marker request could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, record)
			return
		}
		record, replayed, err := state.RequestExternalRemovalMarkerPlan(r.Context(), id, candidate, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_request", "marker request is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "marker_request_conflict", "reconciliation evidence or candidate identity differs; reopen the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_request_unconfirmed", "request may be recorded; reopen this candidate before another action")
			return
		}
		preventSensitiveResponseCaching(w)
		if replayed {
			writeJSON(w, record)
		} else {
			writeJSONStatus(w, http.StatusCreated, record)
		}
	}
}
