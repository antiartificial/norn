package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"
)

const stagingTopologyTarget = "tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801"
const topologyDraftPath = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-drafts/{draftID}"

type FleetTopologyChange struct {
	Pool    string  `json:"pool"`
	Size    *string `json:"size,omitempty"`
	Min     *int    `json:"min,omitempty"`
	Desired *int    `json:"desired,omitempty"`
	Max     *int    `json:"max,omitempty"`
}
type FleetTopologyFieldChange struct {
	Field  string          `json:"field"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}
type FleetTopologyDraft struct {
	SchemaVersion     string                     `json:"schemaVersion"`
	OperationID       string                     `json:"operationId"`
	DraftID           string                     `json:"draftId"`
	TargetID          string                     `json:"targetId"`
	SourceCommit      string                     `json:"sourceCommit"`
	Repository        string                     `json:"repository"`
	SourcePath        string                     `json:"sourcePath"`
	SourceDigest      string                     `json:"sourceDigest"`
	ResultDigest      string                     `json:"resultDigest"`
	Source            []byte                     `json:"source"`
	Document          []byte                     `json:"document"`
	Change            FleetTopologyChange        `json:"change"`
	Changes           []FleetTopologyFieldChange `json:"changes"`
	ReportedBy        string                     `json:"reportedBy"`
	RecordedAt        string                     `json:"recordedAt"`
	RequiresNewCommit *bool                      `json:"requiresNewCommit"`
	AuthorizesPlan    *bool                      `json:"authorizesPlan"`
	AuthorizesApply   *bool                      `json:"authorizesApply"`
	ReleasesFence     *bool                      `json:"releasesFence"`
}

var topologyPool = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,127}$`)

// rejectDuplicateJSON checks all objects, including those nested in the report.
func rejectDuplicateJSON(raw []byte) error {
	return rejectDuplicateJSONWithNull(raw, false)
}

func rejectDuplicateJSONWithNull(raw []byte, allowNull bool) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var value func(int) error
	value = func(depth int) error {
		if depth > 32 {
			return fmt.Errorf("JSON nesting too deep")
		}
		token, err := dec.Token()
		if err != nil {
			return err
		}
		if token == nil {
			if allowNull {
				return nil
			}
			return fmt.Errorf("null JSON field")
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok || seen[name] {
					return fmt.Errorf("duplicate JSON field")
				}
				seen[name] = true
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim('}') {
				return fmt.Errorf("invalid JSON object")
			}
		case '[':
			for dec.More() {
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil || end != json.Delim(']') {
				return fmt.Errorf("invalid JSON array")
			}
		default:
			return fmt.Errorf("invalid JSON value")
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON")
	}
	return nil
}

func (c *Client) FleetTopologyDraft(operationID, draftID string) (*FleetTopologyDraft, error) {
	if !validLifecycleAttemptID(operationID) || !validLifecycleAttemptID(draftID) {
		return nil, fmt.Errorf("canonical operation and draft UUIDs required")
	}
	var capabilities struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := c.get("/api/v1/capabilities", &capabilities); err != nil {
		return nil, fmt.Errorf("topology draft capability unavailable: %w", err)
	}
	enabled := false
	for _, feature := range capabilities.Features {
		if feature == "fleet-lifecycle-topology-draft-v1" {
			enabled = true
		}
	}
	if !enabled || capabilities.Endpoints["fleetLifecycleTopologyDraft"] != topologyDraftPath {
		return nil, fmt.Errorf("authority does not advertise the expected topology draft route")
	}
	op, err := c.FleetLifecycleOperation(operationID)
	if err != nil {
		return nil, fmt.Errorf("operation unavailable: %w", err)
	}
	if op.Action != "change" || op.TargetID != stagingTopologyTarget || !markerSourcePattern.MatchString(op.SourceCommit) {
		return nil, fmt.Errorf("work-staging change operation required")
	}
	path := "/api/v1/fleet/lifecycle/operations/" + url.PathEscape(operationID) + "/topology-drafts/" + url.PathEscape(draftID)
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
		return nil, fmt.Errorf("draft read unavailable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("draft read returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024+1))
	if err != nil || len(raw) == 0 || len(raw) > 512*1024 {
		return nil, fmt.Errorf("draft response unavailable or too large")
	}
	if err = rejectDuplicateJSON(raw); err != nil {
		return nil, fmt.Errorf("invalid draft response: %w", err)
	}
	var result FleetTopologyDraft
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("invalid draft response")
	}
	if err = validateTopologyDraft(&result, op, draftID); err != nil {
		return nil, err
	}
	return &result, nil
}

func validateTopologyDraft(d *FleetTopologyDraft, op *FleetLifecycleOperation, id string) error {
	fail := func() error { return fmt.Errorf("invalid or unconfirmed topology draft evidence") }
	if d == nil || op == nil || d.SchemaVersion != "norn.fleet-lifecycle-topology-draft/v1" || d.OperationID != op.ID || d.DraftID != id || d.TargetID != op.TargetID || d.TargetID != stagingTopologyTarget || d.SourceCommit != op.SourceCommit || d.Repository != "antiartificial/norn-fleet" || d.SourcePath != "environments/staging/nyc3/cluster.yaml" || len(d.Source) == 0 || len(d.Source) > 131072 || len(d.Document) == 0 || len(d.Document) > 131072 || d.ReportedBy == "" || d.RequiresNewCommit == nil || !*d.RequiresNewCommit || d.AuthorizesPlan == nil || *d.AuthorizesPlan || d.AuthorizesApply == nil || *d.AuthorizesApply || d.ReleasesFence == nil || *d.ReleasesFence || !topologyPool.MatchString(d.Change.Pool) || len(d.Changes) == 0 || len(d.Changes) > 4 {
		return fail()
	}
	if _, err := time.Parse(time.RFC3339Nano, d.RecordedAt); err != nil {
		return fail()
	}
	if d.SourceDigest != fmt.Sprintf("sha256:%x", sha256.Sum256(d.Source)) || d.ResultDigest != fmt.Sprintf("sha256:%x", sha256.Sum256(d.Document)) || d.SourceDigest == d.ResultDigest {
		return fail()
	}
	fields := map[string]any{"size": d.Change.Size, "min": d.Change.Min, "desired": d.Change.Desired, "max": d.Change.Max}
	seen := map[string]bool{}
	for _, item := range d.Changes {
		if seen[item.Field] {
			return fail()
		}
		seen[item.Field] = true
		switch item.Field {
		case "size":
			var before, after string
			if d.Change.Size == nil || json.Unmarshal(item.Before, &before) != nil || json.Unmarshal(item.After, &after) != nil || before == after || after != *d.Change.Size || before == "" || after == "" {
				return fail()
			}
		case "min", "desired", "max":
			var ptr *int
			switch item.Field {
			case "min":
				ptr = d.Change.Min
			case "desired":
				ptr = d.Change.Desired
			case "max":
				ptr = d.Change.Max
			}
			var before, after int
			if ptr == nil || json.Unmarshal(item.Before, &before) != nil || json.Unmarshal(item.After, &after) != nil || before < 0 || after < 0 || before == after || after != *ptr {
				return fail()
			}
		default:
			return fail()
		}
	}
	for _, v := range fields {
		switch p := v.(type) {
		case *string:
			if p != nil && *p == "" {
				return fail()
			}
		case *int:
			if p != nil && *p < 0 {
				return fail()
			}
		}
	}
	return nil
}
