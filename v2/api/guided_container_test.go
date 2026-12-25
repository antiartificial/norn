package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"norn/v2/api/internal/launchadmission"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchevidence"
	"norn/v2/api/internal/launchfixture"
	"norn/v2/api/internal/launchimage"
	"norn/v2/api/internal/launchpolicy"
	"norn/v2/api/internal/launchpreflight"
	"norn/v2/api/internal/launchqueue"
	"norn/v2/api/internal/launchreview"
)

// TestGuidedExportLab produces only controlled inputs for the disposable Linux
// qualification runner. The ordinary review API has no execution capability.
func TestGuidedExportLab(t *testing.T) {
	out := os.Getenv("NORN_LAB_EXPORT")
	if out == "" {
		t.Skip("offline qualification only")
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	if !filepath.IsAbs(out) {
		t.Fatal("use a new absolute directory")
	}
	must(os.Mkdir(out, 0700))
	ctx := t.Context()
	for _, shape := range []string{"combined", "endpoint", "worker"} {
		files, e := launchfixture.Files(shape)
		must(e)
		cfg, path, base, next := launchRepoFiles(t, true, files)
		call := launchCaller(t, path)
		dir := filepath.Join(cfg.EvidenceDir, "orders", "local")
		must(os.MkdirAll(dir, 0700))
		revisions := []string{base}
		if shape == "combined" {
			revisions = append(revisions, next)
		}
		for i, rev := range revisions {
			b, e := json.Marshal(launchevidence.OperatorEvidence{Version: launchevidence.EvidenceVersion, App: "orders", Environment: "local", Revision: rev, ObservedAt: time.Now().UTC(), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{}})
			must(e)
			must(os.WriteFile(filepath.Join(dir, rev+".json"), b, 0600))
			const url = "/api/v1/launch/reviews"
			var review launchreview.Review
			call("operator", url, "", map[string]any{"intent": map[string]string{"name": "orders", "environment": "local", "source": launchURL}, "ref": rev, "mappings": map[string]string{}}, &review)
			if review.Scenario.Readiness.Status != "ready" {
				t.Fatalf("%s: %+v", shape, review.Scenario.Readiness)
			}
			roles := map[string]int{}
			for _, w := range review.Scenario.Plan.Intent.Workloads {
				roles[w.Kind]++
			}
			if (roles["endpoint"] == 1) != (shape != "worker") || (roles["worker"] == 1) != (shape != "endpoint") {
				t.Fatalf("unexpected role selection for %s: %v", shape, roles)
			}
			var rec launchapproval.Receipt
			for _, action := range []string{"request", "approve", "submit"} {
				who := "operator"
				if action == "approve" {
					who = "different"
				}
				call(who, url+"/"+review.ID+"/actions", action+"-"+rev, map[string]string{"action": action, "digest": review.Digest}, &rec)
			}
			// Never build operator-provided source. Compare the pinned repository blob
			// with the embedded fixture and compile only the trusted copy.
			blob, e := exec.CommandContext(ctx, "git", "--git-dir", cfg.Sources[launchURL], "show", rev+":main.go").Output()
			must(e)
			if len(blob) == 0 || !bytes.Equal(blob, files["main.go"]) {
				t.Fatal("fixture mismatch")
			}
			tmp := t.TempDir()
			must(os.WriteFile(filepath.Join(tmp, "main.go"), blob, 0600))
			build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags", "-X main.revision="+rev, "-o", "workload", "main.go")
			build.Dir = tmp
			build.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "CGO_ENABLED=0", "GOARCH=arm64", "GOOS=linux", "GOWORK=off", "GOPROXY=off", "GOENV=off", "GOTOOLCHAIN=local"}
			if output, e := build.CombinedOutput(); e != nil {
				t.Fatalf("build: %v %s", e, output)
			}
			binary, e := os.ReadFile(filepath.Join(tmp, "workload"))
			must(e)
			name := shape
			if i > 0 {
				name = "candidate"
			}
			f, e := os.Create(filepath.Join(out, name+".tar"))
			must(e)
			digest, e := launchimage.Build(f, binary, rev)
			must(e)
			must(f.Close())
			stored, req, e := launchreview.Load(filepath.Join(cfg.StateDir, "reviews"), "author", review.ID)
			must(e)
			receipt, e := launchapproval.Load(filepath.Join(cfg.StateDir, "approvals"), review.ID)
			must(e)
			dry, e := launchpreflight.Load(filepath.Join(cfg.StateDir, "preflight"), receipt.OperationID)
			must(e)
			if dry.ID != stored.ID || dry.Digest != stored.Digest || receipt != rec {
				t.Fatal("approval mismatch")
			}
			must(launchpolicy.Recheck(ctx, stored, req, cfg.Plan))
			var inventory struct {
				FreeBytes, FreeMemoryBytes uint64
				ObservedAt                 time.Time
			}
			data, e := os.ReadFile(filepath.Join(filepath.Dir(out), "inventory.json"))
			must(e)
			must(json.Unmarshal(data, &inventory))
			must(launchadmission.Check(launchadmission.Input{Review: stored, Receipt: receipt, Revision: rev, Source: launchURL, App: "orders", Actor: "author", Digest: digest, LocalExecution: os.Getenv("NORN_LAB_AUTHORIZE") == "disposable-guest", FreeBytes: inventory.FreeBytes, FreeMemoryBytes: inventory.FreeMemoryBytes, ObservedAt: inventory.ObservedAt}, time.Now()))
			queue := filepath.Join(cfg.StateDir, "queue")
			accepted, e := launchqueue.Queue(ctx, queue, stored, receipt, digest, "lab-"+rev)
			must(e)
			loaded, e := launchqueue.Load(queue, accepted.Operation.ID)
			must(e)
			replay, e := launchqueue.Queue(ctx, queue, stored, receipt, digest, "lab-"+rev)
			must(e)
			if loaded.Operation.ID == "" || loaded.Operation.ID != replay.Operation.ID {
				t.Fatal("duplicate acceptance")
			}
			b, e = json.Marshal(map[string]string{"OperationID": loaded.Operation.ID, "Revision": rev, "Digest": digest, "Shape": shape})
			must(e)
			must(os.WriteFile(filepath.Join(out, name+".json"), b, 0600))
			t.Logf("accepted %s %s", name, b)
		}
	}
}
