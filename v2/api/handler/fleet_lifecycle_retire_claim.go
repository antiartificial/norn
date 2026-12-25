package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type LifecycleClaimRetirementStore interface {
	RetireLifecycleExecutionClaim(context.Context, string, string, string) (etcdstore.LifecycleExecutionRequestView, bool, error)
}
type lifecycleRetireClaimInput struct {
	AttemptID string `json:"attemptId"`
}

func (v *lifecycleRetireClaimInput) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return operator.ErrInvalid
	}
	if !decoder.More() {
		return operator.ErrInvalid
	}
	token, err = decoder.Token()
	if err != nil || token != "attemptId" {
		return operator.ErrInvalid
	}
	if decoder.Decode(&v.AttemptID) != nil || decoder.More() {
		return operator.ErrInvalid
	}
	token, err = decoder.Token()
	if err != nil || token != json.Delim('}') {
		return operator.ErrInvalid
	}
	_, err = decoder.Token()
	if err != io.EOF {
		return operator.ErrInvalid
	}
	parsed, err := uuid.Parse(v.AttemptID)
	if err != nil || parsed.String() != v.AttemptID {
		return operator.ErrInvalid
	}
	return nil
}

// Retirement is allowed only before a backend reservation or effect and never
// releases a fence. A concurrent reservation can win; the loser must reopen.
func FleetLifecycleRetireClaim(state LifecycleClaimRetirementStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		if p.Source != AccessPrincipalSourceManagedToken || p.TokenID == "" || p.CI != nil {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_claim_retirement", "exact operation and claim attempt required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "execution request authority unavailable")
			return
		}
		var input lifecycleRetireClaimInput
		if decodeControlJSONLimit(w, r, &input, 4096) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_claim_retirement", "exact claim attempt required")
			return
		}
		actor := p.TokenID
		if p.DeviceID != "" {
			actor = p.DeviceID
		}
		result, replay, err := state.RetireLifecycleExecutionClaim(r.Context(), id, input.AttemptID, actor)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_claim_retirement", "invalid operation or claim attempt")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_claim_retirement_conflict", "the claim changed or a reservation may exist; reopen and inspect the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_claim_retirement_unconfirmed", "retirement may be recorded; reopen the operation before any action")
			return
		}
		preventSensitiveResponseCaching(w)
		if replay {
			writeJSON(w, result)
		} else {
			writeJSONStatus(w, http.StatusCreated, result)
		}
	}
}
