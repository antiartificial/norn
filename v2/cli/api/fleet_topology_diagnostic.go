package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

const topologyDiagnosticPath = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests/{draftID}/diagnostic"

type FleetTopologyDiagnostic struct {
	SchemaVersion   string `json:"schemaVersion"`
	OperationID     string `json:"operationId"`
	DraftID         string `json:"draftId"`
	TargetID        string `json:"targetId"`
	Code            string `json:"code"`
	ReportedBy      string `json:"reportedBy"`
	RecordedAt      string `json:"recordedAt"`
	AuthorizesPlan  *bool  `json:"authorizesPlan"`
	AuthorizesApply *bool  `json:"authorizesApply"`
	ReleasesFence   *bool  `json:"releasesFence"`
}

// FleetTopologyDraftDiagnostic reads historical evidence, including when no draft report exists.
func (c *Client) FleetTopologyDraftDiagnostic(operationID, draftID string) (*FleetTopologyDiagnostic, error) {
	if !validLifecycleAttemptID(operationID) || !validLifecycleAttemptID(draftID) {
		return nil, fmt.Errorf("canonical operation and draft UUIDs required")
	}
	var caps struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := c.get("/api/v1/capabilities", &caps); err != nil {
		return nil, fmt.Errorf("diagnostic capability unavailable: %w", err)
	}
	enabled := false
	for _, feature := range caps.Features {
		if feature == "fleet-lifecycle-topology-draft-diagnostic-v1" {
			enabled = true
		}
	}
	if !enabled || caps.Endpoints["fleetLifecycleTopologyDraftDiagnostic"] != topologyDiagnosticPath {
		return nil, fmt.Errorf("authority does not advertise the expected diagnostic route")
	}
	op, err := c.FleetLifecycleOperation(operationID)
	if err != nil {
		return nil, fmt.Errorf("operation unavailable: %w", err)
	}
	if op.Action != "change" || op.TargetID != stagingTopologyTarget || !markerSourcePattern.MatchString(op.SourceCommit) {
		return nil, fmt.Errorf("work-staging change operation required")
	}
	path := "/api/v1/fleet/lifecycle/operations/" + url.PathEscape(operationID) + "/topology-draft-requests/" + url.PathEscape(draftID) + "/diagnostic"
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	c.authorize(req)
	req.Header.Set("Cache-Control", "no-store")
	transport := *c.HTTPClient
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := transport.Do(req)
	if err != nil {
		return nil, fmt.Errorf("diagnostic read unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("diagnostic read returned HTTP %d; draft availability remains unconfirmed", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	if err != nil || len(raw) == 0 || len(raw) > 8192 || rejectDuplicateJSON(raw) != nil {
		return nil, fmt.Errorf("invalid diagnostic response")
	}
	var v FleetTopologyDiagnostic
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("invalid diagnostic response")
	}
	if v.SchemaVersion != "norn.fleet-lifecycle-topology-draft-diagnostic/v1" || v.OperationID != operationID || v.DraftID != draftID || v.TargetID != op.TargetID || (v.Code != "draft_unconfirmed" && v.Code != "publication_unconfirmed") || v.ReportedBy == "" || v.AuthorizesPlan == nil || *v.AuthorizesPlan || v.AuthorizesApply == nil || *v.AuthorizesApply || v.ReleasesFence == nil || *v.ReleasesFence {
		return nil, fmt.Errorf("invalid or unconfirmed diagnostic evidence")
	}
	if _, err := time.Parse(time.RFC3339Nano, v.RecordedAt); err != nil {
		return nil, fmt.Errorf("invalid diagnostic timestamp")
	}
	return &v, nil
}
