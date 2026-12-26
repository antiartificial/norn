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

const draftRevisionPath = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-drafts/{draftID}/successors/{successorID}/revision-report"

type FleetDraftRevision struct {
	SchemaVersion   string `json:"schemaVersion"`
	PredecessorID   string `json:"predecessorId"`
	DraftID         string `json:"draftId"`
	SuccessorID     string `json:"successorId"`
	TargetID        string `json:"targetId"`
	SourceCommit    string `json:"sourceCommit"`
	SourcePath      string `json:"sourcePath"`
	DocumentDigest  string `json:"documentDigest"`
	ReportedBy      string `json:"reportedBy"`
	RecordedAt      string `json:"recordedAt"`
	AuthorizesPlan  *bool  `json:"authorizesPlan"`
	AuthorizesApply *bool  `json:"authorizesApply"`
	ReleasesFence   *bool  `json:"releasesFence"`
}

func (c *Client) FleetDraftRevision(predecessor, draftID, successor string) (*FleetDraftRevision, error) {
	if !validLifecycleAttemptID(predecessor) || !validLifecycleAttemptID(draftID) || !validLifecycleAttemptID(successor) || predecessor == successor {
		return nil, fmt.Errorf("distinct canonical operation and draft UUIDs required")
	}
	var caps struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := c.get("/api/v1/capabilities", &caps); err != nil {
		return nil, fmt.Errorf("draft revision capability unavailable: %w", err)
	}
	found := false
	for _, feature := range caps.Features {
		if feature == "fleet-lifecycle-draft-revision-v1" {
			found = true
		}
	}
	if !found || caps.Endpoints["fleetLifecycleDraftRevision"] != draftRevisionPath {
		return nil, fmt.Errorf("authority does not advertise the expected draft revision route")
	}
	draft, err := c.FleetTopologyDraft(predecessor, draftID)
	if err != nil {
		return nil, err
	}
	op, err := c.FleetLifecycleOperation(successor)
	if err != nil {
		return nil, fmt.Errorf("successor operation unavailable: %w", err)
	}
	path := "/api/v1/fleet/lifecycle/operations/" + url.PathEscape(predecessor) + "/topology-drafts/" + url.PathEscape(draftID) + "/successors/" + url.PathEscape(successor) + "/revision-report"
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
		return nil, fmt.Errorf("revision read unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("revision read returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 65537))
	if err != nil || len(raw) == 0 || len(raw) > 65536 {
		return nil, fmt.Errorf("revision response unavailable or too large")
	}
	if err = rejectDuplicateJSON(raw); err != nil {
		return nil, fmt.Errorf("invalid revision response: %w", err)
	}
	var result FleetDraftRevision
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("invalid revision response")
	}
	if result.SchemaVersion != "norn.fleet-lifecycle-draft-revision/v1" || result.PredecessorID != predecessor || result.DraftID != draftID || result.SuccessorID != successor || result.TargetID != draft.TargetID || result.SourcePath != "environments/staging/nyc3/cluster.yaml" || result.DocumentDigest != draft.ResultDigest || !markerSourcePattern.MatchString(result.SourceCommit) || result.SourceCommit == draft.SourceCommit || result.ReportedBy == "" || result.AuthorizesPlan == nil || *result.AuthorizesPlan || result.AuthorizesApply == nil || *result.AuthorizesApply || result.ReleasesFence == nil || *result.ReleasesFence || op.ID != successor || op.TargetID != draft.TargetID || op.Action != "change" || op.SourceCommit != result.SourceCommit {
		return nil, fmt.Errorf("invalid or unconfirmed draft revision evidence")
	}
	if _, err = time.Parse(time.RFC3339Nano, result.RecordedAt); err != nil {
		return nil, fmt.Errorf("invalid draft revision timestamp")
	}
	return &result, nil
}
