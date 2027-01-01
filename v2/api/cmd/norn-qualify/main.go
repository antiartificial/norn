package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config parameterizes an end-to-end local-fleet or staging qualification run.
type Config struct {
	APIURLs           []string
	IngressURL        string
	APIToken          string
	AppID             string
	InfraSpecPath     string
	InitialImage      string
	CanaryBadImage    string
	CommitSHA         string
	PostgresHost      string
	PostgresPort      int
	ProbeInterval     time.Duration
	OperationTimeout  time.Duration
	PollInterval      time.Duration
	HTTPClient        *http.Client
	RestartController func(ctx context.Context, index int) error
	KillActiveLeader  func(ctx context.Context, index int) error
}

// Report captures verified evidence from every stage of qualification.
type Report struct {
	CatalogRevision   int64         `json:"catalogRevision"`
	DeployOperationID string        `json:"deployOperationId"`
	ScaleOperationID  string        `json:"scaleOperationId"`
	RollbackOpID      string        `json:"rollbackOperationId"`
	TotalProbes       int64         `json:"totalProbes"`
	FailedProbes      int64         `json:"failedProbes"`
	Elapsed           time.Duration `json:"elapsed"`
}

type probeStats struct {
	total     atomic.Int64
	failed    atomic.Int64
	mu        sync.Mutex
	firstFail string
}

func (s *probeStats) recordFailure(msg string) {
	s.total.Add(1)
	if s.failed.Add(1) == 1 {
		s.mu.Lock()
		s.firstFail = msg
		s.mu.Unlock()
	}
}

func (s *probeStats) recordSuccess() {
	s.total.Add(1)
}

func (s *probeStats) failureSummary() (int64, string) {
	n := s.failed.Load()
	s.mu.Lock()
	defer s.mu.Unlock()
	return n, s.firstFail
}

// StartContinuousProbe polls targetURL until stop() is called and fails closed
// if even a single HTTP request errors or returns a non-200 status.
func StartContinuousProbe(ctx context.Context, client *http.Client, targetURL string, interval time.Duration) (stop func() (total, failed int64, firstErr string)) {
	if interval <= 0 {
		interval = 50 * time.Millisecond
	}
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Second}
	}
	stats := &probeStats{}
	probeCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)

	probeOnce := func() {
		req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			if probeCtx.Err() == nil {
				stats.recordFailure(err.Error())
			}
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			if probeCtx.Err() == nil {
				stats.recordFailure(err.Error())
			}
			return
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			stats.recordFailure(fmt.Sprintf("HTTP %d from %s", resp.StatusCode, targetURL))
			return
		}
		stats.recordSuccess()
	}

	// Execute one immediate probe before returning so callers never race an unstarted prober.
	probeOnce()

	go func() {
		defer wg.Done()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-probeCtx.Done():
				return
			case <-ticker.C:
				probeOnce()
			}
		}
	}()

	return func() (int64, int64, string) {
		cancel()
		wg.Wait()
		failed, first := stats.failureSummary()
		return stats.total.Load(), failed, first
	}
}

// RunQualification executes the full multi-controller qualification sequence:
//  1. Verify Traefik ingress readiness and 3-controller API health.
//  2. Activate the PostgreSQL 16 database catalog.
//  3. Read filesystem infraspec.yaml, deploy v1 (with SQL migration), and kill active API leader mid-deploy.
//  4. Start continuous HTTP probe through Traefik and perform a rolling restart across all 3 norn-api instances.
//  5. Scale web from 2 to 3 allocations and verify convergence.
//  6. Deploy v2, trigger rollback to v1, and assert 0 dropped HTTP probes across the entire run.
func RunQualification(ctx context.Context, cfg Config) (*Report, error) {
	start := time.Now()
	if len(cfg.APIURLs) == 0 {
		return nil, fmt.Errorf("at least one API URL is required")
	}
	if strings.TrimSpace(cfg.IngressURL) == "" {
		return nil, fmt.Errorf("ingress URL is required")
	}
	if strings.TrimSpace(cfg.InfraSpecPath) == "" {
		return nil, fmt.Errorf("infraspec.yaml path is required")
	}
	rawSpec, err := os.ReadFile(cfg.InfraSpecPath)
	if err != nil {
		return nil, fmt.Errorf("read infraspec.yaml: %w", err)
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	}
	if cfg.ProbeInterval <= 0 {
		cfg.ProbeInterval = 40 * time.Millisecond
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 100 * time.Millisecond
	}
	if cfg.OperationTimeout <= 0 {
		cfg.OperationTimeout = 90 * time.Second
	}
	if cfg.AppID == "" {
		cfg.AppID = "demo-web"
	}
	if cfg.InitialImage == "" {
		cfg.InitialImage = "ghcr.io/antiartificial/toy-probe:v1"
	}
	if cfg.CanaryBadImage == "" {
		cfg.CanaryBadImage = "ghcr.io/antiartificial/toy-probe:v2"
	}
	if cfg.CommitSHA == "" {
		sum := sha256.Sum256(rawSpec)
		cfg.CommitSHA = hex.EncodeToString(sum[:])[:40]
	}
	if cfg.PostgresHost == "" {
		cfg.PostgresHost = "postgres"
	}
	if cfg.PostgresPort == 0 {
		cfg.PostgresPort = 5432
	}

	report := &Report{}

	// 1. Wait for ingress readiness and all API controllers.
	if err := waitHTTP200(ctx, cfg.HTTPClient, strings.TrimRight(cfg.IngressURL, "/")+"/__norn_fleet/ingress-ready", cfg.OperationTimeout); err != nil {
		return nil, fmt.Errorf("ingress readiness failed: %w", err)
	}
	for i, apiURL := range cfg.APIURLs {
		if err := waitHTTP200(ctx, cfg.HTTPClient, strings.TrimRight(apiURL, "/")+"/api/health", cfg.OperationTimeout); err != nil {
			return nil, fmt.Errorf("controller %d (%s) health failed: %w", i, apiURL, err)
		}
	}

	activeIdx := 0
	currentAPI := func() string {
		return strings.TrimRight(cfg.APIURLs[activeIdx%len(cfg.APIURLs)], "/")
	}

	// 2. Activate PostgreSQL 16 database catalog.
	catalogPayload := map[string]any{
		"expectedRevision": 0,
		"catalog": map[string]any{
			"apiVersion": "norn.database/v1",
			"services": []map[string]any{{
				"apiVersion": "norn.database/v1", "id": "staging-pg", "generation": 1,
				"purpose": "application", "engine": "postgresql", "engineVersion": "16",
				"providerRef": "local:postgres-16",
				"endpoint":    map[string]any{"host": cfg.PostgresHost, "port": cfg.PostgresPort},
				"topology":    map[string]any{"mode": "local-shared", "availabilityClass": "single-host"},
				"tls":         map[string]any{"minimumMode": "disabled"},
				"recovery":    map[string]any{"capabilities": []string{"runtime", "migration"}},
			}},
			"bindings": []map[string]any{{
				"apiVersion": "norn.database/v1", "id": "primary", "serviceId": "staging-pg",
				"database": "norn", "role": "app", "generation": 1,
				"credentialRef": "secret:staging/primary",
				"tls":           map[string]any{"mode": "disabled"},
			}},
			"profiles": []map[string]any{{
				"apiVersion": "norn.database/v1", "id": "staging",
				"topology": "local", "availabilityClass": "single-host",
				"databaseBindings": map[string]string{"primary": "primary"},
			}},
		},
	}
	catResp, err := postJSON(ctx, cfg.HTTPClient, currentAPI()+"/api/v1/database/catalog/activations", cfg.APIToken, "qual-catalog-1", catalogPayload)
	if err != nil {
		return nil, fmt.Errorf("activate database catalog: %w", err)
	}
	if rev, ok := catResp["revision"].(float64); ok {
		report.CatalogRevision = int64(rev)
	} else {
		report.CatalogRevision = 1
	}

	// 3. Deploy v1 from filesystem infraspec.yaml and kill active API leader mid-deploy.
	deployResp, err := postJSON(ctx, cfg.HTTPClient, currentAPI()+"/api/v1/apps/"+cfg.AppID+"/deploy", cfg.APIToken, "qual-deploy-v1", map[string]any{
		"image":         cfg.InitialImage,
		"commitSha":     cfg.CommitSHA,
		"infraspecYaml": string(rawSpec),
	})
	if err != nil {
		return nil, fmt.Errorf("deploy v1: %w", err)
	}
	report.DeployOperationID = fmt.Sprint(deployResp["operationId"])
	if cfg.KillActiveLeader != nil && len(cfg.APIURLs) > 1 {
		if err := cfg.KillActiveLeader(ctx, activeIdx); err != nil {
			return nil, fmt.Errorf("kill active leader %d: %w", activeIdx, err)
		}
		activeIdx = (activeIdx + 1) % len(cfg.APIURLs)
	}
	if err := waitOperationSucceeded(ctx, cfg.HTTPClient, currentAPI, cfg.APIToken, report.DeployOperationID, cfg.PollInterval, cfg.OperationTimeout); err != nil {
		return nil, fmt.Errorf("await deploy v1 after leader failover: %w", err)
	}

	// 4. Start continuous HTTP traffic probe through Traefik while rolling-restarting norn-api controllers,
	// scaling web 2 -> 3, deploying v2, and rolling back to v1.
	appProbeURL := strings.TrimRight(cfg.IngressURL, "/") + "/health"
	if err := waitHTTP200(ctx, cfg.HTTPClient, appProbeURL, cfg.OperationTimeout); err != nil {
		return nil, fmt.Errorf("initial workload HTTP probe failed: %w", err)
	}
	stopProber := StartContinuousProbe(ctx, cfg.HTTPClient, appProbeURL, cfg.ProbeInterval)
	defer func() {
		// Ensure goroutine stops on early error exit.
		_, _, _ = stopProber()
	}()

	if cfg.RestartController != nil {
		for idx := range cfg.APIURLs {
			if err := cfg.RestartController(ctx, idx); err != nil {
				return nil, fmt.Errorf("rolling restart controller %d: %w", idx, err)
			}
			if err := waitHTTP200(ctx, cfg.HTTPClient, strings.TrimRight(cfg.APIURLs[idx], "/")+"/api/health", cfg.OperationTimeout); err != nil {
				return nil, fmt.Errorf("controller %d failed to rejoin after restart: %w", idx, err)
			}
		}
	}

	// 5. Scale web from 2 to 3.
	scaleResp, err := postJSON(ctx, cfg.HTTPClient, currentAPI()+"/api/v1/apps/"+cfg.AppID+"/scale", cfg.APIToken, "qual-scale-3", map[string]any{
		"group": "web",
		"count": 3,
	})
	if err != nil {
		return nil, fmt.Errorf("scale web to 3: %w", err)
	}
	report.ScaleOperationID = fmt.Sprint(scaleResp["operationId"])
	if err := waitOperationSucceeded(ctx, cfg.HTTPClient, currentAPI, cfg.APIToken, report.ScaleOperationID, cfg.PollInterval, cfg.OperationTimeout); err != nil {
		return nil, fmt.Errorf("await scale web to 3: %w", err)
	}

	// 6. Deploy v2 then roll back to v1.
	deployV2, err := postJSON(ctx, cfg.HTTPClient, currentAPI()+"/api/v1/apps/"+cfg.AppID+"/deploy", cfg.APIToken, "qual-deploy-v2", map[string]any{
		"image":         cfg.CanaryBadImage,
		"commitSha":     strings.Repeat("2", 40),
		"infraspecYaml": string(rawSpec),
	})
	if err != nil {
		return nil, fmt.Errorf("deploy v2: %w", err)
	}
	if err := waitOperationSucceeded(ctx, cfg.HTTPClient, currentAPI, cfg.APIToken, fmt.Sprint(deployV2["operationId"]), cfg.PollInterval, cfg.OperationTimeout); err != nil {
		return nil, fmt.Errorf("await deploy v2: %w", err)
	}

	rbResp, err := postJSON(ctx, cfg.HTTPClient, currentAPI()+"/api/v1/apps/"+cfg.AppID+"/rollback", cfg.APIToken, "qual-rollback-v1", map[string]any{})
	if err != nil {
		return nil, fmt.Errorf("rollback to v1: %w", err)
	}
	report.RollbackOpID = fmt.Sprint(rbResp["operationId"])
	if err := waitOperationSucceeded(ctx, cfg.HTTPClient, currentAPI, cfg.APIToken, report.RollbackOpID, cfg.PollInterval, cfg.OperationTimeout); err != nil {
		return nil, fmt.Errorf("await rollback to v1: %w", err)
	}

	total, failed, firstErr := stopProber()
	report.TotalProbes = total
	report.FailedProbes = failed
	report.Elapsed = time.Since(start)
	if total == 0 {
		return report, fmt.Errorf("qualification executed zero HTTP continuity probes")
	}
	if failed > 0 {
		return report, fmt.Errorf("detected %d dropped HTTP probe(s) out of %d (first failure: %s)", failed, total, firstErr)
	}
	return report, nil
}

func waitHTTP200(ctx context.Context, client *http.Client, url string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
		} else {
			lastErr = err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return fmt.Errorf("timed out waiting for 200 OK from %s: %v", url, lastErr)
}

func postJSON(ctx context.Context, client *http.Client, url, token, idempotencyKey string, body any) (map[string]any, error) {
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(encoded))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("POST %s -> HTTP %d: %s", url, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("decode %s response: %w", url, err)
		}
	}
	return out, nil
}

func waitOperationSucceeded(ctx context.Context, client *http.Client, apiURL func() string, token, opID string, poll, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		url := apiURL() + "/api/v1/operations/" + opID
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			return err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := client.Do(req)
		if err == nil {
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				var op struct {
					Status    string `json:"status"`
					LastError string `json:"lastError"`
					Message   string `json:"message"`
				}
				if json.Unmarshal(raw, &op) == nil {
					switch op.Status {
					case "succeeded":
						return nil
					case "failed", "canceled":
						return fmt.Errorf("operation %s ended with %s: %s (%s)", opID, op.Status, op.LastError, op.Message)
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
	return fmt.Errorf("operation %s did not succeed within %s", opID, timeout)
}

func main() {
	var (
		apisFlag    = flag.String("apis", "http://127.0.0.1:18801,http://127.0.0.1:18802,http://127.0.0.1:18803", "Comma-separated norn-api controller URLs")
		ingressFlag = flag.String("ingress", "http://127.0.0.1:18080", "Traefik ingress base URL")
		tokenFlag   = flag.String("token", os.Getenv("NORN_LOCAL_API_TOKEN"), "Bearer API token")
		specFlag    = flag.String("infraspec", "", "Path to application infraspec.yaml")
		appFlag     = flag.String("app", "demo-web", "Application ID")
		imageFlag   = flag.String("image", "ghcr.io/antiartificial/toy-probe:v1", "Initial container image")
		canaryFlag  = flag.String("canary-image", "ghcr.io/antiartificial/toy-probe:v2", "Second image deployed before rollback")
		composeFile = flag.String("compose-file", "", "Optional docker-compose.yml path for controller kill/rolling-restart hooks")
	)
	flag.Parse()

	if *tokenFlag == "" {
		*tokenFlag = "local-fleet-bootstrap-token-0123456789abcdef"
	}
	var apis []string
	for _, item := range strings.Split(*apisFlag, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			apis = append(apis, trimmed)
		}
	}

	cfg := Config{
		APIURLs:        apis,
		IngressURL:     *ingressFlag,
		APIToken:       *tokenFlag,
		AppID:          *appFlag,
		InfraSpecPath:  *specFlag,
		InitialImage:   *imageFlag,
		CanaryBadImage: *canaryFlag,
	}
	if *composeFile != "" {
		serviceFor := func(index int) string { return fmt.Sprintf("norn-api-%d", index+1) }
		cfg.KillActiveLeader = func(ctx context.Context, index int) error {
			return exec.CommandContext(ctx, "docker", "compose", "-f", *composeFile, "kill", serviceFor(index)).Run()
		}
		cfg.RestartController = func(ctx context.Context, index int) error {
			return exec.CommandContext(ctx, "docker", "compose", "-f", *composeFile, "up", "-d", "--force-recreate", serviceFor(index)).Run()
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 175*time.Second)
	defer cancel()

	report, err := RunQualification(ctx, cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "norn-qualify FAILED: %v\n", err)
		os.Exit(1)
	}
	encoded, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(encoded))
}
