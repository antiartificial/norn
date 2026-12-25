package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchevidence"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/handler"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/internal/launchservice"
)

const launchURL = "https://github.com/example/norn-demo.git"

func launchFixture(t *testing.T) (launchservice.Config, string, string) {
	t.Helper()
	cfg, path, sha, _ := launchRepo(t, false)
	return cfg, path, sha
}

func launchRepo(t *testing.T, mixed bool) (launchservice.Config, string, string, string) {
	t.Helper()
	return launchRepoFiles(t, mixed, nil)
}

func launchRepoFiles(t *testing.T, mixed bool, files map[string][]byte) (launchservice.Config, string, string, string) {
	t.Helper()
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if files != nil {
		for name, b := range files {
			if !filepath.IsLocal(name) {
				t.Fatal("invalid fixture name")
			}
			file := filepath.Join(repo, name)
			if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, b, 0600); err != nil {
				t.Fatal(err)
			}
		}
	} else if err := os.CopyFS(repo, os.DirFS("internal/launchlab/testdata/go-http/repo")); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		out, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatalf("git %v: %v %s", args, e, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	if mixed && files == nil {
		worker, err := os.ReadFile("internal/launchlab/testdata/combined/repo/worker.py")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(repo, "worker.py"), worker, 0600); err != nil {
			t.Fatal(err)
		}
	}
	git("add", ".")
	// Create a fixture object directly, without running hooks or changing the developer's repository.
	tree := git("write-tree")
	body := []byte("tree " + tree + "\nauthor Fixture <fixture@example.invalid> 1700000000 +0000\ncommitter Fixture <fixture@example.invalid> 1700000000 +0000\n\nLocal fixture\n")
	file := filepath.Join(dir, "fixture")
	if err := os.WriteFile(file, body, 0600); err != nil {
		t.Fatal(err)
	}
	sha := git("hash-object", "-w", "-t", "commit", file)
	git("update-ref", "refs/heads/main", sha)
	next := ""
	if mixed {
		if err := os.WriteFile(filepath.Join(repo, "release.txt"), []byte("candidate"), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "release.txt")
		candidate := strings.Replace(string(body), "tree "+tree, "tree "+git("write-tree")+"\nparent "+sha, 1)
		if err := os.WriteFile(file, []byte(candidate), 0600); err != nil {
			t.Fatal(err)
		}
		next = git("hash-object", "-w", "-t", "commit", file)
		git("update-ref", "refs/heads/candidate", next)
	}
	mirror := filepath.Join(dir, "mirror.git")
	git("clone", "--bare", "--no-local", repo, mirror)
	cfg := launchservice.Config{Operators: map[string]string{"managed-token:operator": "author", "managed-token:different": "reviewer", "managed-token:alternate": "author"}, StateDir: filepath.Join(dir, "state"), EvidenceDir: filepath.Join(dir, "evidence"), Sources: map[string]string{launchURL: mirror}}
	for _, d := range []string{cfg.StateDir, cfg.EvidenceDir} {
		if e := os.MkdirAll(d, 0700); e != nil {
			t.Fatal(e)
		}
	}
	b, _ := json.Marshal(cfg)
	path := filepath.Join(dir, "config.json")
	if e := os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	return cfg, path, sha, next
}
func launchRouter(t *testing.T, path string) http.Handler {
	router := chi.NewRouter()
	router.Route("/api", func(r chi.Router) {
		if err := registerLaunch(r, path); err != nil {
			t.Fatal(err)
		}
	})
	return router
}
func TestGuidedReview(t *testing.T) {
	_, path, sha := launchFixture(t)
	const endpoint = "/api/v1/launch/reviews"
	const payload = `{"intent":{"name":"go-http","source":"https://github.com/example/norn-demo.git","environment":"local","workloads":[]},"ref":"main","mappings":{}}`
	call := func(path, url, body, subject, scope string) *httptest.ResponseRecorder {
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, url, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		if subject != "" {
			req = handler.WithAccessPrincipal(req, &handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: subject, TokenID: subject, Scopes: []string{scope}})
		}
		rec := httptest.NewRecorder()
		launchRouter(t, path).ServeHTTP(rec, req)
		return rec
	}
	const read = handler.ScopeAPIRead
	const write = handler.ScopeAPIWrite
	if got := call("", endpoint, payload, "operator", write); got.Code != 404 {
		t.Fatal(got.Code)
	}
	for _, r := range []*httptest.ResponseRecorder{
		call(path, endpoint, payload, "", write), call(path, endpoint, payload, "operator", read),
		call(path, endpoint, strings.Replace(payload, "example/", "unauthorized/", 1), "operator", write),
		call(path, endpoint, strings.Replace(payload, `"ref"`, `"checks":{},"ref"`, 1), "operator", write),
		call(path, endpoint, strings.Replace(payload, `"workloads":[]`, `"workloads":[{"name":"invented","kind":"worker"}]`, 1), "operator", write),
	} {
		if r.Code < 400 {
			t.Fatalf("unexpected acceptance %d %s", r.Code, r.Body)
		}
	}
	res := call(path, endpoint, payload, "operator", write)
	if res.Code != 200 {
		t.Fatalf("create %d: %s", res.Code, res.Body)
	}
	var review launchreview.Review
	if err := json.Unmarshal(res.Body.Bytes(), &review); err != nil {
		t.Fatal(err)
	}
	s := review.Scenario
	if review.ID == "" || review.Digest == "" || s.Plan.Intent.Revision != sha || len(s.Plan.Intent.Workloads) != 1 || s.Readiness.Status != "blocked" || s.Verification.Status != "unknown" {
		t.Fatalf("unexpected review %+v", review)
	}
	url := endpoint + "/" + review.ID
	if got := call(path, url, "", "operator", read); got.Code != 200 || !bytes.Equal(got.Body.Bytes(), res.Body.Bytes()) {
		t.Fatalf("restart: %d %s", got.Code, got.Body)
	}
	if got := call(path, url, "", "different", read); got.Code < 400 {
		t.Fatal("cross-scope read")
	}
}

func TestGuidedReady(t *testing.T) {
	cfg, _, sha := launchFixture(t)
	evidence := filepath.Join(cfg.EvidenceDir, "go-http", "local")
	if err := os.MkdirAll(evidence, 0700); err != nil {
		t.Fatal(err)
	}
	input := launchevidence.OperatorEvidence{Version: launchevidence.EvidenceVersion, App: "go-http", Environment: "local", Revision: sha, ObservedAt: time.Now().UTC(), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{}}
	b, _ := json.Marshal(input)
	if err := os.WriteFile(filepath.Join(evidence, sha+".json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	request := launchreview.Request{Ref: "main", Intent: launchcontract.Intent{Name: "go-http", Source: launchURL, Environment: "local"}}
	s, _, err := cfg.Plan(t.Context(), request)
	if err != nil || s.Readiness.Status != "ready" || s.Verification.Status != "unknown" {
		t.Fatalf("plan %v %+v", err, s)
	}
	request.Intent = s.Plan.Intent
	request.Intent.Revision = strings.Repeat("a", 40)
	if _, _, err := cfg.Plan(t.Context(), request); err == nil {
		t.Fatal("revision mismatch accepted")
	}
}

func TestGuidedRestrictedPrincipals(t *testing.T) {
	for _, p := range []handler.AccessPrincipal{
		{Subject: "legacy", Legacy: true},
		{Subject: "scoped", Source: handler.AccessPrincipalSourceManagedToken, Scopes: []string{handler.ScopeAdmin}, App: "other"},
		{Subject: "scoped", Source: handler.AccessPrincipalSourceManagedToken, Scopes: []string{handler.ScopeAdmin}, Environment: "other"},
		{Subject: "shared", Source: handler.AccessPrincipalSourceSharedAPI, Scopes: []string{handler.ScopeAdmin}},
	} {
		r := handler.WithAccessPrincipal(httptest.NewRequest("POST", "/api/v1/launch/reviews", nil), &p)
		if _, err := launchScope(r); err == nil {
			t.Fatal("unexpected review authority")
		}
	}
}
