package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"norn/v2/api/config"
	"norn/v2/api/internal/launchadmission"
	"norn/v2/api/internal/launchapproval"
	cp "norn/v2/api/internal/launchcheckpoint"
	"norn/v2/api/internal/launchdispatch"
	"norn/v2/api/internal/launchexec"
	"norn/v2/api/internal/launchqueue"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/internal/launchservice"
)

const guestTarget = "local-guest"
const demoRepo = "https://github.com/example/norn-demo.git"

func localExecutorRoot(cfg *config.Config) string {
	if cfg == nil || cfg.IsFleetAuthorityOnly() || cfg.IsAppCatalogReadOnly() || cfg.Profile != "development" || cfg.EnvironmentID() != "development" || !net.ParseIP(cfg.BindAddr).IsLoopback() {
		return ""
	}
	return os.Getenv("NORN_LOCAL_EXECUTOR_DIR")
}

type localExecutor struct {
	root   string
	client *http.Client
}
type localGrant struct {
	ReviewID  string    `json:"reviewId"`
	Digest    string    `json:"digest"`
	Revision  string    `json:"revision"`
	Artifact  string    `json:"artifact"`
	Target    string    `json:"target"`
	Requester string    `json:"requester"`
	Baseline  string    `json:"baseline"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func newLocalExecutor(root string) (*localExecutor, error) {
	info, err := os.Lstat(root)
	if !filepath.IsAbs(root) || err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("local executor needs a private absolute directory")
	}
	socket := filepath.Join(root, "executor.sock")
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return &localExecutor{root, &http.Client{Transport: transport, Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

var artifactPatternLocal = regexp.MustCompile("^sha256:[0-9a-f]{64}$")
var revisionPatternLocal = regexp.MustCompile("^[a-f0-9]{40}$")

func (x *localExecutor) grant(actor string, v launchreview.Review) (localGrant, error) {
	var g localGrant
	if !launchID.MatchString(v.ID) {
		return g, errDeploymentNotFound
	}
	// Each guest and ledger belongs to a single requester, across clients.
	owner, err := os.ReadFile(filepath.Join(x.root, "requester"))
	if err != nil || string(owner) != actor {
		return g, errDeploymentNotFound
	}
	path := filepath.Join(x.root, v.ID+".json")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
		return g, errDeploymentNotFound
	}
	data, err := os.ReadFile(path)
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	intent := v.Scenario.Plan.Intent
	if err != nil || d.Decode(&g) != nil || d.Decode(new(any)) != io.EOF || g.ReviewID != v.ID || g.Requester != actor || g.Target != guestTarget || g.Digest != v.Digest || g.Revision != intent.Revision || !artifactPatternLocal.MatchString(g.Artifact) || !revisionPatternLocal.MatchString(g.Revision) || g.Baseline != "" && !revisionPatternLocal.MatchString(g.Baseline) || !time.Now().Before(g.ExpiresAt) || intent.Source != demoRepo || intent.Name != "orders" || intent.Environment != "local" || len(intent.Workloads) != 2 {
		return g, errDeploymentNotFound
	}
	return g, nil
}

func (x *localExecutor) call(ctx context.Context, path string, in, out any) error {
	method := "GET"
	var body io.Reader
	if in != nil {
		method = "POST"
		data, e := json.Marshal(in)
		if e != nil {
			return e
		}
		body = bytes.NewReader(data)
	}
	req, e := http.NewRequestWithContext(ctx, method, "http://executor"+path, body)
	if e != nil {
		return e
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, e := x.client.Do(req)
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return errors.New("local executor unavailable")
	}
	limit := 65536
	if path == "/events" {
		limit = 1 << 20
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, int64(limit+1)))
	if e != nil || len(b) > limit {
		return errors.New("invalid executor response")
	}
	return json.Unmarshal(b, out)
}

type guestCommand struct{ Action, OperationID, Revision, Artifact, Attempt string }

func (x *localExecutor) execute(ctx context.Context, actor string, v launchreview.Review, r launchapproval.Receipt, action, key, artifact string) (deploymentResult, error) {
	var zero deploymentResult
	grant, e := x.grant(actor, v)
	if e != nil {
		return zero, e
	}
	if action != "status" && artifact != grant.Artifact {
		return zero, errDeploymentConflict
	}
	ledger := filepath.Join(x.root, "dispatch")
	if e = os.MkdirAll(ledger, 0700); e != nil {
		return zero, e
	}
	command := guestCommand{Action: "status", Revision: grant.Revision, Artifact: grant.Artifact}
	var state cp.State
	if e = x.call(ctx, "/run", command, &state); e != nil {
		return zero, e
	}
	pending, e := launchdispatch.Pending(ledger)
	if e != nil && !errors.Is(e, launchdispatch.ErrBusy) {
		return zero, e
	}
	busy := errors.Is(e, launchdispatch.ErrBusy)
	matches := func(s cp.State) bool { return s.Active.Revision == grant.Revision && s.Active.Digest == grant.Artifact }
	needsRecovery := func(s cp.State) bool {
		return s.Retiring != (cp.Target{}) || s.Stage == "attention" || s.Pending != (cp.Target{})
	}
	available := func(s cp.State) bool { return !needsRecovery(s) && !matches(s) && s.Active.Revision == grant.Baseline }
	if state.Pending != (cp.Target{}) && (state.Pending.Revision != grant.Revision || state.Pending.Digest != grant.Artifact) {
		return zero, errDeploymentConflict
	}
	inventoryHold := func() string {
		var inv struct {
			FreeBytes, FreeMemoryBytes uint64
			ObservedAt                 time.Time
		}
		if e := x.call(ctx, "/inventory", nil, &inv); e != nil {
			return "inventory_unavailable"
		}
		now := time.Now()
		if inv.ObservedAt.After(now) {
			return "inventory_clock_skew"
		}
		if launchadmission.Check(launchadmission.Input{Review: v, Receipt: r, Revision: grant.Revision, Source: demoRepo, App: "orders", Actor: actor, Digest: grant.Artifact, LocalExecution: true, FreeBytes: inv.FreeBytes, FreeMemoryBytes: inv.FreeMemoryBytes, ObservedAt: inv.ObservedAt}, now) != nil {
			return "admission_hold"
		}
		return ""
	}
	if action != "status" {
		binding := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(actor+"|"+v.ID+"|"+v.Digest+"|"+grant.Artifact+"|"+action)))
		if busy {
			return zero, errDeploymentConflict
		}
		if action == "deploy" && available(state) && !pending {
			if !x.diagnose(ctx, "ready", state.Active.Revision).allowsDeploy() {
				return zero, errDeploymentConflict
			}
			if inventoryHold() != "" {
				return zero, errDeploymentConflict
			}
		}
		run := launchdispatch.Do
		if action == "recover" {
			run = launchdispatch.Recover
		}
		var dispatched string
		state, e = run(ctx, ledger, key, binding, func() (cp.State, error) {
			var current cp.State
			if err := x.call(ctx, "/run", command, &current); err != nil {
				return cp.State{}, err
			}
			fresh, grantErr := x.grant(actor, v)
			if current != state || grantErr != nil || fresh != grant {
				return cp.State{}, errDeploymentConflict
			}
			if action == "deploy" {
				if !available(current) || pending {
					return current, nil
				}
				accepted, err := launchqueue.Queue(ctx, filepath.Join(x.root, "queue"), v, r, grant.Artifact, key)
				if err != nil {
					return cp.State{}, err
				}
				command.OperationID = accepted.Operation.ID
				dispatched = command.OperationID
			} else if action == "recover" {
				if !pending && !needsRecovery(current) {
					return current, nil
				}
				// If the transport failed after completion, reconcile the saved
				// outcome without starting or removing another candidate.
				if !needsRecovery(current) {
					return current, nil
				}
				bound := current.Pending
				if bound == (cp.Target{}) {
					bound = current.Active
				}
				if bound.Revision != grant.Revision || bound.Digest != grant.Artifact {
					return cp.State{}, errDeploymentConflict
				}
				command.OperationID = bound.OperationID
				command.Attempt = strings.TrimSuffix(strings.TrimPrefix(bound.Endpoint, "norn-lab-shared-"), "-e")
			} else {
				return cp.State{}, errDeploymentConflict
			}
			command.Action = action
			if action == "deploy" {
				command.Attempt = fmt.Sprintf("%x", sha256.Sum256([]byte(binding+"|"+key)))[:16]
			}
			var result cp.State
			if err := x.call(ctx, "/run", command, &result); err != nil {
				return cp.State{}, err
			}
			if action == "deploy" && result.Stage == "verified" && (!matches(result) || result.Active.OperationID != command.OperationID) {
				return cp.State{}, errDeploymentConflict
			}
			return result, nil
		})
		if e != nil && dispatched != "" && os.Getenv("NORN_LOCAL_AUTO_REPAIR") == "1" {
			go x.observeDispatch(actor, v, grant, ledger, key, binding, dispatched)
		}
		if errors.Is(e, launchdispatch.ErrConflict) || errors.Is(e, launchdispatch.ErrBusy) {
			return zero, errDeploymentConflict
		}
		if e != nil {
			return zero, e
		}
		pending = false
	}
	result := deploymentResult{ReviewID: v.ID, Digest: v.Digest, Revision: grant.Revision, Artifact: grant.Artifact, Target: guestTarget, Status: "ready", OperationID: r.OperationID, ActiveRevision: state.Active.Revision, CanDeploy: available(state) && !pending && !busy}
	if state.AttemptRevision == grant.Revision && state.AttemptID != "" {
		result.OperationID = state.AttemptID
	}
	if !state.UpdatedAt.IsZero() {
		result.ObservedAt = state.UpdatedAt.UTC().Format(time.RFC3339Nano)
	}
	switch {
	case busy:
		result.Status = "running"
	case pending || needsRecovery(state):
		result.Status = "attention"
		if state.Pending.OperationID != "" {
			result.OperationID = state.Pending.OperationID
		}
		result.CanRecover = true
	case matches(state):
		result.Status = "verified"
		result.OperationID = state.Active.OperationID
	case !available(state):
		result.Status = "blocked"
		result.Reason = "baseline_changed"
	case state.AttemptRevision == grant.Revision && (state.Stage == "rolled-back" || state.Stage == "blocked"):
		result.Status = state.Stage
	}
	if result.Status == "rolled-back" || result.Status == "attention" || result.Status == "blocked" {
		switch state.Reason {
		case "worker_canary_failed", "endpoint_verification_failed", "candidate_start_failed", "candidate_cleanup_failed", "rollback_verification_failed", "interrupted_attempt":
			result.Reason = state.Reason
		}
	}
	// Read history only for the authorized revision. A missing audit trail
	// must never prompt a fresh mutation after a transport failure.
	if !busy && !state.UpdatedAt.IsZero() {
		var events []launchexec.Event
		if err := x.call(ctx, "/events", nil, &events); err != nil {
			return zero, err
		}
		result.Timeline = deploymentTimeline(events, grant.Revision)
	}
	if action == "status" && result.CanDeploy {
		if hold := inventoryHold(); hold != "" {
			result.Status = "blocked"
			result.CanDeploy = false
			result.Reason = hold
		}
	}
	result.Diagnostics = x.diagnose(ctx, result.Status, state.Active.Revision)
	result.CanDeploy = result.CanDeploy && result.Diagnostics.allowsDeploy()
	return result, nil
}

func deploymentTimeline(events []launchexec.Event, revision string) []deploymentEvent {
	var history []deploymentEvent
	for _, event := range events {
		if event.PendingRevision != revision && !(event.PendingRevision == "" && event.ResultingRevision == revision) {
			continue
		}
		history = append(history, deploymentEvent{OperationID: event.Operation, Stage: event.Stage, ObservedAt: event.Timestamp.UTC().Format(time.RFC3339Nano), Reason: event.ReasonCode})
		if len(history) == 32 {
			break
		}
	}
	return history
}

// Display subjects and token IDs are not the operator aliases on receipts.
// This hint controls presentation only. The handler authorizes each request.
func localLaunchOperator(r *http.Request) string {
	id, err := launchScope(r)
	if err != nil {
		return ""
	}
	b, err := os.ReadFile(os.Getenv("NORN_LAUNCH_CONFIG"))
	if err != nil {
		return ""
	}
	var cfg launchservice.Config
	if json.Unmarshal(b, &cfg) != nil || !operatorID.MatchString(cfg.Operators[id]) {
		return ""
	}
	return cfg.Operators[id]
}

// observeDispatch only reconciles a lost acknowledgement. It never sends
// deploy or recovery commands. A stale grant, a different operation, or an
// exhausted observation window leaves explicit recovery available.
func (x *localExecutor) observeDispatch(actor string, v launchreview.Review, g localGrant, ledger, key, binding, operation string) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pending, err := launchdispatch.Pending(ledger)
		if errors.Is(err, launchdispatch.ErrBusy) {
			continue
		}
		if err != nil || !pending {
			return
		}
		fresh, err := x.grant(actor, v)
		if err != nil || fresh != g {
			return
		}
		var state cp.State
		req := guestCommand{Action: "status", Revision: g.Revision, Artifact: g.Artifact}
		if err := x.call(ctx, "/run", req, &state); err != nil || !resolvedAttempt(state, g, operation) {
			continue
		}
		fresh, err = x.grant(actor, v)
		if err != nil || fresh != g {
			return
		}
		if err := launchdispatch.Resolve(ledger, key, binding, state); !errors.Is(err, launchdispatch.ErrBusy) {
			return
		}
	}
}

func resolvedAttempt(s cp.State, g localGrant, operation string) bool {
	if operation == "" || s.AttemptID != operation || s.AttemptRevision != g.Revision || s.Pending != (cp.Target{}) || s.Retiring != (cp.Target{}) {
		return false
	}
	switch s.Stage {
	case "verified":
		return s.Active.OperationID == operation && s.Active.Revision == g.Revision && s.Active.Digest == g.Artifact
	case "rolled-back":
		return g.Baseline != "" && s.Active.Revision == g.Baseline
	case "blocked":
		return g.Baseline == "" && s.Active == (cp.Target{})
	}
	return false
}
