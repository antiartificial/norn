package launchdiscovery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	c "norn/v2/api/internal/launchcontract"
)

func put(t *testing.T, root, name, text string) {
	t.Helper()
	file := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}
func discover(t *testing.T, root string) c.Discovery {
	t.Helper()
	d, err := Discover(root)
	if err != nil {
		t.Fatal(err)
	}
	return d
}
func hasCode(d c.Discovery, code string) bool {
	for _, f := range d.Findings {
		if f.Code == "discovery."+code {
			return true
		}
	}
	return false
}

func TestMonorepo(t *testing.T) {
	root := t.TempDir()
	put(t, root, "api/go.mod", "module example.test/api\n")
	put(t, root, "api/main.go", `package main; func main() { http.ListenAndServe(":8080", nil); os.Getenv("DATABASE_URL") }`)
	put(t, root, "api/Dockerfile", "FROM scratch\nEXPOSE 8080/tcp\n")
	put(t, root, "web/package.json", `{"scripts":{"start":"node server.js"}}`)
	put(t, root, "web/server.js", `app.listen(3000); const key = process.env.API_KEY;`)
	put(t, root, "jobs/pyproject.toml", "[project]\nname = 'jobs'\n")
	put(t, root, "jobs/worker.py", `app = Celery('jobs'); key = os.environ["QUEUE_URL"]`)
	d := discover(t, root)
	want := []c.Workload{
		{Name: "dir-api-endpoint", Kind: "endpoint", Port: 8080, Dockerfile: "api/Dockerfile"},
		{Name: "dir-jobs-worker", Kind: "worker"},
		{Name: "dir-web-endpoint", Kind: "endpoint", Port: 3000},
	}
	if !reflect.DeepEqual(d.Workloads, want) {
		t.Fatalf("workloads: %#v", d.Workloads)
	}
	if !reflect.DeepEqual(d.SecretKeys, []string{"API_KEY", "DATABASE_URL", "QUEUE_URL"}) {
		t.Fatal(d.SecretKeys)
	}
	for _, code := range []string{"language.go", "language.node", "language.python"} {
		if !hasCode(d, code) {
			t.Fatal(code)
		}
	}
	if hasCode(d, "build.missing") {
		t.Fatal(d.Findings)
	}
	if !reflect.DeepEqual(d, discover(t, root)) {
		t.Fatal("unstable discovery")
	}
	for _, p := range d.Evidence {
		if filepath.IsAbs(p) || strings.Contains(p, "..") {
			t.Fatal(p)
		}
	}
}

func TestUncertainty(t *testing.T) {
	for _, tc := range []struct{ name, source, code string }{
		{"ambiguous", "app.listen(3000); app.listen(4000)", "port.ambiguous"},
		{"dynamic", "app.listen(process.env.PORT)", "port.missing"},
		{"invalid", "app.listen(99999)", "port.missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "server.js", tc.source)
			d := discover(t, root)
			if len(d.Workloads) != 1 || d.Workloads[0].Port != 0 || !hasCode(d, tc.code) || !hasCode(d, "build.missing") {
				t.Fatal(d)
			}
		})
	}
}

func TestMaliciousLinksAndRedaction(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	secret := "DO_NOT_DISCLOSE_123"
	put(t, outside, "escape.js", `app.listen(9000); process.env.STOLEN`)
	put(t, root, ".env", "PASSWORD="+secret)
	put(t, root, ".env.example", "EXAMPLE="+secret)
	put(t, root, "production.env", "PASSWORD="+secret)
	put(t, root, "worker.py", `value = os.getenv("TOKEN", "`+secret+`"); other = os.environ.get('OPTIONAL', '`+secret+`')`)
	put(t, root, "Dockerfile", "FROM scratch\nENV PASSWORD="+secret+"\nRUN echo ${BUILD_KEY}\n")
	for _, link := range []struct{ name, target string }{
		{"escape.js", filepath.Join(outside, "escape.js")}, {"escape-dir", outside}, {"loop", root}, {"internal.js", filepath.Join(root, ".env")},
	} {
		if err := os.Symlink(link.target, filepath.Join(root, link.name)); err != nil {
			t.Fatal(err)
		}
	}
	d := discover(t, root)
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), secret) || strings.Contains(string(b), "STOLEN") || strings.Contains(string(b), outside) {
		t.Fatal(string(b))
	}
	if !reflect.DeepEqual(d.SecretKeys, []string{"BUILD_KEY", "OPTIONAL", "TOKEN"}) {
		t.Fatal(d.SecretKeys)
	}
	if !hasCode(d, "link.skipped") {
		t.Fatal(d.Findings)
	}
	for _, p := range d.Evidence {
		if strings.Contains(p, "env") || strings.Contains(p, "escape") || p == "internal.js" {
			t.Fatal(p)
		}
	}
	if _, err := Discover(filepath.Join(root, "loop")); err == nil {
		t.Fatal("accepted symlink root")
	}
}

func TestBoundsAndIgnoredDirectories(t *testing.T) {
	root := t.TempDir()
	put(t, root, "large.js", strings.Repeat("x", maxFileBytes+1))
	put(t, root, "node_modules/worker.js", "process.env.IGNORED")
	put(t, root, strings.Repeat("nested/", maxDepth+2)+"worker.py", "os.getenv('TOO_DEEP')")
	d := discover(t, root)
	if !hasCode(d, "limit.file") || !hasCode(d, "limit.depth") || len(d.SecretKeys) != 0 {
		t.Fatal(d)
	}
	t.Run("entries", func(t *testing.T) {
		root := t.TempDir()
		for i := 0; i <= maxEntries; i++ {
			put(t, root, filepath.Join("files", strconv.Itoa(i)), "")
		}
		if !hasCode(discover(t, root), "limit.entries") {
			t.Fatal("entry bound not enforced")
		}
	})
	t.Run("total", func(t *testing.T) {
		root := t.TempDir()
		for i := 0; i <= maxTotalBytes/maxFileBytes; i++ {
			put(t, root, strconv.Itoa(i)+".js", strings.Repeat(" ", maxFileBytes))
		}
		if !hasCode(discover(t, root), "limit.bytes") {
			t.Fatal("byte bound not enforced")
		}
	})
}

func TestEmptyAndInvalidRoot(t *testing.T) {
	d := discover(t, t.TempDir())
	b, _ := json.Marshal(d)
	if strings.Contains(string(b), "null") || !hasCode(d, "workload.missing") {
		t.Fatal(string(b))
	}
	if _, err := Discover("/nonexistent-launchdiscovery-test-root"); err == nil {
		t.Fatal("missing root accepted")
	}
}

func TestUniqueNamesAndBuildAmbiguity(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"a/api", "b/api", "a%2fapi"} {
		put(t, root, dir+"/worker.py", "# worker")
	}
	put(t, root, "a/api/Dockerfile", "FROM scratch")
	put(t, root, "a/api/Dockerfile.dev", "FROM scratch")
	d := discover(t, root)
	seen := map[string]bool{}
	for _, w := range d.Workloads {
		if seen[w.Name] {
			t.Fatal(w.Name)
		}
		seen[w.Name] = true
		if w.Dockerfile != "" {
			t.Fatal("selected ambiguous build")
		}
	}
	if len(seen) != 3 || !hasCode(d, "build.ambiguous") {
		t.Fatal(d)
	}
}

func TestMappedResolvesExplicitDockerfilesAndReturnsSortedCandidates(t *testing.T) {
	root := filepath.Join("..", "launchlab", "testdata", "combined", "repo")
	d, candidates, err := Mapped(root, map[string]string{
		"root-worker":   "Dockerfile.worker",
		"root-endpoint": "Dockerfile.api",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(candidates, []string{"Dockerfile.api", "Dockerfile.worker"}) {
		t.Fatalf("candidates: %v", candidates)
	}
	if !reflect.DeepEqual(d.Workloads, []c.Workload{
		{Name: "root-endpoint", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile.api"},
		{Name: "root-worker", Kind: "worker", Dockerfile: "Dockerfile.worker"},
	}) {
		t.Fatalf("mapped workloads: %+v", d.Workloads)
	}
	if hasCode(d, "build.ambiguous") || hasCode(d, "build.missing") {
		t.Fatalf("resolved mapping retained build block: %+v", d.Findings)
	}

	automatic := discover(t, root)
	if !hasCode(automatic, "build.ambiguous") {
		t.Fatalf("Discover no longer preserves ambiguity: %+v", automatic.Findings)
	}
}

func TestMappedPreservesPartialAmbiguityAndRejectsInvalidSelections(t *testing.T) {
	root := filepath.Join("..", "launchlab", "testdata", "combined", "repo")
	partial, _, err := Mapped(root, map[string]string{"root-endpoint": "Dockerfile.api"})
	if err != nil {
		t.Fatal(err)
	}
	if !hasCode(partial, "build.ambiguous") {
		t.Fatalf("partial mapping cleared ambiguity: %+v", partial.Findings)
	}

	for name, mappings := range map[string]map[string]string{
		"unknown workload": {"api": "Dockerfile.api"},
		"absolute":         {"root-endpoint": "/Dockerfile.api"},
		"traversal":        {"root-endpoint": "../Dockerfile.api"},
		"backslash":        {"root-endpoint": `dir\Dockerfile`},
		"not candidate":    {"root-endpoint": "main.go"},
	} {
		t.Run(name, func(t *testing.T) {
			_, candidates, err := Mapped(root, mappings)
			if err == nil {
				t.Fatal("invalid mapping accepted")
			}
			if !reflect.DeepEqual(candidates, []string{"Dockerfile.api", "Dockerfile.worker"}) {
				t.Fatalf("candidates missing on validation error: %v", candidates)
			}
		})
	}
}

func TestSelectedResolvesOnlyChosenBuild(t *testing.T) {
	root := filepath.Join("..", "launchlab", "testdata", "combined", "repo")
	d, _, err := Selected(root, map[string]string{"root-worker": "Dockerfile.worker"}, []c.Workload{{Name: "root-worker"}})
	if err != nil || len(d.Workloads) != 2 || hasCode(d, "build.ambiguous") || hasCode(d, "build.missing") {
		t.Fatalf("selected worker: %v %+v", err, d)
	}
}
