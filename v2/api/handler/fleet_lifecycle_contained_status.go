package handler

import (
	"context"
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/etcdstore"
)

type containedBotReader interface {
	ReadBotRequest(context.Context, string, string) (etcdstore.ContainedBotReceipt, error)
}

func FleetContainedBotStatus(s containedBotReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		preventSensitiveResponseCaching(w)
		p, ok := containedBotOperator(r)
		if !ok {
			WriteControlProblem(w, r, http.StatusForbidden, "contained_operator_required", "installed operator required")
			return
		}
		id := chi.URLParam(r, "operationID")
		if r.Method != http.MethodGet || r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.URL.RawQuery != "" || r.URL.ForceQuery || !canonicalReviewOperation(id) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_contained_request", "exact operation required")
			return
		}
		if s == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "contained_request_unavailable", "request authority unavailable")
			return
		}
		result, err := s.ReadBotRequest(r.Context(), id, p.TokenID)
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "contained_request_missing", "no confirmed bot request")
			return
		}
		if err != nil || result.OperationID != id {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "contained_request_unconfirmed", "could not verify recorded request")
			return
		}
		writeJSON(w, result)
	}
}
