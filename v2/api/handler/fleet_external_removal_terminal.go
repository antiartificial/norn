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

const externalRemovalTerminalVerifierSubject = "fleet-external-removal-terminal-verifier:work-staging"

type ExternalRemovalTerminalStore interface {
	RecordExternalRemovalTerminal(context.Context, string, etcdstore.ExternalRemovalTerminalEvidence) (etcdstore.ExternalRemovalTerminalReceipt, error)
	ReadExternalRemovalTerminal(context.Context, string) (etcdstore.ExternalRemovalTerminalReceipt, error)
}

func externalRemovalTerminalVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == externalRemovalTerminalVerifierSubject && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetExternalRemovalTerminalVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

// ExternalRemovalTerminal stores an independent terminal observation. Neither
// POST nor GET releases a fence or claims a protected provider destroy.
func ExternalRemovalTerminal(state ExternalRemovalTerminalStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalTerminalVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_terminal_verifier_required", "a dedicated external-removal terminal verifier credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_terminal", "an exact lifecycle operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_terminal_unavailable", "terminal authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_terminal", "readback has no request body")
				return
			}
			receipt, err := state.ReadExternalRemovalTerminal(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "external_removal_terminal_not_found", "terminal receipt not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_terminal_unavailable", "terminal evidence could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, map[string]any{"receipt": receipt, "releasesFence": false, "authorizesApply": false})
			return
		}
		var input etcdstore.ExternalRemovalTerminalEvidence
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_terminal", "exact terminal evidence is required")
			return
		}
		receipt, err := state.RecordExternalRemovalTerminal(r.Context(), id, input)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_external_removal_terminal", "terminal evidence is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "external_removal_terminal_conflict", "fence, evidence or recorded terminal state differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "external_removal_terminal_unconfirmed", "terminal receipt may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, receipt)
	}
}
