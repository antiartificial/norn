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

type ExternalRemovalMarkerChallengeStore interface {
	RequestExternalRemovalMarkerChallenge(context.Context, string, string, string) (etcdstore.ExternalRemovalMarkerChallenge, bool, error)
	ReadExternalRemovalMarkerChallenge(context.Context, string, string) (etcdstore.ExternalRemovalMarkerChallenge, error)
}

func ExternalRemovalMarkerChallenge(state ExternalRemovalMarkerChallengeStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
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
			actor = p.TokenID
			if p.DeviceID != "" {
				actor = p.DeviceID
			}
		} else if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
			return
		}
		id, candidate := chi.URLParam(r, "operationID"), chi.URLParam(r, "candidateID")
		parsedID, idErr := uuid.Parse(id)
		parsedCandidate, candidateErr := uuid.Parse(candidate)
		if idErr != nil || parsedID.String() != id || candidateErr != nil || parsedCandidate.String() != candidate || id == candidate || len(r.URL.Query()) != 0 || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_challenge", "exact distinct operation and candidate UUIDs with an empty body are required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_challenge_unavailable", "marker challenge authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			challenge, err := state.ReadExternalRemovalMarkerChallenge(r.Context(), id, candidate)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "marker_challenge_not_found", "marker challenge not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_challenge_unavailable", "marker challenge could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, challenge)
			return
		}
		challenge, replay, err := state.RequestExternalRemovalMarkerChallenge(r.Context(), id, candidate, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_marker_challenge", "marker challenge is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "marker_challenge_conflict", "a matching signed review and held reservation are required")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "marker_challenge_unconfirmed", "challenge may be recorded; reopen this candidate")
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
