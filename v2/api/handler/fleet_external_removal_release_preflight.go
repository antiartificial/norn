package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type ExternalRemovalReleasePreflightStore interface {
	RecordExternalRemovalReleasePreflight(context.Context, string, string, etcdstore.ExternalRemovalReleasePreflightEvidence) (etcdstore.ExternalRemovalReleasePreflight, error)
	ReadExternalRemovalReleasePreflight(context.Context, string) (etcdstore.ExternalRemovalReleasePreflight, error)
	ReadExternalRemovalReleasePreflightAttempt(context.Context, string, string) (etcdstore.ExternalRemovalReleasePreflight, error)
}

func externalRemovalInspector(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-external-removal-inspector:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetExternalRemovalInspect && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

// This route records historical observations only; it does not release a fence.
func ExternalRemovalReleasePreflight(state ExternalRemovalReleasePreflightStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_inspector_required", "a dedicated external-removal inspector credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_release_preflight", "an exact operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "release_preflight_unavailable", "release preflight authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_release_preflight", "readback has no request body")
				return
			}
			attempt := chi.URLParam(r, "attemptID")
			var receipt etcdstore.ExternalRemovalReleasePreflight
			var err error
			if attempt == "" {
				receipt, err = state.ReadExternalRemovalReleasePreflight(r.Context(), id)
			} else if uuid.Validate(attempt) != nil {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_release_preflight", "an exact attempt ID is required")
				return
			} else {
				receipt, err = state.ReadExternalRemovalReleasePreflightAttempt(r.Context(), id, attempt)
			}
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "release_preflight_not_found", "release preflight observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "release_preflight_unavailable", "observation could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, receipt)
			return
		}
		var input etcdstore.ExternalRemovalReleasePreflightEvidence
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_release_preflight", "exact observation is required")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		receipt, err := state.RecordExternalRemovalReleasePreflight(r.Context(), id, principal.TokenID, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_release_preflight", "observation is invalid or stale")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "release_preflight_conflict", "observation differs from the signed operation or held reservation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "release_preflight_unconfirmed", "observation may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, receipt)
	}
}
