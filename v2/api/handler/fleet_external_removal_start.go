package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

const externalRemovalVerifierSubject = "fleet-external-removal-verifier:work-staging"

type ExternalRemovalStartStore interface {
	RecordExternalRemovalEffectStart(context.Context, string, string, string, time.Time) (etcdstore.LifecycleEffectStart, error)
	ReadExternalRemovalEffectStart(context.Context, string) (etcdstore.LifecycleEffectStart, error)
}

func externalRemovalVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == externalRemovalVerifierSubject && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetExternalRemovalVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

// ExternalRemovalStart is deliberately verifier-only. A POST result is a
// one-shot marker, not provider authority; GET is readback and cannot be used
// to recover a lost POST as permission to start an effect.
func ExternalRemovalStart(state ExternalRemovalStartStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_verifier_required", "a dedicated external-removal verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_start", "an exact lifecycle operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "external-removal authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_start", "readback has no request body")
				return
			}
			marker, err := state.ReadExternalRemovalEffectStart(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_start_not_found", "no start marker is recorded")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_unavailable", "start evidence could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, map[string]any{"start": marker, "authorizesApply": false})
			return
		}
		var body struct {
			BindingSHA256   string    `json:"bindingSha256"`
			PreflightSHA256 string    `json:"preflightSha256"`
			ExpiresAt       time.Time `json:"expiresAt"`
		}
		if err := decodeControlJSON(w, r, &body); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_start", "exact preflight, binding and expiry are required")
			return
		}
		marker, err := state.RecordExternalRemovalEffectStart(r.Context(), id, body.BindingSHA256, body.PreflightSHA256, body.ExpiresAt)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_start", "invalid digest or expiry")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_start_conflict", "reservation changed or a start was already recorded; inspect and do not replay")
			return
		}
		if err != nil {
			// A transport failure may have committed the start. The caller
			// must not retry or invoke the effect after any error.
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_start_unconfirmed", "start may be recorded; inspect evidence and do not replay")
			return
		}
		preventSensitiveResponseCaching(w)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(marker)
	}
}
