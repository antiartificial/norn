package launchrun

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
)

func qualificationReview(id, revision string) launchreview.Review {
	review := testReview(id, revision)
	review.Scenario.Plan.Intent.Workloads = []c.Workload{
		{Name: "private-worker-marker", Kind: "worker"},
	}
	review.Scenario.Plan.SpecYAML = "name: sample\nrepo:\n  url: https://example.invalid/sample.git\n  branch: " + revision + "\n  autoDeploy: false\nprocesses:\n  private-worker-marker: {}\ndeploy: false\n"
	return review
}

func TestQualificationRestartPreservesRollbackHistoryAndRetry(t *testing.T) {
	dir := t.TempDir()
	baseReview := qualificationReview("review-base", firstRevision)
	candidateReview := qualificationReview("review-candidate", secondRevision)
	reviews := map[string]launchreview.Review{
		"operation-base":      baseReview,
		"operation-candidate": candidateReview,
	}

	base := testLab(dir, "operation-base", baseReview, reviews)
	baseline := run(t, base, "baseline", "healthy")
	if baseline.Status != "verified" || baseline.ActiveRevision != firstRevision {
		t.Fatalf("baseline = %+v", baseline)
	}

	candidate := testLab(dir, "operation-candidate", candidateReview, reviews)
	failedCanary := run(t, candidate, "failed-canary", "failed-canary")
	assertQualificationRollback(t, failedCanary, "canary")

	// Reconstructing Lab models a process restart: only the journal directory and
	// pinned reviews survive. Reusing the key must replay the committed result.
	restarted := testLab(dir, "operation-candidate", candidateReview, reviews)
	if replayed := run(t, restarted, "failed-canary", "failed-canary"); !reflect.DeepEqual(replayed, failedCanary) {
		t.Fatalf("replayed result changed after restart:\n got: %+v\nwant: %+v", replayed, failedCanary)
	}

	failedAgain := run(t, restarted, "failed-again", "failed-canary")
	assertQualificationRollback(t, failedAgain, "canary")
	stale := run(t, restarted, "stale", "stale")
	if stale.Status != "rolled-back" || stale.ActiveRevision != firstRevision || stale.Verification.Status != "unknown" {
		t.Fatalf("stale rollback = %+v", stale)
	}
	recovered := run(t, restarted, "retry-healthy", "healthy")
	if recovered.Status != "verified" || recovered.ActiveRevision != secondRevision || recovered.Verification.Status != "verified" {
		t.Fatalf("healthy retry = %+v", recovered)
	}

	restartedAgain := testLab(dir, "operation-candidate", candidateReview, reviews)
	latest, err := restartedAgain.Latest()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(latest, recovered) {
		t.Fatalf("latest after restart = %+v, want %+v", latest, recovered)
	}
	history, err := restartedAgain.History(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 4 {
		t.Fatalf("history length = %d, want 4", len(history))
	}
	byMode := make(map[string]Result, len(history))
	modeCounts := make(map[string]int, len(history))
	for _, result := range history {
		if result.OperationID != restartedAgain.Operation || result.ReviewID != candidateReview.ID || result.Revision != secondRevision {
			t.Fatalf("history crossed pinned identity: %+v", result)
		}
		byMode[result.Mode] = result
		modeCounts[result.Mode]++
	}
	if len(byMode) != 3 || modeCounts["failed-canary"] != 2 || modeCounts["stale"] != 1 || modeCounts["healthy"] != 1 || byMode["failed-canary"].Status != "rolled-back" || byMode["stale"].Status != "rolled-back" || byMode["healthy"].Status != "verified" {
		t.Errorf("history modes = %+v", byMode)
	}
}

func TestQualificationUnhealthyOrMissingBaselineCannotBecomeRecoveryEvidence(t *testing.T) {
	dir := t.TempDir()
	baseReview := qualificationReview("review-base", firstRevision)
	candidateReview := qualificationReview("review-candidate", secondRevision)
	reviews := map[string]launchreview.Review{
		"operation-base":      baseReview,
		"operation-candidate": candidateReview,
	}

	base := testLab(dir, "operation-base", baseReview, reviews)
	unhealthy := run(t, base, "unhealthy-baseline", "failed-canary")
	if unhealthy.Status != "blocked" || unhealthy.ActiveRevision != "" || unhealthy.Verification.Status != "failed" {
		t.Fatalf("unhealthy first attempt = %+v", unhealthy)
	}

	// A later operation must not reinterpret the saved, unhealthy attempt as a
	// known-good baseline, including after reconstructing the actor from disk.
	candidate := testLab(dir, "operation-candidate", candidateReview, reviews)
	missing := run(t, candidate, "missing-baseline", "failed-canary")
	if missing.Status != "blocked" || missing.ActiveRevision != "" || missing.Verification.Status != "failed" {
		t.Fatalf("missing baseline result = %+v", missing)
	}
	if len(missing.Observations) != 1 {
		t.Fatalf("blocked observation count = %d, want candidate observations only", len(missing.Observations))
	}
	for _, observation := range missing.Observations {
		if observation.Revision != secondRevision {
			t.Fatalf("blocked result incorporated foreign baseline evidence: %+v", observation)
		}
	}

	restarted := testLab(dir, "operation-candidate", candidateReview, reviews)
	history, err := restarted.History(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || !reflect.DeepEqual(history[0], missing) {
		t.Fatalf("candidate history = %+v, want only missing-baseline result", history)
	}
	diagnostic, err := Diagnostics(history[0])
	if err != nil {
		t.Fatal(err)
	}
	if diagnostic.Status != "blocked" || diagnostic.ActiveRevision != "" || !diagnostic.Simulation {
		t.Fatalf("blocked diagnostic = %+v", diagnostic)
	}
	assertQualificationDiagnosticBoundary(t, diagnostic)
}

func assertQualificationRollback(t *testing.T, result Result, failedSignal string) {
	t.Helper()
	if result.Status != "rolled-back" || result.ActiveRevision != firstRevision || result.Verification.Status != "failed" {
		t.Fatalf("rollback = %+v", result)
	}
	if len(result.Observations) != 2 {
		t.Fatalf("rollback observation count = %d, want candidate and restored checkpoint evidence", len(result.Observations))
	}
	counts := map[string]map[string]int{
		secondRevision: {},
		firstRevision:  {},
	}
	for _, observation := range result.Observations {
		if observation.Signal != "route" && observation.Signal != "canary" {
			t.Fatalf("unexpected observation signal: %+v", observation)
		}
		if observation.Revision != firstRevision && observation.Revision != secondRevision {
			t.Fatalf("unexpected observation revision: %+v", observation)
		}
		counts[observation.Revision][observation.Signal+"/"+observation.Result]++
	}
	if counts[secondRevision][failedSignal+"/fail"] != 1 || counts[firstRevision]["canary/pass"] != 1 {
		t.Fatalf("observation integrity counts = %+v", counts)
	}

	diagnostic, err := Diagnostics(result)
	if err != nil {
		t.Fatal(err)
	}
	if diagnostic.Status != "rolled-back" || diagnostic.ActiveRevision != firstRevision || !diagnostic.Simulation {
		t.Fatalf("rollback diagnostic = %+v", diagnostic)
	}
	assertQualificationDiagnosticBoundary(t, diagnostic)
}

func assertQualificationDiagnosticBoundary(t *testing.T, diagnostic Diagnostic) {
	t.Helper()
	data, err := json.Marshal(diagnostic)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	for _, forbiddenField := range []string{"events", "findings", "observations", "mode"} {
		if _, ok := fields[forbiddenField]; ok {
			t.Errorf("diagnostic disclosed field %q", forbiddenField)
		}
	}
	encoded := string(data)
	for _, rawDetail := range []string{"private-worker-marker", "example.invalid"} {
		if strings.Contains(encoded, rawDetail) {
			t.Errorf("diagnostic disclosed raw detail %q: %s", rawDetail, encoded)
		}
	}
}
