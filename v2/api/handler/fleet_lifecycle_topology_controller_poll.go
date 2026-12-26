package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type topologyPollInput struct {
	Status string `json:"status"`
}

func (v *topologyPollInput) UnmarshalJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return fmt.Errorf("invalid poll")
	}
	key, err := decoder.Token()
	if err != nil || key != "status" {
		return fmt.Errorf("invalid poll")
	}
	if err = decoder.Decode(&v.Status); err != nil || v.Status == "" {
		return fmt.Errorf("invalid poll")
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return fmt.Errorf("invalid poll")
	}
	if _, err = decoder.Token(); err != io.EOF {
		return fmt.Errorf("invalid poll")
	}
	return nil
}

type LifecycleTopologyControllerPollStore interface {
	ReadLifecycleTopologyControllerPoll(context.Context) (etcdstore.LifecycleTopologyControllerPoll, error)
	RecordLifecycleTopologyControllerPoll(context.Context, string, string) (etcdstore.LifecycleTopologyControllerPoll, error)
}

// FleetLifecycleTopologyControllerPoll reports the last sweep result from a controller.
// RecordedAt is authority receipt time, not when the sweep ran. Recency is
// only report age, not an assertion of readiness or liveness.
func FleetLifecycleTopologyControllerPoll(state LifecycleTopologyControllerPollStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_controller_poll", "exact controller poll request required")
			return
		}
		if state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "controller_poll_unavailable", "controller poll authority unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
				return
			}
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_controller_poll", "readback has no request body")
				return
			}
			report, err := state.ReadLifecycleTopologyControllerPoll(r.Context())
			if errors.Is(err, etcdstore.ErrNotFound) {
				preventSensitiveResponseCaching(w)
				writeJSON(w, map[string]any{"report": nil, "recency": "never_recorded", "readiness": "not_checked", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false})
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "controller_poll_unavailable", "controller poll evidence could not be verified")
				return
			}
			age := time.Since(report.RecordedAt)
			recency := "stale"
			if age < 0 {
				recency = "clock_unconfirmed"
			} else if age <= time.Minute {
				recency = "recent"
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, map[string]any{"report": report, "recency": recency, "readiness": "not_checked", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false})
			return
		}
		if !lifecycleTopologyDraftVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "topology_draft_verifier_required", "a dedicated topology draft verifier is required")
			return
		}
		var input topologyPollInput
		if decodeControlJSON(w, r, &input) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_controller_poll", "bounded poll status required")
			return
		}
		principal, _ := AccessPrincipalFromRequest(r)
		report, err := state.RecordLifecycleTopologyControllerPoll(r.Context(), principal.TokenID, input.Status)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_controller_poll", "bounded poll status required")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "controller_poll_conflict", "controller report changed")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "controller_poll_unconfirmed", "controller poll may be recorded; reopen readback")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, report)
	}
}
