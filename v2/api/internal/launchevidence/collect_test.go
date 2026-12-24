package launchevidence

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	c "norn/v2/api/internal/launchcontract"
)

func TestCollectFreshScopedEvidence(t *testing.T) {
	root, revision := snapshot(t)
	evidenceDir := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	plan := testPlan(revision)
	writeEvidence(t, evidenceDir, OperatorEvidence{
		Version: EvidenceVersion, App: plan.Intent.Name, Environment: plan.Intent.Environment,
		Revision: revision, ObservedAt: now.Add(-MaxEvidenceAge), Capacity: "pass",
		Dependencies: "pass", Admission: "pass", AvailableKeys: []string{"TOKEN", "DATABASE_URL", "TOKEN"},
	})

	checks, err := Collect(context.Background(), root, plan, evidenceDir, now)
	if err != nil {
		t.Fatal(err)
	}
	wantResults := map[string]string{"source": "pass", "build": "pass", "capacity": "pass", "dependencies": "pass", "admission": "pass"}
	if checks.Revision != revision || !reflect.DeepEqual(checks.Results, wantResults) ||
		!reflect.DeepEqual(checks.AvailableKeys, []string{"DATABASE_URL", "TOKEN"}) {
		t.Fatalf("checks = %#v", checks)
	}
}

func TestCollectEvidenceFailuresCloseChecks(t *testing.T) {
	root, revision := snapshot(t)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	plan := testPlan(revision)
	tests := []struct {
		name   string
		record *OperatorEvidence
	}{
		{name: "missing"},
		{name: "stale", record: &OperatorEvidence{Version: EvidenceVersion, App: "example", Environment: "qualification", Revision: revision, ObservedAt: now.Add(-MaxEvidenceAge - time.Nanosecond), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{"TOKEN"}}},
		{name: "future", record: &OperatorEvidence{Version: EvidenceVersion, App: "example", Environment: "qualification", Revision: revision, ObservedAt: now.Add(time.Nanosecond), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{"TOKEN"}}},
		{name: "mismatched body", record: &OperatorEvidence{Version: EvidenceVersion, App: "other", Environment: "qualification", Revision: revision, ObservedAt: now, Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{"TOKEN"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			evidenceDir := t.TempDir()
			if test.record != nil {
				writeEvidenceAtPlanPath(t, evidenceDir, plan, *test.record)
			}
			checks, err := Collect(context.Background(), root, plan, evidenceDir, now)
			if err != nil {
				t.Fatal(err)
			}
			if checks.Results["source"] != "pass" || checks.Results["build"] != "pass" {
				t.Fatalf("snapshot checks = %#v", checks.Results)
			}
			for _, name := range []string{"capacity", "dependencies", "admission"} {
				if checks.Results[name] != "fail" {
					t.Fatalf("%s did not fail closed: %#v", name, checks)
				}
			}
			if len(checks.AvailableKeys) != 0 {
				t.Fatalf("untrusted keys escaped: %#v", checks.AvailableKeys)
			}
		})
	}
}

func TestCollectPreservesExplicitOperatorFailure(t *testing.T) {
	root, revision := snapshot(t)
	evidenceDir := t.TempDir()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	plan := testPlan(revision)
	writeEvidence(t, evidenceDir, OperatorEvidence{Version: EvidenceVersion, App: "example", Environment: "qualification", Revision: revision, ObservedAt: now, Capacity: "fail", Dependencies: "pass", Admission: "pass"})
	checks, err := Collect(context.Background(), root, plan, evidenceDir, now)
	if err != nil {
		t.Fatal(err)
	}
	if checks.Results["capacity"] != "fail" || checks.Results["dependencies"] != "pass" || checks.Results["admission"] != "pass" {
		t.Fatalf("operator results = %#v", checks.Results)
	}
}

func TestCollectInspectsSnapshotInsteadOfAssumingPass(t *testing.T) {
	root, revision := snapshot(t)
	plan := testPlan(revision)
	if err := os.WriteFile(filepath.Join(root, "untracked"), []byte("not in snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "Dockerfile")); err != nil {
		t.Fatal(err)
	}
	checks, err := Collect(context.Background(), root, plan, t.TempDir(), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if checks.Results["source"] != "fail" || checks.Results["build"] != "fail" {
		t.Fatalf("snapshot checks = %#v", checks.Results)
	}
}

func TestCollectRejectsUnsafeOrMalformedOperatorEvidence(t *testing.T) {
	root, revision := snapshot(t)
	plan := testPlan(revision)
	now := time.Now().UTC()

	if _, err := Collect(context.Background(), root, plan, filepath.Join(root, "evidence"), now); err == nil {
		t.Fatal("evidence inside checkout was accepted")
	}

	evidenceDir := t.TempDir()
	path := evidencePath(evidenceDir, plan)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"version":"norn.launch-readiness-evidence/v1","unknown":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(context.Background(), root, plan, evidenceDir, now); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("malformed evidence error = %v", err)
	}
}

func TestCollectHonorsCanceledContext(t *testing.T) {
	root, revision := snapshot(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Collect(ctx, root, testPlan(revision), t.TempDir(), time.Now().UTC()); err == nil {
		t.Fatal("canceled collection succeeded")
	}
}

func snapshot(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	commands := [][]string{
		{"init", "-q"},
		{"add", "Dockerfile"},
		{"-c", "user.name=Norn Test", "-c", "user.email=norn-test@example.invalid", "commit", "-q", "-m", "snapshot"},
	}
	for _, args := range commands {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	output, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return root, strings.TrimSpace(string(output))
}

func testPlan(revision string) c.Plan {
	return c.Plan{Intent: c.Intent{Name: "example", Environment: "qualification", Revision: revision, Workloads: []c.Workload{{Name: "api", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"}}}}
}

func writeEvidence(t *testing.T, evidenceDir string, record OperatorEvidence) {
	t.Helper()
	writeEvidenceAtPlanPath(t, evidenceDir, testPlan(record.Revision), record)
}

func writeEvidenceAtPlanPath(t *testing.T, evidenceDir string, plan c.Plan, record OperatorEvidence) {
	t.Helper()
	path := evidencePath(evidenceDir, plan)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func evidencePath(evidenceDir string, plan c.Plan) string {
	return filepath.Join(evidenceDir, plan.Intent.Name, plan.Intent.Environment, plan.Intent.Revision+".json")
}
