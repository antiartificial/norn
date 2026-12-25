package launchqueue

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/store"
)

const testRevision = "0123456789abcdef0123456789abcdef01234567"

func TestQueuePersistsPipelineAcceptanceAndReplaysOriginal(t *testing.T) {
	dir := t.TempDir()
	review := demoReview(t)
	receipt := demoReceipt(review)
	artifact := "sha256:" + strings.Repeat("a", 64)

	first, err := Queue(t.Context(), dir, review, receipt, artifact, "execute-1")
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed || first.Operation.Kind != "app.deploy" || first.Operation.App != demoApp || first.Operation.Ref != testRevision {
		t.Fatalf("unexpected first acceptance: %+v", first)
	}
	if first.Deployment == nil || first.Deployment.ImageTag != artifact || first.Intent.Signature.Value == "" || first.Intent.Fingerprint.Digest == "" {
		t.Fatalf("acceptance omitted durable deployment evidence: %+v", first)
	}

	loaded, err := Load(dir, first.Operation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Operation.ID != first.Operation.ID || loaded.AcceptanceIntentID != first.AcceptanceIntentID || loaded.Replayed {
		t.Fatalf("load changed acceptance: first=%+v loaded=%+v", first, loaded)
	}

	replayed, err := Queue(t.Context(), dir, review, receipt, artifact, "execute-1")
	if err != nil {
		t.Fatal(err)
	}
	if !replayed.Replayed || replayed.Operation.ID != first.Operation.ID || replayed.AcceptanceIntentID != first.AcceptanceIntentID {
		t.Fatalf("replay did not restore original acceptance: first=%+v replay=%+v", first, replayed)
	}

	_, err = Queue(t.Context(), dir, review, receipt, "sha256:"+strings.Repeat("b", 64), "execute-1")
	if !errors.Is(err, store.ErrAcceptanceConflict) {
		t.Fatalf("changed request reused execution key: %v", err)
	}
}

func TestQueueConcurrentReplayCreatesOneOperation(t *testing.T) {
	dir := t.TempDir()
	review := demoReview(t)
	receipt := demoReceipt(review)
	artifact := "sha256:" + strings.Repeat("c", 64)
	type result struct {
		id  string
		err error
	}
	results := make(chan result, 8)
	for i := 0; i < cap(results); i++ {
		go func() {
			accepted, err := Queue(context.Background(), dir, review, receipt, artifact, "concurrent")
			results <- result{id: accepted.Operation.ID, err: err}
		}()
	}
	var id string
	for i := 0; i < cap(results); i++ {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}
		if id == "" {
			id = got.id
		} else if got.id != id {
			t.Fatalf("concurrent replay created %q and %q", id, got.id)
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, operationDir))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("accepted %d operation records", len(entries))
	}
}

func TestLoadRejectsTamperedRecord(t *testing.T) {
	dir := t.TempDir()
	review := demoReview(t)
	accepted, err := Queue(t.Context(), dir, review, demoReceipt(review), "sha256:"+strings.Repeat("d", 64), "tamper")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, operationDir, accepted.Operation.ID+".json")
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := strings.Replace(string(encoded), `"app":"orders"`, `"app":"forged"`, 1)
	if tampered == string(encoded) {
		t.Fatal("test did not alter record")
	}
	if err := os.WriteFile(path, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, accepted.Operation.ID); err == nil {
		t.Fatal("Load accepted a tampered operation")
	}
}

func TestQueueRejectsInputsOutsideControlledDemo(t *testing.T) {
	base := demoReview(t)
	tests := map[string]func(*launchreview.Review, *launchapproval.Receipt, *string, *string){
		"artifact": func(_ *launchreview.Review, _ *launchapproval.Receipt, artifact, _ *string) {
			*artifact = "orders:latest"
		},
		"self approval": func(_ *launchreview.Review, receipt *launchapproval.Receipt, _, _ *string) {
			receipt.Decider = receipt.Requester
		},
		"not rehearsed": func(_ *launchreview.Review, receipt *launchapproval.Receipt, _, _ *string) {
			receipt.Status = "approved"
		},
		"source": func(review *launchreview.Review, receipt *launchapproval.Receipt, _, _ *string) {
			review.Scenario.Plan.Intent.Source = "https://github.com/example/other.git"
			refreshReview(t, review, receipt)
		},
		"uppercase revision": func(review *launchreview.Review, receipt *launchapproval.Receipt, _, _ *string) {
			review.Scenario.Plan.Intent.Revision = strings.ToUpper(testRevision)
			refreshReview(t, review, receipt)
		},
		"enabled spec": func(review *launchreview.Review, receipt *launchapproval.Receipt, _, _ *string) {
			review.Scenario.Plan.SpecYAML = strings.Replace(review.Scenario.Plan.SpecYAML, "deploy: false", "deploy: true", 1)
			refreshReview(t, review, receipt)
		},
		"secret": func(review *launchreview.Review, receipt *launchapproval.Receipt, _, _ *string) {
			review.Scenario.Plan.SecretKeys = []string{"TOKEN"}
			refreshReview(t, review, receipt)
		},
		"roles": func(review *launchreview.Review, receipt *launchapproval.Receipt, _, _ *string) {
			review.Scenario.Plan.Intent.Workloads[1].Kind = "endpoint"
			refreshReview(t, review, receipt)
		},
		"empty key": func(_ *launchreview.Review, _ *launchapproval.Receipt, _, key *string) {
			*key = ""
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			review := cloneReview(base)
			receipt := demoReceipt(review)
			artifact, key := "sha256:"+strings.Repeat("e", 64), "execute"
			mutate(&review, &receipt, &artifact, &key)
			if _, err := Queue(t.Context(), t.TempDir(), review, receipt, artifact, key); err == nil {
				t.Fatal("Queue accepted invalid controlled-demo input")
			}
		})
	}
}

func demoReview(t *testing.T) launchreview.Review {
	t.Helper()
	workloads := []launchcontract.Workload{
		{Name: "api", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"},
		{Name: "worker", Kind: "worker", Dockerfile: "Dockerfile"},
	}
	review := launchreview.Review{
		ID: "0123456789abcdef0123456789abcdef",
		Scenario: launchcontract.Scenario{
			Version: launchcontract.Version,
			Discovery: launchcontract.Discovery{
				Workloads:  append([]launchcontract.Workload(nil), workloads...),
				SecretKeys: []string{},
				Evidence:   []string{},
				Findings:   []launchcontract.Finding{},
			},
			Plan: launchcontract.Plan{
				Intent: launchcontract.Intent{
					Name:        demoApp,
					Source:      demoSource,
					Revision:    testRevision,
					Environment: "local",
					Workloads:   append([]launchcontract.Workload(nil), workloads...),
				},
				SpecYAML:   "name: orders\nrepo:\n  url: " + demoSource + "\n  branch: " + testRevision + "\n  autoDeploy: false\nbuild:\n  dockerfile: Dockerfile\nprocesses:\n  api:\n    port: 8080\n  worker: {}\ndeploy: false\n",
				SecretKeys: []string{},
				Findings:   []launchcontract.Finding{},
			},
			Checks: launchcontract.Checks{
				Revision: testRevision,
				Results: map[string]string{
					"source": "pass", "build": "pass", "capacity": "pass", "dependencies": "pass", "admission": "pass",
				},
				AvailableKeys: []string{},
			},
			Observations: []launchcontract.Observation{},
			Readiness:    launchcontract.Report{Status: "ready", Findings: []launchcontract.Finding{}},
			Verification: launchcontract.Report{Status: "verified", Findings: []launchcontract.Finding{}},
		},
		Candidates: []string{"api", "worker"},
	}
	review.Digest, _ = digestReview(review)
	return review
}

func demoReceipt(review launchreview.Review) launchapproval.Receipt {
	return launchapproval.Receipt{
		ReviewID:    review.ID,
		Digest:      review.Digest,
		Status:      "rehearsed",
		Requester:   "operator",
		Decider:     "reviewer",
		OperationID: "rehearsal-operation",
		UpdatedAt:   "2026-12-24T12:00:00Z",
	}
}

func refreshReview(t *testing.T, review *launchreview.Review, receipt *launchapproval.Receipt) {
	t.Helper()
	review.Digest, _ = digestReview(*review)
	receipt.Digest = review.Digest
}

func cloneReview(review launchreview.Review) launchreview.Review {
	encoded, _ := json.Marshal(review)
	var clone launchreview.Review
	_ = json.Unmarshal(encoded, &clone)
	return clone
}
