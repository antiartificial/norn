package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/etcdstore"
)

type containedBotRequester interface {
	RecordBotRequest(context.Context, string, string, etcdstore.ContainedBotReceipt) error
}

func containedBotOperator(r *http.Request) (AccessPrincipal, bool) {
	p, ok := AccessPrincipalFromRequest(r)
	if !ok || p.Source != AccessPrincipalSourceManagedToken || p.Legacy || p.CI != nil || p.DeviceID != "" ||
		p.Subject != "fleet-contained-review-operator:qualification" || p.TokenID == "" ||
		len(p.Scopes) != 2 || !containsScope(p.Scopes, ScopeAPIRead) || !containsScope(p.Scopes, ScopePlatformOperate) ||
		p.ExpiresAt.IsZero() || !time.Now().Before(p.ExpiresAt) {
		return AccessPrincipal{}, false
	}
	return p, true
}

// FleetContainedBotRequest records a bot observation without authorizing an
// apply or releasing a fence. The outer token runtime verifies the original
// managed-token JTI before installing the principal used here.
func FleetContainedBotRequest(s containedBotRequester) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		preventSensitiveResponseCaching(w)
		p, ok := containedBotOperator(r)
		if !ok {
			WriteControlProblem(w, r, http.StatusForbidden, "contained_bot_operator_required", "installed contained review operator required")
			return
		}

		id := chi.URLParam(r, "operationID")
		if r.Method != http.MethodPost || !canonicalReviewOperation(id) || r.URL.RawQuery != "" || r.URL.ForceQuery {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_contained_bot_request", "exact POST operation and receipt required")
			return
		}
		fields, err := decodeLifecycleEvidenceFields(w, r, map[string]bool{
			"operationId": false, "targetId": false, "challengeSha256": false, "requestRunId": false,
			"observedUnixMicros": false, "signature": false,
		})
		var receipt etcdstore.ContainedBotReceipt
		if err == nil {
			raw, marshalErr := json.Marshal(fields)
			if marshalErr != nil || json.Unmarshal(raw, &receipt) != nil || receipt.OperationID != id {
				err = errors.New("invalid receipt")
			}
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_contained_bot_request", "exact bot receipt required")
			return
		}
		if s == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "contained_bot_unavailable", "bot request authority unavailable")
			return
		}

		err = s.RecordBotRequest(r.Context(), id, p.TokenID, receipt)
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "contained_bot_conflict", "request or receipt differs, inspect the operation")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "contained_bot_unconfirmed", "request may be recorded, inspect readback before proceeding")
			return
		}
		writeJSONStatus(w, http.StatusCreated, map[string]any{
			"schemaVersion":   "norn.contained-bot-request-result/v1",
			"recorded":        true,
			"authorizesApply": false,
			"releasesFence":   false,
		})
	}
}
