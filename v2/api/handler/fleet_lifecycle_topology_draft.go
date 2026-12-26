package handler

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/operator"
)

type LifecycleTopologyDraftStore interface {
	RecordLifecycleTopologyDraft(context.Context, string, string, string, []byte, string, string, fleet.PoolProposal) (etcdstore.LifecycleTopologyDraft, bool, error)
	ReadLifecycleTopologyDraft(context.Context, string, string) (etcdstore.LifecycleTopologyDraft, error)
}

func lifecycleTopologyDraftVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-lifecycle-topology-draft-verifier:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetLifecycleTopologyDraftVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

// LifecycleTopologyDraft records or reads a historical report. The reporter's
// source claim is not independently verified here and grants no plan or effect.
func LifecycleTopologyDraft(state LifecycleTopologyDraftStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := AccessPrincipalFromRequest(r)
		if !ok || (r.Method == http.MethodPost && !lifecycleTopologyDraftVerifier(r)) ||
			(r.Method == http.MethodGet && !lifecycleTopologyDraftVerifier(r) && !principal.Allows(ScopeAPIRead)) {
			WriteControlProblem(w, r, http.StatusForbidden, "topology_draft_access_denied", "a dedicated draft verifier or authorized reader is required")
			return
		}
		operationID, draftID := chi.URLParam(r, "operationID"), chi.URLParam(r, "draftID")
		operation, err := uuid.Parse(operationID)
		if err != nil || operation.String() != operationID {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_draft", "canonical operation ID required")
			return
		}
		draft, err := uuid.Parse(draftID)
		if err != nil || draft.String() != draftID || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_draft", "canonical draft ID required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_draft_unavailable", "draft authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_draft", "readback has no body")
				return
			}
			item, err := state.ReadLifecycleTopologyDraft(r.Context(), operationID, draftID)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "topology_draft_not_found", "draft not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_draft_unavailable", "draft could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, item)
			return
		}
		if r.Method != http.MethodPost {
			WriteControlProblem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not supported")
			return
		}
		var input etcdstore.LifecycleTopologyDraftInput
		if decodeControlJSONLimit(w, r, &input, 256*1024) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_draft", "exact draft source and change required")
			return
		}
		item, replayed, err := state.RecordLifecycleTopologyDraft(r.Context(), operationID, draftID, principal.TokenID, input.Source, input.SourceDigest, input.ResultDigest, input.Change)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_draft", "draft source or change is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "topology_draft_conflict", "operation or existing draft differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_draft_unconfirmed", "draft may be recorded; inspect exact readback")
			return
		}
		preventSensitiveResponseCaching(w)
		status := http.StatusCreated
		if replayed {
			status = http.StatusOK
		}
		writeJSONStatus(w, status, map[string]any{"draft": item, "replayed": replayed})
	}
}
