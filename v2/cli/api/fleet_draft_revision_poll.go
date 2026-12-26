package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const draftRevisionPollPath = "/api/v1/fleet/lifecycle/draft-revision-controller/poll"

type FleetDraftRevisionPollReport struct {
	SchemaVersion   string `json:"schemaVersion"`
	Status          string `json:"status"`
	ReportedBy      string `json:"reportedBy"`
	RecordedAt      string `json:"recordedAt"`
	AuthorizesPlan  *bool  `json:"authorizesPlan"`
	AuthorizesApply *bool  `json:"authorizesApply"`
	ReleasesFence   *bool  `json:"releasesFence"`
}
type FleetDraftRevisionPoll struct {
	Report  *FleetDraftRevisionPollReport
	Recency string
}

func (c *Client) FleetDraftRevisionPoll() (*FleetDraftRevisionPoll, error) {
	var caps struct {
		Features  []string          `json:"features"`
		Endpoints map[string]string `json:"endpoints"`
	}
	if err := c.get("/api/v1/capabilities", &caps); err != nil {
		return nil, err
	}
	found := false
	for _, f := range caps.Features {
		if f == "fleet-lifecycle-draft-revision-poll-v1" {
			found = true
		}
	}
	if !found || caps.Endpoints["fleetLifecycleDraftRevisionPoll"] != draftRevisionPollPath {
		return nil, fmt.Errorf("authority does not advertise the expected revision poll route")
	}
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+draftRevisionPollPath, nil)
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
		return nil, fmt.Errorf("revision poll returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	if err != nil || len(raw) == 0 || len(raw) > 8192 || rejectDuplicateJSONWithNull(raw, true) != nil {
		return nil, fmt.Errorf("invalid revision poll evidence")
	}
	var value struct {
		Report          json.RawMessage `json:"report"`
		Recency         string          `json:"recency"`
		Readiness       string          `json:"readiness"`
		AuthorizesPlan  *bool           `json:"authorizesPlan"`
		AuthorizesApply *bool           `json:"authorizesApply"`
		ReleasesFence   *bool           `json:"releasesFence"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&value) != nil || dec.Decode(new(any)) != io.EOF || len(value.Report) == 0 || value.Readiness != "not_checked" || value.AuthorizesPlan == nil || *value.AuthorizesPlan || value.AuthorizesApply == nil || *value.AuthorizesApply || value.ReleasesFence == nil || *value.ReleasesFence {
		return nil, fmt.Errorf("invalid revision poll evidence")
	}
	result := &FleetDraftRevisionPoll{Recency: value.Recency}
	if bytes.Equal(bytes.TrimSpace(value.Report), []byte("null")) {
		if value.Recency != "never_recorded" {
			return nil, fmt.Errorf("invalid revision poll recency")
		}
		return result, nil
	}
	var report FleetDraftRevisionPollReport
	d := json.NewDecoder(bytes.NewReader(value.Report))
	d.DisallowUnknownFields()
	if d.Decode(&report) != nil || d.Decode(new(any)) != io.EOF || report.SchemaVersion != "norn.fleet-lifecycle-draft-revision-controller-poll/v1" || (report.Status != "poll_completed" && report.Status != "poll_incomplete" && report.Status != "poll_failed") || report.ReportedBy == "" || report.AuthorizesPlan == nil || *report.AuthorizesPlan || report.AuthorizesApply == nil || *report.AuthorizesApply || report.ReleasesFence == nil || *report.ReleasesFence || (value.Recency != "recent" && value.Recency != "stale" && value.Recency != "clock_unconfirmed") {
		return nil, fmt.Errorf("invalid revision poll report")
	}
	if _, err = time.Parse(time.RFC3339Nano, report.RecordedAt); err != nil {
		return nil, fmt.Errorf("invalid revision poll timestamp")
	}
	result.Report = &report
	return result, nil
}
