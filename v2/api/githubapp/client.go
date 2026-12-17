// Package githubapp provides the narrowly scoped GitHub App client used by
// Norn's fleet GitOps bridge. It deliberately has no cloud-provider clients.
package githubapp

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"gopkg.in/yaml.v3"

	"norn/v2/api/fleet"
)

const apiVersion = "2026-03-10"

// GitHub's 2026-03-10 REST version removed merge_commit_sha from pull request
// responses. The older version still supplies the exact merged commit needed
// to bind a protected plan, including squash and merge-commit PRs.
const pullMergeCommitAPIVersion = "2022-11-28"

var (
	repositoryRe         = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	workflowRe           = regexp.MustCompile(`^[A-Za-z0-9_.-]+\.ya?ml$`)
	branchRe             = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	commitSHARe          = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Re             = regexp.MustCompile(`^[0-9a-f]{64}$`)
	dispatchNonceRe      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	pilotRunIDRe         = regexp.MustCompile(`^[a-z0-9]{8,24}$`)
	planIDRe             = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-5][0-9a-fA-F]{3}-[89aAbB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)
	ErrNotReady          = errors.New("reviewed fleet plan is not ready")
	ErrStalePlan         = errors.New("fleet plan no longer matches GitHub main")
	ErrDispatchPreSubmit = errors.New("protected dispatch failed before submission")
	ErrDispatchAmbiguous = errors.New("protected dispatch outcome is ambiguous")
	ErrRerunIneligible   = errors.New("protected workflow rerun is not eligible")
)

// DispatchRecoveryFailure carries only a bounded failure stage for server-side
// diagnostics. It deliberately excludes GitHub response bodies, workflow
// titles, dispatch nonces, and credentials from logs and client responses.
type DispatchRecoveryFailure struct {
	Stage string
}

func (e *DispatchRecoveryFailure) Error() string { return ErrDispatchAmbiguous.Error() }
func (e *DispatchRecoveryFailure) Unwrap() error { return ErrDispatchAmbiguous }

func recoveryFailure(stage string) error { return &DispatchRecoveryFailure{Stage: stage} }

const (
	// Fleet apply.yml includes the pilot slot even when staging leaves it empty.
	applyRunDisplayTitleFormat      = "Apply %s pilot  Norn plan %s nonce %s"
	pilotApplyRunDisplayTitleFormat = "Apply %s pilot %s Norn plan %s nonce %s"
)

// RunBoundFleetRoot returns the protected workflow lane for an explicitly
// allowlisted disposable Fleet document. These routes are intentionally
// distinct from staging: a receipt or workflow run for one root must never
// authorize another root. Callers must also require the exact pilot run ID;
// this helper intentionally does not infer a lane from a path.
func RunBoundFleetRoot(configPath string) (string, bool) {
	switch configPath {
	case "environments/disposable/fleet/nyc3/cluster.yaml":
		return "disposable/fleet/nyc3", true
	case "environments/disposable/external-mac/nyc3/cluster.yaml":
		return "disposable/external-mac/nyc3", true
	default:
		return "", false
	}
}

type Config struct {
	AppID          string
	InstallationID int64
	PrivateKeyFile string
	Repository     string
	// Environment is the fixed control-plane lane that maps to the exact Fleet
	// root and protected GitHub Environment passed to the apply workflow.
	Environment   string
	PilotRunID    string
	DefaultBranch string
	ConfigPath    string
	PlanWorkflow  string
	ApplyWorkflow string
	// RecoverWorkflow is the recovery workflow filename observed by
	// ObserveRecoverRun. It defaults to recover.yml.
	RecoverWorkflow string
	APIBaseURL      string
	Production      bool
}

type Client struct {
	cfg        Config
	httpClient *http.Client
	now        func() time.Time
	pause      func(time.Duration)
	tokenMu    sync.Mutex
	tokens     map[string]cachedToken
}

type cachedToken struct {
	value      string
	reuseUntil time.Time
}

type Status struct {
	SchemaVersion string `json:"schemaVersion"`
	Configured    bool   `json:"configured"`
	Connected     bool   `json:"connected"`
	Repository    string `json:"repository,omitempty"`
	Installation  int64  `json:"installationId,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	ConfigPath    string `json:"configPath,omitempty"`
	PlanWorkflow  string `json:"planWorkflow,omitempty"`
	ApplyWorkflow string `json:"applyWorkflow,omitempty"`
	Environment   string `json:"environment,omitempty"`
	PilotRunID    string `json:"pilotRunId,omitempty"`
	Message       string `json:"message,omitempty"`
}

type PullRequest struct {
	Number     int    `json:"number"`
	URL        string `json:"url"`
	Branch     string `json:"branch"`
	State      string `json:"state"`
	Merged     bool   `json:"merged"`
	HeadSHA    string `json:"headSha,omitempty"`
	HeadBranch string `json:"headBranch,omitempty"`
	BaseBranch string `json:"baseBranch,omitempty"`
	Title      string `json:"-"`
	Body       string `json:"-"`
}

type Dispatch struct {
	RunID                int64  `json:"runId"`
	RunAttempt           int    `json:"runAttempt,omitempty"`
	URL                  string `json:"url"`
	PlanRunID            int64  `json:"planRunId"`
	PlanSHA              string `json:"planSha256"`
	ApprovedHeadSHA      string `json:"approvedHeadSha"`
	PilotRunID           string `json:"pilotRunId,omitempty"`
	ScaleUpApprovalRunID int64  `json:"scaleUpApprovalRunId,omitempty"`
	Existing             bool   `json:"existing"`
}

type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("GitHub API returned %d: %s", e.Status, e.Message)
}

func New(cfg Config, httpClient *http.Client) (*Client, error) {
	rawConfigPath := strings.TrimSpace(cfg.ConfigPath)
	if rawConfigPath == "" || strings.HasPrefix(rawConfigPath, "/") || strings.Contains(rawConfigPath, "..") {
		return nil, fmt.Errorf("fleet GitHub config path must be repository-relative without traversal")
	}
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	cfg.PrivateKeyFile = strings.TrimSpace(cfg.PrivateKeyFile)
	cfg.Repository = strings.TrimSpace(cfg.Repository)
	cfg.Environment = strings.ToLower(strings.TrimSpace(cfg.Environment))
	cfg.PilotRunID = strings.ToLower(strings.TrimSpace(cfg.PilotRunID))
	cfg.DefaultBranch = strings.TrimSpace(cfg.DefaultBranch)
	cfg.ConfigPath = path.Clean(rawConfigPath)
	cfg.PlanWorkflow = strings.TrimSpace(cfg.PlanWorkflow)
	cfg.ApplyWorkflow = strings.TrimSpace(cfg.ApplyWorkflow)
	cfg.RecoverWorkflow = strings.TrimSpace(cfg.RecoverWorkflow)
	cfg.APIBaseURL = strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if cfg.DefaultBranch == "" {
		cfg.DefaultBranch = "main"
	}
	if cfg.PlanWorkflow == "" {
		cfg.PlanWorkflow = "plan.yml"
	}
	if cfg.ApplyWorkflow == "" {
		cfg.ApplyWorkflow = "apply.yml"
	}
	if cfg.RecoverWorkflow == "" {
		cfg.RecoverWorkflow = "recover.yml"
	}
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = "https://api.github.com"
	}
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 20 * time.Second}
	}
	return &Client{cfg: cfg, httpClient: httpClient, now: time.Now, pause: time.Sleep, tokens: map[string]cachedToken{}}, nil
}

func Configured(cfg Config) bool {
	return strings.TrimSpace(cfg.AppID) != "" || cfg.InstallationID != 0 || strings.TrimSpace(cfg.PrivateKeyFile) != "" || strings.TrimSpace(cfg.Repository) != "" || strings.TrimSpace(cfg.Environment) != ""
}

func validateConfig(cfg Config) error {
	if cfg.AppID == "" || cfg.InstallationID <= 0 || cfg.PrivateKeyFile == "" || cfg.Repository == "" || cfg.ConfigPath == "" || cfg.Environment == "" {
		return fmt.Errorf("GitHub App ID, installation ID, private key file, repository, fleet config path, and environment are required")
	}
	if cfg.Environment != "staging" && cfg.Environment != "production" {
		return fmt.Errorf("fleet GitHub environment must be staging or production")
	}
	if !repositoryRe.MatchString(cfg.Repository) {
		return fmt.Errorf("GitHub repository must be owner/name")
	}
	if !branchRe.MatchString(cfg.DefaultBranch) || strings.Contains(cfg.DefaultBranch, "..") {
		return fmt.Errorf("GitHub default branch is invalid")
	}
	if !workflowRe.MatchString(cfg.PlanWorkflow) || !workflowRe.MatchString(cfg.ApplyWorkflow) || !workflowRe.MatchString(cfg.RecoverWorkflow) || cfg.RecoverWorkflow == cfg.ApplyWorkflow {
		return fmt.Errorf("GitHub workflow names must be YAML filenames")
	}
	if cfg.ConfigPath == "." || strings.HasPrefix(cfg.ConfigPath, "../") || !strings.HasSuffix(cfg.ConfigPath, ".yaml") {
		return fmt.Errorf("fleet GitHub config path must be a repository-relative YAML path")
	}
	if cfg.PilotRunID != "" {
		if _, allowed := RunBoundFleetRoot(cfg.ConfigPath); cfg.Environment != "staging" || !pilotRunIDRe.MatchString(cfg.PilotRunID) || !allowed {
			return fmt.Errorf("run-bound Fleet dispatch requires staging, an allowlisted disposable root, and an exact pilot run ID")
		}
	} else if cfg.ConfigPath != fmt.Sprintf("environments/%s/nyc3/cluster.yaml", cfg.Environment) {
		return fmt.Errorf("fleet GitHub config path must match the configured %s environment root", cfg.Environment)
	}
	base, err := url.Parse(cfg.APIBaseURL)
	if err != nil || base == nil {
		return fmt.Errorf("GitHub API base URL is invalid")
	}
	loopbackHTTP := base.Scheme == "http" && (base.Hostname() == "127.0.0.1" || base.Hostname() == "localhost" || base.Hostname() == "::1")
	if base.Host == "" || base.User != nil || (base.Scheme != "https" && !loopbackHTTP) {
		return fmt.Errorf("GitHub API base URL must be credential-free HTTPS, except for loopback tests")
	}
	if cfg.Production && !strings.EqualFold(base.Hostname(), "api.github.com") {
		return fmt.Errorf("production GitHub API base URL must be api.github.com")
	}
	return nil
}

func (c *Client) Status(ctx context.Context) Status {
	status := Status{SchemaVersion: "norn.fleet-github-status/v1", Configured: true, Repository: c.cfg.Repository, Installation: c.cfg.InstallationID, Environment: c.cfg.Environment, PilotRunID: c.cfg.PilotRunID, DefaultBranch: c.cfg.DefaultBranch, ConfigPath: c.cfg.ConfigPath, PlanWorkflow: c.cfg.PlanWorkflow, ApplyWorkflow: c.cfg.ApplyWorkflow}
	token, err := c.installationToken(ctx, map[string]string{"metadata": "read"})
	if err != nil {
		status.Message = "GitHub App authentication failed"
		return status
	}
	var repo struct {
		FullName string `json:"full_name"`
	}
	if err := c.request(ctx, token, http.MethodGet, c.repoPath(""), nil, &repo); err != nil || !strings.EqualFold(repo.FullName, c.cfg.Repository) {
		status.Message = "GitHub App cannot access the configured repository"
		return status
	}
	status.Connected = true
	status.Message = "GitHub App installation is ready"
	return status
}

func (c *Client) CreatePullRequest(ctx context.Context, planID, planDigest, poolName, action string, proposed fleet.NodePool, sourceDigest string, temporaryRunnerSSH *bool, capacityPlan *fleet.CapacityPlan) (*PullRequest, error) {
	token, err := c.installationToken(ctx, map[string]string{"contents": "write", "pull_requests": "write"})
	if err != nil {
		return nil, err
	}
	content, fileSHA, err := c.getContent(ctx, token, c.cfg.DefaultBranch)
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(content)
	if sourceDigest != "sha256:"+hex.EncodeToString(digest[:]) {
		return nil, ErrStalePlan
	}
	document, report := fleet.ParseAndValidate(content)
	if document == nil || report == nil || !report.Valid {
		return nil, fmt.Errorf("%w: GitHub fleet document does not pass Norn validation", ErrPermanentNoWrite)
	}
	if !strings.EqualFold(document.Metadata.Repository, c.cfg.Repository) {
		return nil, fmt.Errorf("%w: GitHub fleet document repository does not match the configured installation", ErrPermanentNoWrite)
	}
	if _, ok := document.NodePools[poolName]; !ok {
		return nil, fmt.Errorf("%w: capacity plan node pool is not present on GitHub main", ErrPermanentNoWrite)
	}
	noDesiredChange := reflect.DeepEqual(document.NodePools[poolName], proposed)
	var updated []byte
	var receiptPath string
	var receipt []byte
	if noDesiredChange || protectedPlanReviewReceipt(capacityPlan) {
		receiptPath, receipt, err = planReviewReceipt(planID, planDigest, sourceDigest, poolName, action, proposed, temporaryRunnerSSH, capacityPlan)
		if err != nil {
			return nil, err
		}
	}
	if !noDesiredChange {
		document.NodePools[poolName] = proposed
		updated, err = yaml.Marshal(document)
		if err != nil {
			return nil, fmt.Errorf("encode fleet document: %w", err)
		}
		if _, check := fleet.ParseAndValidate(updated); check == nil || !check.Valid {
			return nil, fmt.Errorf("%w: proposed fleet document failed validation", ErrPermanentNoWrite)
		}
	}
	branch := "norn/plan-" + planID
	baseSHA, err := c.getRef(ctx, token, c.cfg.DefaultBranch)
	if err != nil {
		return nil, err
	}
	created, err := c.createRef(ctx, token, branch, baseSHA)
	if err != nil {
		return nil, err
	}
	if created {
		message := fmt.Sprintf("fleet: apply Norn plan %s", planID)
		if noDesiredChange {
			message = fmt.Sprintf("fleet: record Norn plan %s review receipt", planID)
			if err := c.putContentAt(ctx, token, receiptPath, branch, "", message, receipt); err != nil {
				return nil, err
			}
		} else {
			if err := c.putContent(ctx, token, branch, fileSHA, message, updated); err != nil {
				return nil, err
			}
			if receipt != nil {
				if err := c.putContentAt(ctx, token, receiptPath, branch, "", fmt.Sprintf("fleet: record Norn plan %s review receipt", planID), receipt); err != nil {
					return nil, err
				}
			}
		}
	} else {
		var existing []byte
		var getErr error
		if noDesiredChange {
			existing, _, getErr = c.getContentAt(ctx, token, receiptPath, branch)
		} else {
			existing, _, getErr = c.getContent(ctx, token, branch)
		}
		expected := updated
		if noDesiredChange {
			expected = receipt
		}
		if getErr != nil {
			return nil, fmt.Errorf("read existing plan branch: %w", getErr)
		}
		if !bytes.Equal(existing, expected) {
			return nil, fmt.Errorf("%w: plan branch already exists with different content", ErrPermanentAfterMutation)
		}
		if !noDesiredChange && receipt != nil {
			existingReceipt, _, receiptErr := c.getContentAt(ctx, token, receiptPath, branch)
			if receiptErr != nil || !bytes.Equal(existingReceipt, receipt) {
				return nil, fmt.Errorf("%w: plan branch is missing the protected review receipt", ErrPermanentAfterMutation)
			}
		}
	}
	if existing, _ := c.findPullRequest(ctx, token, branch); existing != nil {
		if existing.State == "closed" && !existing.Merged {
			return nil, fmt.Errorf("%w: fleet pull request was closed without merge; create a fresh Norn plan", ErrPermanentAfterMutation)
		}
		return existing, nil
	}
	title := fmt.Sprintf("Fleet: %s %s", action, poolName)
	body := fmt.Sprintf("Norn capacity plan `%s`\n\nDigest: `%s`\n\nThis pull request changes desired infrastructure only. Provider and state credentials remain in the protected runner.", planID, planDigest)
	if noDesiredChange {
		body = fmt.Sprintf("Norn capacity plan `%s`\n\nDigest: `%s`\n\nDesired topology is already exactly the proposed configuration. This pull request adds the immutable Norn review receipt only; it does not manufacture a topology change. Provider and state credentials remain in the protected runner.", planID, planDigest)
	}
	var response struct {
		Number  int    `json:"number"`
		HTMLURL string `json:"html_url"`
		State   string `json:"state"`
	}
	err = c.request(ctx, token, http.MethodPost, c.repoPath("/pulls"), map[string]any{"title": title, "head": branch, "base": c.cfg.DefaultBranch, "body": body, "maintainer_can_modify": false}, &response)
	if err != nil {
		return nil, err
	}
	return &PullRequest{Number: response.Number, URL: response.HTMLURL, Branch: branch, State: response.State}, nil
}

// ResolveApprovedPlan pins the successful protected plan workflow and its
// review artifact before a dispatch is persisted. Callers must not rediscover
// a moving main branch after this binding is created.
func (c *Client) ResolveApprovedPlan(ctx context.Context, planID, fleetEnvironment string) (*Dispatch, error) {
	if fleetEnvironment != c.fleetRoot() {
		return nil, fmt.Errorf("requested fleet environment is not the configured fleet root")
	}
	token, err := c.installationToken(ctx, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"})
	if err != nil {
		return nil, err
	}
	return c.resolveApprovedPlan(ctx, token, planID, fleetEnvironment)
}

// DispatchBoundPlan dispatches or recovers exactly one server-persisted
// approval binding. The nonce is generated by Norn for this one request and
// never returned or persisted in raw form.
func (c *Client) DispatchBoundPlan(ctx context.Context, planID, fleetEnvironment string, allowDestructive bool, approved *Dispatch, nonce string) (*Dispatch, error) {
	return c.dispatchBoundPlan(ctx, planID, fleetEnvironment, allowDestructive, approved, nonce, "")
}

// DispatchBoundScaleUpPlan binds the separate protected owner approval to the
// signed dispatch reservation before any GitHub write.
func (c *Client) DispatchBoundScaleUpPlan(ctx context.Context, planID, fleetEnvironment string, allowDestructive bool, approved *Dispatch, nonce string, approvalRunID int64) (*Dispatch, error) {
	if approved == nil || approvalRunID < 0 || (approvalRunID > 0 && (fleetEnvironment != "disposable/fleet/nyc3" || c.cfg.PilotRunID == "")) {
		return nil, fmt.Errorf("scale-up approval run ID is invalid for this Fleet root")
	}
	bound := *approved
	bound.ScaleUpApprovalRunID = approvalRunID
	result, err := c.dispatchBoundPlan(ctx, planID, fleetEnvironment, allowDestructive, &bound, nonce, "")
	if result != nil {
		result.ScaleUpApprovalRunID = approvalRunID
	}
	return result, err
}

// DispatchBoundExternalMacPlan transmits the canonical owner-approval digest
// alongside the transient nonce. The raw approval never enters Norn.
func (c *Client) DispatchBoundExternalMacPlan(ctx context.Context, planID, fleetEnvironment string, allowDestructive bool, approved *Dispatch, nonce, approvalEnvelopeSHA256 string) (*Dispatch, error) {
	if !sha256Re.MatchString(approvalEnvelopeSHA256) {
		return nil, fmt.Errorf("dispatch approval digest is invalid")
	}
	return c.dispatchBoundPlan(ctx, planID, fleetEnvironment, allowDestructive, approved, nonce, approvalEnvelopeSHA256)
}

func (c *Client) dispatchBoundPlan(ctx context.Context, planID, fleetEnvironment string, allowDestructive bool, approved *Dispatch, nonce, approvalEnvelopeSHA256 string) (*Dispatch, error) {
	if fleetEnvironment != c.fleetRoot() {
		return nil, fmt.Errorf("requested fleet environment is not the configured fleet root")
	}
	if approved == nil || approved.PlanRunID <= 0 || !sha256Re.MatchString(approved.PlanSHA) || !commitSHARe.MatchString(approved.ApprovedHeadSHA) || !dispatchNonceRe.MatchString(nonce) || approved.PilotRunID != c.cfg.PilotRunID {
		return nil, fmt.Errorf("dispatch binding is invalid")
	}
	token, err := c.installationToken(ctx, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDispatchPreSubmit, err)
	}
	appActor, err := c.appActorLogin(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDispatchPreSubmit, err)
	}
	if approved.RunID > 0 {
		existing, getErr := c.getApplyRun(ctx, token, approved.RunID)
		if getErr != nil {
			return nil, getErr
		}
		if approved.URL != "" && existing.HTMLURL != approved.URL {
			return nil, fmt.Errorf("persisted GitHub apply run URL does not match its protected binding")
		}
		if verifyErr := c.verifyApplyRun(existing, planID, fleetEnvironment, approved, nonce, appActor); verifyErr != nil {
			return nil, verifyErr
		}
		return &Dispatch{RunID: existing.ID, RunAttempt: existing.RunAttempt, URL: existing.HTMLURL, PlanRunID: approved.PlanRunID, PlanSHA: approved.PlanSHA, ApprovedHeadSHA: approved.ApprovedHeadSHA, PilotRunID: approved.PilotRunID, Existing: true}, nil
	}
	if existing, findErr := c.findApplyRun(ctx, token, planID, fleetEnvironment, approved, nonce, appActor); findErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrDispatchPreSubmit, findErr)
	} else if existing != nil {
		existing.Existing = true
		return existing, nil
	}
	var response struct {
		WorkflowRunID int64  `json:"workflow_run_id"`
		HTMLURL       string `json:"html_url"`
	}
	inputs := map[string]string{
		"fleet_environment": fleetEnvironment,
		"plan_run_id":       fmt.Sprintf("%d", approved.PlanRunID),
		"plan_sha256":       approved.PlanSHA,
		"norn_plan_id":      planID,
		"allow_destructive": fmt.Sprintf("%t", allowDestructive),
		"dispatch_nonce":    nonce,
	}
	if approved.ScaleUpApprovalRunID > 0 {
		inputs["scale_up_approval_run_id"] = strconv.FormatInt(approved.ScaleUpApprovalRunID, 10)
	}
	if c.cfg.PilotRunID != "" {
		inputs["pilot_run_id"] = c.cfg.PilotRunID
		if approvalEnvelopeSHA256 != "" {
			inputs["approval_envelope_sha256"] = approvalEnvelopeSHA256
		}
	}
	err = c.request(ctx, token, http.MethodPost, c.repoPath("/actions/workflows/"+url.PathEscape(c.cfg.ApplyWorkflow)+"/dispatches"), map[string]any{
		"ref":                c.cfg.DefaultBranch,
		"return_run_details": true,
		"inputs":             inputs,
	}, &response)
	if err != nil {
		if apiErr := new(apiError); errors.As(err, &apiErr) && apiErr.Status >= 400 && apiErr.Status < 500 {
			return nil, fmt.Errorf("%w: %v", ErrDispatchPreSubmit, err)
		}
		return c.recoverSubmittedDispatch(ctx, token, planID, fleetEnvironment, approved, nonce, appActor)
	}
	if response.WorkflowRunID <= 0 || !canonicalWorkflowURL(c.cfg.Repository, response.WorkflowRunID, response.HTMLURL) {
		return c.recoverSubmittedDispatch(ctx, token, planID, fleetEnvironment, approved, nonce, appActor)
	}
	run, err := c.getApplyRun(ctx, token, response.WorkflowRunID)
	if err != nil {
		return c.recoverSubmittedDispatch(ctx, token, planID, fleetEnvironment, approved, nonce, appActor)
	}
	if err := c.verifyApplyRun(run, planID, fleetEnvironment, approved, nonce, appActor); err != nil {
		return c.recoverSubmittedDispatch(ctx, token, planID, fleetEnvironment, approved, nonce, appActor)
	}
	return &Dispatch{RunID: response.WorkflowRunID, RunAttempt: run.RunAttempt, URL: response.HTMLURL, PlanRunID: approved.PlanRunID, PlanSHA: approved.PlanSHA, ApprovedHeadSHA: approved.ApprovedHeadSHA, PilotRunID: approved.PilotRunID}, nil
}

// RerunBoundExternalMacPlan spends the sole retry for an already-bound
// workflow run. It never dispatches a new workflow and returns ambiguity for
// every outcome that cannot be proved by observing this exact run attempt.
func (c *Client) RerunBoundExternalMacPlan(ctx context.Context, planID, fleetEnvironment string, allowDestructive bool, approved *Dispatch, nonceHash, approvalEnvelopeSHA256 string, runID int64, previousAttempt int) (*Dispatch, error) {
	if err := c.CheckBoundExternalMacRerunEligibility(ctx, planID, fleetEnvironment, approved, nonceHash, approvalEnvelopeSHA256, runID, previousAttempt); err != nil {
		return nil, err
	}
	token, err := c.installationToken(ctx, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"})
	if err != nil {
		return nil, ErrDispatchAmbiguous
	}
	appActor, err := c.appActorLogin(ctx)
	if err != nil {
		return nil, ErrDispatchAmbiguous
	}
	if err := c.request(ctx, token, http.MethodPost, c.repoPath(fmt.Sprintf("/actions/runs/%d/rerun", runID)), map[string]bool{"enable_debug_logging": false}, nil); err != nil {
		return nil, ErrDispatchAmbiguous
	}
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 && c.pause != nil {
			c.pause(time.Duration(attempt) * 25 * time.Millisecond)
		}
		observed, getErr := c.getApplyRun(ctx, token, runID)
		if getErr != nil {
			return nil, ErrDispatchAmbiguous
		}
		if verifyErr := c.verifyApplyRunByNonceHash(observed, planID, fleetEnvironment, approved, nonceHash, appActor); verifyErr != nil {
			return nil, ErrDispatchAmbiguous
		}
		if observed.RunAttempt == previousAttempt+1 {
			return &Dispatch{RunID: observed.ID, RunAttempt: observed.RunAttempt, URL: observed.HTMLURL, PlanRunID: approved.PlanRunID, PlanSHA: approved.PlanSHA, ApprovedHeadSHA: approved.ApprovedHeadSHA, PilotRunID: approved.PilotRunID, Existing: true}, nil
		}
	}
	return nil, ErrDispatchAmbiguous
}

// CheckBoundExternalMacRerunEligibility performs only the conclusive
// pre-submit checks. Callers use it before taking the durable rerun fence so
// a known ineligible run does not get mistaken for an ambiguous submission.
func (c *Client) CheckBoundExternalMacRerunEligibility(ctx context.Context, planID, fleetEnvironment string, approved *Dispatch, nonceHash, approvalEnvelopeSHA256 string, runID int64, previousAttempt int) error {
	if fleetEnvironment != c.fleetRoot() || approved == nil || approved.PlanRunID <= 0 || !sha256Re.MatchString(approved.PlanSHA) || !commitSHARe.MatchString(approved.ApprovedHeadSHA) || !sha256Re.MatchString(nonceHash) || !sha256Re.MatchString(approvalEnvelopeSHA256) || runID <= 0 || previousAttempt <= 0 || approved.PilotRunID != c.cfg.PilotRunID {
		return ErrRerunIneligible
	}
	token, err := c.installationToken(ctx, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"})
	if err != nil {
		return ErrDispatchAmbiguous
	}
	appActor, err := c.appActorLogin(ctx)
	if err != nil {
		return ErrDispatchAmbiguous
	}
	run, err := c.getApplyRun(ctx, token, runID)
	if err != nil {
		return ErrDispatchAmbiguous
	}
	if err := c.verifyApplyRunByNonceHash(run, planID, fleetEnvironment, approved, nonceHash, appActor); err != nil {
		return ErrRerunIneligible
	}
	if run.RunAttempt != previousAttempt || run.Status != "completed" || (run.Conclusion != "failure" && run.Conclusion != "cancelled" && run.Conclusion != "timed_out") {
		return ErrRerunIneligible
	}
	return nil
}

// RecoverBoundExternalMacRerun is lookup-only recovery for a rerun whose POST
// response was lost. It must never be replaced with RerunBoundExternalMacPlan:
// that would issue a second GitHub rerun from an ambiguous durable fence.
func (c *Client) RecoverBoundExternalMacRerun(ctx context.Context, planID, fleetEnvironment string, approved *Dispatch, nonceHash string, runID int64, previousAttempt int) (*Dispatch, error) {
	if fleetEnvironment != c.fleetRoot() || approved == nil || approved.PlanRunID <= 0 || !sha256Re.MatchString(approved.PlanSHA) || !commitSHARe.MatchString(approved.ApprovedHeadSHA) || !sha256Re.MatchString(nonceHash) || runID <= 0 || previousAttempt <= 0 || approved.PilotRunID != c.cfg.PilotRunID {
		return nil, ErrDispatchAmbiguous
	}
	token, err := c.installationToken(ctx, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"})
	if err != nil {
		return nil, ErrDispatchAmbiguous
	}
	appActor, err := c.appActorLogin(ctx)
	if err != nil {
		return nil, ErrDispatchAmbiguous
	}
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 && c.pause != nil {
			c.pause(time.Duration(attempt) * 25 * time.Millisecond)
		}
		observed, getErr := c.getApplyRun(ctx, token, runID)
		if getErr != nil || c.verifyApplyRunByNonceHash(observed, planID, fleetEnvironment, approved, nonceHash, appActor) != nil {
			return nil, ErrDispatchAmbiguous
		}
		if observed.RunAttempt == previousAttempt+1 {
			return &Dispatch{RunID: observed.ID, RunAttempt: observed.RunAttempt, URL: observed.HTMLURL, PlanRunID: approved.PlanRunID, PlanSHA: approved.PlanSHA, ApprovedHeadSHA: approved.ApprovedHeadSHA, PilotRunID: approved.PilotRunID, Existing: true}, nil
		}
	}
	return nil, ErrDispatchAmbiguous
}

// RecoverBoundPlan performs lookup-only recovery of a dispatch whose POST may
// have succeeded before Norn lost its response or crashed.  The durable
// binding intentionally retains only nonceHash, so candidates are selected by
// parsing their exact run title and comparing hashes in constant time.  This
// method never creates a GitHub workflow dispatch.
func (c *Client) RecoverBoundPlan(ctx context.Context, planID, fleetEnvironment string, approved *Dispatch, nonceHash string) (*Dispatch, error) {
	if fleetEnvironment != c.fleetRoot() || approved == nil || approved.PlanRunID <= 0 || !sha256Re.MatchString(approved.PlanSHA) || !commitSHARe.MatchString(approved.ApprovedHeadSHA) || !sha256Re.MatchString(nonceHash) || approved.PilotRunID != c.cfg.PilotRunID {
		return nil, recoveryFailure("binding")
	}
	token, err := c.installationToken(ctx, map[string]string{"actions": "read"})
	if err != nil {
		return nil, recoveryFailure("installation-token")
	}
	appActor, err := c.appActorLogin(ctx)
	if err != nil {
		return nil, recoveryFailure("app-actor")
	}
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 && c.pause != nil {
			c.pause(time.Duration(attempt) * 25 * time.Millisecond)
		}
		found, findErr := c.findApplyRunByNonceHash(ctx, token, planID, fleetEnvironment, approved, nonceHash, appActor)
		if findErr != nil {
			var stage *DispatchRecoveryFailure
			if errors.As(findErr, &stage) {
				return nil, stage
			}
			return nil, recoveryFailure("run-lookup")
		}
		if found != nil {
			found.Existing = true
			return found, nil
		}
	}
	return nil, recoveryFailure("zero-matches")
}

// ReconcileFailedPlanVerification proves that a nonce-bound disposable Fleet
// apply failed at the pre-provider plan-run identity barrier. This is strictly
// lookup-only: it never returns a Dispatch and can only justify canceling the
// reservation as verified-no-write. Normal successful/replay recovery remains
// governed by RecoverBoundPlan's exact approved-HEAD check.
func (c *Client) ReconcileFailedPlanVerification(ctx context.Context, planID, fleetEnvironment string, allowDestructive bool, approved *Dispatch, nonceHash string) (*Reconciliation, error) {
	if fleetEnvironment != "disposable/fleet/nyc3" || approved == nil || approved.PlanRunID <= 0 || !sha256Re.MatchString(approved.PlanSHA) || !commitSHARe.MatchString(approved.ApprovedHeadSHA) || !sha256Re.MatchString(nonceHash) || approved.PilotRunID != c.cfg.PilotRunID || !pilotRunIDRe.MatchString(approved.PilotRunID) {
		return nil, ErrDispatchAmbiguous
	}
	token, err := c.installationToken(ctx, map[string]string{"actions": "read"})
	if err != nil {
		return nil, ErrDispatchAmbiguous
	}
	actor, err := c.appActorLogin(ctx)
	if err != nil {
		return nil, ErrDispatchAmbiguous
	}
	var runs struct {
		WorkflowRuns []struct {
			ID int64 `json:"id"`
		} `json:"workflow_runs"`
	}
	query := "?event=workflow_dispatch&branch=" + url.QueryEscape(c.cfg.DefaultBranch) + "&per_page=100"
	if err := c.request(ctx, token, http.MethodGet, c.repoPath("/actions/workflows/"+url.PathEscape(c.cfg.ApplyWorkflow)+"/runs"+query), nil, &runs); err != nil {
		return nil, ErrDispatchAmbiguous
	}
	var matched *applyRun
	var nonce string
	for _, listed := range runs.WorkflowRuns {
		candidate, err := c.getApplyRun(ctx, token, listed.ID)
		if err != nil {
			return nil, ErrDispatchAmbiguous
		}
		environment, candidatePlanID, candidateNonce, ok := parseApplyRunDisplayTitle(candidate.DisplayTitle, c.cfg.PilotRunID)
		if !ok || environment != fleetEnvironment || candidatePlanID != planID {
			continue
		}
		candidateHash := sha256.Sum256([]byte(candidateNonce))
		if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(candidateHash[:])), []byte(nonceHash)) != 1 {
			continue
		}
		if matched != nil {
			return nil, ErrDispatchAmbiguous
		}
		matched, nonce = candidate, candidateNonce
	}
	if matched == nil || matched.HeadSHA == approved.ApprovedHeadSHA {
		return nil, ErrDispatchAmbiguous
	}
	if !c.verifyFailedPlanVerificationRun(matched, planID, fleetEnvironment, allowDestructive, approved, nonce, actor) {
		return nil, ErrDispatchAmbiguous
	}
	if err := c.verifyFailedPlanVerificationJobs(ctx, token, matched.ID); err != nil {
		return nil, ErrDispatchAmbiguous
	}
	latest, err := c.getApplyRun(ctx, token, matched.ID)
	if err != nil || !c.verifyFailedPlanVerificationRun(latest, planID, fleetEnvironment, allowDestructive, approved, nonce, actor) || latest.RunAttempt != matched.RunAttempt || latest.HeadSHA != matched.HeadSHA || latest.Status != matched.Status || latest.Conclusion != matched.Conclusion {
		return nil, ErrDispatchAmbiguous
	}
	return &Reconciliation{Outcome: "verified-no-write"}, nil
}

func (c *Client) verifyFailedPlanVerificationRun(run *applyRun, planID, fleetEnvironment string, allowDestructive bool, approved *Dispatch, nonce, appActor string) bool {
	if run == nil || approved == nil || run.RunAttempt != 1 || run.Status != "completed" || run.Conclusion != "failure" ||
		!canonicalWorkflowURL(c.cfg.Repository, run.ID, run.HTMLURL) || run.Repository.FullName != c.cfg.Repository ||
		run.Event != "workflow_dispatch" || run.HeadBranch != c.cfg.DefaultBranch || !commitSHARe.MatchString(run.HeadSHA) || run.HeadSHA == approved.ApprovedHeadSHA ||
		!workflowPathMatches(run.Path, c.cfg.ApplyWorkflow, c.cfg.DefaultBranch) || (run.Name != "apply" && run.Name != run.DisplayTitle) ||
		run.Actor.Type != "Bot" || run.Actor.Login != appActor || run.DisplayTitle != applyRunDisplayTitle(fleetEnvironment, c.cfg.PilotRunID, planID, nonce) {
		return false
	}
	expected := map[string]string{
		"fleet_environment":        fleetEnvironment,
		"pilot_run_id":             approved.PilotRunID,
		"plan_run_id":              strconv.FormatInt(approved.PlanRunID, 10),
		"plan_sha256":              approved.PlanSHA,
		"norn_plan_id":             planID,
		"dispatch_nonce":           nonce,
		"allow_destructive":        strconv.FormatBool(allowDestructive),
		"approval_envelope_sha256": "",
	}
	if len(run.Inputs) != len(expected) {
		return false
	}
	for key, value := range expected {
		if run.Inputs[key] != value {
			return false
		}
	}
	return true
}

type workflowJobSnapshot struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Steps      []struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	} `json:"steps"`
}

func (c *Client) verifyFailedPlanVerificationJobs(ctx context.Context, token string, runID int64) error {
	var response struct {
		TotalCount int                   `json:"total_count"`
		Jobs       []workflowJobSnapshot `json:"jobs"`
	}
	if err := c.request(ctx, token, http.MethodGet, c.repoPath(fmt.Sprintf("/actions/runs/%d/jobs?filter=latest&per_page=100", runID)), nil, &response); err != nil || response.TotalCount != 2 || len(response.Jobs) != 2 {
		return ErrDispatchAmbiguous
	}
	var admission, apply *workflowJobSnapshot
	for index := range response.Jobs {
		job := &response.Jobs[index]
		switch job.Name {
		case "pilot_admission":
			if admission != nil {
				return ErrDispatchAmbiguous
			}
			admission = job
		case "apply":
			if apply != nil {
				return ErrDispatchAmbiguous
			}
			apply = job
		default:
			return ErrDispatchAmbiguous
		}
	}
	if admission == nil || apply == nil || admission.Status != "completed" || admission.Conclusion != "success" || apply.Status != "completed" || apply.Conclusion != "failure" {
		return ErrDispatchAmbiguous
	}
	if len(admission.Steps) != 2 || admission.Steps[0].Name != "Require selected admission runner" {
		return ErrDispatchAmbiguous
	}
	for _, step := range admission.Steps {
		if step.Status != "completed" || step.Conclusion != "success" {
			return ErrDispatchAmbiguous
		}
	}
	barrier := "Verify the approved plan workflow run"
	readOnlyBefore := map[string]bool{
		"Reject GitHub workflow reruns":                          false,
		"Require exact protected pilot effect runner":            true,
		"Validate manual approval inputs":                        true,
		"Checkout":                                               true,
		"Prepare pinned disposable provider inventory runtime":   true,
		"Validate selected Fleet topology before provider apply": true,
	}
	foundBarrier := false
	seen := map[string]bool{}
	for _, step := range apply.Steps {
		if step.Name == barrier {
			if foundBarrier || step.Status != "completed" || step.Conclusion != "failure" {
				return ErrDispatchAmbiguous
			}
			foundBarrier = true
			continue
		}
		if !foundBarrier {
			requiredSuccess, known := readOnlyBefore[step.Name]
			if !known || seen[step.Name] || step.Status != "completed" || (step.Conclusion != "success" && step.Conclusion != "skipped") || (requiredSuccess && step.Conclusion != "success") || (!requiredSuccess && step.Conclusion != "skipped") {
				return ErrDispatchAmbiguous
			}
			seen[step.Name] = true
		} else if step.Status != "completed" || step.Conclusion != "skipped" {
			return ErrDispatchAmbiguous
		}
	}
	for name := range readOnlyBefore {
		if !seen[name] {
			return ErrDispatchAmbiguous
		}
	}
	if !foundBarrier {
		return ErrDispatchAmbiguous
	}
	return nil
}

func (c *Client) recoverSubmittedDispatch(ctx context.Context, token, planID, fleetEnvironment string, approved *Dispatch, nonce, appActor string) (*Dispatch, error) {
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 && c.pause != nil {
			c.pause(time.Duration(attempt) * 25 * time.Millisecond)
		}
		found, err := c.findApplyRun(ctx, token, planID, fleetEnvironment, approved, nonce, appActor)
		if err == nil && found != nil {
			found.Existing = true
			return found, nil
		}
	}
	return nil, ErrDispatchAmbiguous
}

func (c *Client) resolveApprovedPlan(ctx context.Context, token, planID, fleetEnvironment string) (*Dispatch, error) {
	pr, err := c.findPullRequest(ctx, token, "norn/plan-"+planID)
	if err != nil || pr == nil || !pr.Merged {
		return nil, ErrNotReady
	}
	var pulls struct {
		MergeCommitSHA string `json:"merge_commit_sha"`
		MergedAt       string `json:"merged_at"`
	}
	if err := c.requestWithVersion(ctx, token, http.MethodGet, c.repoPath(fmt.Sprintf("/pulls/%d", pr.Number)), nil, &pulls, pullMergeCommitAPIVersion); err != nil || pulls.MergedAt == "" || pulls.MergeCommitSHA == "" {
		return nil, ErrNotReady
	}
	// Disposable apply requires an explicitly dispatched plan. Other Fleet
	// environments ordinarily consume the protected push plan from the PR merge.
	planEvent := "push"
	if fleetEnvironment == "disposable/fleet/nyc3" || fleetEnvironment == "disposable/external-mac/nyc3" {
		planEvent = "workflow_dispatch"
	}
	// The interrupted staging database already exists outside the Fleet state.
	// Its import plan is a protected manual run, bound to the exact merged
	// single-target review receipt and the import-only plan summary.
	if fleetEnvironment == "staging/nyc3" {
		target, targetErr := c.databaseAdoptionReceiptTarget(ctx, token, planID, pulls.MergeCommitSHA)
		if targetErr == nil {
			return c.findApprovedPlanRun(ctx, token, pulls.MergeCommitSHA, fleetEnvironment, "workflow_dispatch", target)
		}
	}
	return c.findApprovedPlanRun(ctx, token, pulls.MergeCommitSHA, fleetEnvironment, planEvent, "")
}

func (c *Client) findApprovedPlanRun(ctx context.Context, token, mergeSHA, fleetEnvironment, planEvent, adoptionTarget string) (*Dispatch, error) {
	// GitHub's full 100-run response can exceed the bounded JSON read.
	const pageSize, maxPages = 25, 4
	for page := 1; page <= maxPages; page++ {
		var runs struct {
			WorkflowRuns []struct {
				ID         int64  `json:"id"`
				HeadSHA    string `json:"head_sha"`
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
			} `json:"workflow_runs"`
		}
		query := fmt.Sprintf("?event=%s&branch=%s&status=success&per_page=%d&page=%d", planEvent, url.QueryEscape(c.cfg.DefaultBranch), pageSize, page)
		if err := c.request(ctx, token, http.MethodGet, c.repoPath("/actions/workflows/"+url.PathEscape(c.cfg.PlanWorkflow)+"/runs"+query), nil, &runs); err != nil {
			return nil, err
		}
		for _, run := range runs.WorkflowRuns {
			if run.HeadSHA != mergeSHA || run.Status != "completed" || run.Conclusion != "success" {
				continue
			}
			if adoptionTarget != "" {
				full, fullErr := c.getApplyRun(ctx, token, run.ID)
				if fullErr != nil || full.RunAttempt != 1 || full.Event != "workflow_dispatch" || full.HeadBranch != c.cfg.DefaultBranch || full.HeadSHA != mergeSHA || !workflowPathMatches(full.Path, c.cfg.PlanWorkflow, c.cfg.DefaultBranch) {
					continue
				}
			}
			planSHA, artifactErr := c.planArtifactSHA(ctx, token, run.ID, fleetEnvironment)
			if artifactErr == nil && (adoptionTarget == "" || c.databaseAdoptionPlanSummary(ctx, token, run.ID, fleetEnvironment, adoptionTarget) == nil) {
				return &Dispatch{PlanRunID: run.ID, PlanSHA: planSHA, ApprovedHeadSHA: mergeSHA, PilotRunID: c.cfg.PilotRunID}, nil
			}
		}
		if len(runs.WorkflowRuns) < pageSize {
			break
		}
	}
	return nil, ErrNotReady
}

func (c *Client) databaseAdoptionReceiptTarget(ctx context.Context, token, planID, mergeSHA string) (string, error) {
	if !planIDRe.MatchString(planID) || !commitSHARe.MatchString(mergeSHA) {
		return "", ErrNotReady
	}
	raw, _, err := c.getContentAt(ctx, token, ".norn/fleet-plan-receipts/"+planID+".json", mergeSHA)
	if err != nil || len(raw) > 8192 {
		return "", ErrNotReady
	}
	var receipt struct {
		SchemaVersion          string `json:"schemaVersion"`
		PlanID                 string `json:"planID"`
		Action                 string `json:"action"`
		NodePool               string `json:"nodePool"`
		ProtectedApplyPrestate struct {
			ProviderTargetID    string `json:"providerTargetId"`
			ProviderTargetState string `json:"providerTargetState"`
		} `json:"protectedApplyPrestate"`
		ProtectedApplyTransitionRule struct {
			ProviderTargetState string `json:"providerTargetState"`
			StateChange         string `json:"stateChange"`
		} `json:"protectedApplyTransitionRule"`
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.SchemaVersion != "norn.fleet-plan-review-receipt/v2" || receipt.PlanID != planID || receipt.Action != "reconcile" || receipt.NodePool != "control" || !planIDRe.MatchString(receipt.ProtectedApplyPrestate.ProviderTargetID) || receipt.ProtectedApplyPrestate.ProviderTargetState != "present" || receipt.ProtectedApplyTransitionRule.ProviderTargetState != "present" || receipt.ProtectedApplyTransitionRule.StateChange != "write" {
		return "", ErrNotReady
	}
	return receipt.ProtectedApplyPrestate.ProviderTargetID, nil
}

func (c *Client) databaseAdoptionPlanSummary(ctx context.Context, token string, runID int64, environment, target string) error {
	var artifacts struct {
		Artifacts []struct {
			ID      int64  `json:"id"`
			Name    string `json:"name"`
			Expired bool   `json:"expired"`
		} `json:"artifacts"`
	}
	if err := c.request(ctx, token, http.MethodGet, c.repoPath(fmt.Sprintf("/actions/runs/%d/artifacts", runID)), nil, &artifacts); err != nil {
		return err
	}
	name := fmt.Sprintf("fleet-plan-%s-%d", strings.ReplaceAll(environment, "/", "-"), runID)
	var id int64
	for _, artifact := range artifacts.Artifacts {
		if artifact.Name == name {
			if id != 0 || artifact.Expired {
				return ErrNotReady
			}
			id = artifact.ID
		}
	}
	if id <= 0 {
		return ErrNotReady
	}
	archive, err := c.requestBytes(ctx, token, c.repoPath(fmt.Sprintf("/actions/artifacts/%d/zip", id)), 16<<20)
	if err != nil {
		return err
	}
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return ErrNotReady
	}
	var summary *zip.File
	for _, file := range reader.File {
		if !safeArtifactEntry(file.Name) {
			return ErrNotReady
		}
		if file.Name == "fleet-plan-summary.json" {
			if summary != nil || file.FileInfo().IsDir() || file.UncompressedSize64 > 64<<10 {
				return ErrNotReady
			}
			summary = file
		}
	}
	if summary == nil {
		return ErrNotReady
	}
	opened, err := summary.Open()
	if err != nil {
		return ErrNotReady
	}
	raw, err := io.ReadAll(io.LimitReader(opened, 64<<10+1))
	_ = opened.Close()
	if err != nil || len(raw) > 64<<10 {
		return ErrNotReady
	}
	var value struct {
		Destructive      bool                `json:"destructive"`
		CreatedNodeCount int                 `json:"createdNodeCount"`
		Imports          map[string]string   `json:"imports"`
		Changes          map[string][]string `json:"changes"`
	}
	if json.Unmarshal(raw, &value) != nil || value.Destructive || value.CreatedNodeCount != 0 || len(value.Imports) != 1 || len(value.Changes) != 3 {
		return ErrNotReady
	}
	cluster := `module.application_databases.digitalocean_database_cluster.database["application-postgres"]`
	db := `module.application_databases.digitalocean_database_db.database["application-postgres"]`
	firewall := `module.application_databases.digitalocean_database_firewall.database["application-postgres"]`
	if value.Imports[cluster] != target || !reflect.DeepEqual(value.Changes, map[string][]string{cluster: {"import"}, db: {"create"}, firewall: {"create"}}) {
		return ErrNotReady
	}
	return nil
}

func (c *Client) planArtifactSHA(ctx context.Context, token string, runID int64, fleetEnvironment string) (string, error) {
	var artifacts struct {
		Artifacts []struct {
			ID      int64  `json:"id"`
			Name    string `json:"name"`
			Expired bool   `json:"expired"`
		} `json:"artifacts"`
	}
	if err := c.request(ctx, token, http.MethodGet, c.repoPath(fmt.Sprintf("/actions/runs/%d/artifacts", runID)), nil, &artifacts); err != nil {
		return "", err
	}
	matching := []int{}
	for index, artifact := range artifacts.Artifacts {
		if artifact.Name == fmt.Sprintf("fleet-plan-%s-%d", strings.ReplaceAll(fleetEnvironment, "/", "-"), runID) {
			matching = append(matching, index)
		}
	}
	if len(matching) != 1 || artifacts.Artifacts[matching[0]].Expired {
		return "", ErrNotReady
	}
	for _, index := range matching {
		artifact := artifacts.Artifacts[index]
		archive, err := c.requestBytes(ctx, token, c.repoPath(fmt.Sprintf("/actions/artifacts/%d/zip", artifact.ID)), 16<<20)
		if err != nil {
			return "", err
		}
		reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return "", err
		}
		var candidate, pilotRun *zip.File
		for _, file := range reader.File {
			if !safeArtifactEntry(file.Name) {
				return "", ErrNotReady
			}
			if file.Name == "pilot-run-id.txt" {
				if pilotRun != nil || file.FileInfo().IsDir() || file.UncompressedSize64 > 128 {
					return "", ErrNotReady
				}
				pilotRun = file
				continue
			}
			if file.Name != "fleet-plan.sha256" {
				continue
			}
			if candidate != nil || file.FileInfo().IsDir() || file.UncompressedSize64 > 256 {
				return "", ErrNotReady
			}
			candidate = file
		}
		if c.cfg.PilotRunID != "" && pilotRun == nil {
			return "", ErrNotReady
		}
		if pilotRun != nil {
			opened, openErr := pilotRun.Open()
			if openErr != nil {
				return "", openErr
			}
			value, readErr := io.ReadAll(io.LimitReader(opened, 129))
			_ = opened.Close()
			pilot := strings.TrimSpace(string(value))
			if readErr != nil || (c.cfg.PilotRunID != "" && pilot != c.cfg.PilotRunID) || (c.cfg.PilotRunID == "" && pilot != "") {
				return "", ErrNotReady
			}
		}
		if candidate != nil {
			file := candidate
			opened, openErr := file.Open()
			if openErr != nil {
				return "", openErr
			}
			value, readErr := io.ReadAll(io.LimitReader(opened, 257))
			_ = opened.Close()
			sha := strings.TrimSpace(string(value))
			if readErr == nil && sha256Re.MatchString(sha) {
				return sha, nil
			}
		}
	}
	return "", ErrNotReady
}

func (c *Client) findApplyRun(ctx context.Context, token, planID, fleetEnvironment string, approved *Dispatch, nonce, appActor string) (*Dispatch, error) {
	var runs struct {
		WorkflowRuns []applyRun `json:"workflow_runs"`
	}
	query := "?event=workflow_dispatch&branch=" + url.QueryEscape(c.cfg.DefaultBranch) + "&per_page=100"
	if err := c.request(ctx, token, http.MethodGet, c.repoPath("/actions/workflows/"+url.PathEscape(c.cfg.ApplyWorkflow)+"/runs"+query), nil, &runs); err != nil {
		return nil, err
	}
	var match *Dispatch
	for _, listed := range runs.WorkflowRuns {
		if c.verifyApplyRunIdentity(&listed, approved, appActor) != nil || listed.DisplayTitle != applyRunDisplayTitle(fleetEnvironment, c.cfg.PilotRunID, planID, nonce) {
			continue
		}
		candidate, err := c.getApplyRun(ctx, token, listed.ID)
		if err != nil {
			return nil, err
		}
		if approved.ScaleUpApprovalRunID > 0 && candidate.DisplayTitle == applyRunDisplayTitle(fleetEnvironment, c.cfg.PilotRunID, planID, nonce) && candidate.Inputs["scale_up_approval_run_id"] != strconv.FormatInt(approved.ScaleUpApprovalRunID, 10) {
			return nil, ErrDispatchAmbiguous
		}
		if err := c.verifyApplyRun(candidate, planID, fleetEnvironment, approved, nonce, appActor); err == nil {
			if match != nil {
				return nil, ErrDispatchAmbiguous
			}
			match = &Dispatch{RunID: candidate.ID, RunAttempt: candidate.RunAttempt, URL: candidate.HTMLURL, PlanRunID: approved.PlanRunID, PlanSHA: approved.PlanSHA, ApprovedHeadSHA: approved.ApprovedHeadSHA, PilotRunID: approved.PilotRunID}
		}
	}
	return match, nil
}

func (c *Client) findApplyRunByNonceHash(ctx context.Context, token, planID, fleetEnvironment string, approved *Dispatch, nonceHash, appActor string) (*Dispatch, error) {
	var runs struct {
		WorkflowRuns []applyRun `json:"workflow_runs"`
	}
	query := "?event=workflow_dispatch&branch=" + url.QueryEscape(c.cfg.DefaultBranch) + "&per_page=100"
	if err := c.request(ctx, token, http.MethodGet, c.repoPath("/actions/workflows/"+url.PathEscape(c.cfg.ApplyWorkflow)+"/runs"+query), nil, &runs); err != nil {
		return nil, recoveryFailure("run-list")
	}
	var match *Dispatch
	for _, listed := range runs.WorkflowRuns {
		if c.verifyApplyRunIdentity(&listed, approved, appActor) != nil {
			continue
		}
		environment, candidatePlanID, candidateNonce, ok := parseApplyRunDisplayTitle(listed.DisplayTitle, c.cfg.PilotRunID)
		if !ok || environment != fleetEnvironment || candidatePlanID != planID {
			continue
		}
		candidateHash := sha256.Sum256([]byte(candidateNonce))
		if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(candidateHash[:])), []byte(nonceHash)) != 1 {
			continue
		}
		candidate, err := c.getApplyRun(ctx, token, listed.ID)
		if err != nil {
			return nil, recoveryFailure("run-fetch")
		}
		if err := c.verifyApplyRunByNonceHash(candidate, planID, fleetEnvironment, approved, nonceHash, appActor); err != nil {
			continue
		}
		// A completed failed or cancelled run is not a recovered dispatch.
		// Leave it to the exact-run reconciler, which may still be unable to
		// prove whether the workflow's cleanup had provider effects.
		if candidate.Status == "completed" && candidate.Conclusion != "success" {
			continue
		}
		if match != nil {
			return nil, recoveryFailure("multiple-matches")
		}
		match = &Dispatch{RunID: candidate.ID, RunAttempt: candidate.RunAttempt, URL: candidate.HTMLURL, PlanRunID: approved.PlanRunID, PlanSHA: approved.PlanSHA, ApprovedHeadSHA: approved.ApprovedHeadSHA, PilotRunID: approved.PilotRunID}
	}
	return match, nil
}

type applyRun struct {
	ID           int64             `json:"id"`
	HTMLURL      string            `json:"html_url"`
	Event        string            `json:"event"`
	HeadSHA      string            `json:"head_sha"`
	HeadBranch   string            `json:"head_branch"`
	Path         string            `json:"path"`
	Name         string            `json:"name"`
	DisplayTitle string            `json:"display_title"`
	Status       string            `json:"status"`
	Conclusion   string            `json:"conclusion"`
	RunAttempt   int               `json:"run_attempt"`
	UpdatedAt    string            `json:"updated_at"`
	Inputs       map[string]string `json:"inputs"`
	Repository   struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Actor struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"actor"`
}

// PilotApplyReconciliation reports that only the approved target apply was
// skipped. The always-run SSH cleanup can itself mutate a firewall, so this
// result explicitly leaves whole-provider effects unknown.
type PilotApplyReconciliation struct {
	SchemaVersion        string `json:"schemaVersion"`
	Outcome              string `json:"outcome"`
	RunID                int64  `json:"runId"`
	ApplyJobID           int64  `json:"applyJobId"`
	ApprovedPlanRunID    int64  `json:"approvedPlanRunId"`
	ApprovedPlanSHA256   string `json:"approvedPlanSha256"`
	TargetApply          string `json:"targetApply"`
	RunnerSSHCleanup     string `json:"runnerSshCleanup"`
	WholeProviderEffects string `json:"wholeProviderEffects"`
}

type reconciliationStep struct {
	Number     int    `json:"number"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

type reconciliationJob struct {
	ID          int64                `json:"id"`
	RunID       int64                `json:"run_id"`
	RunAttempt  int                  `json:"run_attempt"`
	HeadSHA     string               `json:"head_sha"`
	Name        string               `json:"name"`
	Status      string               `json:"status"`
	Conclusion  string               `json:"conclusion"`
	StartedAt   string               `json:"started_at"`
	CompletedAt string               `json:"completed_at"`
	RunnerID    int64                `json:"runner_id"`
	RunnerName  string               `json:"runner_name"`
	Labels      []string             `json:"labels"`
	Steps       []reconciliationStep `json:"steps"`
}

type reconciliationSnapshot struct {
	Run     applyRun
	Jobs    []reconciliationJob
	RawRun  []byte
	RawJobs []byte
}

const (
	observedPilotRunID       = int64(37893727725)
	observedPilotPlanRunID   = int64(37893643367)
	observedPilotApplyJobID  = int64(113700233233)
	observedPilotAdmissionID = int64(113700210905)
	observedPilotPlanID      = "0586dc87-bbe6-421b-8e8e-49f7e2a43699"
	observedPilotNonce       = "a5f90addbc28cafc28e42aa58edd28ed13bdf7b5771f17e0814c2857f422a9c8"
	observedPilotHeadSHA     = "55d3472f808cb1ca066e4b658aaa0ef1e182fff3"
	observedPilotPlanSHA     = "676fd1f48f7e06e73821d9a4e94810ab8473491a8868a4d6553b2d182eac68cb"
	observedPilotTitle       = "Apply disposable/fleet/nyc3 pilot pilot261006c Norn plan " + observedPilotPlanID + " nonce " + observedPilotNonce
	observedPilotRunnerName  = "norn-pilot-pilot261006c-runner"
	observedPilotRepository  = "antiartificial/norn-fleet"
)

// ReconcileObservedPilotApply accepts only the one observed nonce-bound pilot
// run. It verifies the approved artifact and immutable protected run, then
// double-fetches canonical run/job snapshots and rejects any change. The
// target provider apply was skipped. Cleanup failed during console evaluation,
// before its plan/apply commands. This classifies workflow provider-resource
// mutation only; it does not substitute for independent provider readback.
// GitHub's run REST representation omits dispatch inputs (inputs:null); the
// protected workflow's exact successful input-validation and artifact-binding
// steps plus Norn's persisted nonce hash and the immutable run title provide
// that binding. When REST does return inputs, they must match the full set.
func (c *Client) ReconcileObservedPilotApply(ctx context.Context, planID, fleetEnvironment string, allowDestructive bool, approved *Dispatch, nonceHash string) (*PilotApplyReconciliation, error) {
	observedNonceSHA := sha256.Sum256([]byte(observedPilotNonce))
	if fleetEnvironment != "disposable/fleet/nyc3" || planID != observedPilotPlanID || !allowDestructive || !sha256Re.MatchString(nonceHash) || subtle.ConstantTimeCompare([]byte(nonceHash), []byte(hex.EncodeToString(observedNonceSHA[:]))) != 1 || approved == nil || approved.PlanRunID != observedPilotPlanRunID || approved.PlanSHA != observedPilotPlanSHA || approved.ApprovedHeadSHA != observedPilotHeadSHA || approved.PilotRunID != "pilot261006c" {
		return nil, fmt.Errorf("pilot apply reconciliation binding is not the observed immutable run")
	}
	if c.cfg.Repository != observedPilotRepository || c.cfg.PilotRunID != "pilot261006c" || c.cfg.ConfigPath != "environments/disposable/fleet/nyc3/cluster.yaml" || fleetEnvironment != c.fleetRoot() {
		return nil, fmt.Errorf("pilot reconciliation is unavailable outside the exact disposable Fleet root")
	}
	token, err := c.installationToken(ctx, map[string]string{"actions": "read", "contents": "read"})
	if err != nil {
		return nil, err
	}
	planRun, err := c.getApplyRun(ctx, token, approved.PlanRunID)
	if err != nil || planRun.ID != approved.PlanRunID || !canonicalWorkflowURL(c.cfg.Repository, planRun.ID, planRun.HTMLURL) || planRun.Event != "workflow_dispatch" || planRun.Name != "plan" || planRun.Status != "completed" || planRun.Conclusion != "success" || planRun.HeadBranch != c.cfg.DefaultBranch || planRun.HeadSHA != approved.ApprovedHeadSHA || !workflowPathMatches(planRun.Path, "plan.yml", c.cfg.DefaultBranch) || planRun.RunAttempt != 1 {
		return nil, fmt.Errorf("approved pilot plan run no longer matches its immutable binding")
	}
	artifactSHA, err := c.planArtifactSHA(ctx, token, approved.PlanRunID, fleetEnvironment)
	if err != nil || artifactSHA != approved.PlanSHA {
		return nil, fmt.Errorf("approved pilot plan artifact no longer matches its immutable binding")
	}
	first, err := c.pilotReconciliationSnapshot(ctx, token, observedPilotRunID)
	if err != nil {
		return nil, err
	}
	second, err := c.pilotReconciliationSnapshot(ctx, token, observedPilotRunID)
	if err != nil {
		return nil, err
	}
	if !reflect.DeepEqual(first, second) {
		return nil, fmt.Errorf("pilot apply run or job snapshot changed during reconciliation")
	}
	if err := verifyObservedPilotApplySnapshot(first, c.cfg.Repository, c.cfg.DefaultBranch, planID, fleetEnvironment, nonceHash, approved); err != nil {
		return nil, err
	}
	return &PilotApplyReconciliation{
		SchemaVersion: "norn.fleet-github-pilot-apply-reconciliation/v1",
		Outcome:       "verified-no-provider-resource-apply",
		RunID:         observedPilotRunID, ApplyJobID: observedPilotApplyJobID,
		ApprovedPlanRunID: approved.PlanRunID, ApprovedPlanSHA256: approved.PlanSHA,
		TargetApply: "skipped", RunnerSSHCleanup: "console-failed-before-cleanup-plan-apply",
		WholeProviderEffects: "no-workflow-provider-resource-mutation-evidenced",
	}, nil
}

func (c *Client) pilotReconciliationSnapshot(ctx context.Context, token string, runID int64) (reconciliationSnapshot, error) {
	var snapshot reconciliationSnapshot
	var rawRun json.RawMessage
	if err := c.request(ctx, token, http.MethodGet, c.repoPath(fmt.Sprintf("/actions/runs/%d", runID)), nil, &rawRun); err != nil {
		return snapshot, err
	}
	if err := json.Unmarshal(rawRun, &snapshot.Run); err != nil {
		return snapshot, err
	}
	var err error
	snapshot.RawRun, err = canonicalJSON(rawRun)
	if err != nil {
		return snapshot, err
	}
	var jobs struct {
		TotalCount int                 `json:"total_count"`
		Jobs       []reconciliationJob `json:"jobs"`
	}
	var rawJobs json.RawMessage
	if err := c.request(ctx, token, http.MethodGet, c.repoPath(fmt.Sprintf("/actions/runs/%d/jobs?per_page=100", runID)), nil, &rawJobs); err != nil {
		return snapshot, err
	}
	if err := json.Unmarshal(rawJobs, &jobs); err != nil {
		return snapshot, err
	}
	if jobs.TotalCount != len(jobs.Jobs) {
		return snapshot, fmt.Errorf("pilot apply jobs are incomplete")
	}
	snapshot.Jobs = jobs.Jobs
	snapshot.RawJobs, err = canonicalJSON(rawJobs)
	if err != nil {
		return snapshot, err
	}
	return snapshot, nil
}

func canonicalJSON(raw []byte) ([]byte, error) {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func verifyObservedPilotApplySnapshot(snapshot reconciliationSnapshot, repository, branch, planID, fleetEnvironment, nonceHash string, approved *Dispatch) error {
	run := snapshot.Run
	if approved == nil || run.ID != observedPilotRunID || !canonicalWorkflowURL(repository, run.ID, run.HTMLURL) || run.Repository.FullName != observedPilotRepository || run.Event != "workflow_dispatch" || run.HeadBranch != branch || run.HeadSHA != observedPilotHeadSHA || run.Path != ".github/workflows/apply.yml" || (run.Name != "apply" && run.Name != run.DisplayTitle) || run.RunAttempt != 1 || run.Status != "completed" || run.Conclusion != "cancelled" || run.DisplayTitle != observedPilotTitle || planID != observedPilotPlanID || fleetEnvironment != "disposable/fleet/nyc3" || approved.PlanRunID != observedPilotPlanRunID || approved.PlanSHA != observedPilotPlanSHA || approved.ApprovedHeadSHA != observedPilotHeadSHA || approved.PilotRunID != "pilot261006c" || run.Actor.Type != "Bot" || run.Actor.Login != "norn-fleet-pilot-antiartificial[bot]" {
		return fmt.Errorf("GitHub apply run does not match the observed immutable cancelled run")
	}
	runNonceSHA := sha256.Sum256([]byte(observedPilotNonce))
	if subtle.ConstantTimeCompare([]byte(nonceHash), []byte(hex.EncodeToString(runNonceSHA[:]))) != 1 {
		return fmt.Errorf("GitHub apply run title does not match Norn's protected nonce hash")
	}
	if err := verifyObservedPilotApplyInputs(run.Inputs); err != nil {
		return err
	}
	if len(snapshot.Jobs) != 2 {
		return fmt.Errorf("GitHub apply run has an unexpected job set")
	}
	var admission, apply *reconciliationJob
	for i := range snapshot.Jobs {
		job := &snapshot.Jobs[i]
		if job.RunID != run.ID || job.RunAttempt != 1 || job.Status != "completed" || job.CompletedAt == "" || job.StartedAt == "" || job.RunnerID != 229 || job.RunnerName != observedPilotRunnerName || !reflect.DeepEqual(job.Labels, []string{"self-hosted", "norn-fleet-protected", "norn-pilot-pilot261006c", "Linux"}) {
			return fmt.Errorf("GitHub apply job identity is not the observed immutable runner")
		}
		switch job.Name {
		case "pilot_admission":
			if admission != nil || job.ID != observedPilotAdmissionID || job.Conclusion != "success" {
				return fmt.Errorf("GitHub admission job is not the exact successful admission")
			}
			admission = job
		case "apply":
			if apply != nil || job.ID != observedPilotApplyJobID || job.Conclusion != "cancelled" {
				return fmt.Errorf("GitHub apply job is not the exact cancelled apply")
			}
			apply = job
		default:
			return fmt.Errorf("GitHub apply run has an unexpected job")
		}
	}
	if admission == nil || apply == nil {
		return fmt.Errorf("GitHub apply run is missing an admission or apply job")
	}
	if !reflect.DeepEqual(admission.Steps, observedPilotAdmissionSteps()) {
		return fmt.Errorf("GitHub admission steps do not match the exact successful runner admission")
	}
	if !reflect.DeepEqual(apply.Steps, observedPilotApplySteps()) {
		return fmt.Errorf("GitHub apply steps do not match the exact failed-gate/cancelled-cleanup outcome")
	}
	return nil
}

func verifyObservedPilotApplyInputs(inputs map[string]string) error {
	// GitHub's Actions REST run response currently serializes dispatch inputs as
	// null. In that case the exact protected validation/artifact-binding steps
	// and the nonce-bound run title are the observable workflow evidence. A
	// present object must still match the complete expected input set.
	if inputs == nil {
		return nil
	}
	expected := map[string]string{
		"fleet_environment":        "disposable/fleet/nyc3",
		"pilot_run_id":             "pilot261006c",
		"plan_run_id":              fmt.Sprintf("%d", observedPilotPlanRunID),
		"plan_sha256":              observedPilotPlanSHA,
		"norn_plan_id":             observedPilotPlanID,
		"dispatch_nonce":           observedPilotNonce,
		"allow_destructive":        "true",
		"approval_envelope_sha256": "",
	}
	if len(inputs) != len(expected) {
		return fmt.Errorf("GitHub apply inputs do not match the exact approved artifact binding")
	}
	for key, value := range expected {
		if inputs[key] != value {
			return fmt.Errorf("GitHub apply inputs do not match the exact approved artifact binding")
		}
	}
	return nil
}

func observedPilotAdmissionSteps() []reconciliationStep {
	return []reconciliationStep{
		{1, "Set up job", "completed", "success"},
		{2, "Require selected admission runner", "completed", "success"},
		{3, "Run set -euo pipefail", "completed", "success"},
		{4, "Complete job", "completed", "success"},
	}
}

func observedPilotApplySteps() []reconciliationStep {
	return []reconciliationStep{
		{1, "Set up job", "completed", "success"},
		{2, "Reject GitHub workflow reruns", "completed", "skipped"},
		{3, "Require exact protected pilot effect runner", "completed", "success"},
		{4, "Validate manual approval inputs", "completed", "success"},
		{5, "Run actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683", "completed", "success"},
		{6, "Configure protected macOS Python trust", "completed", "skipped"},
		{7, "Prepare pinned external-Mac Python runtime", "completed", "skipped"},
		{8, "Authenticate admitted owner Mac and active runner before effects", "completed", "skipped"},
		{9, "Prepare pinned disposable provider inventory runtime", "completed", "success"},
		{10, "Validate selected Fleet topology before provider apply", "completed", "success"},
		{11, "Prove runner access to a configured Droplet SSH key", "completed", "skipped"},
		{12, "Verify the approved plan workflow run", "completed", "success"},
		{13, "Download approved review artifact", "completed", "success"},
		{14, "Bind approved pilot artifact to exact dispatch run", "completed", "success"},
		{15, "Run opentofu/setup-opentofu@9d84900f3238fab8cd84ce47d658d25dd008be2f", "completed", "success"},
		{16, "Preflight disposable Fleet runner inputs", "completed", "success"},
		{17, "Bind disposable target to exact run config before provider access", "completed", "success"},
		{18, "Bind external-Mac root, runner, live price approval, and five node keys", "completed", "skipped"},
		{19, "Prove pre-issued disposable public ingress TLS before provider apply", "completed", "failure"},
		{20, "Prove exact disposable precreate provider absence", "completed", "skipped"},
		{21, "Require hands-off reconciliation configuration", "completed", "skipped"},
		{22, "Collect fresh empty external-Mac inventory immediately before first create", "completed", "skipped"},
		{23, "Prove external-Mac state and lock are absent before first provider apply", "completed", "skipped"},
		{24, "Record verified pre-create external-Mac registry boundaries", "completed", "skipped"},
		{25, "Initialize locked provider selections and remote state", "completed", "success"},
		{26, "Revalidate temporary runner SSH route against current state", "completed", "skipped"},
		{27, "Re-create and bind the approved plan", "completed", "skipped"},
		{28, "Classify and bind a staged contraction", "completed", "skipped"},
		{29, "Consume external-Mac owner approval before recovery authority", "completed", "skipped"},
		{30, "Persist recovery binding before provider mutation", "completed", "skipped"},
		{31, "Run actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02", "completed", "skipped"},
		{32, "Run actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02", "completed", "skipped"},
		{33, "Verify external-Mac ACL immediately before durable attempt", "completed", "skipped"},
		{34, "Start durable Fleet runner attempt", "completed", "skipped"},
		{35, "Create contraction identity receipt before any node fencing", "completed", "skipped"},
		{36, "Persist contraction identity receipt before provider deletion", "completed", "skipped"},
		{37, "Prove headroom, readiness, and drain before deletion", "completed", "skipped"},
		{38, "Apply verified plan", "completed", "skipped"},
		{39, "Resume node configuration, enrollment, and assurance", "completed", "skipped"},
		{40, "Close temporary runner SSH after bootstrap or failure", "completed", "failure"},
		{41, "Prove the external-Mac controller reaches all enrolled Tailscale identities", "completed", "skipped"},
		{42, "Close and authenticate first-bootstrap SSH after external-Mac enrollment", "completed", "skipped"},
		{43, "Record non-secret evidence", "completed", "success"},
		{44, "Admit the separately executed disposable MySQL workload", "completed", "skipped"},
		{45, "Run actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02", "completed", "success"},
		{46, "Run actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02", "completed", "skipped"},
		{92, "Post Run actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683", "completed", "success"},
		{93, "Complete job", "completed", "success"},
	}
}

func (c *Client) getApplyRun(ctx context.Context, token string, runID int64) (*applyRun, error) {
	if runID <= 0 {
		return nil, fmt.Errorf("GitHub workflow run ID is invalid")
	}
	var run applyRun
	if err := c.request(ctx, token, http.MethodGet, c.repoPath(fmt.Sprintf("/actions/runs/%d", runID)), nil, &run); err != nil {
		return nil, err
	}
	return &run, nil
}

func (c *Client) verifyApplyRun(run *applyRun, planID, fleetEnvironment string, approved *Dispatch, nonce, appActor string) error {
	if err := c.verifyApplyRunIdentity(run, approved, appActor); err != nil {
		return err
	}
	if approved.ScaleUpApprovalRunID > 0 && run.Inputs["scale_up_approval_run_id"] != strconv.FormatInt(approved.ScaleUpApprovalRunID, 10) {
		return fmt.Errorf("GitHub apply run has a different scale-up approval")
	}
	if run.DisplayTitle != applyRunDisplayTitle(fleetEnvironment, c.cfg.PilotRunID, planID, nonce) {
		return fmt.Errorf("GitHub apply run does not carry the dispatch nonce")
	}
	return nil
}

func (c *Client) verifyApplyRunByNonceHash(run *applyRun, planID, fleetEnvironment string, approved *Dispatch, nonceHash, appActor string) error {
	if approved != nil && approved.ScaleUpApprovalRunID > 0 && run != nil && run.Inputs["scale_up_approval_run_id"] != strconv.FormatInt(approved.ScaleUpApprovalRunID, 10) {
		return fmt.Errorf("GitHub apply run has a different scale-up approval")
	}
	if err := c.verifyApplyRunIdentity(run, approved, appActor); err != nil {
		return err
	}
	environment, candidatePlanID, candidateNonce, ok := parseApplyRunDisplayTitle(run.DisplayTitle, c.cfg.PilotRunID)
	if !ok || environment != fleetEnvironment || candidatePlanID != planID {
		return fmt.Errorf("GitHub apply run does not carry the protected dispatch identity")
	}
	candidateHash := sha256.Sum256([]byte(candidateNonce))
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(candidateHash[:])), []byte(nonceHash)) != 1 {
		return fmt.Errorf("GitHub apply run does not carry the protected dispatch nonce")
	}
	return nil
}

func (c *Client) verifyApplyRunIdentity(run *applyRun, approved *Dispatch, appActor string) error {
	if run == nil || approved == nil || approved.PilotRunID != c.cfg.PilotRunID || !canonicalWorkflowURL(c.cfg.Repository, run.ID, run.HTMLURL) || run.Event != "workflow_dispatch" || run.HeadBranch != c.cfg.DefaultBranch || run.HeadSHA != approved.ApprovedHeadSHA || !workflowPathMatches(run.Path, c.cfg.ApplyWorkflow, c.cfg.DefaultBranch) || (run.Name != "apply" && run.Name != run.DisplayTitle) || run.Actor.Type != "Bot" || run.Actor.Login != appActor {
		return fmt.Errorf("GitHub apply run does not match the protected dispatch identity")
	}
	return nil
}

func applyRunDisplayTitle(fleetEnvironment, pilotRunID, planID, nonce string) string {
	if pilotRunID != "" {
		return fmt.Sprintf(pilotApplyRunDisplayTitleFormat, fleetEnvironment, pilotRunID, planID, nonce)
	}
	return fmt.Sprintf(applyRunDisplayTitleFormat, fleetEnvironment, planID, nonce)
}

func parseApplyRunDisplayTitle(value, pilotRunID string) (environment, planID, nonce string, ok bool) {
	const planMarker = " Norn plan "
	const nonceMarker = " nonce "
	if !strings.HasPrefix(value, "Apply ") {
		return "", "", "", false
	}
	value = strings.TrimPrefix(value, "Apply ")
	marker := " pilot " + planMarker
	if pilotRunID != "" {
		marker = " pilot " + pilotRunID + planMarker
	}
	environment, rest, found := strings.Cut(value, marker)
	if !found || environment == "" {
		return "", "", "", false
	}
	planID, nonce, found = strings.Cut(rest, nonceMarker)
	if !found || planID == "" || !dispatchNonceRe.MatchString(nonce) {
		return "", "", "", false
	}
	return environment, planID, nonce, true
}

func workflowPathMatches(value, workflow, defaultBranch string) bool {
	want := ".github/workflows/" + workflow
	if value == want {
		return true
	}
	base, ref, found := strings.Cut(value, "@")
	return found && base == want && (ref == defaultBranch || ref == "refs/heads/"+defaultBranch)
}

func (c *Client) appActorLogin(ctx context.Context) (string, error) {
	now := c.now().UTC()
	key, err := c.privateKey()
	if err != nil {
		return "", err
	}
	claims := jwt.MapClaims{"iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": c.cfg.AppID}
	appJWT, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(key)
	if err != nil {
		return "", fmt.Errorf("sign GitHub App JWT: %w", err)
	}
	var app struct {
		Slug string `json:"slug"`
	}
	if err := c.requestWithAuth(ctx, appJWT, http.MethodGet, "/app", nil, &app); err != nil || !regexp.MustCompile(`^[A-Za-z0-9-]+$`).MatchString(app.Slug) {
		return "", fmt.Errorf("GitHub App identity is unavailable")
	}
	return app.Slug + "[bot]", nil
}

func canonicalWorkflowURL(repository string, runID int64, value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil || parsed.Scheme != "https" || parsed.Host != "github.com" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return false
	}
	return parsed.Path == "/"+repository+fmt.Sprintf("/actions/runs/%d", runID)
}

func safeArtifactEntry(name string) bool {
	if name == "" || strings.HasPrefix(name, "/") || strings.HasPrefix(name, ".") || strings.Contains(name, "\\\\") || path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func (c *Client) fleetRoot() string {
	if c.cfg.PilotRunID != "" {
		root, _ := RunBoundFleetRoot(c.cfg.ConfigPath) // New validates this configuration.
		return root
	}
	return c.cfg.Environment + "/nyc3"
}

func (c *Client) findPullRequest(ctx context.Context, token, branch string) (*PullRequest, error) {
	owner := strings.SplitN(c.cfg.Repository, "/", 2)[0]
	query := "?state=all&head=" + url.QueryEscape(owner+":"+branch) + "&base=" + url.QueryEscape(c.cfg.DefaultBranch) + "&per_page=10"
	var pulls []struct {
		Number   int    `json:"number"`
		HTMLURL  string `json:"html_url"`
		State    string `json:"state"`
		MergedAt string `json:"merged_at"`
		Head     struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := c.request(ctx, token, http.MethodGet, c.repoPath("/pulls"+query), nil, &pulls); err != nil {
		return nil, err
	}
	if len(pulls) == 0 {
		return nil, nil
	}
	return &PullRequest{Number: pulls[0].Number, URL: pulls[0].HTMLURL, Branch: branch, State: pulls[0].State, Merged: pulls[0].MergedAt != "", HeadSHA: pulls[0].Head.SHA, HeadBranch: pulls[0].Head.Ref, BaseBranch: pulls[0].Base.Ref, Title: pulls[0].Title, Body: pulls[0].Body}, nil
}

func (c *Client) getRef(ctx context.Context, token, branch string) (string, error) {
	var response struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.request(ctx, token, http.MethodGet, c.repoPath("/git/ref/heads/"+url.PathEscape(branch)), nil, &response); err != nil {
		return "", err
	}
	return response.Object.SHA, nil
}

func (c *Client) createRef(ctx context.Context, token, branch, sha string) (bool, error) {
	err := c.request(ctx, token, http.MethodPost, c.repoPath("/git/refs"), map[string]string{"ref": "refs/heads/" + branch, "sha": sha}, nil)
	if apiErr := new(apiError); errors.As(err, &apiErr) && apiErr.Status == http.StatusUnprocessableEntity {
		return false, nil
	}
	return err == nil, err
}

func (c *Client) getContent(ctx context.Context, token, ref string) ([]byte, string, error) {
	return c.getContentAt(ctx, token, c.cfg.ConfigPath, ref)
}

func (c *Client) getContentAt(ctx context.Context, token, repoPath, ref string) ([]byte, string, error) {
	var response struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
		SHA      string `json:"sha"`
		Size     int64  `json:"size"`
	}
	endpoint := c.repoPath("/contents/"+escapePath(repoPath)) + "?ref=" + url.QueryEscape(ref)
	if err := c.request(ctx, token, http.MethodGet, endpoint, nil, &response); err != nil {
		return nil, "", err
	}
	if response.Encoding != "base64" || response.Size > 64<<10 {
		return nil, "", fmt.Errorf("fleet document response is invalid or too large")
	}
	content, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(response.Content, "\n", ""))
	return content, response.SHA, err
}

func (c *Client) putContent(ctx context.Context, token, branch, sha, message string, content []byte) error {
	return c.putContentAt(ctx, token, c.cfg.ConfigPath, branch, sha, message, content)
}

func (c *Client) putContentAt(ctx context.Context, token, repoPath, branch, sha, message string, content []byte) error {
	payload := map[string]string{"message": message, "content": base64.StdEncoding.EncodeToString(content), "branch": branch}
	if sha != "" {
		payload["sha"] = sha
	}
	return c.request(ctx, token, http.MethodPut, c.repoPath("/contents/"+escapePath(repoPath)), payload, nil)
}

func protectedPlanReviewReceipt(plan *fleet.CapacityPlan) bool {
	return plan != nil && (plan.ProtectedApplyPrestate != nil || plan.ProtectedApplyTransitionRule != nil ||
		plan.ProtectedFleetApplyPrestate != nil || plan.ProtectedFleetApplyRule != nil)
}

// planReviewReceipt creates the deterministic, plan-ID-addressed review
// receipt. It is the only diff for a no-op plan and accompanies a protected
// plan's topology change so its provider/state transition contract is reviewed
// with the signed capacity plan.
func planReviewReceipt(planID, planDigest, sourceDigest, poolName, action string, proposed fleet.NodePool, temporaryRunnerSSH *bool, capacityPlan *fleet.CapacityPlan) (string, []byte, error) {
	if !planIDRe.MatchString(planID) || !strings.HasPrefix(planDigest, "sha256:") || !strings.HasPrefix(sourceDigest, "sha256:") || !sha256Re.MatchString(strings.TrimPrefix(planDigest, "sha256:")) || !sha256Re.MatchString(strings.TrimPrefix(sourceDigest, "sha256:")) || poolName == "" || action == "" {
		return "", nil, fmt.Errorf("plan review receipt inputs are invalid")
	}
	if capacityPlan != nil && (capacityPlan.ID != planID || capacityPlan.Digest != planDigest || capacityPlan.SourceDigest != sourceDigest || capacityPlan.Pool != poolName || capacityPlan.Action != action || !reflect.DeepEqual(capacityPlan.Proposed, proposed) || !reflect.DeepEqual(capacityPlan.TemporaryRunnerSSH, temporaryRunnerSSH)) {
		return "", nil, fmt.Errorf("plan review receipt does not match capacity plan")
	}
	if capacityPlan != nil && (capacityPlan.ProtectedFleetApplyPrestate != nil || capacityPlan.ProtectedFleetApplyRule != nil) {
		form, err := capacityPlan.ProtectedTerminalForm()
		if err != nil || form != "whole-fleet" || !strings.HasPrefix(capacityPlan.Signature, "hmac-sha256:") || !sha256Re.MatchString(strings.TrimPrefix(capacityPlan.Signature, "hmac-sha256:")) {
			return "", nil, fmt.Errorf("whole-fleet plan review receipt is invalid")
		}
		receipt := struct {
			SchemaVersion      string                            `json:"schemaVersion"`
			PlanID             string                            `json:"planID"`
			PlanDigest         string                            `json:"planDigest"`
			PlanSignature      string                            `json:"planSignature"`
			SourceDigest       string                            `json:"sourceDigest"`
			NodePool           string                            `json:"nodePool"`
			Action             string                            `json:"action"`
			Proposed           fleet.NodePool                    `json:"proposed"`
			TemporaryRunnerSSH bool                              `json:"temporaryRunnerSSH"`
			ProtectedPrestate  fleet.ProtectedFleetApplyPrestate `json:"protectedFleetApplyPrestate"`
			ProtectedRule      fleet.ProtectedFleetApplyRule     `json:"protectedFleetApplyRule"`
		}{"norn.fleet-plan-review-receipt/v3", planID, planDigest,
			capacityPlan.Signature, sourceDigest, poolName, action, proposed,
			temporaryRunnerSSH != nil && *temporaryRunnerSSH,
			*capacityPlan.ProtectedFleetApplyPrestate, *capacityPlan.ProtectedFleetApplyRule}
		encoded, err := json.MarshalIndent(receipt, "", "  ")
		if err != nil {
			return "", nil, fmt.Errorf("encode whole-fleet plan review receipt: %w", err)
		}
		return ".norn/fleet-plan-receipts/" + strings.ToLower(planID) + ".json", append(encoded, '\n'), nil
	}
	if capacityPlan != nil && (capacityPlan.ProtectedApplyPrestate != nil || capacityPlan.ProtectedApplyTransitionRule != nil) {
		if capacityPlan.ProtectedApplyPrestate == nil || capacityPlan.ProtectedApplyTransitionRule == nil || !capacityPlan.ProtectedApplyPrestate.Valid() || !capacityPlan.ProtectedApplyTransitionRule.Valid() || !strings.HasPrefix(capacityPlan.Signature, "hmac-sha256:") || !sha256Re.MatchString(strings.TrimPrefix(capacityPlan.Signature, "hmac-sha256:")) {
			return "", nil, fmt.Errorf("protected plan review receipt is invalid")
		}
		receipt := struct {
			SchemaVersion                string                             `json:"schemaVersion"`
			PlanID                       string                             `json:"planID"`
			PlanDigest                   string                             `json:"planDigest"`
			PlanSignature                string                             `json:"planSignature"`
			SourceDigest                 string                             `json:"sourceDigest"`
			NodePool                     string                             `json:"nodePool"`
			Action                       string                             `json:"action"`
			Proposed                     fleet.NodePool                     `json:"proposed"`
			TemporaryRunnerSSH           bool                               `json:"temporaryRunnerSSH"`
			ProtectedApplyPrestate       fleet.ProtectedApplyPrestate       `json:"protectedApplyPrestate"`
			ProtectedApplyTransitionRule fleet.ProtectedApplyTransitionRule `json:"protectedApplyTransitionRule"`
		}{
			SchemaVersion:                "norn.fleet-plan-review-receipt/v2",
			PlanID:                       strings.ToLower(planID),
			PlanDigest:                   planDigest,
			PlanSignature:                capacityPlan.Signature,
			SourceDigest:                 sourceDigest,
			NodePool:                     poolName,
			Action:                       action,
			Proposed:                     proposed,
			TemporaryRunnerSSH:           temporaryRunnerSSH != nil && *temporaryRunnerSSH,
			ProtectedApplyPrestate:       *capacityPlan.ProtectedApplyPrestate,
			ProtectedApplyTransitionRule: *capacityPlan.ProtectedApplyTransitionRule,
		}
		encoded, err := json.MarshalIndent(receipt, "", "  ")
		if err != nil {
			return "", nil, fmt.Errorf("encode protected plan review receipt: %w", err)
		}
		return ".norn/fleet-plan-receipts/" + strings.ToLower(planID) + ".json", append(encoded, '\n'), nil
	}
	receipt := struct {
		SchemaVersion      string         `json:"schemaVersion"`
		PlanID             string         `json:"planID"`
		PlanDigest         string         `json:"planDigest"`
		SourceDigest       string         `json:"sourceDigest"`
		NodePool           string         `json:"nodePool"`
		Action             string         `json:"action"`
		Proposed           fleet.NodePool `json:"proposed"`
		TemporaryRunnerSSH bool           `json:"temporaryRunnerSSH"`
	}{
		SchemaVersion:      "norn.fleet-plan-review-receipt/v1",
		PlanID:             strings.ToLower(planID),
		PlanDigest:         planDigest,
		SourceDigest:       sourceDigest,
		NodePool:           poolName,
		Action:             action,
		Proposed:           proposed,
		TemporaryRunnerSSH: temporaryRunnerSSH != nil && *temporaryRunnerSSH,
	}
	encoded, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return "", nil, fmt.Errorf("encode plan review receipt: %w", err)
	}
	return ".norn/fleet-plan-receipts/" + strings.ToLower(planID) + ".json", append(encoded, '\n'), nil
}

func escapePath(value string) string {
	parts := strings.Split(value, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func (c *Client) installationToken(ctx context.Context, permissions map[string]string) (string, error) {
	cacheKey := permissionCacheKey(permissions)
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	now := c.now().UTC()
	if cached, ok := c.tokens[cacheKey]; ok && cached.reuseUntil.After(now) {
		return cached.value, nil
	}
	token, expiresAt, err := c.mintInstallationToken(ctx, permissions)
	if err != nil {
		return "", err
	}
	reuseUntil := expiresAt.Add(-2 * time.Minute)
	if ceiling := now.Add(10 * time.Minute); reuseUntil.After(ceiling) {
		reuseUntil = ceiling
	}
	c.tokens[cacheKey] = cachedToken{value: token, reuseUntil: reuseUntil}
	return token, nil
}

// IssueRepoReadToken mints a fresh GitHub App installation token for a host
// that must fetch the configured repository: restricted to that one
// repository and to contents:read only. It is never cached or shared (each
// call is one GitHub mint), and GitHub fixes its expiry at about one hour.
// The caller must not log or store the token.
func (c *Client) IssueRepoReadToken(ctx context.Context) (string, time.Time, error) {
	return c.mintInstallationToken(ctx, map[string]string{"contents": "read"})
}

// RevokeRepoReadToken revokes a token from IssueRepoReadToken that was never
// handed out (DELETE /installation/token, authenticated by the token itself).
func (c *Client) RevokeRepoReadToken(ctx context.Context, token string) error {
	return c.requestWithAuth(ctx, token, http.MethodDelete, "/installation/token", nil, nil)
}

// mintInstallationToken requests a token for the configured repository with
// exactly permissions and returns it with GitHub's expiry.
func (c *Client) mintInstallationToken(ctx context.Context, permissions map[string]string) (string, time.Time, error) {
	now := c.now().UTC()
	key, err := c.privateKey()
	if err != nil {
		return "", time.Time{}, err
	}
	claims := jwt.MapClaims{"iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": c.cfg.AppID}
	appJWT, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(key)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("sign GitHub App JWT: %w", err)
	}
	var response struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	body := map[string]any{"repositories": []string{strings.SplitN(c.cfg.Repository, "/", 2)[1]}, "permissions": permissions}
	endpoint := fmt.Sprintf("/app/installations/%d/access_tokens", c.cfg.InstallationID)
	if err := c.requestWithAuth(ctx, appJWT, http.MethodPost, endpoint, body, &response); err != nil {
		return "", time.Time{}, err
	}
	if response.Token == "" || !response.ExpiresAt.After(now.Add(time.Minute)) {
		return "", time.Time{}, fmt.Errorf("GitHub returned an invalid installation token")
	}
	return response.Token, response.ExpiresAt, nil
}

func permissionCacheKey(permissions map[string]string) string {
	keys := make([]string, 0, len(permissions))
	for key := range permissions {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var builder strings.Builder
	for _, key := range keys {
		builder.WriteString(key)
		builder.WriteByte('=')
		builder.WriteString(permissions[key])
		builder.WriteByte('\n')
	}
	return builder.String()
}

func (c *Client) privateKey() (*rsa.PrivateKey, error) {
	info, err := os.Lstat(c.cfg.PrivateKeyFile)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("GitHub App private key is unavailable")
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("GitHub App private key must not be group/world accessible")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != os.Getuid() {
		return nil, fmt.Errorf("GitHub App private key must be owned by the Norn process user")
	}
	pem, err := os.ReadFile(c.cfg.PrivateKeyFile)
	if err != nil || len(pem) > 64<<10 {
		return nil, fmt.Errorf("GitHub App private key is unreadable")
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM(pem)
	if err != nil {
		return nil, fmt.Errorf("GitHub App private key is invalid")
	}
	return key, nil
}

func (c *Client) request(ctx context.Context, token, method, endpoint string, body, response any) error {
	return c.requestWithAuth(ctx, token, method, endpoint, body, response)
}

func (c *Client) requestWithAuth(ctx context.Context, token, method, endpoint string, body, response any) error {
	return c.requestWithVersion(ctx, token, method, endpoint, body, response, apiVersion)
}

func (c *Client) requestWithVersion(ctx context.Context, token, method, endpoint string, body, response any, version string) error {
	return c.requestWithVersionAndLimit(ctx, token, method, endpoint, body, response, version, 1<<20)
}

func (c *Client) requestWithVersionAndLimit(ctx context.Context, token, method, endpoint string, body, response any, version string, responseLimit int64) error {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.APIBaseURL+endpoint, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("GitHub request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var problem struct {
			Message string `json:"message"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 32<<10)).Decode(&problem)
		if problem.Message == "" {
			problem.Message = http.StatusText(resp.StatusCode)
		}
		return &apiError{Status: resp.StatusCode, Message: problem.Message}
	}
	if response == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, responseLimit)).Decode(response); err != nil {
		return fmt.Errorf("decode GitHub response: %w", err)
	}
	return nil
}

func (c *Client) requestBytes(ctx context.Context, token, endpoint string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.APIBaseURL+endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", apiVersion)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("GitHub artifact exceeds size limit")
	}
	return data, err
}

func (c *Client) repoPath(suffix string) string {
	parts := strings.SplitN(c.cfg.Repository, "/", 2)
	return "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]) + suffix
}
