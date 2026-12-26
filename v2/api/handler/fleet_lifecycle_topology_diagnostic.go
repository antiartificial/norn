package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type LifecycleTopologyDiagnosticStore interface {
	ReadLifecycleTopologyDraftDiagnostic(context.Context, string, string) (etcdstore.LifecycleTopologyDraftDiagnostic, error)
	RecordLifecycleTopologyDraftDiagnostic(context.Context, string, string, string, string) (etcdstore.LifecycleTopologyDraftDiagnostic, error)
}
type topologyDiagnosticInput struct {
	Code string `json:"code"`
}

func (v *topologyDiagnosticInput) UnmarshalJSON(raw []byte) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return fmt.Errorf("invalid diagnostic")
	}
	key, err := d.Token()
	if err != nil || key != "code" {
		return fmt.Errorf("invalid diagnostic")
	}
	if err = d.Decode(&v.Code); err != nil || v.Code == "" {
		return fmt.Errorf("invalid diagnostic")
	}
	end, err := d.Token()
	if err != nil || end != json.Delim('}') {
		return fmt.Errorf("invalid diagnostic")
	}
	if _, err = d.Token(); err != io.EOF {
		return fmt.Errorf("invalid diagnostic")
	}
	return nil
}
func LifecycleTopologyDraftDiagnostic(state LifecycleTopologyDiagnosticStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := AccessPrincipalFromRequest(r)
		if !ok || (r.Method == http.MethodPost && !lifecycleTopologyDraftVerifier(r)) || (r.Method == http.MethodGet && !p.Allows(ScopeAPIRead) && !lifecycleTopologyDraftVerifier(r)) {
			WriteControlProblem(w, r, http.StatusForbidden, "topology_diagnostic_forbidden", "reader or dedicated verifier required")
			return
		}
		operationID, draftID := chi.URLParam(r, "operationID"), chi.URLParam(r, "draftID")
		op, err := uuid.Parse(operationID)
		if err != nil || op.String() != operationID {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_diagnostic", "canonical operation required")
			return
		}
		id, err := uuid.Parse(draftID)
		if err != nil || id.String() != draftID || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_diagnostic", "canonical draft required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_diagnostic_unavailable", "diagnostic authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_diagnostic", "read has no body")
				return
			}
			value, err := state.ReadLifecycleTopologyDraftDiagnostic(r.Context(), operationID, draftID)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "topology_diagnostic_not_found", "diagnostic not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_diagnostic_unavailable", "diagnostic could not be verified")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, value)
			return
		}
		if r.Method != http.MethodPost {
			WriteControlProblem(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not supported")
			return
		}
		var input topologyDiagnosticInput
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_diagnostic", "bounded diagnostic code required")
			return
		}
		value, err := state.RecordLifecycleTopologyDraftDiagnostic(r.Context(), operationID, draftID, p.TokenID, input.Code)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_topology_diagnostic", "unsupported diagnostic code")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "topology_diagnostic_conflict", "request or report changed; reopen draft")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "topology_diagnostic_unconfirmed", "diagnostic may be recorded; reopen evidence")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, value)
	}
}
