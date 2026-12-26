package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type LifecycleWorkloadObservationStore interface {
	RecordLifecycleWorkloadObservation(context.Context, string, etcdstore.LifecycleWorkloadEvidence) (etcdstore.LifecycleWorkloadObservation, error)
	ReadLifecycleWorkloadObservation(context.Context, string) (etcdstore.LifecycleWorkloadObservation, error)
}

var (
	lifecycleWorkloadTargetPattern = regexp.MustCompile(`^tgt_[0-9a-f]{64}$`)
	lifecycleWorkloadSHA256Pattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	lifecycleWorkloadUTC           = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$`)
)

func lifecycleWorkloadVerifier(r *http.Request) bool {
	p, ok := AccessPrincipalFromRequest(r)
	return ok && p.Source == AccessPrincipalSourceManagedToken && !p.Legacy && p.CI == nil && p.DeviceID == "" &&
		p.Subject == "fleet-lifecycle-workload-verifier:work-staging" && p.TokenID != "" && len(p.Scopes) == 1 &&
		p.Scopes[0] == ScopeFleetLifecycleWorkloadVerify && !p.ExpiresAt.IsZero() && time.Now().Before(p.ExpiresAt)
}

func decodeLifecycleWorkloadEvidence(w http.ResponseWriter, r *http.Request) (etcdstore.LifecycleWorkloadEvidence, error) {
	var evidence etcdstore.LifecycleWorkloadEvidence
	required := map[string]bool{
		"operationId": false, "targetId": false, "planDigest": false, "postStateSha256": false,
		"terminalEvidenceSha256": false, "contractSha256": false, "observationSha256": false,
		"nonceSha256": false, "responseSha256": false, "observedAt": false,
	}
	values, err := decodeLifecycleEvidenceFields(w, r, required)
	if err != nil {
		return evidence, err
	}
	stringsByName := map[string]*string{
		"operationId": &evidence.OperationID, "targetId": &evidence.TargetID, "planDigest": &evidence.PlanDigest,
		"postStateSha256": &evidence.PostStateSHA256, "terminalEvidenceSha256": &evidence.TerminalEvidenceSHA256,
		"contractSha256": &evidence.ContractSHA256, "observationSha256": &evidence.ObservationSHA256,
		"nonceSha256": &evidence.NonceSHA256, "responseSha256": &evidence.ResponseSHA256,
	}
	for name, target := range stringsByName {
		if err := json.Unmarshal(values[name], target); err != nil {
			return evidence, fmt.Errorf("member %q must be a string", name)
		}
	}
	var observedAt string
	if err := json.Unmarshal(values["observedAt"], &observedAt); err != nil || !lifecycleWorkloadUTC.MatchString(observedAt) {
		return evidence, fmt.Errorf("observedAt must be an ISO8601 UTC timestamp")
	}
	evidence.ObservedAt, err = time.Parse(time.RFC3339Nano, observedAt)
	if err != nil {
		return evidence, fmt.Errorf("observedAt must be an ISO8601 UTC timestamp")
	}
	return evidence, nil
}

func validLifecycleWorkloadEvidence(e etcdstore.LifecycleWorkloadEvidence, operationID, targetID, contractSHA256 string, now time.Time) bool {
	if e.OperationID != operationID || e.TargetID != targetID || e.ContractSHA256 != contractSHA256 ||
		!lifecycleWorkloadTargetPattern.MatchString(e.TargetID) || e.ObservedAt.IsZero() || e.ObservedAt.After(now) || e.ObservedAt.Before(now.Add(-2*time.Minute)) {
		return false
	}
	for _, value := range []string{e.PlanDigest, e.PostStateSHA256, e.TerminalEvidenceSHA256, e.ContractSHA256, e.ObservationSHA256, e.NonceSHA256, e.ResponseSHA256} {
		if !lifecycleWorkloadSHA256Pattern.MatchString(value) {
			return false
		}
	}
	return true
}

func FleetLifecycleWorkloadObservation(state LifecycleWorkloadObservationStore, targetID, contractSHA256 string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !lifecycleWorkloadVerifier(r) {
			WriteControlProblem(w, r, http.StatusForbidden, "lifecycle_workload_verifier_required", "the dedicated lifecycle workload verifier is required")
			return
		}
		id := chi.URLParam(r, "operationID")
		parsed, err := uuid.Parse(id)
		if err != nil || parsed.String() != id || len(r.URL.Query()) != 0 {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_workload_observation", "exact canonical operation required")
			return
		}
		if !lifecycleWorkloadTargetPattern.MatchString(targetID) || !lifecycleWorkloadSHA256Pattern.MatchString(contractSHA256) || state == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_workload_observation_unavailable", "workload observation authority is unavailable")
			return
		}
		if r.Method == http.MethodGet {
			if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
				WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_workload_observation", "readback has no body")
				return
			}
			result, err := state.ReadLifecycleWorkloadObservation(r.Context(), id)
			if errors.Is(err, etcdstore.ErrNotFound) {
				WriteControlProblem(w, r, http.StatusNotFound, "lifecycle_workload_observation_not_found", "workload observation not found")
				return
			}
			if err != nil {
				WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_workload_observation_unavailable", "workload observation could not be verified")
				return
			}
			if result.TargetID != targetID || result.ContractSHA256 != contractSHA256 {
				WriteControlProblem(w, r, http.StatusConflict, "lifecycle_workload_observation_conflict", "workload observation differs from the pinned scope")
				return
			}
			preventSensitiveResponseCaching(w)
			writeJSON(w, result)
			return
		}
		evidence, err := decodeLifecycleWorkloadEvidence(w, r)
		if err != nil || !validLifecycleWorkloadEvidence(evidence, id, targetID, contractSHA256, time.Now().UTC()) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_workload_observation", "exact fresh pinned workload evidence required")
			return
		}
		result, err := state.RecordLifecycleWorkloadObservation(r.Context(), id, evidence)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_lifecycle_workload_observation", "invalid, stale or future workload evidence")
			return
		}
		if errors.Is(err, etcdstore.ErrNotFound) || errors.Is(err, etcdstore.ErrLifecycleIntentConflict) || errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "lifecycle_workload_observation_conflict", "terminal scope, replay nonce or workload evidence differs")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "lifecycle_workload_observation_unconfirmed", "observation may be recorded; inspect readback without retrying")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSONStatus(w, http.StatusCreated, result)
	}
}
