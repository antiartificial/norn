package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"
)

const topologyRequestPath = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests/{draftID}"

type FleetTopologyRequest struct {
	SchemaVersion   string              `json:"schemaVersion"`
	OperationID     string              `json:"operationId"`
	DraftID         string              `json:"draftId"`
	TargetID        string              `json:"targetId"`
	SourceCommit    string              `json:"sourceCommit"`
	Change          FleetTopologyChange `json:"change"`
	RequestedBy     string              `json:"requestedBy"`
	RequestedAt     string              `json:"requestedAt"`
	AuthorizesPlan  *bool               `json:"authorizesPlan"`
	AuthorizesApply *bool               `json:"authorizesApply"`
	ReleasesFence   *bool               `json:"releasesFence"`
}

func ValidFleetTopologyChange(v FleetTopologyChange) bool {
	if !topologyPool.MatchString(v.Pool) || (v.Size == nil && v.Min == nil && v.Desired == nil && v.Max == nil) {
		return false
	}
	if v.Size != nil && (len(*v.Size) == 0 || len(*v.Size) > 128) {
		return false
	}
	for _, n := range []*int{v.Min, v.Desired, v.Max} {
		if n != nil && *n < 0 {
			return false
		}
	}
	return true
}
func (c *Client) topologyRequestPreflight(operationID, draftID string) (*FleetLifecycleOperation, string, error) {
	if !validLifecycleAttemptID(operationID) || !validLifecycleAttemptID(draftID) {
		return nil, "", fmt.Errorf("canonical operation and draft UUIDs required")
	}
	var caps struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := c.get("/api/v1/capabilities", &caps); err != nil {
		return nil, "", fmt.Errorf("request capability unavailable: %w", err)
	}
	enabled := false
	for _, f := range caps.Features {
		if f == "fleet-lifecycle-topology-draft-request-v1" {
			enabled = true
		}
	}
	if !enabled || caps.Endpoints["fleetLifecycleTopologyDraftRequest"] != topologyRequestPath {
		return nil, "", fmt.Errorf("authority does not advertise the expected request route")
	}
	op, err := c.FleetLifecycleOperation(operationID)
	if err != nil {
		return nil, "", err
	}
	if op.Action != "change" || op.TargetID != stagingTopologyTarget || !markerSourcePattern.MatchString(op.SourceCommit) {
		return nil, "", fmt.Errorf("work-staging change operation required")
	}
	return op, "/api/v1/fleet/lifecycle/operations/" + url.PathEscape(operationID) + "/topology-draft-requests/" + url.PathEscape(draftID), nil
}
func decodeTopologyRequest(raw []byte, op *FleetLifecycleOperation, id string, expected *FleetTopologyChange) (*FleetTopologyRequest, error) {
	if len(raw) == 0 || len(raw) > 8192 || rejectDuplicateJSON(raw) != nil {
		return nil, fmt.Errorf("invalid topology request evidence")
	}
	var result FleetTopologyRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF || result.SchemaVersion != "norn.fleet-lifecycle-topology-draft-request/v1" || result.OperationID != op.ID || result.DraftID != id || result.TargetID != op.TargetID || result.SourceCommit != op.SourceCommit || !ValidFleetTopologyChange(result.Change) || (expected != nil && !reflect.DeepEqual(result.Change, *expected)) || result.RequestedBy == "" || result.AuthorizesPlan == nil || *result.AuthorizesPlan || result.AuthorizesApply == nil || *result.AuthorizesApply || result.ReleasesFence == nil || *result.ReleasesFence {
		return nil, fmt.Errorf("invalid or mismatched topology request evidence")
	}
	if _, err := time.Parse(time.RFC3339Nano, result.RequestedAt); err != nil {
		return nil, fmt.Errorf("invalid topology request timestamp")
	}
	return &result, nil
}
func (c *Client) topologyRequestRead(path string, op *FleetLifecycleOperation, id string, expected *FleetTopologyChange) (*FleetTopologyRequest, error) {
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
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("request read returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	if err != nil {
		return nil, err
	}
	return decodeTopologyRequest(raw, op, id, expected)
}

// PrepareFleetTopologyRequest verifies both advertised routes before custody is created.
func (c *Client) PrepareFleetTopologyRequest(operationID, draftID string) (*FleetLifecycleOperation, error) {
	op, _, err := c.topologyRequestPreflight(operationID, draftID)
	if err != nil {
		return nil, err
	}
	var caps struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err = c.get("/api/v1/capabilities", &caps); err != nil {
		return nil, err
	}
	enabled := false
	for _, f := range caps.Features {
		if f == "fleet-lifecycle-request-actor-v1" {
			enabled = true
		}
	}
	if !enabled || caps.Endpoints["fleetLifecycleRequestActor"] != "/api/v1/fleet/lifecycle/request-actor" {
		return nil, fmt.Errorf("authority does not advertise the expected actor route")
	}
	return op, nil
}
func (c *Client) FleetTopologyRequest(operationID, draftID string) (*FleetTopologyRequest, error) {
	op, path, err := c.topologyRequestPreflight(operationID, draftID)
	if err != nil {
		return nil, err
	}
	return c.topologyRequestRead(path, op, draftID, nil)
}
func (c *Client) RequestFleetTopologyDraft(operationID, draftID, actor string, change FleetTopologyChange) (*FleetTopologyRequest, error) {
	if !ValidFleetTopologyChange(change) || len(actor) != 64 || strings.Trim(actor, "0123456789abcdef") != "" {
		return nil, fmt.Errorf("invalid change or actor binding; request not sent")
	}
	op, path, err := c.topologyRequestPreflight(operationID, draftID)
	if err != nil {
		return nil, fmt.Errorf("request not sent: %w", err)
	}
	body, _ := json.Marshal(map[string]any{"change": change})
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("request not sent: %w", err)
	}
	c.authorize(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Norn-Lifecycle-Request-Actor", actor)
	transport := *c.HTTPClient
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := transport.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request may be recorded; inspect the same draft ID: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("request unconfirmed (HTTP %d); inspect the same draft ID", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16385))
	if err != nil || len(raw) > 16384 || rejectDuplicateJSON(raw) != nil {
		return nil, fmt.Errorf("request response unconfirmed; inspect the same draft ID")
	}
	var receipt struct {
		Request  json.RawMessage `json:"request"`
		Replayed *bool           `json:"replayed"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&receipt) != nil || dec.Decode(new(any)) != io.EOF || receipt.Replayed == nil {
		return nil, fmt.Errorf("request response unconfirmed; inspect the same draft ID")
	}
	if _, err = decodeTopologyRequest(receipt.Request, op, draftID, &change); err != nil {
		return nil, fmt.Errorf("request response unconfirmed; inspect the same draft ID")
	}
	confirmed, err := c.topologyRequestRead(path, op, draftID, &change)
	if err != nil {
		return nil, fmt.Errorf("request readback unconfirmed; inspect the same draft ID: %w", err)
	}
	return confirmed, nil
}

const topologyDirectoryPath = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests"

type FleetTopologyRequestDirectory struct {
	SchemaVersion   string            `json:"schemaVersion"`
	OperationID     string            `json:"operationId"`
	Items           []json.RawMessage `json:"items"`
	NextCursor      string            `json:"nextCursor"`
	AuthorizesPlan  *bool             `json:"authorizesPlan"`
	AuthorizesApply *bool             `json:"authorizesApply"`
	ReleasesFence   *bool             `json:"releasesFence"`
}

func (c *Client) FleetTopologyRequests(operationID, cursor string) ([]FleetTopologyRequest, string, error) {
	if !validLifecycleAttemptID(operationID) || (cursor != "" && !validLifecycleAttemptID(cursor)) {
		return nil, "", fmt.Errorf("canonical operation and cursor UUIDs required")
	}
	var caps struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := c.get("/api/v1/capabilities", &caps); err != nil {
		return nil, "", err
	}
	enabled := false
	for _, f := range caps.Features {
		if f == "fleet-lifecycle-topology-draft-directory-v1" {
			enabled = true
		}
	}
	if !enabled || caps.Endpoints["fleetLifecycleTopologyDraftDirectory"] != topologyDirectoryPath {
		return nil, "", fmt.Errorf("authority does not advertise the expected directory route")
	}
	op, err := c.FleetLifecycleOperation(operationID)
	if err != nil {
		return nil, "", err
	}
	if op.Action != "change" || op.TargetID != stagingTopologyTarget || !markerSourcePattern.MatchString(op.SourceCommit) {
		return nil, "", fmt.Errorf("work-staging change operation required")
	}
	path := "/api/v1/fleet/lifecycle/operations/" + url.PathEscape(operationID) + "/topology-draft-requests"
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, "", err
	}
	c.authorize(req)
	req.Header.Set("Cache-Control", "no-store")
	transport := *c.HTTPClient
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := transport.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("directory read returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024+1))
	if err != nil || len(raw) == 0 || len(raw) > 512*1024 || rejectDuplicateJSON(raw) != nil {
		return nil, "", fmt.Errorf("invalid directory response")
	}
	var page FleetTopologyRequestDirectory
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&page) != nil || dec.Decode(new(any)) != io.EOF || page.SchemaVersion != "norn.fleet-lifecycle-topology-draft-directory/v1" || page.OperationID != operationID || page.Items == nil || len(page.Items) > 50 || page.AuthorizesPlan == nil || *page.AuthorizesPlan || page.AuthorizesApply == nil || *page.AuthorizesApply || page.ReleasesFence == nil || *page.ReleasesFence {
		return nil, "", fmt.Errorf("invalid directory evidence")
	}
	items := make([]FleetTopologyRequest, 0, len(page.Items))
	last := cursor
	for _, entry := range page.Items {
		var id struct {
			DraftID string `json:"draftId"`
		}
		if json.Unmarshal(entry, &id) != nil || !validLifecycleAttemptID(id.DraftID) || (last != "" && id.DraftID <= last) {
			return nil, "", fmt.Errorf("invalid directory ordering")
		}
		item, err := decodeTopologyRequest(entry, op, id.DraftID, nil)
		if err != nil {
			return nil, "", err
		}
		items = append(items, *item)
		last = id.DraftID
	}
	if page.NextCursor != "" && (len(items) != 50 || page.NextCursor != last) {
		return nil, "", fmt.Errorf("invalid directory cursor")
	}
	return items, page.NextCursor, nil
}
