package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type fakeRuntime struct {
	mu            sync.Mutex
	live          map[string]string
	failing       map[string]bool
	failingRemove map[string]bool
	imports       int
	starts        int
}

func newFakeRuntime() *fakeRuntime {
	return &fakeRuntime{live: map[string]string{}, failing: map[string]bool{}, failingRemove: map[string]bool{}}
}

func (f *fakeRuntime) Import(context.Context, string, string, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.imports++
	return nil
}

func (f *fakeRuntime) Start(_ context.Context, name, revision, role, fault string, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.live[name] = revision
	if role == "worker" && fault == "canary" {
		f.failing[name] = true
	}
	return nil
}

func (f *fakeRuntime) ProbeWorker(_ context.Context, name string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failing[name] {
		return "", errors.New("canary failed")
	}
	return f.live[name], nil
}

func (f *fakeRuntime) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failingRemove[name] {
		return errors.New("removal failed")
	}
	delete(f.live, name)
	delete(f.failing, name)
	return nil
}

type fakeRoute struct {
	mu       sync.Mutex
	port     int
	revision string
}

func newFakeRoute(t *testing.T) *fakeRoute {
	t.Helper()
	return &fakeRoute{}
}

func (r *fakeRoute) Promote(_ context.Context, port int, revision string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.port, r.revision = port, revision
	return nil
}

func (r *fakeRoute) Active() (int, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.port, r.revision
}

func (r *fakeRoute) URL() string  { return "http://127.0.0.1:1" }
func (r *fakeRoute) Close() error { return nil }

func requestRun(t *testing.T, handler http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/run", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requestJSON(input runRequest) string {
	encoded, _ := json.Marshal(input)
	return string(encoded)
}

func TestDeployReplayOneShotCanaryAndHealth(t *testing.T) {
	dir := t.TempDir()
	runtime := newFakeRuntime()
	route := newFakeRoute(t)
	failedRevision := strings.Repeat("b", 40)
	daemon := newDaemon(dir, runtime, route, failedRevision)
	daemon.checkRoute = func(_ context.Context, _ string, revision string) error {
		_, active := route.Active()
		if active != revision {
			return errors.New("route mismatch")
		}
		return nil
	}
	handler := daemon.handler()

	baseline := runRequest{
		Action: "deploy", OperationID: "29ddc7dc-7095-4ae9-9671-e679d3330389",
		Revision: strings.Repeat("a", 40), Artifact: "sha256:" + strings.Repeat("1", 64), Attempt: "0000000000000001",
	}
	if err := os.WriteFile(filepath.Join(dir, baseline.Revision+".tar"), []byte("trusted"), 0o600); err != nil {
		t.Fatal(err)
	}
	response := requestRun(t, handler, requestJSON(baseline))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"Stage":"verified"`) || !strings.Contains(response.Body.String(), `"Active"`) {
		t.Fatalf("deploy response %d %s", response.Code, response.Body.String())
	}
	response = requestRun(t, handler, requestJSON(baseline))
	if response.Code != http.StatusOK || runtime.imports != 1 || runtime.starts != 2 {
		t.Fatalf("replay response %d imports=%d starts=%d: %s", response.Code, runtime.imports, runtime.starts, response.Body.String())
	}

	candidate := runRequest{
		Action: "deploy", OperationID: "fef10b9d-dbc9-4870-bb0e-cae09cd6f71c",
		Revision: failedRevision, Artifact: "sha256:" + strings.Repeat("2", 64), Attempt: "0000000000000002",
	}
	if err := os.WriteFile(filepath.Join(dir, candidate.Revision+".tar"), []byte("trusted"), 0o600); err != nil {
		t.Fatal(err)
	}
	response = requestRun(t, handler, requestJSON(candidate))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"Stage":"rolled-back"`) {
		t.Fatalf("canary response %d %s", response.Code, response.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, ".fail-canary-once-"+failedRevision+".consumed")); err != nil {
		t.Fatalf("canary marker: %v", err)
	}
	response = requestRun(t, handler, requestJSON(candidate))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"Stage":"verified"`) {
		t.Fatalf("healthy retry response %d %s", response.Code, response.Body.String())
	}

	healthRequest := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	healthResponse := httptest.NewRecorder()
	handler.ServeHTTP(healthResponse, healthRequest)
	if healthResponse.Code != http.StatusOK || healthResponse.Body.String() != failedRevision {
		t.Fatalf("health response %d %q", healthResponse.Code, healthResponse.Body.String())
	}
}

func TestDiagnosticsReportsFreshHealthAndRepairState(t *testing.T) {
	dir := t.TempDir()
	runtime := newFakeRuntime()
	route := newFakeRoute(t)
	d := newDaemon(dir, runtime, route, "")
	d.checkRoute = func(_ context.Context, _ string, revision string) error {
		_, active := route.Active()
		if active != revision {
			return errors.New("route mismatch")
		}
		return nil
	}
	handler := d.handler()

	assertDiagnostics(t, handler, "idle", "manual", "")
	input := runRequest{
		Action: "deploy", OperationID: "29ddc7dc-7095-4ae9-9671-e679d3330389",
		Revision: strings.Repeat("a", 40), Artifact: "sha256:" + strings.Repeat("1", 64), Attempt: "0000000000000001",
	}
	if err := os.WriteFile(filepath.Join(dir, input.Revision+".tar"), []byte("trusted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if response := requestRun(t, handler, requestJSON(input)); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	d.setRepairState("enabled")
	assertDiagnostics(t, handler, "healthy", "enabled", input.Revision)
	runtime.failing[targetFor(input).Worker] = true
	d.setRepairState("paused")
	assertDiagnostics(t, handler, "unhealthy", "paused", input.Revision)
}

func TestDiagnosticsReportsUnknownWithoutWaitingWhenBusy(t *testing.T) {
	d := newDaemon(t.TempDir(), newFakeRuntime(), newFakeRoute(t), "")
	d.mu.Lock()
	defer d.mu.Unlock()
	assertDiagnostics(t, d.handler(), "unknown", "manual", "")
}

func TestDiagnosticsAllowsOnlyGet(t *testing.T) {
	d := newDaemon(t.TempDir(), newFakeRuntime(), newFakeRoute(t), "")
	request := httptest.NewRequest(http.MethodPost, "/diagnostics", nil)
	response := httptest.NewRecorder()
	d.handler().ServeHTTP(response, request)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("diagnostics response %d allow=%q body=%s", response.Code, response.Header().Get("Allow"), response.Body.String())
	}
}

func assertDiagnostics(t *testing.T, handler http.Handler, health, repair, revision string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/diagnostics", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var got diagnosticsResponse
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &got) != nil {
		t.Fatalf("diagnostics response %d %s", response.Code, response.Body.String())
	}
	if got.Health != health || got.Repair != repair || got.Revision != revision {
		t.Fatalf("diagnostics = %+v, want health=%q repair=%q revision=%q", got, health, repair, revision)
	}
	checkedAt, err := time.Parse(time.RFC3339, got.CheckedAt)
	if err != nil || checkedAt.Location() != time.UTC || !strings.HasSuffix(got.CheckedAt, "Z") {
		t.Fatalf("checkedAt=%q err=%v", got.CheckedAt, err)
	}
	wantBody := `{"health":"` + health + `","checkedAt":"` + got.CheckedAt + `","repair":"` + repair + `","revision":"` + revision + `"}` + "\n"
	if response.Body.String() != wantBody {
		t.Fatalf("diagnostics body %q, want %q", response.Body.String(), wantBody)
	}
}

func TestRecoverRequiresExactCheckpointBinding(t *testing.T) {
	dir := t.TempDir()
	runtime := newFakeRuntime()
	daemon := newDaemon(dir, runtime, newFakeRoute(t), "")
	input := runRequest{
		Action: "deploy", OperationID: "29ddc7dc-7095-4ae9-9671-e679d3330389",
		Revision: strings.Repeat("a", 40), Artifact: "sha256:" + strings.Repeat("1", 64), Attempt: "0000000000000001",
	}
	if err := os.WriteFile(filepath.Join(dir, input.Revision+".tar"), []byte("trusted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if response := requestRun(t, daemon.handler(), requestJSON(input)); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	input.Action = "recover"
	input.Attempt = "0000000000000002"
	response := requestRun(t, daemon.handler(), requestJSON(input))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "execution_conflict") {
		t.Fatalf("recover response %d %s", response.Code, response.Body.String())
	}
}

func TestRestartReconcilesVerifiedRouteAndWorker(t *testing.T) {
	dir := t.TempDir()
	runtime := newFakeRuntime()
	firstRoute := newFakeRoute(t)
	first := newDaemon(dir, runtime, firstRoute, "")
	input := runRequest{
		Action: "deploy", OperationID: "29ddc7dc-7095-4ae9-9671-e679d3330389",
		Revision: strings.Repeat("a", 40), Artifact: "sha256:" + strings.Repeat("1", 64), Attempt: "0000000000000001",
	}
	if err := os.WriteFile(filepath.Join(dir, input.Revision+".tar"), []byte("trusted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if response := requestRun(t, first.handler(), requestJSON(input)); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}

	restartedRoute := newFakeRoute(t)
	restarted := newDaemon(dir, runtime, restartedRoute, "")
	if err := reconcileOnStart(t.Context(), restarted); err != nil {
		t.Fatal(err)
	}
	port, revision := restartedRoute.Active()
	want := targetFor(input)
	if port != want.Port || revision != input.Revision {
		t.Fatalf("reconciled route port=%d revision=%q", port, revision)
	}
}

func TestRestartPreservesInterruptedAttemptForExplicitRecovery(t *testing.T) {
	dir := t.TempDir()
	runtime := newFakeRuntime()
	first := newDaemon(dir, runtime, newFakeRoute(t), "")
	baseline := runRequest{
		Action: "deploy", OperationID: "29ddc7dc-7095-4ae9-9671-e679d3330389",
		Revision: strings.Repeat("a", 40), Artifact: "sha256:" + strings.Repeat("1", 64), Attempt: "0000000000000001",
	}
	candidate := runRequest{
		Action: "deploy", OperationID: "fef10b9d-dbc9-4870-bb0e-cae09cd6f71c",
		Revision: strings.Repeat("b", 40), Artifact: "sha256:" + strings.Repeat("2", 64), Attempt: "0000000000000002",
	}
	for _, input := range []runRequest{baseline, candidate} {
		if err := os.WriteFile(filepath.Join(dir, input.Revision+".tar"), []byte("trusted"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if response := requestRun(t, first.handler(), requestJSON(baseline)); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	runtime.failing[targetFor(candidate).Worker] = true
	runtime.failingRemove[targetFor(candidate).Endpoint] = true
	response := requestRun(t, first.handler(), requestJSON(candidate))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"Stage":"attention"`) {
		t.Fatalf("interrupted response %d %s", response.Code, response.Body.String())
	}

	restarted := newDaemon(dir, runtime, newFakeRoute(t), "")
	if err := reconcileOnStart(t.Context(), restarted); err != nil {
		t.Fatal(err)
	}
	if _, revision := restarted.route.Active(); revision != baseline.Revision {
		t.Fatal("last verified route was not restored")
	}
	response = requestRun(t, restarted.handler(), `{"Action":"status"}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"Stage":"attention"`) || !strings.Contains(response.Body.String(), candidate.OperationID) {
		t.Fatalf("status response %d %s", response.Code, response.Body.String())
	}
	delete(runtime.failingRemove, targetFor(candidate).Endpoint)
	candidate.Action = "recover"
	response = requestRun(t, restarted.handler(), requestJSON(candidate))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"Stage":"rolled-back"`) {
		t.Fatalf("recover response %d %s", response.Code, response.Body.String())
	}
}

func TestEventsAreNewestFirstAndCorruptionFailsClosed(t *testing.T) {
	dir := t.TempDir()
	daemon := newDaemon(dir, newFakeRuntime(), newFakeRoute(t), "")
	input := runRequest{
		Action: "deploy", OperationID: "29ddc7dc-7095-4ae9-9671-e679d3330389",
		Revision: strings.Repeat("a", 40), Artifact: "sha256:" + strings.Repeat("1", 64), Attempt: "0000000000000001",
	}
	if err := os.WriteFile(filepath.Join(dir, input.Revision+".tar"), []byte("trusted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if response := requestRun(t, daemon.handler(), requestJSON(input)); response.Code != http.StatusOK {
		t.Fatal(response.Body.String())
	}
	request := httptest.NewRequest(http.MethodGet, "/events", nil)
	response := httptest.NewRecorder()
	daemon.handler().ServeHTTP(response, request)
	var events []struct {
		Operation string `json:"operation"`
		Stage     string `json:"stage"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &events) != nil || len(events) != 4 || events[0].Stage != "verified" || events[3].Stage != "starting" || events[0].Operation != input.OperationID {
		t.Fatalf("events response %d %s", response.Code, response.Body.String())
	}
	if err := os.WriteFile(filepath.Join(dir, checkpointApp+".events.jsonl"), []byte("not-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	daemon.handler().ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || response.Body.String() != "{\"Error\":\"events_unavailable\"}\n" {
		t.Fatalf("corrupt events response %d %s", response.Code, response.Body.String())
	}
}

func TestStatusIsReadOnlyAndRejectsUnknownInput(t *testing.T) {
	d := newDaemon(t.TempDir(), newFakeRuntime(), newFakeRoute(t), "")
	response := requestRun(t, d.handler(), `{"Action":"status","Fault":"canary"}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unknown field response %d %s", response.Code, response.Body.String())
	}
	response = requestRun(t, d.handler(), `{"Action":"status"}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"Active"`) || !strings.Contains(response.Body.String(), `"UpdatedAt":"0001-01-01T00:00:00Z"`) {
		t.Fatalf("status response %d %s", response.Code, response.Body.String())
	}
}

func TestInventoryHandlerAndMemoryParsing(t *testing.T) {
	d := newDaemon(t.TempDir(), newFakeRuntime(), newFakeRoute(t), "")
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	d.readInventory = func(string) (inventory, error) {
		return inventory{FreeBytes: 12, FreeMemoryBytes: 34, ObservedAt: now}, nil
	}
	request := httptest.NewRequest(http.MethodGet, "/inventory", nil)
	response := httptest.NewRecorder()
	d.handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Body.String() != "{\"FreeBytes\":12,\"FreeMemoryBytes\":34,\"ObservedAt\":\"2026-12-25T12:00:00Z\"}\n" {
		t.Fatalf("inventory response %d %s", response.Code, response.Body.String())
	}
	path := filepath.Join(t.TempDir(), "meminfo")
	if err := os.WriteFile(path, []byte("MemTotal: 2000 kB\nMemAvailable: 1024 kB\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	available, err := readAvailableMemory(path)
	if err != nil || available != 1024*1024 {
		t.Fatalf("available=%d err=%v", available, err)
	}
}

func TestPrivateDirectoryLockAndSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "norn-p9-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ensurePrivateDirectory(dir); err != nil {
		t.Fatal(err)
	}
	first, err := acquireProcessLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Flock(int(first.Fd()), syscall.LOCK_UN)
		_ = first.Close()
	}()
	if second, err := acquireProcessLock(dir); err == nil {
		_ = second.Close()
		t.Fatal("second process lock unexpectedly succeeded")
	}
	socketPath := filepath.Join(dir, "executor.sock")
	if err := os.WriteFile(socketPath, []byte("do not replace"), 0o600); err != nil {
		t.Fatal(err)
	}
	if listener, _, err := listenUnix(dir); err == nil {
		_ = listener.Close()
		t.Fatal("regular file at socket path was replaced")
	}
}
