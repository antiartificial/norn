package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchpolicy"
	"norn/v2/api/internal/launchpreflight"
	"norn/v2/api/internal/launchreview"
)

var (
	errDeploymentNotFound = errors.New("launch deployment grant not found")
	errDeploymentConflict = errors.New("launch deployment conflict")

	deploymentDigestPattern    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	deploymentRevisionPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	deploymentReasonPattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	deploymentOperationPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
)

type deploymentEvent struct {
	OperationID string `json:"operationId"`
	Stage       string `json:"stage"`
	ObservedAt  string `json:"observedAt"`
	Reason      string `json:"reason"`
}

type deploymentResult struct {
	ReviewID       string                 `json:"reviewId"`
	Digest         string                 `json:"digest"`
	Revision       string                 `json:"revision"`
	Artifact       string                 `json:"artifact"`
	Target         string                 `json:"target"`
	Status         string                 `json:"status"`
	OperationID    string                 `json:"operationId"`
	ActiveRevision string                 `json:"activeRevision"`
	ObservedAt     string                 `json:"observedAt"`
	Reason         string                 `json:"reason"`
	CanDeploy      bool                   `json:"canDeploy"`
	CanRecover     bool                   `json:"canRecover"`
	Timeline       []deploymentEvent      `json:"timeline,omitempty"`
	Diagnostics    *deploymentDiagnostics `json:"diagnostics,omitempty"`
}

type deploymentDiagnostics struct {
	Health    string `json:"health"`
	CheckedAt string `json:"checkedAt"`
	Repair    string `json:"repair"`
	Alert     string `json:"alert"`
}

type deploymentRequest struct {
	Action   string `json:"action"`
	Digest   string `json:"digest"`
	Revision string `json:"revision"`
	Artifact string `json:"artifact"`
	Target   string `json:"target"`
}

func (a launchAPI) deploymentHandler(execute func(context.Context, string, launchreview.Review, launchapproval.Receipt, string, string, string) (deploymentResult, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")

		actor, _, err := a.actor(r)
		if err != nil {
			http.Error(w, "operator required", http.StatusForbidden)
			return
		}
		id := chi.URLParam(r, "id")
		if !launchID.MatchString(id) {
			http.NotFound(w, r)
			return
		}

		receipt, err := launchapproval.Load(a.approvals, id)
		if errors.Is(err, launchapproval.ErrNotFound) || err == nil && receipt.Requester != actor {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "deployment state unavailable", http.StatusServiceUnavailable)
			return
		}
		if receipt.Status != "rehearsed" || receipt.ReviewID != id || receipt.Digest == "" || receipt.OperationID == "" {
			http.Error(w, "deployment is not bound to a completed rehearsal", http.StatusConflict)
			return
		}

		stored, request, err := launchreview.Load(a.reviews, actor, id)
		if err != nil || stored.ID != receipt.ReviewID || stored.Digest != receipt.Digest {
			http.Error(w, "deployment review binding is invalid", http.StatusConflict)
			return
		}
		preflight, err := launchpreflight.Load(a.operations, receipt.OperationID)
		if err != nil || !reflect.DeepEqual(preflight, stored) {
			http.Error(w, "deployment rehearsal binding is invalid", http.StatusConflict)
			return
		}
		if stored.Scenario.Plan.Intent.Environment != "local" || !deploymentRevisionPattern.MatchString(stored.Scenario.Plan.Intent.Revision) || !deploymentDigestPattern.MatchString(stored.Digest) {
			http.Error(w, "deployment review binding is invalid", http.StatusConflict)
			return
		}
		if execute == nil {
			http.Error(w, "local executor unavailable", http.StatusServiceUnavailable)
			return
		}

		action, key, artifact := "status", "", ""
		if r.Method == http.MethodPost {
			mediaType, _, parseErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
			key = r.Header.Get("Idempotency-Key")
			if parseErr != nil || mediaType != "application/json" || !validDeploymentKey(key) {
				http.Error(w, "JSON and Idempotency-Key required", http.StatusBadRequest)
				return
			}
			var input deploymentRequest
			decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&input) != nil || requireDeploymentJSONEOF(decoder) != nil {
				http.Error(w, "invalid deployment request", http.StatusBadRequest)
				return
			}
			if (input.Action != "deploy" && input.Action != "recover") || input.Digest != stored.Digest || input.Revision != stored.Scenario.Plan.Intent.Revision || !deploymentDigestPattern.MatchString(input.Artifact) || input.Target != "local-guest" {
				http.Error(w, "deployment request does not match the reviewed grant", http.StatusConflict)
				return
			}
			action, artifact = input.Action, input.Artifact
			if action == "deploy" {
				if err := launchpolicy.Recheck(r.Context(), stored, request, a.cfg.Plan); err != nil {
					http.Error(w, "deployment review evidence is stale", http.StatusConflict)
					return
				}
			}
		} else if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet+", "+http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		result, err := execute(r.Context(), actor, stored, receipt, action, key, artifact)
		if err != nil {
			switch {
			case errors.Is(err, errDeploymentNotFound):
				http.NotFound(w, r)
			case errors.Is(err, errDeploymentConflict):
				http.Error(w, "deployment conflict", http.StatusConflict)
			default:
				http.Error(w, "local executor unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		if err := validateDeploymentResult(result, stored, artifact); err != nil {
			http.Error(w, "local executor returned invalid state", http.StatusServiceUnavailable)
			return
		}
		// Evidence can expire while a review stays open. Only recheck an
		// otherwise eligible deploy. Reads and recovery must remain available.
		if action == "status" && result.CanDeploy && !result.CanRecover {
			if err := launchpolicy.Recheck(r.Context(), stored, request, a.cfg.Plan); err != nil {
				result.CanDeploy = false
				result.Status = "blocked"
				result.Reason = "review_recheck_required"
				if result.Diagnostics != nil {
					diagnostics := *result.Diagnostics
					diagnostics.Alert = "blocked"
					result.Diagnostics = &diagnostics
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(result)
	}
}

func validDeploymentKey(key string) bool {
	if key == "" || len(key) > 200 || strings.TrimSpace(key) != key {
		return false
	}
	for _, char := range key {
		if char < 0x20 || char == 0x7f {
			return false
		}
	}
	return true
}

func requireDeploymentJSONEOF(decoder *json.Decoder) error {
	var extra any
	err := decoder.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return errors.New("multiple JSON values")
	}
	return err
}

func validateDeploymentResult(result deploymentResult, review launchreview.Review, requestedArtifact string) error {
	if result.ReviewID != review.ID || result.Digest != review.Digest || result.Revision != review.Scenario.Plan.Intent.Revision || result.Target != "local-guest" || !deploymentDigestPattern.MatchString(result.Artifact) {
		return errors.New("invalid deployment binding")
	}
	if requestedArtifact != "" && result.Artifact != requestedArtifact {
		return errors.New("artifact binding changed")
	}
	switch result.Status {
	case "ready", "running", "verified", "rolled-back", "blocked", "attention", "interrupted":
	default:
		return errors.New("invalid deployment status")
	}
	if result.OperationID == "" || len(result.OperationID) > 4096 || strings.TrimSpace(result.OperationID) != result.OperationID || containsDeploymentControl(result.OperationID) {
		return errors.New("invalid deployment operation ID")
	}
	if result.ActiveRevision != "" && !deploymentRevisionPattern.MatchString(result.ActiveRevision) {
		return errors.New("invalid active revision")
	}
	if result.ObservedAt != "" {
		observed, err := time.Parse(time.RFC3339, result.ObservedAt)
		if err != nil || !strings.HasSuffix(result.ObservedAt, "Z") {
			return errors.New("invalid observation time")
		}
		_, offset := observed.Zone()
		if offset != 0 {
			return errors.New("observation time is not UTC")
		}
	}
	if result.Reason != "" && !deploymentReasonPattern.MatchString(result.Reason) {
		return errors.New("invalid deployment reason")
	}
	if err := validateDeploymentTimeline(result.Timeline); err != nil {
		return err
	}
	if err := validateDeploymentDiagnostics(result.Diagnostics); err != nil {
		return err
	}
	return nil
}

func validateDeploymentDiagnostics(diagnostics *deploymentDiagnostics) error {
	if diagnostics == nil {
		return nil
	}
	switch diagnostics.Health {
	case "healthy", "unhealthy", "unknown", "idle":
	default:
		return errors.New("invalid deployment diagnostics health")
	}
	checkedAt, err := time.Parse(time.RFC3339, diagnostics.CheckedAt)
	if err != nil || !strings.HasSuffix(diagnostics.CheckedAt, "Z") {
		return errors.New("invalid deployment diagnostics check time")
	}
	_, offset := checkedAt.Zone()
	if offset != 0 {
		return errors.New("deployment diagnostics check time is not UTC")
	}
	switch diagnostics.Repair {
	case "manual", "enabled", "paused", "unknown":
	default:
		return errors.New("invalid deployment diagnostics repair")
	}
	switch diagnostics.Alert {
	case "none", "verified", "rollback", "attention", "blocked", "unhealthy", "repair-paused", "unavailable":
	default:
		return errors.New("invalid deployment diagnostics alert")
	}
	return nil
}

func validateDeploymentTimeline(timeline []deploymentEvent) error {
	if len(timeline) > 32 {
		return errors.New("deployment timeline is too long")
	}
	var previous time.Time
	for index, event := range timeline {
		if !deploymentOperationPattern.MatchString(event.OperationID) {
			return errors.New("invalid deployment timeline operation ID")
		}
		switch event.Stage {
		case "starting", "verifying", "promoting", "verified", "rolled-back", "blocked", "attention", "interrupted":
		default:
			return errors.New("invalid deployment timeline stage")
		}
		observed, err := time.Parse(time.RFC3339, event.ObservedAt)
		if err != nil || !strings.HasSuffix(event.ObservedAt, "Z") {
			return errors.New("invalid deployment timeline observation time")
		}
		_, offset := observed.Zone()
		if offset != 0 {
			return errors.New("deployment timeline observation time is not UTC")
		}
		if index > 0 && observed.After(previous) {
			return errors.New("deployment timeline is not newest first")
		}
		if event.Reason != "" && !deploymentReasonPattern.MatchString(event.Reason) {
			return errors.New("invalid deployment timeline reason")
		}
		previous = observed
	}
	return nil
}

func containsDeploymentControl(value string) bool {
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return true
		}
	}
	return false
}
