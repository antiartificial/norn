package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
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
	"norn/v2/api/fleet"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/handler"
	"norn/v2/api/internal/integrationtest"
	"norn/v2/api/store"
)

func TestDraftRevisionPublisherPinnedTLSJoined(t *testing.T) {
	python, scripts := os.Getenv("NORN_TEST_STAGE_CONTROLLER_PYTHON"), os.Getenv("NORN_TEST_STAGE_CONTROLLER_SCRIPTS")
	if python == "" || scripts == "" {
		t.Skip("qualification Python and scripts paths required")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "source")
	path := filepath.Join(repo, "environments/staging/nyc3/cluster.yaml")
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	original := []byte(`apiVersion: norn.dev/fleet/v1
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
`)
	if err = os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("/usr/bin/git", append([]string{"-C", repo}, args...)...)
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("git %v: %v %s", args, e, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "environments/staging/nyc3/cluster.yaml")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "original")
	oldCommit := git("rev-parse", "HEAD")
	desired := 3
	change := fleet.PoolProposal{Pool: "app", Desired: &desired}
	proposal, err := fleet.ProposePoolEdit(original, fleet.Digest(original), change)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, proposal.Document, 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "environments/staging/nyc3/cluster.yaml")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "proposal")
	newCommit := git("rev-parse", "HEAD")
	client, prefix := integrationtest.Etcd(t)
	signer, err := store.NewHMACAcceptanceSigner("draft-revision-joined-test-signing-key-000")
	if err != nil {
		t.Fatal(err)
	}
	operations, err := etcdstore.NewV3OperationStore(client, prefix, uuid.NewString(), signer)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	target, err := operations.RegisterFleetTarget(ctx, lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "17f40050233d1cd4962b44050e82a0dd01f8dff7", StateBackend: "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}, []string{"environment:staging/nyc3"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	create := func(key, commit string) string {
		t.Helper()
		op, _, e := operations.CreateSignedFleetLifecycleIntent(ctx, etcdstore.LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: key, Action: operator.Change, SourceCommit: commit}, store.OperationActor{Issuer: "norn://managed-token", Subject: "operator"}, store.AcceptanceAuditContext{Source: "test"})
		if e != nil {
			t.Fatal(e)
		}
		return op.ID
	}
	predecessor, successor := create("draft-revision-old", oldCommit), create("draft-revision-new", newCommit)
	draftID := uuid.NewString()
	if _, _, err = operations.RecordLifecycleTopologyDraft(ctx, predecessor, draftID, "draft-verifier", original, fleet.Digest(original), proposal.ResultDigest, change); err != nil {
		t.Fatal(err)
	}
	const secret = "0123456789abcdef0123456789abcdef"
	cfg := &config.Config{APIToken: secret, FleetLifecyclePlanVerifierEnabled: true, FleetLifecycleTopologyDraftEnabled: true, FleetLifecycleDraftRevisionEnabled: true, FleetLifecycleRequestActorEnabled: true, FleetGitHubRepository: "antiartificial/norn-fleet"}
	router := chi.NewRouter()
	router.Get("/api/v1/capabilities", func(w http.ResponseWriter, r *http.Request) {
		writeEtcdSourceJSON(w, http.StatusOK, etcdFleetCapabilities(cfg, false))
	})
	registerEtcdFleetTargetRoutes(router, cfg, activeManagedIdentity{}, operations, nil)
	token := func(subject, scope string) (string, string) {
		t.Helper()
		record, e := handler.NewManagedAccessTokenRecord(subject, []string{scope}, time.Hour, time.Now())
		if e != nil {
			t.Fatal(e)
		}
		signed, e := handler.SignManagedAccessToken(secret, record)
		if e != nil {
			t.Fatal(e)
		}
		return signed, record.JTI
	}
	readToken, _ := token("operator", handler.ScopeAPIRead)
	operatorToken, _ := token("operator", handler.ScopePlatformOperate)
	webToken := func(subject string) string {
		record, e := handler.NewManagedAccessTokenRecord(subject, []string{handler.ScopeAPIRead, handler.ScopePlatformOperate}, time.Hour, time.Now())
		if e != nil {
			t.Fatal(e)
		}
		value, e := handler.SignManagedAccessToken(secret, record)
		if e != nil {
			t.Fatal(e)
		}
		return value
	}
	webPrimary, webOther := webToken("revision-web-primary"), webToken("revision-web-other")
	verifyToken, reporter := token("fleet-lifecycle-draft-revision-verifier:work-staging", handler.ScopeFleetLifecycleDraftRevisionVerify)
	var posts atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/revision-report") {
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
	var revisionReads, webRequestPosts atomic.Int32
	cliServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/revision-request") && r.Header.Get("Authorization") == "Bearer "+webPrimary {
			if webRequestPosts.Add(1) == 1 {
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
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/revision-report") {
			revisionReads.Add(1)
		}
		router.ServeHTTP(w, r)
	}))
	defer cliServer.Close()
	call := func(method, path, credential, actor string, expected int) []byte {
		t.Helper()
		req, e := http.NewRequest(method, cliServer.URL+path, nil)
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Authorization", "Bearer "+credential)
		if actor != "" {
			req.Header.Set("X-Norn-Lifecycle-Request-Actor", actor)
		}
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		raw, e := io.ReadAll(resp.Body)
		if e != nil || resp.StatusCode != expected {
			t.Fatalf("route %s returned %d: %s %v", path, resp.StatusCode, raw, e)
		}
		return raw
	}
	requestPath := "/api/v1/fleet/lifecycle/operations/" + predecessor + "/topology-drafts/" + draftID + "/successors/" + successor + "/revision-request"
	if node := os.Getenv("NORN_TEST_WEB_NODE"); node != "" {
		web := exec.Command(node, "node_modules/vitest/vitest.mjs", "run", "src/components/FleetDraftRevisionRequestIntegration.test.tsx")
		web.Dir = filepath.Join("..", "ui")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_WEB_REVISION_REQUEST_") {
				web.Env = append(web.Env, item)
			}
		}
		for name, value := range map[string]string{"ORIGIN": cliServer.URL, "PRIMARY": webPrimary, "OTHER": webOther, "OPERATION": predecessor, "DRAFT": draftID, "SUCCESSOR": successor, "OLD": oldCommit, "TARGET": target.TargetID, "DIGEST": proposal.ResultDigest} {
			web.Env = append(web.Env, "NORN_TEST_WEB_REVISION_REQUEST_"+name+"="+value)
		}
		if out, e := web.CombinedOutput(); e != nil {
			t.Fatalf("web revision request recovery: %v\n%s", e, out)
		} else {
			t.Log(string(out))
		}
		if webRequestPosts.Load() != 2 {
			t.Fatalf("web revision request posts=%d", webRequestPosts.Load())
		}
	} else if cli := os.Getenv("NORN_TEST_CLI_BIN"); cli != "" {
		retryFile := filepath.Join(root, "cli-revision-retry.json")
		runCLI := func(credential string, args ...string) ([]byte, error) {
			t.Helper()
			command := exec.Command(cli, append([]string{"--api", cliServer.URL, "fleet"}, args...)...)
			for _, entry := range os.Environ() {
				if !strings.HasPrefix(entry, "NORN_TOKEN=") && !strings.HasPrefix(entry, "NORN_API_TOKEN=") {
					command.Env = append(command.Env, entry)
				}
			}
			command.Env = append(command.Env, "NORN_TOKEN="+credential)
			return command.CombinedOutput()
		}
		args := []string{"draft-revision-request", predecessor, draftID, successor, "--retry-file", retryFile}
		if out, e := runCLI(webPrimary, args...); e == nil || !strings.Contains(string(out), "request unconfirmed") {
			t.Fatalf("lost CLI request: %v %s", e, out)
		}
		if out, e := runCLI(webPrimary, "draft-revision-request-status", predecessor, draftID, successor); e != nil || !strings.Contains(string(out), "Verifier processing and report availability remain unconfirmed") {
			t.Fatalf("CLI inspect: %v %s", e, out)
		}
		if out, e := runCLI(webOther, args...); e == nil || !strings.Contains(string(out), "no request sent") {
			t.Fatalf("changed CLI actor: %v %s", e, out)
		}
		if out, e := runCLI(webPrimary, args...); e != nil || !strings.Contains(string(out), "Verification request recorded") {
			t.Fatalf("CLI retry: %v %s", e, out)
		}
		if webRequestPosts.Load() != 2 {
			t.Fatalf("CLI request posts=%d", webRequestPosts.Load())
		}
	} else if project := os.Getenv("NORN_TEST_NATIVE_PROJECT"); project != "" {
		args := []string{"-project", filepath.Join(project, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64"}
		if derived := os.Getenv("NORN_TEST_NATIVE_DERIVED"); derived != "" {
			args = append(args, "-derivedDataPath", derived)
		}
		args = append(args, "-only-testing:NornUITests/NornClientTests/testLoopbackDraftRevisionRequestRecovery", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
		native := exec.Command("xcodebuild", args...)
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_NATIVE_REVISION_") && !strings.HasPrefix(item, "TEST_RUNNER_NORN_TEST_NATIVE_REVISION_") {
				native.Env = append(native.Env, item)
			}
		}
		for name, value := range map[string]string{"ORIGIN": cliServer.URL, "PRIMARY": webPrimary, "OTHER": webOther, "OPERATION": predecessor, "DRAFT": draftID, "SUCCESSOR": successor, "COMMIT": newCommit} {
			native.Env = append(native.Env, "NORN_TEST_NATIVE_REVISION_"+name+"="+value, "TEST_RUNNER_NORN_TEST_NATIVE_REVISION_"+name+"="+value)
		}
		if out, e := native.CombinedOutput(); e != nil {
			t.Fatalf("native revision request recovery: %v\n%s", e, out)
		} else {
			t.Log(string(out))
		}
		if webRequestPosts.Load() != 2 {
			t.Fatalf("native revision request posts=%d", webRequestPosts.Load())
		}
	} else {
		var actor struct {
			ActorSHA256 string `json:"actorSha256"`
		}
		if err = json.Unmarshal(call("GET", "/api/v1/fleet/lifecycle/request-actor", operatorToken, "", 200), &actor); err != nil || actor.ActorSHA256 == "" {
			t.Fatalf("request actor: %v", err)
		}
		call("POST", requestPath, operatorToken, actor.ActorSHA256, 201)
		call("POST", requestPath, operatorToken, actor.ActorSHA256, 200)
	}
	queuePath := "/api/v1/fleet/lifecycle/draft-revision-requests"
	var queue struct {
		Items []etcdstore.LifecycleDraftRevisionRequest `json:"items"`
	}
	if err = json.Unmarshal(call("GET", queuePath, verifyToken, "", 200), &queue); err != nil || len(queue.Items) != 1 || queue.Items[0].SuccessorID != successor {
		t.Fatalf("queued request: %+v %v", queue, err)
	}
	ca := filepath.Join(root, "ca.pem")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err = os.WriteFile(ca, cert, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(cert)
	readFile, verifyFile := filepath.Join(root, "read-token"), filepath.Join(root, "verify-token")
	for file, value := range map[string]string{readFile: readToken, verifyFile: verifyToken} {
		if err = os.WriteFile(file, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(python, "testdata/qualify_draft_revision_publisher.py", server.URL, ca, hex.EncodeToString(sum[:]), readFile, verifyFile, repo, root, predecessor, draftID, successor, newCommit, reporter, cliServer.URL)
	cmd.Env = append(os.Environ(), "PYTHONPATH="+scripts)
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("joined publisher: %v\n%s", e, out)
	} else {
		t.Log(string(out))
	}
	if node := os.Getenv("NORN_TEST_WEB_NODE"); node != "" {
		before := revisionReads.Load()
		web := exec.Command(node, "node_modules/vitest/vitest.mjs", "run", "src/components/FleetDraftRevisionIntegration.test.tsx")
		web.Dir = filepath.Join("..", "ui")
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_WEB_REVISION_") {
				web.Env = append(web.Env, item)
			}
		}
		for name, value := range map[string]string{"ORIGIN": cliServer.URL, "TOKEN": readToken, "OPERATION": predecessor, "DRAFT": draftID, "SUCCESSOR": successor, "OLD": oldCommit, "COMMIT": newCommit, "TARGET": target.TargetID} {
			web.Env = append(web.Env, "NORN_TEST_WEB_REVISION_"+name+"="+value)
		}
		if out, e := web.CombinedOutput(); e != nil {
			t.Fatalf("web revision readback: %v\n%s", e, out)
		} else {
			t.Log(string(out))
		}
		if revisionReads.Load() <= before {
			t.Fatal("web did not read revision authority")
		}
	}
	if project := os.Getenv("NORN_TEST_NATIVE_PROJECT"); project != "" {
		before := revisionReads.Load()
		args := []string{"-project", filepath.Join(project, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64"}
		if derived := os.Getenv("NORN_TEST_NATIVE_DERIVED"); derived != "" {
			args = append(args, "-derivedDataPath", derived)
		}
		args = append(args, "-only-testing:NornUITests/NornClientTests/testLoopbackDraftRevisionReadback", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
		native := exec.Command("xcodebuild", args...)
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "NORN_TEST_NATIVE_REVISION_") && !strings.HasPrefix(item, "TEST_RUNNER_NORN_TEST_NATIVE_REVISION_") {
				native.Env = append(native.Env, item)
			}
		}
		for name, value := range map[string]string{"ORIGIN": cliServer.URL, "TOKEN": readToken, "OPERATION": predecessor, "DRAFT": draftID, "SUCCESSOR": successor, "COMMIT": newCommit} {
			native.Env = append(native.Env, "NORN_TEST_NATIVE_REVISION_"+name+"="+value, "TEST_RUNNER_NORN_TEST_NATIVE_REVISION_"+name+"="+value)
		}
		if out, e := native.CombinedOutput(); e != nil {
			t.Fatalf("native revision readback: %v\n%s", e, out)
		} else {
			t.Log(string(out))
		}
		if revisionReads.Load() <= before {
			t.Fatal("native test did not read revision authority")
		}
	}
	if got := posts.Load(); got != 1 {
		t.Fatalf("expected one POST, got %d", got)
	}
	if err = json.Unmarshal(call("GET", queuePath, verifyToken, "", 200), &queue); err != nil || len(queue.Items) != 0 {
		t.Fatalf("completed request queue: %+v %v", queue, err)
	}
	observed, err := operations.ReadLifecycleDraftRevision(ctx, predecessor, draftID, successor)
	if err != nil || observed.DocumentDigest != proposal.ResultDigest || observed.ReportedBy != reporter || observed.AuthorizesPlan || observed.AuthorizesApply || observed.ReleasesFence {
		t.Fatalf("signed report: %+v %v", observed, err)
	}
	for _, id := range []string{predecessor, successor} {
		op, err := operations.GetFleetLifecycleIntent(ctx, id)
		if err != nil || op.Phase != operator.Requested || op.Revision != 1 {
			t.Fatalf("publication changed lifecycle operation: %+v %v", op, err)
		}
	}
}
