package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"norn/v2/api/internal/launchcheckpoint"
	"norn/v2/api/internal/launchcontainer"
	"norn/v2/api/internal/launchexec"
	"norn/v2/api/internal/launchfence"
	"norn/v2/api/internal/launchrepair"
	"norn/v2/api/internal/launchroute"
)

const (
	namespace       = "norn-lab-shared"
	checkpointApp   = "orders"
	maxRequestBytes = 4096
	requestTimeout  = 25 * time.Second
	healthTimeout   = 3 * time.Second
)

var (
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	artifactPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	attemptPattern  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

type containerRuntime interface {
	Import(context.Context, string, string, string) error
	Start(context.Context, string, string, string, string, int) error
	ProbeWorker(context.Context, string) (string, error)
	Remove(context.Context, string) error
}

type router interface {
	Promote(context.Context, int, string) error
	Active() (int, string)
	URL() string
	Close() error
}

type runRequest struct {
	Action      string
	OperationID string
	Revision    string
	Artifact    string
	Attempt     string
}

type inventory struct {
	FreeBytes       uint64
	FreeMemoryBytes uint64
	ObservedAt      time.Time
}

// stateResponse deliberately has no JSON tags. The guest protocol exposes the
// Go field names of launchcheckpoint.State rather than its on-disk encoding.
type stateResponse struct {
	Retiring        targetResponse
	AttemptID       string
	AttemptRevision string
	Active          targetResponse
	Pending         targetResponse
	Stage           string
	UpdatedAt       time.Time
	Reason          string
}

type targetResponse struct {
	OperationID string
	Revision    string
	Digest      string
	Endpoint    string
	Worker      string
	Port        int
}

type daemon struct {
	dir              string
	runtime          containerRuntime
	route            router
	runner           launchexec.Runner
	failCanaryOnce   string
	readInventory    func(string) (inventory, error)
	checkRoute       func(context.Context, string, string) error
	operationTimeout time.Duration

	mu       sync.Mutex
	repairMu sync.RWMutex
	repair   string
}

func newDaemon(dir string, rt containerRuntime, route router, failCanaryOnce string) *daemon {
	return &daemon{
		dir: dir, runtime: rt, route: route, failCanaryOnce: failCanaryOnce,
		runner:        launchexec.Runner{RetirePrevious: true, Dir: dir, App: checkpointApp, Runtime: rt, Route: route},
		readInventory: readInventory, checkRoute: checkRoute, operationTimeout: requestTimeout,
		repair: "manual",
	}
}

func (d *daemon) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/run", d.serveRun)
	mux.HandleFunc("/events", d.serveEvents)
	mux.HandleFunc("/inventory", d.serveInventory)
	mux.HandleFunc("/healthz", d.serveHealth)
	mux.HandleFunc("/diagnostics", d.serveDiagnostics)
	return mux
}

func (d *daemon) serveRun(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		methodNotAllowed(w, http.MethodPost)
		return
	}
	if mediaType, _, err := mime.ParseMediaType(request.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		writeError(w, http.StatusBadRequest, "content_type_invalid")
		return
	}
	var input runRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, request.Body, maxRequestBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "request_invalid")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "request_invalid")
		return
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	ctx, cancel := context.WithTimeout(request.Context(), d.operationTimeout)
	defer cancel()

	var state launchcheckpoint.State
	var err error
	switch input.Action {
	case "status":
		state, err = launchcheckpoint.Read(d.dir, checkpointApp)
		if err == nil && !d.ownsWork(state) {
			state.Stage = "attention"
		}
	case "deploy":
		if !validBoundRequest(input) {
			writeError(w, http.StatusBadRequest, "request_invalid")
			return
		}
		state, err = d.deploy(ctx, input)
	case "recover":
		if !validBoundRequest(input) {
			writeError(w, http.StatusBadRequest, "request_invalid")
			return
		}
		state, err = d.recover(ctx, input)
	default:
		writeError(w, http.StatusBadRequest, "action_invalid")
		return
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		if errors.Is(err, errConflict) {
			status = http.StatusConflict
		}
		writeError(w, status, errorCode(err))
		return
	}
	writeJSON(w, http.StatusOK, responseFor(state))
}

var errConflict = errors.New("execution conflict")

func (d *daemon) ownsWork(state launchcheckpoint.State) bool {
	if d.runner.Authorize == nil {
		return true
	}
	owner, err := launchfence.Owner(d.dir)
	return err == nil && owner == state.Active.Worker
}

func (d *daemon) deploy(ctx context.Context, input runRequest) (launchcheckpoint.State, error) {
	current, err := launchcheckpoint.Read(d.dir, checkpointApp)
	if err != nil {
		return launchcheckpoint.State{}, err
	}
	if !d.ownsWork(current) {
		return launchcheckpoint.State{}, errConflict
	}
	candidate := targetFor(input)
	if current.Active == candidate && current.Pending == (launchcheckpoint.Target{}) {
		if err := d.runner.Run(ctx, candidate, ""); err != nil {
			return launchcheckpoint.State{}, err
		}
		return launchcheckpoint.Read(d.dir, checkpointApp)
	}
	if current.Active.Port == candidate.Port && current.Active != (launchcheckpoint.Target{}) {
		return launchcheckpoint.State{}, fmt.Errorf("%w: attempt port collides with active target", errConflict)
	}
	if current.Pending != (launchcheckpoint.Target{}) || current.Stage == "attention" {
		return launchcheckpoint.State{}, fmt.Errorf("%w: recovery is required", errConflict)
	}
	archive := filepath.Join(d.dir, input.Revision+".tar")
	if err := validateArchive(archive); err != nil {
		return launchcheckpoint.State{}, err
	}
	if err := d.runtime.Import(ctx, archive, input.Revision, input.Artifact); err != nil {
		return launchcheckpoint.State{}, fmt.Errorf("import trusted artifact: %w", err)
	}
	fault, err := d.consumeCanaryFault(input.Revision)
	if err != nil {
		return launchcheckpoint.State{}, err
	}
	runErr := d.runner.Run(ctx, candidate, fault)
	state, readErr := launchcheckpoint.Read(d.dir, checkpointApp)
	if readErr != nil {
		return launchcheckpoint.State{}, errors.Join(runErr, readErr)
	}
	if !d.ownsWork(state) || state.Retiring != (launchcheckpoint.Target{}) {
		return launchcheckpoint.State{}, errors.New("cleanup incomplete")
	}
	if runErr != nil && !d.terminalStateFor(state, candidate.OperationID) {
		return launchcheckpoint.State{}, runErr
	}
	return state, nil
}

func (d *daemon) recover(ctx context.Context, input runRequest) (launchcheckpoint.State, error) {
	state, err := launchcheckpoint.Read(d.dir, checkpointApp)
	if err != nil {
		return launchcheckpoint.State{}, err
	}
	bound := state.Active
	if state.Pending != (launchcheckpoint.Target{}) {
		bound = state.Pending
	}
	if bound == (launchcheckpoint.Target{}) || bound.OperationID != input.OperationID || bound.Revision != input.Revision || bound.Digest != input.Artifact ||
		bound.Endpoint != namespace+"-"+input.Attempt+"-e" || bound.Worker != namespace+"-"+input.Attempt+"-w" {
		return launchcheckpoint.State{}, fmt.Errorf("%w: recovery binding does not match checkpoint", errConflict)
	}
	recoverErr := d.runner.Recover(ctx)
	state, readErr := launchcheckpoint.Read(d.dir, checkpointApp)
	if readErr != nil {
		return launchcheckpoint.State{}, errors.Join(recoverErr, readErr)
	}
	if !d.ownsWork(state) || state.Retiring != (launchcheckpoint.Target{}) {
		return launchcheckpoint.State{}, errors.New("work handoff incomplete")
	}
	if recoverErr != nil && !(state.Stage == "rolled-back" || state.Stage == "blocked" || state.Stage == "attention") {
		return launchcheckpoint.State{}, recoverErr
	}
	return state, nil
}

func targetFor(input runRequest) launchcheckpoint.Target {
	n := strings.TrimPrefix(input.Attempt, "0")
	if n == "" {
		n = "0"
	}
	value, _ := strconv.ParseUint(n, 16, 64)
	return launchcheckpoint.Target{
		OperationID: input.OperationID,
		Revision:    input.Revision,
		Digest:      input.Artifact,
		Endpoint:    namespace + "-" + input.Attempt + "-e",
		Worker:      namespace + "-" + input.Attempt + "-w",
		Port:        20000 + int(value%30000),
	}
}

func validBoundRequest(input runRequest) bool {
	id, err := uuid.Parse(input.OperationID)
	return err == nil && id != uuid.Nil && id.String() == input.OperationID && revisionPattern.MatchString(input.Revision) &&
		artifactPattern.MatchString(input.Artifact) && attemptPattern.MatchString(input.Attempt)
}

func (d *daemon) terminalStateFor(state launchcheckpoint.State, operationID string) bool {
	switch state.Stage {
	case "verified", "rolled-back", "blocked", "attention", "interrupted":
		if state.Active.OperationID == operationID || state.Pending.OperationID == operationID {
			return true
		}
		events, err := launchexec.Events(d.dir, checkpointApp)
		return err == nil && len(events) > 0 && events[0].Operation == operationID && events[0].Stage == state.Stage
	default:
		return false
	}
}

func (d *daemon) consumeCanaryFault(revision string) (string, error) {
	if d.failCanaryOnce == "" || revision != d.failCanaryOnce {
		return "", nil
	}
	path := filepath.Join(d.dir, ".fail-canary-once-"+revision+".consumed")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if errors.Is(err, os.ErrExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("persist canary marker: %w", err)
	}
	if err = file.Sync(); err == nil {
		err = file.Close()
	} else {
		_ = file.Close()
	}
	if err != nil {
		return "", fmt.Errorf("persist canary marker: %w", err)
	}
	directory, err := os.Open(d.dir)
	if err != nil {
		return "", fmt.Errorf("open canary marker directory: %w", err)
	}
	err = directory.Sync()
	_ = directory.Close()
	if err != nil {
		return "", fmt.Errorf("sync canary marker directory: %w", err)
	}
	return "canary", nil
}

func (d *daemon) serveEvents(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	events, err := launchexec.Events(d.dir, checkpointApp)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "events_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, events)
}

func (d *daemon) serveInventory(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	result, err := d.readInventory(d.dir)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "inventory_unavailable")
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (d *daemon) serveHealth(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	ctx, cancel := context.WithTimeout(request.Context(), healthTimeout)
	defer cancel()
	result := d.checkHealth(ctx)
	if result.health != "healthy" {
		writeError(w, http.StatusServiceUnavailable, result.errorCode)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, result.revision)
}

type healthResult struct {
	health    string
	revision  string
	errorCode string
}

type diagnosticsResponse struct {
	Health    string `json:"health"`
	CheckedAt string `json:"checkedAt"`
	Repair    string `json:"repair"`
	Revision  string `json:"revision"`
}

// checkHealth must be called while d.mu is held so diagnostics and healthz
// observe the same checkpoint, route, worker, and fence state.
func (d *daemon) checkHealth(ctx context.Context) healthResult {
	state, err := launchcheckpoint.Read(d.dir, checkpointApp)
	if err != nil {
		return healthResult{health: "unhealthy", errorCode: "active_target_unavailable"}
	}
	if state.Active == (launchcheckpoint.Target{}) {
		return healthResult{health: "idle", errorCode: "active_target_unavailable"}
	}
	result := healthResult{health: "unhealthy", revision: state.Active.Revision, errorCode: "active_target_unavailable"}
	if state.Active.Endpoint == "" || state.Active.Worker == "" {
		return result
	}
	port, revision := d.route.Active()
	if port != state.Active.Port || revision != state.Active.Revision || d.checkRoute(ctx, d.route.URL(), state.Active.Revision) != nil {
		result.errorCode = "active_route_unavailable"
		return result
	}
	workerRevision, err := d.runtime.ProbeWorker(ctx, state.Active.Worker)
	if err != nil || workerRevision != state.Active.Revision {
		result.errorCode = "active_worker_unavailable"
		return result
	}
	if rt, ok := d.runtime.(launchcontainer.Runtime); ok && rt.FenceDir != "" {
		rev, err := rt.ProbeWork(ctx, state.Active.Worker)
		if err != nil || rev != state.Active.Revision {
			result.errorCode = "worker_fenced"
			return result
		}
	}
	result.health = "healthy"
	result.errorCode = ""
	return result
}

func (d *daemon) serveDiagnostics(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		methodNotAllowed(w, http.MethodGet)
		return
	}
	result := healthResult{health: "unknown"}
	if d.mu.TryLock() {
		ctx, cancel := context.WithTimeout(request.Context(), healthTimeout)
		result = d.checkHealth(ctx)
		cancel()
		d.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, diagnosticsResponse{
		Health: result.health, CheckedAt: time.Now().UTC().Format(time.RFC3339),
		Repair: d.repairState(), Revision: result.revision,
	})
}

func (d *daemon) repairState() string {
	d.repairMu.RLock()
	defer d.repairMu.RUnlock()
	return d.repair
}

func (d *daemon) setRepairState(state string) {
	d.repairMu.Lock()
	d.repair = state
	d.repairMu.Unlock()
}

func checkRoute(ctx context.Context, baseURL, revision string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/healthz", nil)
	if err != nil {
		return err
	}
	request.Close = true
	client := &http.Client{Timeout: healthTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect refused") }}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 128))
	if err != nil || response.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != revision {
		return errors.New("route health mismatch")
	}
	return nil
}

func readInventory(dir string) (inventory, error) {
	var filesystem syscall.Statfs_t
	if err := syscall.Statfs(dir, &filesystem); err != nil || filesystem.Bsize <= 0 {
		return inventory{}, errors.New("read filesystem inventory")
	}
	blockSize := uint64(filesystem.Bsize)
	if uint64(filesystem.Bavail) > math.MaxUint64/blockSize {
		return inventory{}, errors.New("filesystem inventory overflow")
	}
	memory, err := readAvailableMemory("/proc/meminfo")
	if err != nil {
		return inventory{}, err
	}
	return inventory{FreeBytes: uint64(filesystem.Bavail) * blockSize, FreeMemoryBytes: memory, ObservedAt: time.Now().UTC()}, nil
}

func readAvailableMemory(path string) (uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("open memory inventory: %w", err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(io.LimitReader(file, 64<<10))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 3 && fields[0] == "MemAvailable:" && fields[2] == "kB" {
			value, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil || value > math.MaxUint64/1024 {
				return 0, errors.New("invalid memory inventory")
			}
			return value * 1024, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return 0, fmt.Errorf("read memory inventory: %w", err)
	}
	return 0, errors.New("available memory is absent")
}

func validateArchive(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("trusted revision archive unavailable")
	}
	return nil
}

func responseFor(state launchcheckpoint.State) stateResponse {
	return stateResponse{Retiring: targetResponseFor(state.Retiring), AttemptID: state.AttemptID, AttemptRevision: state.AttemptRevision, Active: targetResponseFor(state.Active), Pending: targetResponseFor(state.Pending), Stage: state.Stage, UpdatedAt: state.UpdatedAt, Reason: state.Reason}
}

func targetResponseFor(target launchcheckpoint.Target) targetResponse {
	return targetResponse{OperationID: target.OperationID, Revision: target.Revision, Digest: target.Digest, Endpoint: target.Endpoint, Worker: target.Worker, Port: target.Port}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, struct{ Error string }{Error: code})
}

func methodNotAllowed(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
}

func errorCode(err error) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "execution_interrupted"
	}
	if errors.Is(err, errConflict) {
		return "execution_conflict"
	}
	return "executor_unavailable"
}

func ensurePrivateDirectory(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return errors.New("-dir must be a clean absolute path")
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return errors.New("-dir must be a private directory")
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("-dir must be owned by the executor user")
	}
	return nil
}

func acquireProcessLock(dir string) (*os.File, error) {
	path := filepath.Join(dir, "executor.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, errors.New("another local executor owns this directory")
	}
	return file, nil
}

func listenUnix(dir string) (net.Listener, string, error) {
	path := filepath.Join(dir, "executor.sock")
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, path, errors.New("executor socket path is not a socket")
		}
		if err := os.Remove(path); err != nil {
			return nil, path, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, path, err
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, path, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = listener.Close()
		_ = os.Remove(path)
		return nil, path, err
	}
	return listener, path, nil
}

func reconcileOnStart(ctx context.Context, d *daemon) error {
	state, err := launchcheckpoint.Read(d.dir, checkpointApp)
	if err != nil || state == (launchcheckpoint.State{}) {
		return err
	}
	if state.Stage == "blocked" && state.Pending == (launchcheckpoint.Target{}) && state.Active == (launchcheckpoint.Target{}) {
		return nil
	}
	// Preserve incomplete work for an explicit, checkpoint-bound recovery.
	// Starting the private daemon must not hide the durable failure or mutate
	// pending/cleanup state before the operator can inspect it.
	if state.Pending != (launchcheckpoint.Target{}) || state.Retiring != (launchcheckpoint.Target{}) || state.Stage == "attention" {
		// Restore only a freshly probed baseline. Even if it is unavailable,
		// keep the private status and recovery routes reachable.
		a := state.Active
		if a.Worker != "" && a.Endpoint != "" {
			if rev, err := d.runtime.ProbeWorker(ctx, a.Worker); err == nil && rev == a.Revision {
				_ = d.route.Promote(ctx, a.Port, a.Revision)
			}
		}
		return nil
	}
	return d.runner.Recover(ctx)
}

func run(ctx context.Context, dir, failCanaryOnce string, autoRepair bool) error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "arm64" {
		return errors.New("norn-local-executor requires linux/arm64")
	}
	if err := ensurePrivateDirectory(dir); err != nil {
		return err
	}
	if failCanaryOnce != "" && !revisionPattern.MatchString(failCanaryOnce) {
		return errors.New("-fail-canary-once must be a revision")
	}
	lock, err := acquireProcessLock(dir)
	if err != nil {
		return err
	}
	defer func() {
		_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
		_ = lock.Close()
	}()

	route, err := launchroute.Start(ctx)
	if err != nil {
		return err
	}
	defer route.Close()
	if err := launchfence.Init(dir); err != nil {
		return err
	}
	rt := launchcontainer.Runtime{Namespace: namespace, FenceDir: filepath.Join(dir, "fence")}
	d := newDaemon(dir, rt, route, failCanaryOnce)
	d.runner.Authorize = func(ctx context.Context, t launchcheckpoint.Target) error {
		if err := launchfence.Set(ctx, dir, t.Worker); err != nil {
			return err
		}
		rev, err := rt.ProbeWork(ctx, t.Worker)
		if err != nil || rev != t.Revision {
			return errors.New("active worker did not accept work")
		}
		return nil
	}
	startupCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	err = reconcileOnStart(startupCtx, d)
	cancel()
	if err != nil {
		return fmt.Errorf("reconcile local executor: %w", err)
	}

	listener, socketPath, err := listenUnix(dir)
	if err != nil {
		return err
	}
	defer func() {
		_ = listener.Close()
		_ = os.Remove(socketPath)
	}()
	if autoRepair {
		d.setRepairState("enabled")
		repairCtx, stop := context.WithCancel(ctx)
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			if err := launchrepair.Run(repairCtx, 5*time.Second, requestTimeout, d.repairOnce); err != nil && repairCtx.Err() == nil {
				d.setRepairState("paused")
				fmt.Fprintln(os.Stderr, "automatic local repair paused after repeated failures; inspect status and recover explicitly")
			}
		}()
		defer func() { stop(); <-stopped }()
	}
	server := &http.Server{
		Handler:           d.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       requestTimeout + 5*time.Second,
		WriteTimeout:      requestTimeout + 35*time.Second,
		IdleTimeout:       15 * time.Second,
		MaxHeaderBytes:    8 << 10,
	}
	done := make(chan error, 1)
	go func() {
		err := server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return errors.Join(server.Shutdown(shutdownCtx), <-done)
	}
}

func main() {
	dir := flag.String("dir", "", "absolute private executor directory")
	failCanaryOnce := flag.String("fail-canary-once", "", "test-only revision whose first canary fails")
	autoRepair := flag.Bool("auto-repair", false, "reconcile interrupted local checkpoints without starting new work")
	flag.Parse()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, *dir, *failCanaryOnce, *autoRepair); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// A crash after the verified checkpoint but before the exclusive handoff
// leaves the previous worker as the sole valid owner. Recovery must re-probe
// the committed candidate before it can transfer authority and retire it.
func (d *daemon) canRepairOwner(s launchcheckpoint.State) bool {
	if d.runner.Authorize == nil {
		return true
	}
	owner, err := launchfence.Owner(d.dir)
	if err != nil {
		return false
	}
	if owner == s.Active.Worker {
		return true
	}
	return s.Stage == "verified" && s.Retiring.Worker != "" && owner == s.Retiring.Worker && s.Pending == (launchcheckpoint.Target{})
}
