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

type LifecycleDraftRevisionStore interface {
	RecordLifecycleDraftRevision(context.Context, string, string, string, string, string) (etcdstore.LifecycleDraftRevision, bool, error)
	ReadLifecycleDraftRevision(context.Context, string, string, string) (etcdstore.LifecycleDraftRevision, error)
}

func lifecycleDraftRevisionVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-lifecycle-draft-revision-verifier:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetLifecycleDraftRevisionVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

// LifecycleDraftRevision records a verifier's historical claim. Neither the
// authority nor this handler verifies protected main or authorizes execution.
func LifecycleDraftRevision(state LifecycleDraftRevisionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := AccessPrincipalFromRequest(r)
		if !ok || (r.Method == http.MethodPost && !lifecycleDraftRevisionVerifier(r)) ||
			(r.Method == http.MethodGet && !lifecycleDraftRevisionVerifier(r) && !principal.Allows(ScopeAPIRead)) {
			WriteControlProblem(w, r, http.StatusForbidden, "draft_revision_access_denied", "a dedicated revision verifier or authorized reader is required")
			return
		}
		predecessor, draft, successor := chi.URLParam(r, "operationID"), chi.URLParam(r, "draftID"), chi.URLParam(r, "successorID")
		for _, value := range []string{predecessor, draft, successor} {
			id, err := uuid.Parse(value)
			if err != nil || id.String() != value {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision", "canonical operation and draft IDs required")
				return
			}
		}
		if predecessor == successor || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision", "distinct operations and no query required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "draft_revision_unavailable", "revision authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision", "readback has no body")
				return
			}
			item, err := state.ReadLifecycleDraftRevision(r.Context(), predecessor, draft, successor)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "draft_revision_not_found", "revision report not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "draft_revision_unavailable", "revision report could not be verified")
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
		var input etcdstore.LifecycleDraftRevisionInput
		if decodeControlJSONLimit(w, r, &input, 4096) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision", "exact document digest required")
			return
		}
		item, replayed, err := state.RecordLifecycleDraftRevision(r.Context(), predecessor, draft, successor, principal.TokenID, input.DocumentDigest)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_draft_revision", "revision identity or digest invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "draft_revision_conflict", "operation, draft or existing report differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "draft_revision_unconfirmed", "report may be recorded; inspect exact readback")
			return
		}
		preventSensitiveResponseCaching(w)
		status := http.StatusCreated
		if replayed {
			status = http.StatusOK
		}
		writeJSONStatus(w, status, map[string]any{"revision": item, "replayed": replayed})
	}
}
