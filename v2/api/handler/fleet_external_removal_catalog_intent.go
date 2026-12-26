package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type ExternalRemovalCatalogIntentStore interface {
	RecordExternalRemovalCatalogIntent(context.Context, string, string, etcdstore.ExternalRemovalCatalogIntent) (etcdstore.ExternalRemovalCatalogIntentRecord, error)
	ReadExternalRemovalCatalogIntent(context.Context, string) (etcdstore.ExternalRemovalCatalogIntentRecord, error)
}

// The record is a historical inspector report, not an install authorization.
func ExternalRemovalCatalogIntent(state ExternalRemovalCatalogIntentStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !externalRemovalInspector(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "external_removal_inspector_required", "a dedicated external-removal inspector credential is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_catalog_intent", "a canonical operation ID is required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "catalog_intent_unavailable", "catalog intent authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_catalog_intent", "readback has no request body")
				return
			}
			record, err := state.ReadExternalRemovalCatalogIntent(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "catalog_intent_not_found", "catalog intent not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "catalog_intent_unavailable", "catalog intent could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, record)
			return
		}
		var input etcdstore.ExternalRemovalCatalogIntentRequest
		if err := decodeControlJSONLimit(w, r, &input, 16384); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_catalog_intent", "exact catalog intent is required")
			return
		}
		binding, _ := json.Marshal(map[string]string{"operationId": id})
		sum := sha256.Sum256(binding)
		if input.BindingSHA256 != hex.EncodeToString(sum[:]) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_catalog_intent", "operation binding differs")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		record, err := state.RecordExternalRemovalCatalogIntent(r.Context(), id, principal.TokenID, input.Intent)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_catalog_intent", "catalog intent is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "catalog_intent_conflict", "catalog intent already exists")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "catalog_intent_unconfirmed", "catalog intent may be recorded; inspect readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, record)
	}
}
