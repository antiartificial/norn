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

const draftRevisionRequestPath = "/api/v1/fleet/lifecycle/operations/{operationID}/topology-drafts/{draftID}/successors/{successorID}/revision-request"

type FleetDraftRevisionRequest struct {
	SchemaVersion   string `json:"schemaVersion"`
	PredecessorID   string `json:"predecessorId"`
	DraftID         string `json:"draftId"`
	SuccessorID     string `json:"successorId"`
	TargetID        string `json:"targetId"`
	SourceCommit    string `json:"sourceCommit"`
	DocumentDigest  string `json:"documentDigest"`
	RequestedBy     string `json:"requestedBy"`
	RequestedAt     string `json:"requestedAt"`
	AuthorizesPlan  *bool  `json:"authorizesPlan"`
	AuthorizesApply *bool  `json:"authorizesApply"`
	ReleasesFence   *bool  `json:"releasesFence"`
}
type FleetDraftRevisionRequestBinding struct {
	Draft     *FleetTopologyDraft
	Successor *FleetLifecycleOperation
	Path      string
}

func (c *Client) PrepareFleetDraftRevisionRequest(old, draftID, next string, write bool) (*FleetDraftRevisionRequestBinding, error) {
	if !validLifecycleAttemptID(old) || !validLifecycleAttemptID(draftID) || !validLifecycleAttemptID(next) || old == next {
		return nil, fmt.Errorf("distinct canonical operation and draft UUIDs required")
	}
	var caps struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := c.get("/api/v1/capabilities", &caps); err != nil {
		return nil, err
	}
	has := func(name string) bool {
		for _, f := range caps.Features {
			if f == name {
				return true
			}
		}
		return false
	}
	if !has("fleet-lifecycle-draft-revision-request-v1") || caps.Endpoints["fleetLifecycleDraftRevisionRequest"] != draftRevisionRequestPath {
		return nil, fmt.Errorf("authority does not advertise the expected revision request route")
	}
	if write && (!has("fleet-lifecycle-request-actor-v1") || caps.Endpoints["fleetLifecycleRequestActor"] != "/api/v1/fleet/lifecycle/request-actor") {
		return nil, fmt.Errorf("authority does not advertise the expected actor route")
	}
	draft, err := c.FleetTopologyDraft(old, draftID)
	if err != nil {
		return nil, err
	}
	op, err := c.FleetLifecycleOperation(next)
	if err != nil {
		return nil, err
	}
	if op.ID != next || op.TargetID != draft.TargetID || op.Action != "change" || !markerSourcePattern.MatchString(op.SourceCommit) || op.SourceCommit == draft.SourceCommit {
		return nil, fmt.Errorf("matching successor change required")
	}
	path := "/api/v1/fleet/lifecycle/operations/" + url.PathEscape(old) + "/topology-drafts/" + url.PathEscape(draftID) + "/successors/" + url.PathEscape(next) + "/revision-request"
	return &FleetDraftRevisionRequestBinding{Draft: draft, Successor: op, Path: path}, nil
}
func decodeDraftRevisionRequest(raw []byte, b *FleetDraftRevisionRequestBinding) (*FleetDraftRevisionRequest, error) {
	if len(raw) == 0 || len(raw) > 8192 || rejectDuplicateJSON(raw) != nil {
		return nil, fmt.Errorf("invalid revision request evidence")
	}
	var v FleetDraftRevisionRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&v) != nil || dec.Decode(new(any)) != io.EOF || b == nil || b.Draft == nil || b.Successor == nil || v.SchemaVersion != "norn.fleet-lifecycle-draft-revision-request/v1" || v.PredecessorID != b.Draft.OperationID || v.DraftID != b.Draft.DraftID || v.SuccessorID != b.Successor.ID || v.TargetID != b.Draft.TargetID || v.SourceCommit != b.Successor.SourceCommit || v.DocumentDigest != b.Draft.ResultDigest || v.RequestedBy == "" || v.AuthorizesPlan == nil || *v.AuthorizesPlan || v.AuthorizesApply == nil || *v.AuthorizesApply || v.ReleasesFence == nil || *v.ReleasesFence {
		return nil, fmt.Errorf("invalid or mismatched revision request evidence")
	}
	if _, err := time.Parse(time.RFC3339Nano, v.RequestedAt); err != nil {
		return nil, fmt.Errorf("invalid revision request timestamp")
	}
	return &v, nil
}
func (c *Client) readDraftRevisionRequest(b *FleetDraftRevisionRequestBinding) (*FleetDraftRevisionRequest, error) {
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+b.Path, nil)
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
	return decodeDraftRevisionRequest(raw, b)
}
func (c *Client) FleetDraftRevisionRequest(old, draft, next string) (*FleetDraftRevisionRequest, error) {
	binding, err := c.PrepareFleetDraftRevisionRequest(old, draft, next, false)
	if err != nil {
		return nil, err
	}
	return c.readDraftRevisionRequest(binding)
}
func (c *Client) RequestFleetDraftRevision(old, draft, next, actor string, expected *FleetDraftRevisionRequestBinding) (*FleetDraftRevisionRequest, error) {
	if len(actor) != 64 || strings.Trim(actor, "0123456789abcdef") != "" {
		return nil, fmt.Errorf("invalid actor binding; request not sent")
	}
	binding, err := c.PrepareFleetDraftRevisionRequest(old, draft, next, true)
	if err != nil {
		return nil, fmt.Errorf("request not sent: %w", err)
	}
	if expected == nil || expected.Draft == nil || expected.Successor == nil || expected.Path != binding.Path ||
		expected.Draft.OperationID != binding.Draft.OperationID || expected.Draft.DraftID != binding.Draft.DraftID ||
		expected.Draft.TargetID != binding.Draft.TargetID || expected.Draft.SourceCommit != binding.Draft.SourceCommit ||
		expected.Draft.ResultDigest != binding.Draft.ResultDigest || expected.Successor.ID != binding.Successor.ID ||
		expected.Successor.TargetID != binding.Successor.TargetID || expected.Successor.SourceCommit != binding.Successor.SourceCommit {
		return nil, fmt.Errorf("request binding changed; request not sent")
	}
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+binding.Path, nil)
	if err != nil {
		return nil, fmt.Errorf("request not sent: %w", err)
	}
	c.authorize(req)
	req.Header.Set("X-Norn-Lifecycle-Request-Actor", actor)
	transport := *c.HTTPClient
	transport.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := transport.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request may be recorded; inspect exact request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("request unconfirmed (HTTP %d); inspect exact request", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16385))
	if err != nil || len(raw) > 16384 || rejectDuplicateJSON(raw) != nil {
		return nil, fmt.Errorf("request response unconfirmed; inspect exact request")
	}
	var receipt struct {
		Request  json.RawMessage `json:"request"`
		Replayed *bool           `json:"replayed"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&receipt) != nil || dec.Decode(new(any)) != io.EOF || receipt.Replayed == nil {
		return nil, fmt.Errorf("request response unconfirmed; inspect exact request")
	}
	accepted, err := decodeDraftRevisionRequest(receipt.Request, binding)
	if err != nil {
		return nil, fmt.Errorf("request response unconfirmed; inspect exact request")
	}
	confirmed, err := c.readDraftRevisionRequest(binding)
	if err != nil || !reflect.DeepEqual(accepted, confirmed) {
		return nil, fmt.Errorf("request readback unconfirmed; inspect exact request")
	}
	return confirmed, nil
}
