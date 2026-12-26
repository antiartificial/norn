package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/config"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/handler"
	"norn/v2/api/internal/integrationtest"
	"norn/v2/api/store"
)

func TestLifecycleTopologyDraftPublisherPinnedTLSJoined(t *testing.T) {
	if os.Getenv("NORN_TEST_UI_PROJECT") != "" {
		if err := requireUnlockedNativeUITestSession(); err != nil {
			t.Fatal(err)
		}
	}
	python, scripts := os.Getenv("NORN_TEST_STAGE_CONTROLLER_PYTHON"), os.Getenv("NORN_TEST_STAGE_CONTROLLER_SCRIPTS")
	if python == "" || scripts == "" {
		t.Skip("qualification Python and scripts paths required")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "source")
	source := filepath.Join(repo, "environments/staging/nyc3/cluster.yaml")
	if err := os.MkdirAll(filepath.Dir(source), 0700); err != nil {
		t.Fatal(err)
	}
	fixture := `apiVersion: norn.dev/fleet/v1
kind: Cluster
cluster: {name: staging, provider: digitalocean, region: nyc3}
nodePools:
  app:
    size: s-2vcpu-4gb
    min: 2
    desired: 2
    max: 3
    labels: {workload: app}
    replacement: {strategy: rolling}
`
	if err := os.WriteFile(source, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("/usr/bin/git", append([]string{"-C", repo}, args...)...)
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git: %v: %s", err, output)
		}
		return strings.TrimSpace(string(output))
	}
	git("init", "-q")
	git("add", "environments/staging/nyc3/cluster.yaml")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "fixture")
	commit := git("rev-parse", "HEAD")
	proposer := filepath.Join(root, "proposer")
	cmd := exec.Command("go", "build", "-buildvcs=false", "-o", proposer, "./cmd/fleet-topology-proposal")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build proposer: %v: %s", err, output)
	}

	client, prefix := integrationtest.Etcd(t)
	signer, err := store.NewHMACAcceptanceSigner("topology-draft-joined-test-signing-key-000")
	if err != nil {
		t.Fatal(err)
	}
	operations, err := etcdstore.NewV3OperationStore(client, prefix, uuid.NewString(), signer)
	if err != nil {
		t.Fatal(err)
	}
	target, err := operations.RegisterFleetTarget(context.Background(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := operations.CreateSignedFleetLifecycleIntent(context.Background(), etcdstore.LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "draft-joined", Action: operator.Change, SourceCommit: commit}, store.OperationActor{Issuer: "norn://managed-token", Subject: "operator"}, store.AcceptanceAuditContext{Source: "test"})
	if err != nil {
		t.Fatal(err)
	}
	const secret = "0123456789abcdef0123456789abcdef"
	cfg := &config.Config{APIToken: secret, FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleTopologyDraftEnabled: true, FleetLifecycleRequestActorEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}
	router := chi.NewRouter()
	router.Get("/api/v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
		writeEtcdSourceJSON(w, http.StatusOK, etcdFleetCapabilities(cfg, false))
	})
	registerEtcdFleetTargetRoutes(router, cfg, activeManagedIdentity{}, operations, nil)
	token := func(subject, scope string) string {
		record, e := handler.NewManagedAccessTokenRecord(subject, []string{scope}, time.Hour, time.Now())
		if e != nil {
			t.Fatal(e)
		}
		signed, e := handler.SignManagedAccessToken(secret, record)
		if e != nil {
			t.Fatal(e)
		}
		return signed
	}
	readToken := token("operator", handler.ScopeAPIRead)
	operatorToken := token("operator", handler.ScopePlatformOperate)
	verifierToken := token("fleet-lifecycle-topology-draft-verifier:work-staging", handler.ScopeFleetLifecycleTopologyDraftVerify)
	webToken := func(subject string) string {
		record, e := handler.NewManagedAccessTokenRecord(subject, []string{handler.ScopeAPIRead, handler.ScopePlatformOperate}, time.Hour, time.Now())
		if e != nil {
			t.Fatal(e)
		}
		signed, e := handler.SignManagedAccessToken(secret, record)
		if e != nil {
			t.Fatal(e)
		}
		return signed
	}
	webPrimary, webOther := webToken("web-primary"), webToken("web-other")
	uiToken := webToken("ui-topology-fixture")
	webDraftID := uuid.NewString()
	cliDraftID := uuid.NewString()
	nativeDraftID := uuid.NewString()
	var posts atomic.Int32
	var nativeReads atomic.Int32
	var webPosts atomic.Int32
	var cliPosts atomic.Int32
	var nativePosts atomic.Int32
	var uiPosts atomic.Int32
	var changePosts atomic.Int32
	newChanges := make(chan string, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/topology-drafts/") {
			posts.Add(1)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, r)
			if rec.Code != http.StatusCreated {
				http.Error(w, rec.Body.String(), rec.Code)
				return
			}
			conn, _, e := w.(http.Hijacker).Hijack()
			if e != nil {
				t.Error(e)
				return
			}
			conn.Close()
			return
		}
		router.ServeHTTP(w, r)
	}))
	defer server.Close()
	cliServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/lifecycle/requests" && r.Header.Get("Authorization") == "Bearer "+webPrimary {
			changePosts.Add(1)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, r)
			var accepted struct {
				ID string `json:"id"`
			}
			if rec.Code == http.StatusCreated && json.Unmarshal(rec.Body.Bytes(), &accepted) == nil {
				select {
				case newChanges <- accepted.ID:
				default:
				}
			}
			for name, values := range rec.Header() {
				for _, value := range values {
					w.Header().Add(name, value)
				}
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write(rec.Body.Bytes())
			return
		}
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/topology-draft-requests/") && r.Header.Get("Authorization") == "Bearer "+uiToken {
			if uiPosts.Add(1) == 1 {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, r)
				if rec.Code != http.StatusCreated {
					http.Error(w, rec.Body.String(), rec.Code)
					return
				}
				http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
				return
			}
			time.Sleep(750 * time.Millisecond)
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/topology-draft-requests/"+nativeDraftID) && nativePosts.Add(1) == 1 {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, r)
			if rec.Code != http.StatusCreated {
				http.Error(w, rec.Body.String(), rec.Code)
				return
			}
			http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/topology-draft-requests/"+cliDraftID) && cliPosts.Add(1) == 1 {
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, r)
			if rec.Code != http.StatusCreated {
				http.Error(w, rec.Body.String(), rec.Code)
				return
			}
			http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/topology-draft-requests/"+webDraftID) && r.Header.Get("Authorization") == "Bearer "+webPrimary {
			if webPosts.Add(1) == 1 {
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, r)
				if rec.Code != http.StatusCreated {
					http.Error(w, rec.Body.String(), rec.Code)
					return
				}
				http.Error(w, "synthetic response loss after acceptance", http.StatusServiceUnavailable)
				return
			}
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/topology-drafts/") && r.Header.Get("Authorization") == "Bearer "+readToken {
			nativeReads.Add(1)
		}
		router.ServeHTTP(w, r)
	}))
	defer cliServer.Close()
	ca := filepath.Join(root, "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err = os.WriteFile(ca, cert, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(cert)
	readFile := filepath.Join(root, "read-token")
	verifyFile := filepath.Join(root, "verify-token")
	for path, value := range map[string]string{readFile: readToken, verifyFile: verifierToken} {
		if err = os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	draftID := uuid.NewString()
	requestPath := "/api/v1/fleet/lifecycle/operations/" + op.ID + "/topology-draft-requests/" + draftID
	request := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, requestPath, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+operatorToken)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if got := request(`{"change":{"pool":"app","desired":3}}`); got.Code != http.StatusCreated {
		t.Fatalf("draft request: %d %s", got.Code, got.Body)
	}
	if got := request(`{"change":{"pool":"app","desired":3}}`); got.Code != http.StatusOK {
		t.Fatalf("draft request replay: %d %s", got.Code, got.Body)
	}
	if got := request(`{"change":{"pool":"app","desired":2}}`); got.Code != http.StatusConflict {
		t.Fatalf("draft request conflict: %d %s", got.Code, got.Body)
	}
	cmd = exec.Command(python, "testdata/qualify_topology_draft_client.py", server.URL, ca, hex.EncodeToString(sum[:]), readFile, verifyFile, repo, proposer, root, op.ID, commit, cliServer.URL, draftID)
	cmd.Env = append(os.Environ(), "PYTHONPATH="+scripts)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("joined publisher: %v\n%s", err, output)
	}
	if posts.Load() != 1 {
		t.Fatalf("POST attempts=%d", posts.Load())
	}
	if cli := os.Getenv("NORN_TEST_CLI_BIN"); cli != "" {
		custody := filepath.Join(root, "cli-topology-request.json")
		runCLI := func(credential string, args ...string) (string, error) {
			t.Helper()
			cmd := exec.Command(cli, append([]string{"--api", cliServer.URL, "fleet"}, args...)...)
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "NORN_TOKEN=") && !strings.HasPrefix(entry, "NORN_API_TOKEN=") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "NORN_TOKEN="+credential)
			out, err := cmd.CombinedOutput()
			return string(out), err
		}
		output, e := runCLI(webPrimary, "topology-request", op.ID, cliDraftID, "--retry-file", custody, "--pool", "app", "--desired", "3")
		if e == nil || !strings.Contains(output, "request unconfirmed") {
			t.Fatalf("lost CLI response: %v %s", e, output)
		}
		output, e = runCLI(webPrimary, "topology-requests", op.ID)
		if e != nil || !strings.Contains(output, cliDraftID) || !strings.Contains(output, draftID) {
			t.Fatalf("CLI historical request directory: %v %s", e, output)
		}
		output, e = runCLI(webPrimary, "topology-request-status", op.ID, cliDraftID)
		if e != nil || !strings.Contains(output, "is recorded") {
			t.Fatalf("CLI request readback: %v %s", e, output)
		}
		output, e = runCLI(webOther, "topology-request", op.ID, cliDraftID, "--retry-file", custody)
		if e == nil || !strings.Contains(output, "HTTP 409") {
			t.Fatalf("different operator retry was not rejected by the authority: %v %s", e, output)
		}
		output, e = runCLI(webPrimary, "topology-request", op.ID, cliDraftID, "--retry-file", custody)
		if e != nil || !strings.Contains(output, "is recorded") {
			t.Fatalf("CLI same-actor retry: %v %s", e, output)
		}
		if cliPosts.Load() != 3 {
			t.Fatalf("CLI request deliveries=%d", cliPosts.Load())
		}
	}
	if node := os.Getenv("NORN_TEST_WEB_NODE"); node != "" {
		web := exec.Command(node, "node_modules/vitest/vitest.mjs", "run", "src/components/FleetTopologyDraftRequestIntegration.test.tsx")
		web.Dir = filepath.Join("..", "ui")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_WEB_DRAFT_") {
				web.Env = append(web.Env, item)
			}
		}
		web.Env = append(web.Env, "NORN_TEST_WEB_DRAFT_ORIGIN="+cliServer.URL, "NORN_TEST_WEB_DRAFT_PRIMARY="+webPrimary, "NORN_TEST_WEB_DRAFT_OTHER="+webOther, "NORN_TEST_WEB_DRAFT_OPERATION="+op.ID, "NORN_TEST_WEB_DRAFT_ID="+webDraftID, "NORN_TEST_WEB_DRAFT_COMMIT="+commit)
		if output, e := web.CombinedOutput(); e != nil {
			t.Fatalf("web draft request qualification: %v\n%s", e, output)
		}
		if webPosts.Load() != 2 {
			t.Fatalf("web request submissions=%d", webPosts.Load())
		}
		newCommit := strings.Repeat("c", 40)
		if newCommit == commit {
			newCommit = strings.Repeat("d", 40)
		}
		handoff := exec.Command(node, "node_modules/vitest/vitest.mjs", "run", "src/components/FleetDraftChangeHandoffIntegration.test.tsx")
		handoff.Dir = filepath.Join("..", "ui")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_WEB_HANDOFF_") {
				handoff.Env = append(handoff.Env, item)
			}
		}
		handoff.Env = append(handoff.Env, "NORN_TEST_WEB_HANDOFF_ORIGIN="+cliServer.URL, "NORN_TEST_WEB_HANDOFF_TOKEN="+webPrimary,
			"NORN_TEST_WEB_HANDOFF_OPERATION="+op.ID, "NORN_TEST_WEB_HANDOFF_DRAFT="+draftID,
			"NORN_TEST_WEB_HANDOFF_OLD="+commit, "NORN_TEST_WEB_HANDOFF_NEW="+newCommit, "NORN_TEST_WEB_HANDOFF_TARGET="+target.TargetID)
		if output, e := handoff.CombinedOutput(); e != nil {
			t.Fatalf("web draft handoff: %v\n%s", e, output)
		}
		if changePosts.Load() != 1 {
			t.Fatalf("new change requests=%d", changePosts.Load())
		}
		select {
		case newID := <-newChanges:
			created, e := operations.GetFleetLifecycleIntent(context.Background(), newID)
			if e != nil || newID == op.ID || created.TargetID != target.TargetID || created.Action != operator.Change || created.SourceCommit != newCommit || created.Phase != operator.Requested || created.Plan != nil {
				t.Fatalf("new signed change request: %+v %v", created, e)
			}
		default:
			t.Fatal("new change request not accepted")
		}
	}
	if project := os.Getenv("NORN_TEST_NATIVE_PROJECT"); project != "" {
		before := nativeReads.Load()
		derived := os.Getenv("NORN_TEST_NATIVE_DERIVED")
		if derived == "" {
			derived = filepath.Join(t.TempDir(), "native-derived")
		}
		cmd = exec.Command("xcodebuild", "-project", filepath.Join(project, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64", "-derivedDataPath", derived, "-only-testing:NornUITests/NornClientTests/testLoopbackTopologyDraftReadback", "-only-testing:NornUITests/NornClientTests/testLoopbackTopologyRequestRecovery", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
		cmd.Env = []string{}
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_NATIVE_DRAFT_") && !strings.HasPrefix(item, "TEST_RUNNER_NORN_TEST_NATIVE_DRAFT_") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		for name, value := range map[string]string{"ORIGIN": cliServer.URL, "READER": readToken, "OPERATION": op.ID, "ID": draftID, "PRIMARY": webPrimary, "OTHER": webOther, "REQUEST_ID": nativeDraftID} {
			cmd.Env = append(cmd.Env, "NORN_TEST_NATIVE_DRAFT_"+name+"="+value, "TEST_RUNNER_NORN_TEST_NATIVE_DRAFT_"+name+"="+value)
		}
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("native draft qualification: %v\n%s", err, output)
		}
		if nativeReads.Load() <= before {
			t.Fatal("native draft test did not read the authority")
		}
		if nativePosts.Load() != 3 {
			t.Fatalf("native request deliveries=%d", nativePosts.Load())
		}
	}
	if project := os.Getenv("NORN_TEST_UI_PROJECT"); project != "" {
		derived := os.Getenv("NORN_TEST_UI_DERIVED")
		if derived == "" {
			derived = filepath.Join(t.TempDir(), "ui-derived")
		}
		uiContext, cancelUI := context.WithTimeout(context.Background(), 180*time.Second)
		defer cancelUI()
		cmd = exec.CommandContext(uiContext, "xcodebuild", "-project", filepath.Join(project, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64", "-derivedDataPath", derived, "-only-testing:NornUIUITests/NornUIUITests/testTopologyRequestRecoversAfterAppInterruption", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_UI_DRAFT_") && !strings.HasPrefix(item, "TEST_RUNNER_NORN_TEST_UI_DRAFT_") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		for name, value := range map[string]string{"ORIGIN": cliServer.URL, "TOKEN": uiToken, "OPERATION": op.ID, "PROFILE": uuid.NewString(), "APP_PATH": filepath.Join(derived, "Build/Products/Debug/NornUI.app")} {
			cmd.Env = append(cmd.Env, "NORN_TEST_UI_DRAFT_"+name+"="+value, "TEST_RUNNER_NORN_TEST_UI_DRAFT_"+name+"="+value)
		}
		if output, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("native window qualification: %v\n%s", e, output)
		}
		if uiPosts.Load() != 2 {
			t.Fatalf("native window request deliveries=%d", uiPosts.Load())
		}
	}
	current, err := operations.GetFleetLifecycleIntent(context.Background(), op.ID)
	if err != nil || current.Phase != operator.Requested || current.Revision != op.Revision {
		t.Fatalf("draft changed the lifecycle operation: %+v %v", current, err)
	}
}
