package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"time"
)

type FleetMarkerRequest struct {
	SchemaVersion          string  `json:"schemaVersion"`
	OperationID            string  `json:"operationId"`
	CandidateID            string  `json:"candidateId"`
	TargetID               string  `json:"targetId"`
	SourceCommit           string  `json:"sourceCommit"`
	TerminalEvidenceSHA256 string  `json:"terminalEvidenceSha256"`
	PostStateSHA256        string  `json:"postStateSha256"`
	PostBackendVersionID   string  `json:"postBackendVersionId"`
	PostLineage            string  `json:"postLineage"`
	PostSerial             *uint64 `json:"postSerial"`
	RequestedBy            string  `json:"requestedBy"`
	RequestedAt            string  `json:"requestedAt"`
	AuthorizesApply        *bool   `json:"authorizesApply"`
	ReleasesFence          *bool   `json:"releasesFence"`
}

type FleetMarkerApprovalBinding struct {
	SchemaVersion string            `json:"schemaVersion"`
	OperationID   string            `json:"operationId"`
	CandidateID   string            `json:"candidateId"`
	Review        FleetMarkerReview `json:"review"`
}

type FleetMarkerChallenge struct {
	SchemaVersion                        string                     `json:"schemaVersion"`
	Binding                              FleetMarkerApprovalBinding `json:"binding"`
	BindingJSON                          string                     `json:"bindingJson"`
	BindingSHA256                        string                     `json:"bindingSha256"`
	RequestedBy                          string                     `json:"requestedBy"`
	RequestedAt                          string                     `json:"requestedAt"`
	RequiresFreshStateVerification       *bool                      `json:"requiresFreshStateVerification"`
	RequiresFreshContainmentVerification *bool                      `json:"requiresFreshContainmentVerification"`
	Approved                             *bool                      `json:"approved"`
	AuthorizesApply                      *bool                      `json:"authorizesApply"`
	ReleasesFence                        *bool                      `json:"releasesFence"`
}

type FleetMarkerReviewSelection struct {
	SchemaVersion       string  `json:"schemaVersion"`
	OperationID         string  `json:"operationId"`
	CandidateID         string  `json:"candidateId"`
	TargetID            string  `json:"targetId"`
	ChallengeSHA256     string  `json:"challengeSha256"`
	ReviewRunID         *uint64 `json:"reviewRunId"`
	ReplacesReviewRunID *uint64 `json:"replacesReviewRunId"`
	RequestedBy         string  `json:"requestedBy"`
	RequestedAt         string  `json:"requestedAt"`
	AuthorizesApply     *bool   `json:"authorizesApply"`
	ReleasesFence       *bool   `json:"releasesFence"`
}

type FleetMarkerApprovalObservation struct {
	SchemaVersion string `json:"schemaVersion"`
	OperationID   string `json:"operationId"`
	CandidateID   string `json:"candidateId"`
	TargetID      string `json:"targetId"`
	Evidence      struct {
		ChallengeSHA256  string `json:"challengeSha256"`
		ReviewRunID      uint64 `json:"reviewRunId"`
		RepositoryID     uint64 `json:"repositoryId"`
		EnvironmentID    uint64 `json:"environmentId"`
		ReviewerID       uint64 `json:"reviewerId"`
		WorkflowSHA256   string `json:"workflowSha256"`
		WorkflowCommit   string `json:"workflowCommit"`
		TranscriptSHA256 string `json:"transcriptSha256"`
		SourceCommit     string `json:"sourceCommit"`
		ObservedAt       string `json:"observedAt"`
	} `json:"evidence"`
	RecordedAt                           string `json:"recordedAt"`
	RequiresFreshStateVerification       *bool  `json:"requiresFreshStateVerification"`
	RequiresFreshContainmentVerification *bool  `json:"requiresFreshContainmentVerification"`
	AuthorizesApply                      *bool  `json:"authorizesApply"`
	ReleasesFence                        *bool  `json:"releasesFence"`
}

func validMarkerSelection(value *FleetMarkerReviewSelection, challenge *FleetMarkerChallenge) bool {
	if value == nil || challenge == nil || !validMarkerChallenge(challenge, &challenge.Binding.Review) || value.SchemaVersion != "norn.external-removal-marker-review-selection/v1" || value.OperationID != challenge.Binding.OperationID || value.CandidateID != challenge.Binding.CandidateID ||
		value.TargetID != challenge.Binding.Review.TargetID || value.ChallengeSHA256 != challenge.BindingSHA256 || value.ReviewRunID == nil || *value.ReviewRunID == 0 || *value.ReviewRunID > 1<<53-1 || value.ReplacesReviewRunID == nil || *value.ReplacesReviewRunID > 1<<53-1 || *value.ReviewRunID == *value.ReplacesReviewRunID ||
		value.RequestedBy == "" || value.AuthorizesApply == nil || *value.AuthorizesApply || value.ReleasesFence == nil || *value.ReleasesFence {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, value.RequestedAt)
	return err == nil
}

func (c *Client) FleetMarkerSelection(challenge *FleetMarkerChallenge) (*FleetMarkerReviewSelection, error) {
	if challenge == nil || !validMarkerChallenge(challenge, &challenge.Binding.Review) {
		return nil, fmt.Errorf("exact marker challenge required")
	}
	path, err := markerPath(challenge.Binding.OperationID, challenge.Binding.CandidateID)
	if err != nil {
		return nil, err
	}
	var result FleetMarkerReviewSelection
	if err = c.get(path+"/"+url.PathEscape(challenge.Binding.CandidateID)+"/review-selection", &result); err != nil {
		return nil, err
	}
	if !validMarkerSelection(&result, challenge) {
		return nil, fmt.Errorf("invalid marker review selection")
	}
	return &result, nil
}

func (c *Client) FleetMarkerApproval(challenge *FleetMarkerChallenge, selection *FleetMarkerReviewSelection) (*FleetMarkerApprovalObservation, error) {
	if !validMarkerSelection(selection, challenge) {
		return nil, fmt.Errorf("exact marker selection required")
	}
	path, err := markerPath(challenge.Binding.OperationID, challenge.Binding.CandidateID)
	if err != nil {
		return nil, err
	}
	var result FleetMarkerApprovalObservation
	if err = c.get(path+"/"+url.PathEscape(challenge.Binding.CandidateID)+"/review-observation", &result); err != nil {
		return nil, err
	}
	e := result.Evidence
	if result.SchemaVersion != "norn.external-removal-marker-approval-observation/v1" || result.OperationID != selection.OperationID || result.CandidateID != selection.CandidateID || result.TargetID != selection.TargetID ||
		e.ChallengeSHA256 != selection.ChallengeSHA256 || e.ReviewRunID != *selection.ReviewRunID || e.RepositoryID == 0 || e.RepositoryID > 1<<53-1 || e.EnvironmentID == 0 || e.EnvironmentID > 1<<53-1 || e.ReviewerID == 0 || e.ReviewerID > 1<<53-1 ||
		e.WorkflowSHA256 != "4ac1d6c859786f4cb2a6ff3978dea6f6ec51e763b1d59ffaf714091593423c69" || !markerSourcePattern.MatchString(e.WorkflowCommit) || !lifecycleDispatchSHA.MatchString(e.TranscriptSHA256) || e.SourceCommit != challenge.Binding.Review.SourceCommit ||
		result.RequiresFreshStateVerification == nil || !*result.RequiresFreshStateVerification || result.RequiresFreshContainmentVerification == nil || !*result.RequiresFreshContainmentVerification || result.AuthorizesApply == nil || *result.AuthorizesApply || result.ReleasesFence == nil || *result.ReleasesFence {
		return nil, fmt.Errorf("invalid marker review observation")
	}
	if _, err = time.Parse(time.RFC3339Nano, e.ObservedAt); err != nil {
		return nil, fmt.Errorf("invalid review observation time")
	}
	if _, err = time.Parse(time.RFC3339Nano, result.RecordedAt); err != nil {
		return nil, fmt.Errorf("invalid review record time")
	}
	current, err := c.FleetMarkerSelection(challenge)
	if err != nil || !reflect.DeepEqual(current, selection) {
		return nil, fmt.Errorf("marker review selection changed during readback")
	}
	return &result, nil
}

func validMarkerChallenge(value *FleetMarkerChallenge, review *FleetMarkerReview) bool {
	if value == nil || review == nil || value.SchemaVersion != "norn.external-removal-marker-challenge/v1" ||
		value.Binding.SchemaVersion != "norn.external-removal-marker-approval-binding/v1" ||
		value.Binding.OperationID != review.OperationID || value.Binding.CandidateID != review.CandidateID ||
		!reflect.DeepEqual(value.Binding.Review, *review) || value.RequestedBy == "" ||
		value.RequiresFreshStateVerification == nil || !*value.RequiresFreshStateVerification ||
		value.RequiresFreshContainmentVerification == nil || !*value.RequiresFreshContainmentVerification ||
		value.Approved == nil || *value.Approved || value.AuthorizesApply == nil || *value.AuthorizesApply || value.ReleasesFence == nil || *value.ReleasesFence {
		return false
	}
	if _, err := time.Parse(time.RFC3339Nano, value.RequestedAt); err != nil {
		return false
	}
	var decoded FleetMarkerApprovalBinding
	decoder := json.NewDecoder(strings.NewReader(value.BindingJSON))
	decoder.DisallowUnknownFields()
	if len(value.BindingJSON) == 0 || len(value.BindingJSON) > 65536 || decoder.Decode(&decoded) != nil || decoder.Decode(new(any)) != io.EOF || !reflect.DeepEqual(decoded, value.Binding) {
		return false
	}
	sum := sha256.Sum256([]byte(value.BindingJSON))
	return hex.EncodeToString(sum[:]) == value.BindingSHA256
}

func (c *Client) FleetMarkerChallenge(review *FleetMarkerReview, create bool) (*FleetMarkerChallenge, error) {
	if review == nil {
		return nil, fmt.Errorf("exact marker review required")
	}
	path, err := markerPath(review.OperationID, review.CandidateID)
	if err != nil {
		return nil, err
	}
	path += "/" + url.PathEscape(review.CandidateID) + "/approval-challenge"
	var result FleetMarkerChallenge
	if create {
		err = c.postJSON(path, "", &result)
	} else {
		err = c.get(path, &result)
	}
	if err != nil {
		return nil, err
	}
	if !validMarkerChallenge(&result, review) {
		return nil, fmt.Errorf("marker challenge unconfirmed; reopen the candidate")
	}
	return &result, nil
}

func (c *Client) SelectFleetMarkerReview(challenge *FleetMarkerChallenge, run, replaces uint64) (*FleetMarkerReviewSelection, error) {
	if challenge == nil || !validMarkerChallenge(challenge, &challenge.Binding.Review) || run == 0 || run > 1<<53-1 || replaces > 1<<53-1 || run == replaces {
		return nil, fmt.Errorf("exact marker challenge and review runs required")
	}
	path, err := markerPath(challenge.Binding.OperationID, challenge.Binding.CandidateID)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]uint64{"reviewRunId": run, "replacesReviewRunId": replaces})
	if err != nil {
		return nil, err
	}
	var result FleetMarkerReviewSelection
	if err = c.postJSON(path+"/"+url.PathEscape(challenge.Binding.CandidateID)+"/review-selection", string(body), &result); err != nil {
		return nil, err
	}
	if !validMarkerSelection(&result, challenge) || *result.ReviewRunID != run || *result.ReplacesReviewRunID != replaces {
		return nil, fmt.Errorf("marker review selection unconfirmed; reopen the candidate")
	}
	return &result, nil
}

type FleetMarkerReview struct {
	SchemaVersion          string  `json:"schemaVersion"`
	OperationID            string  `json:"operationId"`
	CandidateID            string  `json:"candidateId"`
	TargetID               string  `json:"targetId"`
	Account                string  `json:"account"`
	StateBackend           string  `json:"stateBackend"`
	SourceCommit           string  `json:"sourceCommit"`
	TerminalEvidenceSHA256 string  `json:"terminalEvidenceSha256"`
	PostStateSHA256        string  `json:"postStateSha256"`
	PostBackendVersionID   string  `json:"postBackendVersionId"`
	PostLineage            string  `json:"postLineage"`
	PostSerial             *uint64 `json:"postSerial"`
	FenceGeneration        int64   `json:"fenceGeneration"`
	AuthorityEpoch         int64   `json:"authorityEpoch"`
	Evidence               struct {
		PlanSHA256     string `json:"planSha256"`
		PlanJSONSHA256 string `json:"planJsonSha256"`
		MarkerIDSHA256 string `json:"markerIdSha256"`
		Outputs        []struct {
			Name      string `json:"name"`
			Sensitive *bool  `json:"sensitive"`
		} `json:"outputs"`
	} `json:"evidence"`
	ReportedBy      string `json:"reportedBy"`
	RecordedAt      string `json:"recordedAt"`
	AuthorizesApply *bool  `json:"authorizesApply"`
	ReleasesFence   *bool  `json:"releasesFence"`
}

var markerOutputPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,127}$`)
var markerSourcePattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var markerTargetPattern = regexp.MustCompile(`^tgt_[0-9a-f]{64}$`)

func markerPath(operation, candidate string) (string, error) {
	if !validLifecycleAttemptID(operation) || !validLifecycleAttemptID(candidate) || operation == candidate {
		return "", fmt.Errorf("distinct canonical operation and candidate UUIDs are required")
	}
	return "/api/v1/fleet/lifecycle/operations/" + url.PathEscape(operation) + "/external-removal-marker-requests", nil
}

func validMarkerRequest(r *FleetMarkerRequest, op, candidate string) bool {
	if r == nil || r.SchemaVersion != "norn.external-removal-marker-request/v1" || r.OperationID != op || r.CandidateID != candidate ||
		!markerTargetPattern.MatchString(r.TargetID) || !markerSourcePattern.MatchString(r.SourceCommit) ||
		!lifecycleDispatchSHA.MatchString(r.TerminalEvidenceSHA256) || !lifecycleDispatchSHA.MatchString(r.PostStateSHA256) ||
		r.PostBackendVersionID == "" || r.PostBackendVersionID == "null" || !validLifecycleAttemptID(r.PostLineage) || r.PostSerial == nil || *r.PostSerial > 1<<53-1 ||
		r.RequestedBy == "" || r.AuthorizesApply == nil || *r.AuthorizesApply || r.ReleasesFence == nil || *r.ReleasesFence {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, r.RequestedAt)
	return err == nil
}

func (c *Client) RequestFleetMarker(operation, candidate string) (*FleetMarkerRequest, error) {
	path, err := markerPath(operation, candidate)
	if err != nil {
		return nil, err
	}
	var result FleetMarkerRequest
	if err = c.postJSONWithIdempotency(path, "", candidate, &result); err != nil {
		return nil, err
	}
	if !validMarkerRequest(&result, operation, candidate) {
		return nil, fmt.Errorf("invalid marker request evidence")
	}
	return &result, nil
}

func (c *Client) FleetMarkerRequest(operation, candidate string) (*FleetMarkerRequest, error) {
	path, err := markerPath(operation, candidate)
	if err != nil {
		return nil, err
	}
	var result FleetMarkerRequest
	if err = c.get(path+"/"+url.PathEscape(candidate), &result); err != nil {
		return nil, err
	}
	if !validMarkerRequest(&result, operation, candidate) {
		return nil, fmt.Errorf("invalid marker request evidence")
	}
	return &result, nil
}

func (c *Client) FleetMarkerReview(request *FleetMarkerRequest) (*FleetMarkerReview, error) {
	if request == nil || !validMarkerRequest(request, request.OperationID, request.CandidateID) {
		return nil, fmt.Errorf("exact marker request required")
	}
	path, err := markerPath(request.OperationID, request.CandidateID)
	if err != nil {
		return nil, err
	}
	var r FleetMarkerReview
	if err = c.get(path+"/"+url.PathEscape(request.CandidateID)+"/review", &r); err != nil {
		return nil, err
	}
	if r.SchemaVersion != "norn.external-removal-marker-review/v1" || r.OperationID != request.OperationID || r.CandidateID != request.CandidateID ||
		r.TargetID != request.TargetID || r.SourceCommit != request.SourceCommit || r.TerminalEvidenceSHA256 != request.TerminalEvidenceSHA256 ||
		r.PostStateSHA256 != request.PostStateSHA256 || r.PostBackendVersionID != request.PostBackendVersionID || r.PostLineage != request.PostLineage ||
		r.PostSerial == nil || *r.PostSerial != *request.PostSerial || r.Account == "" || r.StateBackend == "" || r.FenceGeneration < 1 || r.AuthorityEpoch < 1 ||
		!lifecycleDispatchSHA.MatchString(r.Evidence.PlanSHA256) || !lifecycleDispatchSHA.MatchString(r.Evidence.PlanJSONSHA256) || !lifecycleDispatchSHA.MatchString(r.Evidence.MarkerIDSHA256) ||
		r.Evidence.Outputs == nil || len(r.Evidence.Outputs) > 256 || r.ReportedBy == "" || r.AuthorizesApply == nil || *r.AuthorizesApply || r.ReleasesFence == nil || *r.ReleasesFence {
		return nil, fmt.Errorf("invalid marker review evidence")
	}
	if _, err = time.Parse(time.RFC3339Nano, r.RecordedAt); err != nil {
		return nil, fmt.Errorf("invalid marker review timestamp")
	}
	for i, output := range r.Evidence.Outputs {
		if !markerOutputPattern.MatchString(output.Name) || output.Sensitive == nil || (i > 0 && r.Evidence.Outputs[i-1].Name >= output.Name) {
			return nil, fmt.Errorf("invalid marker output review")
		}
	}
	return &r, nil
}
