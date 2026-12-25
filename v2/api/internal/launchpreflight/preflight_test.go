package launchpreflight

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
)

const testRevision = "0123456789abcdef0123456789abcdef01234567"

func TestRehearseReplayRestartAndLoad(t *testing.T) {
	dir := t.TempDir()
	review := readyReview(t)

	first, err := Rehearse(context.Background(), dir, review, "operator-a")
	if err != nil {
		t.Fatal(err)
	}
	second, err := Rehearse(context.Background(), dir, review, "operator-a")
	if err != nil {
		t.Fatal(err)
	}
	if first == "" || second != first {
		t.Fatalf("operation IDs = %q, %q", first, second)
	}

	loaded, err := Load(dir, first)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(loaded, review) {
		t.Fatalf("loaded review differs:\n got: %#v\nwant: %#v", loaded, review)
	}

	record, err := readRecord(filepath.Join(dir, "operations", first+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if record.Revision != testRevision || record.Actor != "operator-a" || record.Review.Scenario.Plan.SpecYAML != review.Scenario.Plan.SpecYAML {
		t.Fatalf("incomplete rehearsal snapshot: %#v", record)
	}
	if record.SpecDigest == "" || record.Preflight.Semantics["mode"] != "dry-run" || record.Preflight.Semantics["deployEnabled"] != false {
		t.Fatalf("unsafe preflight snapshot: %#v", record.Preflight)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "operations")); err != nil || len(entries) != 1 {
		t.Fatalf("operation entries = %v, err = %v", entries, err)
	}
}

func TestRehearseRejectsReplayConflicts(t *testing.T) {
	dir := t.TempDir()
	review := readyReview(t)
	if _, err := Rehearse(context.Background(), dir, review, "operator-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := Rehearse(context.Background(), dir, review, "operator-b"); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("actor conflict error = %v", err)
	}

	changed := review
	changed.Candidates = []string{"worker"}
	changed.Digest = mustReviewDigest(t, changed)
	if _, err := Rehearse(context.Background(), dir, changed, "operator-a"); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatalf("digest conflict error = %v", err)
	}
}

func TestRehearseRejectsUnsafeOrMismatchedReview(t *testing.T) {
	tests := []struct {
		name   string
		change func(*launchreview.Review)
		want   string
	}{
		{
			name: "non-local",
			change: func(review *launchreview.Review) {
				review.Scenario.Plan.Intent.Environment = "production"
			},
			want: "local environment",
		},
		{
			name: "unready",
			change: func(review *launchreview.Review) {
				review.Scenario.Checks.Results["build"] = "fail"
			},
			want: "not ready",
		},
		{
			name: "enabled spec",
			change: func(review *launchreview.Review) {
				review.Scenario.Plan.SpecYAML = strings.Replace(review.Scenario.Plan.SpecYAML, "deploy: false", "deploy: true", 1)
			},
			want: "not ready",
		},
		{
			name: "mismatched revision",
			change: func(review *launchreview.Review) {
				review.Scenario.Plan.SpecYAML = strings.Replace(review.Scenario.Plan.SpecYAML, testRevision, strings.Repeat("a", 40), 1)
			},
			want: "reviewed source",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			review := readyReview(t)
			test.change(&review)
			review.Digest = mustReviewDigest(t, review)
			_, err := Rehearse(context.Background(), t.TempDir(), review, "operator")
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestRehearseHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Rehearse(ctx, t.TempDir(), readyReview(t), "operator")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}

func TestRehearseRepairsCrashBetweenReceiptWrites(t *testing.T) {
	dir := t.TempDir()
	review := readyReview(t)
	operationID, err := Rehearse(context.Background(), dir, review, "operator")
	if err != nil {
		t.Fatal(err)
	}
	reviewPath := filepath.Join(dir, "reviews", review.ID+".json")
	operationPath := filepath.Join(dir, "operations", operationID+".json")

	if err := os.Remove(operationPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, operationID); err == nil {
		t.Fatal("Load accepted a missing operation receipt")
	}
	if _, err := Rehearse(context.Background(), dir, review, "operator"); err != nil {
		t.Fatalf("repair operation receipt: %v", err)
	}
	assertSameFile(t, reviewPath, operationPath)

	if err := os.Remove(reviewPath); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, operationID); err == nil {
		t.Fatal("Load accepted a missing review receipt")
	}
	if _, err := Rehearse(context.Background(), dir, review, "operator"); err != nil {
		t.Fatalf("repair review receipt: %v", err)
	}
	assertSameFile(t, reviewPath, operationPath)
}

func TestRehearseConcurrentRetriesConverge(t *testing.T) {
	dir := t.TempDir()
	review := readyReview(t)
	const attempts = 24
	start := make(chan struct{})
	results := make(chan string, attempts)
	errs := make(chan error, attempts)
	var workers sync.WaitGroup
	for range attempts {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			operationID, err := Rehearse(context.Background(), dir, review, "operator")
			if err != nil {
				errs <- err
				return
			}
			results <- operationID
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent rehearsal: %v", err)
	}
	want := operationID(review.ID, review.Digest)
	count := 0
	for got := range results {
		count++
		if got != want {
			t.Errorf("operation ID = %q, want %q", got, want)
		}
	}
	if count != attempts {
		t.Fatalf("successful rehearsals = %d, want %d", count, attempts)
	}
	assertSameFile(t, filepath.Join(dir, "reviews", review.ID+".json"), filepath.Join(dir, "operations", want+".json"))
}

func TestLoadAndRetryFailClosedForInconsistentReceipts(t *testing.T) {
	dir := t.TempDir()
	review := readyReview(t)
	operationID, err := Rehearse(context.Background(), dir, review, "operator")
	if err != nil {
		t.Fatal(err)
	}
	operationPath := filepath.Join(dir, "operations", operationID+".json")
	record, err := readRecord(operationPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(operationPath); err != nil {
		t.Fatal(err)
	}
	record.UpdatedAt = time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(operationPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Load(dir, operationID); err == nil || !strings.Contains(err.Error(), "inconsistent") {
		t.Fatalf("Load error = %v", err)
	}
	if _, err := Rehearse(context.Background(), dir, review, "operator"); err == nil || !strings.Contains(err.Error(), "inconsistent") {
		t.Fatalf("Rehearse error = %v", err)
	}
}

func TestRetryFailsClosedForPartialReceipt(t *testing.T) {
	dir := t.TempDir()
	review := readyReview(t)
	operationID, err := Rehearse(context.Background(), dir, review, "operator")
	if err != nil {
		t.Fatal(err)
	}
	operationPath := filepath.Join(dir, "operations", operationID+".json")
	if err := os.Remove(operationPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(operationPath, []byte(`{"version":`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Rehearse(context.Background(), dir, review, "operator"); err == nil {
		t.Fatal("Rehearse accepted a partial operation receipt")
	}
}

func assertSameFile(t *testing.T, left, right string) {
	t.Helper()
	leftInfo, err := os.Stat(left)
	if err != nil {
		t.Fatal(err)
	}
	rightInfo, err := os.Stat(right)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(leftInfo, rightInfo) {
		t.Fatalf("%s and %s are not links to the same receipt", left, right)
	}
}

func readyReview(t *testing.T) launchreview.Review {
	t.Helper()
	workload := launchcontract.Workload{Name: "web", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"}
	plan := launchcontract.Plan{
		Intent: launchcontract.Intent{
			Name:        "sample",
			Source:      "https://example.invalid/sample.git",
			Revision:    testRevision,
			Environment: "local",
			Workloads:   []launchcontract.Workload{workload},
		},
		SpecYAML: "name: sample\nrepo:\n  url: https://example.invalid/sample.git\n  branch: " + testRevision + "\nbuild:\n  dockerfile: Dockerfile\nprocesses:\n  web:\n    port: 8080\n    health:\n      path: /readyz\n    resources:\n      cpu: 100\n      memory: 64\ndeploy: false\n",
	}
	review := launchreview.Review{
		ID: "0123456789abcdef0123456789abcdef",
		Scenario: launchcontract.Scenario{
			Version:   launchcontract.Version,
			Plan:      plan,
			Checks:    launchcontract.Checks{Revision: testRevision, Results: map[string]string{"source": "pass", "build": "pass", "capacity": "pass", "dependencies": "pass", "admission": "pass"}, AvailableKeys: []string{}},
			Readiness: launchcontract.Report{Status: "ready", Findings: []launchcontract.Finding{}},
		},
		Candidates: []string{"web"},
	}
	review.Digest = mustReviewDigest(t, review)
	return review
}

func mustReviewDigest(t *testing.T, review launchreview.Review) string {
	t.Helper()
	digest, err := reviewDigest(review)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}
