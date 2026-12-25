package launchadmission

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
)

const qualificationSecretKey = "GUIDED_LAUNCH_TOKEN"

func TestQualificationRecoversOnlyAfterIntegratedHoldsAreCorrected(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	reviewDir := t.TempDir()
	approvalDir := t.TempDir()

	heldScenario := qualificationScenario()
	heldScenario.Discovery.Findings = []launchcontract.Finding{
		{Code: "resource.capacity", Severity: "block", Message: "disposable guest capacity is unavailable", Action: "refresh inventory"},
		{Code: "secret.unavailable", Severity: "block", Message: "a required secret is unavailable", Action: "provide the key locally"},
	}
	heldReview := qualificationReview(t, reviewDir, heldScenario)
	heldReceipt := qualificationReceipt(t, approvalDir, heldReview, "fake-operator", "fake-admin")

	in := qualificationInput(heldReview, heldReceipt, now)
	assertQualificationRefusedWithoutSecret(t, in, now)

	cleanReview := qualificationReview(t, reviewDir, qualificationScenario())
	cleanReceipt := qualificationReceipt(t, approvalDir, cleanReview, "fake-operator", "fake-admin")
	in.Review = cleanReview

	// A receipt for another genuinely rehearsed review cannot authorize this one.
	assertQualificationRefusedWithoutSecret(t, in, now)
	in.Receipt = cleanReceipt

	// Inputs observed after review must remain exactly bound to its source.
	in.Source = "https://github.com/example/changed-source.git"
	assertQualificationRefusedWithoutSecret(t, in, now)
	in.Source = demoSource

	// Secret presence, resource capacity, and inventory freshness recover
	// independently; correcting a later gate must not bypass an earlier one.
	in.AvailableKeys = nil
	assertQualificationRefusedWithoutSecret(t, in, now)
	in.AvailableKeys = []string{qualificationSecretKey}
	in.FreeBytes = minimumFreeBytes - 1
	assertQualificationRefusedWithoutSecret(t, in, now)
	in.FreeBytes = minimumFreeBytes
	in.ObservedAt = now.Add(-maximumInventoryAge)
	assertQualificationRefusedWithoutSecret(t, in, now)

	in.ObservedAt = now.Add(-maximumInventoryAge + time.Nanosecond)
	if err := Check(in, now); err != nil {
		t.Fatalf("corrected qualification was refused: %v", err)
	}
}

func qualificationReview(t *testing.T, dir string, scenario launchcontract.Scenario) launchreview.Review {
	t.Helper()
	handler := launchreview.Handler(dir,
		func(*http.Request) (string, error) { return "fake-operator", nil },
		func(context.Context, launchreview.Request) (launchcontract.Scenario, []string, error) {
			return scenario, []string{"api", "worker"}, nil
		},
	)
	request := launchreview.Request{
		Intent:   scenario.Plan.Intent,
		Ref:      scenario.Plan.Intent.Revision,
		Mappings: map[string]string{"api": "Dockerfile", "worker": "Dockerfile"},
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/launch/reviews", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("create launch review status = %d", response.Code)
	}
	var review launchreview.Review
	if err := json.NewDecoder(response.Body).Decode(&review); err != nil {
		t.Fatal(err)
	}
	stored, _, err := launchreview.Load(dir, "fake-operator", review.ID)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func qualificationReceipt(t *testing.T, dir string, review launchreview.Review, requester, decider string) launchapproval.Receipt {
	t.Helper()
	ctx := context.Background()
	validate := func(context.Context) error { return nil }
	apply := func(input launchapproval.Input, rehearse func(context.Context) (string, error)) {
		t.Helper()
		if _, err := launchapproval.Apply(ctx, dir, input, validate, rehearse); err != nil {
			t.Fatal(err)
		}
	}
	apply(launchapproval.Input{ReviewID: review.ID, Digest: review.Digest, Action: "request", Actor: requester, Key: "request"}, nil)
	apply(launchapproval.Input{ReviewID: review.ID, Digest: review.Digest, Action: "approve", Actor: decider, Key: "approve", Admin: true}, nil)
	apply(launchapproval.Input{ReviewID: review.ID, Digest: review.Digest, Action: "submit", Actor: requester, Key: "submit"},
		func(context.Context) (string, error) { return "local-rehearsal-" + review.ID, nil })
	receipt, err := launchapproval.Load(dir, review.ID)
	if err != nil {
		t.Fatal(err)
	}
	return receipt
}

func qualificationScenario() launchcontract.Scenario {
	workloads := []launchcontract.Workload{
		{Name: "api", Kind: "endpoint", Port: 8080, Dockerfile: "Dockerfile"},
		{Name: "worker", Kind: "worker", Dockerfile: "Dockerfile"},
	}
	return launchcontract.Scenario{
		Version: launchcontract.Version,
		Discovery: launchcontract.Discovery{
			Workloads:  workloads,
			SecretKeys: []string{qualificationSecretKey},
			Evidence:   []string{"Dockerfile", "infraspec.yaml"},
			Findings:   []launchcontract.Finding{},
		},
		Plan: launchcontract.Plan{
			Intent: launchcontract.Intent{
				Name: demoApp, Source: demoSource, Revision: testRevision, Environment: "local", Workloads: workloads,
			},
			SpecYAML:   "name: orders\nrepo:\n  url: https://github.com/example/norn-demo.git\n  branch: " + testRevision + "\n  autoDeploy: false\nbuild:\n  dockerfile: Dockerfile\nprocesses:\n  api:\n    port: 8080\n  worker: {}\nsecrets:\n  - " + qualificationSecretKey + "\ndeploy: false\n",
			SecretKeys: []string{qualificationSecretKey},
			Findings:   []launchcontract.Finding{},
		},
		Checks: launchcontract.Checks{
			Revision: testRevision, Results: map[string]string{"parse": "pass"}, AvailableKeys: []string{qualificationSecretKey},
		},
		Readiness:    launchcontract.Report{Status: "ready", Findings: []launchcontract.Finding{}},
		Verification: launchcontract.Report{Status: "unknown", Findings: []launchcontract.Finding{}},
	}
}

func qualificationInput(review launchreview.Review, receipt launchapproval.Receipt, now time.Time) Input {
	return Input{
		Review: review, Receipt: receipt, Revision: testRevision, Source: demoSource, App: demoApp,
		Actor: "fake-operator", Digest: "sha256:" + strings.Repeat("a", 64), LocalExecution: true,
		AvailableKeys: []string{qualificationSecretKey}, FreeBytes: minimumFreeBytes,
		FreeMemoryBytes: minimumFreeMemory, ObservedAt: now.Add(-time.Minute),
	}
}

func assertQualificationRefusedWithoutSecret(t *testing.T, in Input, now time.Time) {
	t.Helper()
	err := Check(in, now)
	if err == nil {
		t.Fatal("unsafe qualification was admitted")
	}
	if strings.Contains(err.Error(), qualificationSecretKey) {
		t.Fatalf("qualification error disclosed a secret key: %v", err)
	}
}
