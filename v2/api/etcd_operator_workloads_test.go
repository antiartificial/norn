package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"

	"norn/v2/api/config"
	"norn/v2/api/connector"
	"norn/v2/api/database"
	"norn/v2/api/handler"
	"norn/v2/api/model"
	"norn/v2/api/store"
)

type fakeOpWorkloadStore struct {
	mu       sync.Mutex
	ops      []model.Operation
	byKey    map[string]store.AcceptedOperation
	catalog  store.DatabaseCatalogRevision
	replicas map[string]int
}

func newFakeOpWorkloadStore() *fakeOpWorkloadStore {
	return &fakeOpWorkloadStore{
		byKey:    make(map[string]store.AcceptedOperation),
		replicas: map[string]int{"web": 2},
		catalog: store.DatabaseCatalogRevision{
			Revision: 5,
			Catalog: database.Catalog{
				APIVersion: database.APIVersion,
				Services: []database.DatabaseService{{
					APIVersion: database.APIVersion, ID: "staging-pg", Generation: 1, Purpose: database.PurposeApplication,
					Engine: database.EnginePostgreSQL, EngineVersion: "16", ProviderRef: "do:staging-pg",
					Endpoint: database.DatabaseEndpoint{Host: "10.43.0.99", Port: 25060},
					Topology: database.DatabaseTopology{Mode: database.TopologyLocalShared, AvailabilityClass: database.AvailabilitySingleHost},
					TLS:      database.DatabaseTLSPolicy{MinimumMode: database.TLSDisabled},
					Recovery: database.RecoveryPolicy{Capabilities: []database.Capability{database.CapabilityRuntime, database.CapabilityMigration}},
				}},
				Bindings: []database.DatabaseBinding{{
					APIVersion: database.APIVersion, ID: "primary", ServiceID: "staging-pg",
					Database: "norn", Role: "app", Generation: 1,
					CredentialRef: "secret:staging/primary",
					TLS:           database.DatabaseTLS{Mode: database.TLSDisabled},
				}},
				Profiles: []database.DeploymentProfile{{
					APIVersion: database.APIVersion, ID: "staging", Topology: database.DeploymentTopologyLocal,
					AvailabilityClass: database.AvailabilitySingleHost,
					DatabaseBindings:  map[string]string{"primary": "primary"},
				}},
			},
		},
	}
}

func (f *fakeOpWorkloadStore) Authority(context.Context) (string, error) {
	return "norn://staging", nil
}
func (f *fakeOpWorkloadStore) ActiveDatabaseCatalog(context.Context) (store.DatabaseCatalogRevision, error) {
	return f.catalog, nil
}
func (f *fakeOpWorkloadStore) DesiredReplicaCounts(_ context.Context, _, _ string) (map[string]int, error) {
	return f.replicas, nil
}
func (f *fakeOpWorkloadStore) keyFor(i store.OperationRequestIdentity) string {
	return i.Kind + "|" + i.Resource + "|" + i.Actor.Subject + "|" + i.Key
}
func (f *fakeOpWorkloadStore) ResolveIdentity(_ context.Context, i store.OperationRequestIdentity) (store.AcceptedOperation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if got, ok := f.byKey[f.keyFor(i)]; ok {
		return got, nil
	}
	return store.AcceptedOperation{}, store.ErrAcceptanceNotFound
}
func (f *fakeOpWorkloadStore) Accept(_ context.Context, a store.OperationAcceptance) (store.AcceptedOperation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.keyFor(a.Identity)
	if prior, ok := f.byKey[k]; ok {
		if prior.Intent.Fingerprint != a.Fingerprint {
			return store.AcceptedOperation{}, store.ErrAcceptanceConflict
		}
		prior.Replayed = true
		return prior, nil
	}
	acc := store.AcceptedOperation{
		Operation: a.Operation,
		Intent:    store.SignedAcceptanceIntent{Fingerprint: a.Fingerprint},
	}
	f.byKey[k] = acc
	f.ops = append([]model.Operation{a.Operation}, f.ops...)
	return acc, nil
}
func (f *fakeOpWorkloadStore) ListOperations(_ context.Context, limit int) ([]model.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if limit > len(f.ops) {
		limit = len(f.ops)
	}
	out := make([]model.Operation, limit)
	copy(out, f.ops[:limit])
	return out, nil
}
func (f *fakeOpWorkloadStore) ListOperationsByKind(_ context.Context, kind string, limit int) ([]model.Operation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []model.Operation
	for _, op := range f.ops {
		if op.Kind == kind {
			out = append(out, op)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

type fakeOpIdentityStore struct{}

func (fakeOpIdentityStore) RootAccessToken(_ context.Context, tokenID string) (string, error) {
	return "root:" + tokenID, nil
}

type fakeOpConnector struct {
	mu           sync.Mutex
	submitted    []connector.SubmitRequest
	restarted    []string
	healthyCalls []string
	logText      string
	events       []string
}

func (c *fakeOpConnector) Name() string { return connector.NomadConsul }
func (c *fakeOpConnector) Info(context.Context) connector.Info {
	return connector.Info{Name: connector.NomadConsul, Available: true}
}
func (c *fakeOpConnector) Validate(*model.InfraSpec, bool) error { return nil }
func (c *fakeOpConnector) Healthy(context.Context) error         { return nil }
func (c *fakeOpConnector) Submit(_ context.Context, req connector.SubmitRequest) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.submitted = append(c.submitted, req)
	c.events = append(c.events, "submit:"+req.Image)
	return "eval-123", nil
}
func (c *fakeOpConnector) Poll(_ context.Context, app string, region model.ResolvedRegion) ([]connector.Allocation, error) {
	healthy := true
	return []connector.Allocation{{ID: "alloc123", Process: "web", Status: "running", Healthy: &healthy, NodeRegion: region.Name}}, nil
}
func (c *fakeOpConnector) WaitHealthy(_ context.Context, app string, _ model.ResolvedRegion, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.healthyCalls = append(c.healthyCalls, app)
	c.events = append(c.events, "healthy:"+app)
	return nil
}
func (c *fakeOpConnector) Promote(context.Context, string, model.ResolvedRegion) error { return nil }
func (c *fakeOpConnector) Fail(context.Context, string, model.ResolvedRegion) error    { return nil }
func (c *fakeOpConnector) Status(context.Context, string) (string, error)              { return "running", nil }
func (c *fakeOpConnector) Restart(_ context.Context, app string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restarted = append(c.restarted, app)
	return nil
}
func (c *fakeOpConnector) Scale(context.Context, string, string, int) error { return nil }
func (c *fakeOpConnector) ServiceHealth(context.Context, string) ([]connector.ServiceHealth, error) {
	return nil, nil
}
func (c *fakeOpConnector) EndpointOrigin(context.Context, *model.InfraSpec) (string, error) {
	return "", nil
}
func (c *fakeOpConnector) JobResourceUsage(context.Context, string) ([]connector.ResourceUsage, error) {
	return nil, nil
}
func (c *fakeOpConnector) ClusterStats(context.Context) (int, int, []connector.UptimeEntry, error) {
	return 0, 0, nil, nil
}
func (c *fakeOpConnector) StreamLogs(context.Context, string, bool) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(c.logText)), nil
}
func (c *fakeOpConnector) ResolveExecTarget(context.Context, string, string, string) (string, string, error) {
	return "", "", nil
}
func (c *fakeOpConnector) ExecWebSocket(context.Context, string, string, []string, *websocket.Conn) error {
	return nil
}

type fakeMigrationRunner struct {
	mu     sync.Mutex
	calls  []string
	events *[]string
}

func (m *fakeMigrationRunner) RunMigration(_ context.Context, spec *model.InfraSpec, image string, _ model.ResolvedRegion, dbRev int64, opID string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := spec.App + ":" + image
	m.calls = append(m.calls, entry)
	if m.events != nil {
		*m.events = append(*m.events, "migrate:"+image)
	}
	return spec.App + "-migrate-" + shortOpPrefix(opID), nil
}

func mustTestClaim(t *testing.T, opID string) store.OperationClaim {
	t.Helper()
	claim, err := store.NewOperationClaim(opID, "worker-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	return claim
}

func writeTestAppFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	appDir := filepath.Join(dir, "demo-web")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	spec := `schemaVersion: norn.app/v2
name: demo-web
deploy: true
migrations: "./bin/migrate up"
regions:
  nyc3:
    nomadRegion: global
databases:
  - name: primary
    purpose: application
    capabilities: [runtime, migration]
    runtime:
      env: DATABASE_URL
processes:
  web:
    port: 8080
    scaling:
      min: 2
      max: 3
    health:
      path: /healthz
`
	specPath := filepath.Join(appDir, "infraspec.yaml")
	if err := os.WriteFile(specPath, []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := model.LoadInfraSpec(specPath); err != nil {
		t.Fatalf("test fixture infraspec.yaml invalid: %v", err)
	}
	return dir
}

func withPrincipal(p handler.AccessPrincipal) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cp := p
			next.ServeHTTP(w, handler.WithAccessPrincipal(r, &cp))
		})
	}
}

func TestEtcdOperatorWorkloadsEndToEndLifecycle(t *testing.T) {
	appsDir := writeTestAppFixture(t)
	st := newFakeOpWorkloadStore()
	conn := &fakeOpConnector{logText: "line-1\nline-2\n"}
	mig := &fakeMigrationRunner{events: &conn.events}
	rt := &etcdOperatorWorkloadRuntime{
		cfg:        &config.Config{AppsDir: appsDir, DatabaseProfile: "staging"},
		store:      st,
		identities: fakeOpIdentityStore{},
		workloads:  conn,
		migrations: mig,
	}
	opPrincipal := handler.AccessPrincipal{
		Source:   handler.AccessPrincipalSourceManagedToken,
		TokenID:  "tok-1",
		DeviceID: "dev-1",
		Scopes:   []string{handler.ScopeAPIRead, handler.ScopeAPIWrite},
	}
	router := chi.NewRouter()
	registerEtcdOperatorWorkloadRoutes(router, rt, withPrincipal(opPrincipal), withPrincipal(opPrincipal))

	// 1. ListApps and GetApp return live status and healthy allocations.
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/apps status=%d body=%s", rec.Code, rec.Body.String())
	}
	var apps []model.AppStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &apps); err != nil || len(apps) != 1 || !apps[0].Healthy {
		t.Fatalf("unexpected apps payload: %+v err=%v", apps, err)
	}

	// 2. Deploy is idempotent, rejects conflicting key reuse, and runs migration before Nomad submit.
	deployReq := func(key, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo-web/deploy", bytes.NewBufferString(body))
		req.Header.Set("Idempotency-Key", key)
		out := httptest.NewRecorder()
		router.ServeHTTP(out, req)
		return out
	}
	first := deployReq("deploy-v1", `{"image":"ghcr.io/org/demo-web:v1","commitSha":"aaa111"}`)
	if first.Code != http.StatusAccepted {
		t.Fatalf("deploy v1 status=%d body=%s", first.Code, first.Body.String())
	}
	var op1 model.Operation
	_ = json.Unmarshal(first.Body.Bytes(), &op1)

	replay := deployReq("deploy-v1", `{"image":"ghcr.io/org/demo-web:v1","commitSha":"aaa111"}`)
	if replay.Code != http.StatusOK {
		t.Fatalf("idempotent replay status=%d body=%s", replay.Code, replay.Body.String())
	}
	conflict := deployReq("deploy-v1", `{"image":"ghcr.io/org/demo-web:v2","commitSha":"bbb222"}`)
	if conflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict on reused key, got %d body=%s", conflict.Code, conflict.Body.String())
	}

	exec := &etcdOperatorWorkloadExecutor{rt: rt}
	res1, err := exec.ExecuteOperation(context.Background(), &op1, mustTestClaim(t, op1.ID))
	if err != nil || res1.Status != model.OperationSucceeded {
		t.Fatalf("execute deploy v1 res=%+v err=%v", res1, err)
	}
	wantOrder := []string{"migrate:ghcr.io/org/demo-web:v1", "submit:ghcr.io/org/demo-web:v1", "healthy:demo-web"}
	if strings.Join(conn.events, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("deploy execution order=%v want=%v", conn.events, wantOrder)
	}
	// Mark v1 succeeded and deploy v2 succeeded so automatic rollback picks v1.
	st.ops[0].Status = model.OperationSucceeded
	second := deployReq("deploy-v2", `{"image":"ghcr.io/org/demo-web:v2","commitSha":"bbb222"}`)
	if second.Code != http.StatusAccepted {
		t.Fatalf("deploy v2 status=%d body=%s", second.Code, second.Body.String())
	}
	st.ops[0].Status = model.OperationSucceeded

	// 3. Automatic rollback selects v1 and skips migrations.
	rbReq := httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo-web/rollback", nil)
	rbReq.Header.Set("Idempotency-Key", "rb-1")
	rbRec := httptest.NewRecorder()
	router.ServeHTTP(rbRec, rbReq)
	if rbRec.Code != http.StatusAccepted {
		t.Fatalf("rollback status=%d body=%s", rbRec.Code, rbRec.Body.String())
	}
	var rbOp model.Operation
	_ = json.Unmarshal(rbRec.Body.Bytes(), &rbOp)
	if rbOp.Ref != "ghcr.io/org/demo-web:v1" {
		t.Fatalf("expected rollback target v1, got %q", rbOp.Ref)
	}
	conn.events = nil
	resRB, err := exec.ExecuteOperation(context.Background(), &rbOp, mustTestClaim(t, rbOp.ID))
	if err != nil || resRB.Status != model.OperationSucceeded {
		t.Fatalf("execute rollback res=%+v err=%v", resRB, err)
	}
	if strings.Join(conn.events, ",") != "submit:ghcr.io/org/demo-web:v1,healthy:demo-web" {
		t.Fatalf("rollback should skip migration and submit v1, got events=%v", conn.events)
	}

	// 4. Restart queues and executes restart via connector.
	rstReq := httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo-web/restart", nil)
	rstReq.Header.Set("Idempotency-Key", "rst-1")
	rstRec := httptest.NewRecorder()
	router.ServeHTTP(rstRec, rstReq)
	if rstRec.Code != http.StatusAccepted {
		t.Fatalf("restart status=%d body=%s", rstRec.Code, rstRec.Body.String())
	}
	var rstOp model.Operation
	_ = json.Unmarshal(rstRec.Body.Bytes(), &rstOp)
	resRst, err := exec.ExecuteOperation(context.Background(), &rstOp, mustTestClaim(t, rstOp.ID))
	if err != nil || resRst.Status != model.OperationSucceeded || len(conn.restarted) != 1 || conn.restarted[0] != "demo-web" {
		t.Fatalf("restart exec res=%+v restarted=%v err=%v", resRst, conn.restarted, err)
	}

	// 5. Standalone migrations endpoint queues and executes migration batch job.
	migReq := httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo-web/migrations", bytes.NewBufferString(`{"image":"ghcr.io/org/demo-web:v2"}`))
	migReq.Header.Set("Idempotency-Key", "mig-1")
	migRec := httptest.NewRecorder()
	router.ServeHTTP(migRec, migReq)
	if migRec.Code != http.StatusAccepted {
		t.Fatalf("migrations status=%d body=%s", migRec.Code, migRec.Body.String())
	}
	var migOp model.Operation
	_ = json.Unmarshal(migRec.Body.Bytes(), &migOp)
	resMig, err := exec.ExecuteOperation(context.Background(), &migOp, mustTestClaim(t, migOp.ID))
	if err != nil || resMig.Status != model.OperationSucceeded {
		t.Fatalf("migrate exec res=%+v err=%v", resMig, err)
	}

	// 6. Logs stream succeeds for operator and rejects wrong app-bound credential.
	logRec := httptest.NewRecorder()
	router.ServeHTTP(logRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo-web/logs", nil))
	if logRec.Code != http.StatusOK || logRec.Body.String() != "line-1\nline-2\n" {
		t.Fatalf("logs status=%d body=%q", logRec.Code, logRec.Body.String())
	}
	otherAppRouter := chi.NewRouter()
	wrongApp := opPrincipal
	wrongApp.App = "other-app"
	registerEtcdOperatorWorkloadRoutes(otherAppRouter, rt, withPrincipal(wrongApp), withPrincipal(wrongApp))
	deniedLog := httptest.NewRecorder()
	otherAppRouter.ServeHTTP(deniedLog, httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo-web/logs", nil))
	if deniedLog.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-app log read, got %d", deniedLog.Code)
	}

	// 7. Capabilities expose operator workloads and drop app-mutations from unsupported.
	caps := etcdFleetCapabilities(&config.Config{Environment: "staging"}, false, true, true, true, false, true)
	endpoints := caps["endpoints"].(map[string]string)
	for _, key := range []string{"apps", "app", "appOperations", "appLogs", "appDeploy", "appRollback", "appRestart", "appMigrations"} {
		if endpoints[key] == "" {
			t.Fatalf("missing endpoint %q in capabilities: %+v", key, endpoints)
		}
	}
	for _, item := range caps["unsupported"].([]string) {
		if item == "app-mutations" || item == "other-app-mutations" {
			t.Fatalf("operator workloads should clear %q from unsupported: %+v", item, caps["unsupported"])
		}
	}
}

func TestEtcdOperatorDeployFromFilesystemInfraSpecWithoutPreexistingCatalog(t *testing.T) {
	emptyAppsDir := t.TempDir()
	st := newFakeOpWorkloadStore()
	conn := &fakeOpConnector{logText: "booted\n"}
	mig := &fakeMigrationRunner{events: &conn.events}
	rt := &etcdOperatorWorkloadRuntime{
		cfg:        &config.Config{AppsDir: emptyAppsDir, AppCatalogReadOnly: true, DatabaseProfile: "staging"},
		store:      st,
		identities: fakeOpIdentityStore{},
		workloads:  conn,
		migrations: mig,
	}
	opPrincipal := handler.AccessPrincipal{
		Source:   handler.AccessPrincipalSourceManagedToken,
		TokenID:  "tok-spec",
		DeviceID: "dev-spec",
		Scopes:   []string{handler.ScopeAPIRead, handler.ScopeAPIWrite},
	}
	router := chi.NewRouter()
	registerEtcdOperatorWorkloadRoutes(router, rt, withPrincipal(opPrincipal), withPrincipal(opPrincipal))

	repoInfraSpec := `schemaVersion: norn.app/v2
name: repo-native-app
deploy: true
migrations: "./bin/migrate up"
regions:
  nyc3:
    nomadRegion: global
databases:
  - name: primary
    purpose: application
    capabilities: [runtime, migration]
    runtime:
      env: DATABASE_URL
processes:
  web:
    port: 3000
    health:
      path: /readyz
`
	// Name mismatch in uploaded infraspec.yaml must fail closed with 400.
	badBody, _ := json.Marshal(map[string]any{
		"image":         "ghcr.io/org/repo-native-app:v1",
		"commitSha":     "deadbeef",
		"infraspecYaml": strings.Replace(repoInfraSpec, "name: repo-native-app", "name: wrong-name", 1),
	})
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/apps/repo-native-app/deploy", bytes.NewReader(badBody))
	badReq.Header.Set("Idempotency-Key", "bad-spec")
	badRec := httptest.NewRecorder()
	router.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on mismatched infraspec name, got %d body=%s", badRec.Code, badRec.Body.String())
	}

	// Valid repo filesystem infraspec.yaml deploys cleanly with read-only server AppsDir.
	goodBody, _ := json.Marshal(map[string]any{
		"image":         "ghcr.io/org/repo-native-app:v1",
		"commitSha":     "deadbeef",
		"infraspecYaml": repoInfraSpec,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/apps/repo-native-app/deploy", bytes.NewReader(goodBody))
	req.Header.Set("Idempotency-Key", "good-spec-1")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("deploy from filesystem spec status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		model.Operation
		OperationID string `json:"operationId"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.OperationID == "" || resp.OperationID != resp.ID {
		t.Fatalf("expected operationId compatibility field, got %+v err=%v", resp, err)
	}
	if _, err := os.Stat(filepath.Join(emptyAppsDir, "repo-native-app", "infraspec.yaml")); !os.IsNotExist(err) {
		t.Fatalf("read-only AppsDir should not be written, got err=%v", err)
	}

	// App is now discoverable through GET /api/v1/apps/{id} directly from etcd snapshot,
	// and worker executes migration + Nomad submit cleanly.
	getRec := httptest.NewRecorder()
	router.ServeHTTP(getRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/repo-native-app", nil))
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/apps/repo-native-app status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	exec := &etcdOperatorWorkloadExecutor{rt: rt}
	res, err := exec.ExecuteOperation(context.Background(), &resp.Operation, mustTestClaim(t, resp.ID))
	if err != nil || res.Status != model.OperationSucceeded {
		t.Fatalf("execute repo-native deploy res=%+v err=%v", res, err)
	}

	// When AppCatalogReadOnly is false, deploying mirrors infraspec.yaml to disk.
	rt.cfg.AppCatalogReadOnly = false
	mirrorReq := httptest.NewRequest(http.MethodPost, "/api/apps/repo-native-app/deploy", bytes.NewReader(goodBody))
	mirrorReq.Header.Set("Idempotency-Key", "good-spec-mirror")
	mirrorRec := httptest.NewRecorder()
	router.ServeHTTP(mirrorRec, mirrorReq)
	if mirrorRec.Code != http.StatusAccepted {
		t.Fatalf("compat /api/apps deploy status=%d body=%s", mirrorRec.Code, mirrorRec.Body.String())
	}
	mirrored, err := os.ReadFile(filepath.Join(emptyAppsDir, "repo-native-app", "infraspec.yaml"))
	if err != nil || string(mirrored) != repoInfraSpec {
		t.Fatalf("expected mirrored infraspec.yaml on disk, err=%v", err)
	}
}

func TestEtcdOperatorScaleDriftVisibility(t *testing.T) {
	appsDir := writeTestAppFixture(t)
	st := newFakeOpWorkloadStore()
	conn := &fakeOpConnector{}
	rt := &etcdOperatorWorkloadRuntime{
		cfg:        &config.Config{AppsDir: appsDir, DatabaseProfile: "staging"},
		store:      st,
		identities: fakeOpIdentityStore{},
		workloads:  conn,
	}
	opPrincipal := handler.AccessPrincipal{
		Source:   handler.AccessPrincipalSourceManagedToken,
		TokenID:  "tok-scale",
		DeviceID: "dev-scale",
		Scopes:   []string{handler.ScopeAPIRead, handler.ScopeAPIWrite},
	}
	router := chi.NewRouter()
	registerEtcdOperatorWorkloadRoutes(router, rt, withPrincipal(opPrincipal), withPrincipal(opPrincipal))

	// Initially matches infraspec.yaml (web scaling.min=2 -> specReplicas=2, liveReplicas=2, scaleDrift=false).
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo-web", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/apps/demo-web status=%d body=%s", rec.Code, rec.Body.String())
	}
	var initial model.AppStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &initial); err != nil {
		t.Fatalf("unmarshal initial status: %v", err)
	}
	if initial.SpecReplicas != 2 || initial.LiveReplicas != 2 || initial.ScaleDrift {
		t.Fatalf("initial status = spec:%d live:%d drift:%v, want spec:2 live:2 drift:false",
			initial.SpecReplicas, initial.LiveReplicas, initial.ScaleDrift)
	}
	if strings.Contains(rec.Body.String(), `"scaleDrift"`) {
		t.Fatalf("scaleDrift should be omitted when false: %s", rec.Body.String())
	}

	// Scale web from 2 to 3 via ScaleApp and execute the operation.
	scaleReq := httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo-web/scale", bytes.NewBufferString(`{"group":"web","count":3}`))
	scaleReq.Header.Set("Idempotency-Key", "scale-up-3")
	scaleRec := httptest.NewRecorder()
	router.ServeHTTP(scaleRec, scaleReq)
	if scaleRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/v1/apps/demo-web/scale status=%d body=%s", scaleRec.Code, scaleRec.Body.String())
	}
	var scaleOp model.Operation
	if err := json.Unmarshal(scaleRec.Body.Bytes(), &scaleOp); err != nil {
		t.Fatalf("unmarshal scale op: %v", err)
	}
	exec := &etcdOperatorWorkloadExecutor{rt: rt}
	res, err := exec.ExecuteOperation(context.Background(), &scaleOp, mustTestClaim(t, scaleOp.ID))
	if err != nil || res.Status != model.OperationSucceeded {
		t.Fatalf("execute scale op res=%+v err=%v", res, err)
	}
	st.ops[0].Status = model.OperationSucceeded

	// appStatus must now report ScaleDrift: true with SpecReplicas: 2 and LiveReplicas: 3.
	driftRec := httptest.NewRecorder()
	router.ServeHTTP(driftRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo-web", nil))
	if driftRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/apps/demo-web after scale status=%d body=%s", driftRec.Code, driftRec.Body.String())
	}
	var drifted model.AppStatus
	if err := json.Unmarshal(driftRec.Body.Bytes(), &drifted); err != nil {
		t.Fatalf("unmarshal drifted status: %v", err)
	}
	if !drifted.ScaleDrift || drifted.SpecReplicas != 2 || drifted.LiveReplicas != 3 {
		t.Fatalf("drifted status = spec:%d live:%d drift:%v, want spec:2 live:3 drift:true",
			drifted.SpecReplicas, drifted.LiveReplicas, drifted.ScaleDrift)
	}

	// Scaling back to 2 clears ScaleDrift.
	backReq := httptest.NewRequest(http.MethodPost, "/api/v1/apps/demo-web/scale", bytes.NewBufferString(`{"group":"web","count":2}`))
	backReq.Header.Set("Idempotency-Key", "scale-back-2")
	backRec := httptest.NewRecorder()
	router.ServeHTTP(backRec, backReq)
	if backRec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/v1/apps/demo-web/scale back status=%d body=%s", backRec.Code, backRec.Body.String())
	}
	st.ops[0].Status = model.OperationSucceeded

	clearedRec := httptest.NewRecorder()
	router.ServeHTTP(clearedRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/demo-web", nil))
	var cleared model.AppStatus
	if err := json.Unmarshal(clearedRec.Body.Bytes(), &cleared); err != nil {
		t.Fatalf("unmarshal cleared status: %v", err)
	}
	if cleared.ScaleDrift || cleared.SpecReplicas != 2 || cleared.LiveReplicas != 2 {
		t.Fatalf("cleared status = spec:%d live:%d drift:%v, want spec:2 live:2 drift:false",
			cleared.SpecReplicas, cleared.LiveReplicas, cleared.ScaleDrift)
	}
}

type fakeOpSecretStore struct {
	mu   sync.Mutex
	data map[string]map[string]string
}

func newFakeOpSecretStore() *fakeOpSecretStore {
	return &fakeOpSecretStore{data: make(map[string]map[string]string)}
}

func (f *fakeOpSecretStore) List(app string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.data[app]
	if !ok {
		return nil, os.ErrNotExist
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys, nil
}

func (f *fakeOpSecretStore) Set(app string, updates map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.data[app] == nil {
		f.data[app] = make(map[string]string)
	}
	for k, v := range updates {
		f.data[app][k] = v
	}
	return nil
}

func (f *fakeOpSecretStore) Delete(app string, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.data[app]
	if !ok {
		return os.ErrNotExist
	}
	delete(m, key)
	return nil
}

func TestEtcdOperatorSecretsLifecycleAndStatus(t *testing.T) {
	appsDir := t.TempDir()
	appDir := filepath.Join(appsDir, "secret-web")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	spec := `schemaVersion: norn.app/v2
name: secret-web
deploy: true
secrets:
  - API_KEY
  - JWT_SECRET
regions:
  nyc3:
    nomadRegion: global
processes:
  web:
    port: 8080
    health:
      path: /healthz
`
	specPath := filepath.Join(appDir, "infraspec.yaml")
	if err := os.WriteFile(specPath, []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := model.LoadInfraSpec(specPath); err != nil {
		t.Fatalf("fixture infraspec.yaml invalid: %v", err)
	}

	secretStore := newFakeOpSecretStore()
	rt := &etcdOperatorWorkloadRuntime{
		cfg:        &config.Config{AppsDir: appsDir},
		store:      newFakeOpWorkloadStore(),
		identities: fakeOpIdentityStore{},
		workloads:  &fakeOpConnector{},
		secrets:    secretStore,
	}
	opPrincipal := handler.AccessPrincipal{
		Source:   handler.AccessPrincipalSourceManagedToken,
		TokenID:  "tok-sec",
		DeviceID: "dev-sec",
		Scopes:   []string{handler.ScopeAPIRead, handler.ScopeAPIWrite},
	}
	router := chi.NewRouter()
	registerEtcdOperatorWorkloadRoutes(router, rt, withPrincipal(opPrincipal), withPrincipal(opPrincipal))

	// 1. Initial GET /secrets returns empty list and GET /secrets/status reports missingEncrypted and ok:false.
	listRec := httptest.NewRecorder()
	router.ServeHTTP(listRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/secret-web/secrets", nil))
	if listRec.Code != http.StatusOK || strings.TrimSpace(listRec.Body.String()) != "[]" {
		t.Fatalf("initial GET /secrets status=%d body=%s", listRec.Code, listRec.Body.String())
	}

	statusRec := httptest.NewRecorder()
	router.ServeHTTP(statusRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/secret-web/secrets/status", nil))
	if statusRec.Code != http.StatusOK {
		t.Fatalf("initial GET /secrets/status status=%d body=%s", statusRec.Code, statusRec.Body.String())
	}
	var initial handler.SecretStatus
	if err := json.Unmarshal(statusRec.Body.Bytes(), &initial); err != nil {
		t.Fatalf("unmarshal initial status: %v", err)
	}
	if initial.OK || strings.Join(initial.MissingEncrypted, ",") != "API_KEY,JWT_SECRET" {
		t.Fatalf("unexpected initial status: %+v", initial)
	}

	// 2. PUT rejects empty map (400) and invalid key syntax (400).
	emptyRec := httptest.NewRecorder()
	router.ServeHTTP(emptyRec, httptest.NewRequest(http.MethodPut, "/api/v1/apps/secret-web/secrets", bytes.NewBufferString(`{}`)))
	if emptyRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on empty map, got %d body=%s", emptyRec.Code, emptyRec.Body.String())
	}
	badKeyRec := httptest.NewRecorder()
	router.ServeHTTP(badKeyRec, httptest.NewRequest(http.MethodPut, "/api/v1/apps/secret-web/secrets", bytes.NewBufferString(`{"1INVALID":"val"}`)))
	if badKeyRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid key, got %d body=%s", badKeyRec.Code, badKeyRec.Body.String())
	}

	// 3. PUT valid updates succeeds (200) with sorted keys.
	putRec := httptest.NewRecorder()
	router.ServeHTTP(putRec, httptest.NewRequest(http.MethodPut, "/api/v1/apps/secret-web/secrets", bytes.NewBufferString(`{"JWT_SECRET":"s2","API_KEY":"s1"}`)))
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /secrets status=%d body=%s", putRec.Code, putRec.Body.String())
	}
	var putResp struct {
		Status string   `json:"status"`
		Keys   []string `json:"keys"`
	}
	if err := json.Unmarshal(putRec.Body.Bytes(), &putResp); err != nil || putResp.Status != "updated" || strings.Join(putResp.Keys, ",") != "API_KEY,JWT_SECRET" {
		t.Fatalf("unexpected PUT response: %+v err=%v", putResp, err)
	}

	// 4. GET /secrets lists saved keys sorted, and GET /secrets/status reports ok:true with empty missingEncrypted.
	listAfterRec := httptest.NewRecorder()
	router.ServeHTTP(listAfterRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/secret-web/secrets", nil))
	if listAfterRec.Code != http.StatusOK {
		t.Fatalf("GET /secrets after PUT status=%d body=%s", listAfterRec.Code, listAfterRec.Body.String())
	}
	var keys []string
	if err := json.Unmarshal(listAfterRec.Body.Bytes(), &keys); err != nil || strings.Join(keys, ",") != "API_KEY,JWT_SECRET" {
		t.Fatalf("unexpected keys after PUT: %v err=%v", keys, err)
	}

	okStatusRec := httptest.NewRecorder()
	router.ServeHTTP(okStatusRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/secret-web/secrets/status", nil))
	if okStatusRec.Code != http.StatusOK {
		t.Fatalf("GET /secrets/status after PUT status=%d body=%s", okStatusRec.Code, okStatusRec.Body.String())
	}
	var okStatus handler.SecretStatus
	if err := json.Unmarshal(okStatusRec.Body.Bytes(), &okStatus); err != nil {
		t.Fatalf("unmarshal ok status: %v", err)
	}
	if !okStatus.OK || len(okStatus.MissingEncrypted) != 0 || len(okStatus.EncryptedUndeclared) != 0 {
		t.Fatalf("expected ok:true with no missing/undeclared, got %+v", okStatus)
	}

	// 5. DELETE removes key and /secrets/status reflects it back in missingEncrypted.
	delBadRec := httptest.NewRecorder()
	router.ServeHTTP(delBadRec, httptest.NewRequest(http.MethodDelete, "/api/v1/apps/secret-web/secrets/bad-key", nil))
	if delBadRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid delete key, got %d body=%s", delBadRec.Code, delBadRec.Body.String())
	}

	delRec := httptest.NewRecorder()
	router.ServeHTTP(delRec, httptest.NewRequest(http.MethodDelete, "/api/v1/apps/secret-web/secrets/API_KEY", nil))
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /secrets/API_KEY status=%d body=%s", delRec.Code, delRec.Body.String())
	}
	var delResp struct {
		Status string `json:"status"`
		Key    string `json:"key"`
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &delResp); err != nil || delResp.Status != "deleted" || delResp.Key != "API_KEY" {
		t.Fatalf("unexpected DELETE response: %+v err=%v", delResp, err)
	}

	afterDelRec := httptest.NewRecorder()
	router.ServeHTTP(afterDelRec, httptest.NewRequest(http.MethodGet, "/api/v1/apps/secret-web/secrets/status", nil))
	if afterDelRec.Code != http.StatusOK {
		t.Fatalf("GET /secrets/status after DELETE status=%d body=%s", afterDelRec.Code, afterDelRec.Body.String())
	}
	var afterDel handler.SecretStatus
	if err := json.Unmarshal(afterDelRec.Body.Bytes(), &afterDel); err != nil {
		t.Fatalf("unmarshal after-delete status: %v", err)
	}
	if afterDel.OK || strings.Join(afterDel.MissingEncrypted, ",") != "API_KEY" || strings.Join(afterDel.Encrypted, ",") != "JWT_SECRET" {
		t.Fatalf("unexpected status after delete: %+v", afterDel)
	}
}
