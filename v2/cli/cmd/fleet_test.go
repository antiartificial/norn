package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"norn/v2/cli/api"
)

func TestFleetCLILeavesProtectedRunnerMutationsToGitHubWorkflows(t *testing.T) {
	var attemptsVisible, mutationGroupVisible bool
	for _, command := range fleetCmd.Commands() {
		switch command.Name() {
		case "attempts":
			attemptsVisible = true
		case "attempt":
			mutationGroupVisible = true
		}
	}
	if !attemptsVisible {
		t.Fatal("fleet attempts read-only status command is missing")
	}
	if mutationGroupVisible {
		t.Fatal("human CLI exposed protected runner mutation commands")
	}
}

func TestFleetLifecycleShowsHistoricalWorkloadObservationWithoutReadiness(t *testing.T) {
	observation := &api.FleetLifecycleWorkloadObservation{
		PlanDigest: strings.Repeat("a", 64), PostStateSHA256: strings.Repeat("b", 64), TerminalEvidenceSHA256: strings.Repeat("c", 64),
		ContractSHA256: strings.Repeat("d", 64), ObservationSHA256: strings.Repeat("e", 64), NonceSHA256: strings.Repeat("f", 64), ResponseSHA256: strings.Repeat("1", 64),
		ObservedAt: "2026-12-26T12:00:30Z", RecordedAt: "2026-12-26T12:01:00Z",
	}
	var output bytes.Buffer
	printLifecycleWorkloadObservation(&output, observation, func(value string) string { return value })
	for _, required := range []string{"Historical application response", "the application answered for the scoped evidence then", observation.ObservedAt, observation.ContractSHA256, observation.ResponseSHA256, "Current application health and readiness are unknown", "does not authorize apply or release either fence"} {
		if !strings.Contains(output.String(), required) {
			t.Fatalf("missing %q in output: %s", required, output.String())
		}
	}
	for _, forbidden := range []string{"currently ready", "readiness established", "release authorized"} {
		if strings.Contains(output.String(), forbidden) {
			t.Fatalf("unexpected readiness or authority claim %q: %s", forbidden, output.String())
		}
	}
}

func TestFleetAttemptFailureShowsSafeBoundedDetail(t *testing.T) {
	if got := fleetAttemptFailure(api.FleetRunnerAttempt{Status: "running", LastError: "old failure"}); got != "" {
		t.Fatalf("running attempt reported failure: %q", got)
	}
	got := fleetAttemptFailure(api.FleetRunnerAttempt{Status: "failed", LastError: "failed\n\x1b[31mretry"})
	if got != "failed  [31mretry" {
		t.Fatalf("control characters not sanitized: %q", got)
	}
	got = fleetAttemptFailure(api.FleetRunnerAttempt{Status: "canceled"})
	if !strings.Contains(got, "protected workflow and checkpoints") {
		t.Fatalf("missing recovery guidance: %q", got)
	}
	got = fleetAttemptFailure(api.FleetRunnerAttempt{Status: "failed", LastError: strings.Repeat("a", 501)})
	if len([]rune(got)) != 501 || !strings.HasSuffix(got, "…") {
		t.Fatalf("failure detail not bounded: %q", got)
	}
}

func TestFleetControllerPollExplainsHistoricalEvidence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/fleet/lifecycle/execution-controller/poll" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"report":{"schemaVersion":"norn.fleet-lifecycle-controller-poll/v1","status":"poll_failed","reportedBy":"controller","recordedAt":"2026-12-23T12:00:00Z","authorizesApply":false},"recency":"stale","readiness":"not_checked","authorizesApply":false}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleControllerPollCmd)
	if err != nil || !strings.Contains(out, "sweep failed") || !strings.Contains(out, "sweep time is not recorded") || !strings.Contains(out, "stale") || !strings.Contains(out, "executor readiness are not established") {
		t.Fatalf("poll display=%q err=%v", out, err)
	}
}

func TestFleetCheckpointsIdentifyAttemptAndUnboundEvidence(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/fleet/plans/plan-1/reconciliations" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"reconciliations":[{"status":"succeeded","payload":{"phase":"readiness_verified","attemptId":"attempt-1"}},{"status":"failed","payload":{"phase":"postchange_verified"}}]}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetCheckpointsCmd, "plan-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ATTEMPT") || !strings.Contains(out, "attempt-1") || !strings.Contains(out, "unbound") {
		t.Fatalf("checkpoint attempt bindings missing: %s", out)
	}
}

func TestFleetAttemptsDisplaysReportedFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/fleet/plans/plan-1/attempts" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"attempts":[{"attempt":2,"status":"failed","currentPhase":"postchange_verified","lastError":"proof unavailable\nretry review"}]}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetAttemptsCmd, "plan-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "postchange_verified") || !strings.Contains(out, "Attempt 2: proof unavailable retry review") {
		t.Fatalf("attempt failure missing: %s", out)
	}
}

func TestFleetExecuteNonceReadsExactPrivateInode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dispatch-nonce")
	nonce := strings.Repeat("a", 64) + "\n"
	if err := os.WriteFile(path, []byte(nonce), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readPrivateFleetDispatchNonce(path)
	if err != nil || got != strings.TrimSpace(nonce) {
		t.Fatalf("private nonce = %q, %v", got, err)
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivateFleetDispatchNonce(path); err == nil {
		t.Fatal("group-readable nonce accepted")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "nonce-link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivateFleetDispatchNonce(link); err == nil {
		t.Fatal("symlinked nonce accepted")
	}
	copy := filepath.Join(t.TempDir(), "nonce-hardlink")
	if err := os.Link(path, copy); err != nil {
		t.Fatal(err)
	}
	if _, err := readPrivateFleetDispatchNonce(path); err == nil {
		t.Fatal("hardlinked nonce accepted")
	}
}

func TestFleetGitHubPrepareResetIsExplicit(t *testing.T) {
	var found bool
	for _, command := range fleetGitHubCmd.Commands() {
		if command.Name() == "prepare-reset" {
			found = true
			if command.Flags().Lookup("confirm-lost-nonce") == nil {
				t.Fatal("prepare reset lacks explicit lost-nonce confirmation")
			}
		}
	}
	if !found {
		t.Fatal("fleet GitHub prepare-reset command is missing")
	}
}

func TestFleetAttemptTimingDisplayShowsAdvisoryRangeOnlyWhenAvailable(t *testing.T) {
	elapsed, eta, confidence := fleetAttemptTimingDisplay(&api.FleetRunnerTiming{
		Availability: "available", ElapsedMs: 2_000, Confidence: "low",
		EstimatedRemaining: &api.FleetTimingRange{LowMs: 900_000, HighMs: 1_800_000},
	})
	if elapsed != "2s" || eta != "15m0s–30m0s" || confidence != "low" {
		t.Fatalf("display = %q, %q, %q", elapsed, eta, confidence)
	}
	_, eta, confidence = fleetAttemptTimingDisplay(&api.FleetRunnerTiming{Availability: "unavailable", ElapsedMs: 2_000, Confidence: "none"})
	if eta != "—" || confidence != "none" {
		t.Fatalf("unavailable display = %q, %q", eta, confidence)
	}
	_, eta, _ = fleetAttemptTimingDisplay(&api.FleetRunnerTiming{
		Availability: "available", EstimatedRemaining: &api.FleetTimingRange{}, Confidence: "low",
	})
	if eta != "0s" {
		t.Fatalf("equal endpoint eta = %q", eta)
	}
}

func TestFleetLifecycleReopensRecordAndExplainsUncertainState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/fleet/lifecycle/operations/operation-1" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"uncertain","revision":4,"attemptId":"attempt-1"}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "uncertain") || !strings.Contains(out, "attempt-1") || !strings.Contains(out, "before any retry") {
		t.Fatalf("missing recovery state: %s", out)
	}
}

func TestFleetLifecycleExplainsStateReviewDiagnostic(t *testing.T) {
	code := "plan_state_review_required"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"install","sourceCommit":"source","phase":"requested","revision":1,"planSelection":{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"operation-1","targetId":"target","action":"install","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"time","authorizesApply":false},"planVerification":{"request":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-request/v1","operationId":"operation-1","targetId":"target","planRunId":123,"requestedBy":"operator","requestedAt":"time","authorizesApply":false},"claim":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-claim/v1","operationId":"operation-1","planRunId":123,"attemptId":"attempt","generation":1,"claimedBy":"verifier","claimedAt":"time","authorizesApply":false},"diagnostic":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-diagnostic/v1","operationId":"operation-1","planRunId":123,"attemptId":"attempt","generation":1,"code":%q,"reportedBy":"verifier","recordedAt":"time","authorizesApply":false},"status":"dispatch_unconfirmed","authorizesApply":false}}`, code)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, phrase := range []string{"state change requiring separate review, such as drift, an import", "No plan review or approval", "does not authorize a state change"} {
		if !strings.Contains(out, phrase) {
			t.Fatalf("missing %q in: %s", phrase, out)
		}
	}
	code = "plan_inputs_changed"
	out, _, err = frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "input changed during plan verification") || !strings.Contains(out, "No plan review or approval was recorded") {
		t.Fatalf("changed input guidance: %v %s", err, out)
	}
}

func TestFleetLifecycleDoesNotRetryDiagnosedPlan(t *testing.T) {
	for _, code := range []string{"plan_checks_unqualified", "plan_state_review_required", "plan_inputs_changed"} {
		t.Run(code, func(t *testing.T) {
			posts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					posts++
					http.Error(w, "unexpected mutation", http.StatusInternalServerError)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"install","sourceCommit":"source","phase":"requested","revision":1,"planSelection":{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"operation-1","targetId":"target","action":"install","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"time","authorizesApply":false},"planVerification":{"request":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-request/v1","operationId":"operation-1","targetId":"target","planRunId":123,"requestedBy":"operator","requestedAt":"time","authorizesApply":false},"claim":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-claim/v1","operationId":"operation-1","planRunId":123,"attemptId":"attempt","generation":1,"claimedBy":"verifier","claimedAt":"time","authorizesApply":false},"diagnostic":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-diagnostic/v1","operationId":"operation-1","planRunId":123,"attemptId":"attempt","generation":1,"code":%q,"reportedBy":"verifier","recordedAt":"time","authorizesApply":false},"status":"dispatch_unconfirmed","authorizesApply":false}}`, code)
			}))
			defer srv.Close()
			previous := client
			client = api.New(srv.URL)
			t.Cleanup(func() { client = previous })
			_, _, err := frRun(t, fleetLifecycleRetryPlanCmd, "operation-1")
			if err == nil || !strings.Contains(err.Error(), "inspect the selected protected plan") || posts != 0 {
				t.Fatalf("diagnosed retry: error=%v posts=%d", err, posts)
			}
		})
	}
}

func TestFleetLifecycleRetriesUnconfirmedVerification(t *testing.T) {
	posts := 0
	request := `{"schemaVersion":"norn.fleet-lifecycle-plan-verification-request/v1","operationId":"operation-1","targetId":"target","planRunId":123,"requestedBy":"operator","requestedAt":"time","authorizesApply":false}`
	claim := `{"schemaVersion":"norn.fleet-lifecycle-plan-verification-claim/v1","operationId":"operation-1","planRunId":123,"attemptId":"attempt","generation":1,"claimedBy":"verifier","claimedAt":"time","authorizesApply":false}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			posts++
			if r.URL.Path != "/api/v1/fleet/lifecycle/operations/operation-1/plan-verification/retry" {
				t.Errorf("unexpected retry path: %s", r.URL.Path)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"request":%s,"claim":%s,"retry":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-retry/v1","operationId":"operation-1","planRunId":123,"generation":2,"previousAttemptId":"attempt","requestedBy":"operator","requestedAt":"time","authorizesApply":false},"status":"retry_queued","authorizesApply":false}`, request, claim)
			return
		}
		_, _ = fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"install","sourceCommit":"source","phase":"requested","revision":1,"planSelection":{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"operation-1","targetId":"target","action":"install","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"time","authorizesApply":false},"planVerification":{"request":%s,"claim":%s,"status":"dispatch_unconfirmed","authorizesApply":false}}`, request, claim)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleRetryPlanCmd, "operation-1")
	if err != nil || posts != 1 || !strings.Contains(out, "attempt attempt fenced") {
		t.Fatalf("unconfirmed retry: error=%v posts=%d output=%s", err, posts, out)
	}
}

func TestFleetLifecycleWatchReportsChangesAndReadRecovery(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/fleet/lifecycle/operations/operation-1" {
			t.Errorf("watch made an unexpected request: %s %s", r.Method, r.URL.Path)
		}
		calls++
		if calls == 3 {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		phase := "requested"
		if calls >= 2 {
			phase = "uncertain"
		}
		fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":%q,"revision":2}`, phase)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var output bytes.Buffer
	err := watchFleetLifecycle(ctx, &output, time.Millisecond, func(w io.Writer) error {
		err := renderFleetLifecycle(w, "operation-1")
		if calls == 5 {
			cancel()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got := output.String()
	for _, want := range []string{"Request record phase: requested", "Request record phase: uncertain", "before any retry", "last snapshot may be out of date", "Authority read restored", "snapshot unchanged"} {
		if !strings.Contains(got, want) {
			t.Fatalf("watch omitted %q: %s", want, got)
		}
	}
	if strings.Count(got, "Request record phase: uncertain") != 2 {
		t.Fatalf("watch should show changed and restored snapshots, but suppress an unchanged one: %s", got)
	}
}

type watchFailingWriter struct {
	writes, failAt int
}

func (w *watchFailingWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.writes == w.failAt {
		return 0, io.ErrClosedPipe
	}
	return len(p), nil
}

func TestFleetLifecycleWatchStopsWhenOutputFails(t *testing.T) {
	for _, failAt := range []int{1, 2, 3} {
		writer := &watchFailingWriter{failAt: failAt}
		reads := 0
		err := watchFleetLifecycle(context.Background(), writer, time.Millisecond, func(w io.Writer) error {
			reads++
			_, err := fmt.Fprintln(w, "unchanged record")
			return err
		})
		if !errors.Is(err, io.ErrClosedPipe) || reads != failAt-1 {
			t.Fatalf("failure at write %d: error=%v reads=%d", failAt, err, reads)
		}
	}
}

func TestFleetLifecycleWatchValidatesInterval(t *testing.T) {
	for _, interval := range []string{"0s", "500ms", "61s"} {
		_, _, err := frRun(t, fleetLifecycleCmd, "operation-1", "--watch", "--interval", interval)
		if err == nil || !strings.Contains(err.Error(), "between 1s and 1m") {
			t.Fatalf("interval %s was not rejected: %v", interval, err)
		}
	}
}

func TestFleetLifecycleStartMarkerDoesNotImplyCompletion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"effectStart":{"status":"outcome_unknown","recordedAt":"2026-12-23T12:00:00Z","fenceGeneration":3,"authorityEpoch":2,"preflightSha256":"abc"}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "Start recorded") || !strings.Contains(out, "Effect outcome is unknown") || !strings.Contains(out, "before any retry") {
		t.Fatalf("start marker: %s %v", out, err)
	}
}

func TestFleetLifecycleDirectoryProvidesReopenableIdentity(t *testing.T) {
	id := "01234567-89ab-4cde-8123-456789abcdef"
	target := "tgt_" + strings.Repeat("a", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/fleet/lifecycle/operations" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-directory/v1","items":[{"id":%q,"targetId":%q,"action":"refresh","createdAt":"2026-12-23T12:00:00Z"}],"nextCursor":""}`, id, target)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleListCmd)
	if err != nil || !strings.Contains(out, id) || !strings.Contains(out, "reopen an operation for current progress") {
		t.Fatalf("directory %s %v", out, err)
	}
}

func TestFleetTargetDirectoryShowsRegisteredIdentityWithoutClaimingOnline(t *testing.T) {
	id := "tgt_" + strings.Repeat("a", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/fleet/targets" {
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
		_, _ = fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-target-directory/v1","items":[{"targetId":%q,"provider":"digitalocean","providerAccount":"account","stateBackend":"s3://bucket/state","aliases":["environment:staging/nyc3"],"createdAt":"2026-12-23T12:00:00Z"}],"nextCursor":""}`, id)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetTargetListCmd)
	if err != nil || !strings.Contains(out, id) || !strings.Contains(out, "environment:staging/nyc3") || !strings.Contains(out, "current provider and fence state are not established") {
		t.Fatalf("directory %s %v", out, err)
	}
}

func TestFleetLifecycleVerifiedPoststateDoesNotImplyFenceRelease(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"effectStart":{"status":"poststate_verified","recordedAt":"2026-12-23T12:00:00Z","fenceGeneration":3,"authorityEpoch":2,"preflightSha256":"abc"},"terminalObservation":{"recordedAt":"2026-12-23T12:01:00Z","postLineage":"lineage","postSerial":4,"postBackendVersionId":"version","postStateSha256":"state","terminalEvidenceSha256":"evidence","receiptReleasesFence":false,"protectedDestroyPerformed":false},"backendObservation":{"recordedAt":"2026-12-23T12:03:00Z","journalCompletedAt":"2026-12-23T12:02:00Z","writerGeneration":5,"backendFenceHeldAtObservation":true,"receiptReleasesFence":false},"releasePreflightObservation":{"visibleWritableKeyCount":0,"attemptId":"01234567-89ab-4cde-8123-456789abcdef","observedAt":"2026-12-23T12:04:00Z","recordedAt":"2026-12-23T12:04:01Z","writerGeneration":5,"executorIsolatedAtObservation":true,"writerKeyAbsentAtObservation":true,"nativeLockAbsentAtObservation":true,"backendFenceHeldAtObservation":true,"targetFenceHeldAtObservation":true,"credentialsRevoked":false,"authorizesRelease":false},"handoffObservation":{"inspectionAttemptId":"01234567-89ab-4cde-8123-456789abcdef","handoffAttemptId":"11234567-89ab-4cde-8123-456789abcdef","handoffIntentSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","observedAt":"2026-12-23T12:05:00Z","recordedAt":"2026-12-23T12:05:01Z","writerGeneration":5,"backendFenceHeldAtObservation":true,"authorizesRelease":false,"authorizesApply":false}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "Post-state and provider absence verified") || !strings.Contains(out, "Phase describes the request record") || !strings.Contains(out, "does not record whether the Fleet contract check was verified") || !strings.Contains(out, "does not release the fence") || !strings.Contains(out, "not a current fence status") || !strings.Contains(out, "Credential issuance, in-flight writes") || !strings.Contains(out, "Account census: 0 visible write-capable key(s)") || !strings.Contains(out, "Handoff intent observed") || !strings.Contains(out, "recorded 2026-12-23T12:05:01Z") || !strings.Contains(out, "inspector reported the backend fence held") || !strings.Contains(out, "does not release a fence or authorize an effect") || strings.Contains(out, "Effect outcome is unknown") {
		t.Fatalf("verified observation: %s %v", out, err)
	}
}

func TestFleetLifecycleShowsTerminalEvidenceComponents(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"effectStart":{"status":"poststate_verified","recordedAt":"now","fenceGeneration":3,"authorityEpoch":2},"terminalObservation":{"recordedAt":"now","postLineage":"lineage","postSerial":4,"postVersion":4,"postBackendVersionId":"v2","postStateSha256":"state","firstProviderZeroSha256":%q,"secondProviderZeroSha256":%q,"terminalEvidenceSha256":"evidence","receiptReleasesFence":false,"protectedDestroyPerformed":false}}`, first, second)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "State format version: 4") || !strings.Contains(out, first) || !strings.Contains(out, second) || !strings.Contains(out, "current state may have changed") {
		t.Fatalf("terminal evidence: %s %v", out, err)
	}
}

func TestFleetLifecycleShowsReviewedResourcesAndRedactsSensitiveOutputs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"plan":{"digest":"plan","account":"account","resourceReviewSha256":"review","state":{"lineage":"lineage","serial":1,"backendVersion":"v1"}},"planReview":{"schemaVersion":"norn.external-removal-plan-review/v1","reviewSha256":"review","resources":[{"address":"database.main","type":"digitalocean_database_cluster","id":"db-1","change":"state_forget_external_absence"}],"outputs":[{"name":"endpoint","sensitive":false,"beforeJson":"\"old\"","afterJson":"null"},{"name":"password","sensitive":true}],"databaseAddresses":["database.main"]},"reservationObservation":{"status":"held","observedAt":"2026-12-23T12:00:00Z","fenceGeneration":3,"authorityEpoch":2,"authorizesApply":false},"approvalObservation":{"recordedAt":"2026-12-23T12:00:00Z","expiresAt":"2026-12-23T12:01:00Z","githubRunUrl":"https://github.com/antiartificial/norn-fleet/actions/runs/123","ownerApprovalSha256":"owner","githubReviewSha256":"review","expired":true,"authorizesApply":false}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "database.main") || !strings.Contains(out, "db-1") || !strings.Contains(out, "sensitive values redacted") || !strings.Contains(out, `"old" -> null`) || !strings.Contains(out, "Target fence observed held") || !strings.Contains(out, "This observation has expired") || !strings.Contains(out, "https://github.com/antiartificial/norn-fleet/actions/runs/123") {
		t.Fatalf("review view: %s %v", out, err)
	}
}

func TestFleetLifecycleShowsApprovalRequest(t *testing.T) {
	digest := strings.Repeat("a", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"plan":{"digest":"plan","account":"account","resourceReviewSha256":"review","state":{"lineage":"lineage","serial":1,"backendVersion":"v1"}},"planReview":{"schemaVersion":"norn.external-removal-plan-review/v1","reviewSha256":"review","resources":[{"address":"droplet.a","type":"digitalocean_droplet","id":"1","change":"state_forget_external_absence"}],"outputs":[],"databaseAddresses":[]},"approvalRequest":{"schemaVersion":"norn.external-removal-approval-request/v1","operationId":"operation-1","binding":{"operationId":"operation-1","targetId":"target","planBinarySHA256":"plan","hostId":"host","invocationId":"run","spacesWriterKeySHA256":"` + strings.Repeat("b", 64) + `"},"approvalBindingSHA256":"` + digest + `","recordedAt":"2026-12-23T12:00:00Z","authorizesApply":false,"requiresFreshVerification":true},"admissionObservation":{"recordedAt":"2026-12-23T12:00:01Z","journalAdmittedAt":"2026-12-23T12:00:00Z","journalExpiresAt":"2026-12-23T12:05:00Z","observedAt":"2026-12-23T12:00:01Z","writerGeneration":3,"backendFenceHeldAtObservation":true,"expired":true,"authorizesApply":false}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, digest) || !strings.Contains(out, strings.Repeat("b", 64)) || !strings.Contains(out, "admission expired") || !strings.Contains(out, "current fence state is not established") || !strings.Contains(out, "This record does not establish current containment readiness") {
		t.Fatalf("approval request: %s %v", out, err)
	}
}

func TestFleetLifecycleShowsReviewedNoOp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"refresh","phase":"planned","revision":2,"sourceCommit":"source","plan":{"digest":"plan","account":"account","resourceReviewSha256":"review","state":{"lineage":"lineage","serial":1,"backendVersion":"v1"}},"planSelection":{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"operation-1","targetId":"target","action":"refresh","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"now","authorizesApply":false},"lifecyclePlanReview":{"schemaVersion":"norn.fleet-lifecycle-plan-review/v1","reviewSha256":"review","action":"refresh","planRunId":123,"outcome":"no_changes","resources":[],"outputs":[],"databaseAddresses":[]}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "Lifecycle plan review: no_changes") || !strings.Contains(out, "Approval has not been recorded") {
		t.Fatalf("no-op review: %s %v", out, err)
	}
}

func TestFleetLifecycleShowsUnverifiedLauncherReport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"refresh","phase":"requested","revision":1,"sourceCommit":"source","planLaunch":{"request":{"schemaVersion":"norn.fleet-lifecycle-plan-launch-request/v1","operationId":"operation-1","targetId":"target","action":"refresh","sourceCommit":"source","requestedBy":"operator","requestedAt":"now","authorizesApply":false},"claim":{"schemaVersion":"norn.fleet-lifecycle-plan-launch-claim/v1","operationId":"operation-1","attemptId":"attempt","claimedBy":"controller","claimedAt":"now","authorizesApply":false},"report":{"schemaVersion":"norn.fleet-lifecycle-plan-launch-report/v1","operationId":"operation-1","attemptId":"attempt","runId":123,"reportedBy":"controller","reportedAt":"now","independentlyVerified":false,"authorizesApply":false},"status":"dispatch_reported","authorizesApply":false}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "independent verification is still required") || !strings.Contains(out, "https://github.com/antiartificial/norn-fleet/actions/runs/123") {
		t.Fatalf("launch report: %s %v", out, err)
	}
}

func TestFleetLifecycleLaunchPlanQueuesWithoutClaimingDispatch(t *testing.T) {
	target := "tgt_" + strings.Repeat("a", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/fleet/targets/"+target {
			fmt.Fprintf(w, `{"targetId":%q,"provider":"digitalocean","providerAccount":"17f40050233d1cd4962b44050e82a0dd01f8dff7","stateBackend":"s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}`, target)
			return
		}
		if r.Method == http.MethodGet {
			fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":%q,"action":"refresh","phase":"requested","revision":1,"sourceCommit":"source"}`, target)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/operation-1/plan-launch" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprintf(w, `{"request":{"schemaVersion":"norn.fleet-lifecycle-plan-launch-request/v1","operationId":"operation-1","targetId":%q,"action":"refresh","sourceCommit":"source","requestedBy":"operator","requestedAt":"now","authorizesApply":false},"status":"queued","authorizesApply":false}`, target)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleLaunchPlanCmd, "operation-1")
	if err != nil || !strings.Contains(out, "Plan launch queued") || !strings.Contains(out, "does not approve or apply") {
		t.Fatalf("launch: %s %v", out, err)
	}
}

func TestFleetLifecycleLaunchPlanRefusesNonRequestedPhaseWithoutPosting(t *testing.T) {
	target := "tgt_" + strings.Repeat("a", 64)
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			posts++
			http.Error(w, "unexpected", http.StatusInternalServerError)
			return
		}
		if r.URL.Path == "/api/v1/fleet/targets/"+target {
			fmt.Fprintf(w, `{"targetId":%q,"provider":"digitalocean","providerAccount":"17f40050233d1cd4962b44050e82a0dd01f8dff7","stateBackend":"s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}`, target)
		} else {
			fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":%q,"action":"refresh","phase":"planned","revision":2,"sourceCommit":"source"}`, target)
		}
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	_, _, err := frRun(t, fleetLifecycleLaunchPlanCmd, "operation-1")
	if err == nil || !strings.Contains(err.Error(), "this lifecycle request was not sent") || strings.Contains(err.Error(), "request unconfirmed") || posts != 0 {
		t.Fatalf("posts=%d err=%v", posts, err)
	}
}

func TestFleetLifecycleLaunchPlanDoesNotRetryAnUnconfirmedRequest(t *testing.T) {
	posts := 0
	target := "tgt_" + strings.Repeat("a", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path == "/api/v1/fleet/targets/"+target {
				fmt.Fprintf(w, `{"targetId":%q,"provider":"digitalocean","providerAccount":"17f40050233d1cd4962b44050e82a0dd01f8dff7","stateBackend":"s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}`, target)
			} else {
				fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":%q,"action":"refresh","phase":"requested","revision":1,"sourceCommit":"source"}`, target)
			}
			return
		}
		posts++
		http.Error(w, "unconfirmed", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	_, _, err := frRun(t, fleetLifecycleLaunchPlanCmd, "operation-1")
	if err == nil || !strings.Contains(err.Error(), "reopen the operation before retrying") || posts != 1 {
		t.Fatalf("launch uncertainty: posts=%d err=%v", posts, err)
	}
}

func TestFleetLifecycleLaunchPlanRefusesOtherTarget(t *testing.T) {
	target := "tgt_" + strings.Repeat("a", 64)
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			posts++
			return
		}
		if r.URL.Path == "/api/v1/fleet/targets/"+target {
			fmt.Fprintf(w, `{"targetId":%q,"provider":"digitalocean","providerAccount":"other","stateBackend":"s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"}`, target)
		} else {
			fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":%q,"action":"refresh","phase":"requested","revision":1,"sourceCommit":"source"}`, target)
		}
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	defer func() { client = previous }()
	_, _, err := frRun(t, fleetLifecycleLaunchPlanCmd, "operation-1")
	if err == nil || !strings.Contains(err.Error(), "no request was sent") || posts != 0 {
		t.Fatalf("unexpected launch: posts=%d err=%v", posts, err)
	}
}

func TestFleetLifecycleSelectPlanRun(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/operation-1/plan-selection" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"operation-1","targetId":"target","action":"install","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"now","authorizesApply":false}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleSelectPlanCmd, "operation-1", "123")
	if err != nil || !strings.Contains(out, "run 123") || !strings.Contains(out, "does not dispatch") {
		t.Fatalf("selection: %s %v", out, err)
	}
}

func TestFleetLifecycleRequestsPlanVerification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"install","sourceCommit":"source","phase":"requested","revision":1,"planSelection":{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"operation-1","targetId":"target","action":"install","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"now","authorizesApply":false}}`))
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/operation-1/plan-verification" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"request":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-request/v1","operationId":"operation-1","targetId":"target","planRunId":123,"requestedBy":"operator","requestedAt":"now","authorizesApply":false},"status":"queued","authorizesApply":false}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleVerifyPlanCmd, "operation-1")
	if err != nil || !strings.Contains(out, "queued") || !strings.Contains(out, "does not approve or apply") {
		t.Fatalf("verification: %s %v", out, err)
	}
}

func TestFleetLifecycleShowsUnknownInstallOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"install","phase":"planned","revision":2,"sourceCommit":"source","plan":{"digest":"plan","account":"account","resourceReviewSha256":"review","state":{"absent":true,"lineage":"","serial":0,"backendVersion":"","snapshotSha256":""}},"planSelection":{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"operation-1","targetId":"target","action":"install","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"now","authorizesApply":false},"lifecyclePlanReview":{"schemaVersion":"norn.fleet-lifecycle-plan-review/v1","reviewSha256":"review","action":"install","planRunId":123,"outcome":"unknown","resources":[],"outputs":[{"name":"endpoint","sensitive":false,"beforeJson":"null","afterUnknown":true}],"databaseAddresses":[]}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "unknown until execution") || !strings.Contains(out, "No prior state object") {
		t.Fatalf("unknown output: %s %v", out, err)
	}
}

func TestFleetLifecycleShowsSelectedTopology(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"change","phase":"planned","revision":2,"sourceCommit":"source","plan":{"digest":"plan","account":"account","resourceReviewSha256":"review","state":{"lineage":"lineage","serial":1,"backendVersion":"v1"}},"planSelection":{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"operation-1","targetId":"target","action":"change","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"now","authorizesApply":false},"lifecyclePlanReview":{"schemaVersion":"norn.fleet-lifecycle-plan-review/v1","reviewSha256":"review","action":"change","planRunId":123,"outcome":"changes","resources":[{"address":"node.main","type":"digitalocean_droplet","change":"update","beforeId":"1","afterId":"1","topologyDetails":[{"field":"size","beforeJson":"\"small\"","afterJson":"\"large\""}]}],"outputs":[],"databaseAddresses":[]}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, `size: "small" -> "large"`) || !strings.Contains(out, "review the protected plan for the complete provider diff") {
		t.Fatalf("topology review: %s %v", out, err)
	}
}

func TestFleetLifecycleManualPlanGuidanceRequiresExactTarget(t *testing.T) {
	id, targetID := "01234567-89ab-4cde-8123-456789abcdef", "tgt_"+strings.Repeat("b", 64)
	for _, test := range []struct {
		name, provider, account, backend, responseID string
		unavailable, wantLink                        bool
	}{
		{"staging", "digitalocean", "17f40050233d1cd4962b44050e82a0dd01f8dff7", "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate", targetID, false, true},
		{"account", "digitalocean", "other", "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate", targetID, false, false},
		{"backend", "digitalocean", "17f40050233d1cd4962b44050e82a0dd01f8dff7", "s3://other/state", targetID, false, false},
		{"provider", "other", "17f40050233d1cd4962b44050e82a0dd01f8dff7", "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate", targetID, false, false},
		{"identity", "digitalocean", "17f40050233d1cd4962b44050e82a0dd01f8dff7", "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate", "tgt_" + strings.Repeat("c", 64), false, false},
		{"unavailable", "", "", "", "", true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/fleet/lifecycle/operations/" + id:
					fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":%q,"targetId":%q,"action":"refresh","phase":"requested","revision":1,"sourceCommit":%q}`, id, targetID, strings.Repeat("a", 40))
				case "/api/v1/fleet/targets/" + targetID:
					if test.unavailable {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					json.NewEncoder(w).Encode(map[string]string{"targetId": test.responseID, "provider": test.provider, "providerAccount": test.account, "stateBackend": test.backend})
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()
			previous := client
			client = api.New(srv.URL)
			defer func() { client = previous }()
			out, _, err := frRun(t, fleetLifecycleCmd, id)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "github.com/antiartificial/norn-fleet/actions/workflows/plan.yml") != test.wantLink {
				t.Fatalf("unexpected guidance: %s", out)
			}
			if !test.wantLink && !strings.Contains(out, "Plan creation guidance is unavailable") {
				t.Fatalf("missing unavailable state: %s", out)
			}
		})
	}
}

func TestFleetLifecycleReviewGuidanceRequiresWorkStagingBinding(t *testing.T) {
	var challenge api.FleetLifecycleApprovalChallenge
	challenge.BindingSHA256 = strings.Repeat("b", 64)
	challenge.Binding.Target.Provider = "digitalocean"
	challenge.Binding.Target.ProviderAccount = "17f40050233d1cd4962b44050e82a0dd01f8dff7"
	challenge.Binding.Target.StateBackend = "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"
	challenge.Binding.SourceCommit = strings.Repeat("a", 40)
	if !isWorkStagingLifecycleReview(&challenge) {
		t.Fatal("exact staging binding rejected")
	}
	var guidance bytes.Buffer
	printLifecycleReviewGuidance(&guidance, &challenge)
	for _, required := range []string{
		"repository antiartificial/norn-fleet (ID 1344250967)",
		"norn-work-staging-fleet[bot] (ID 343804920)",
		"binding_sha256=" + challenge.BindingSHA256 + ", decision=request, request_run_id=0",
		"run name lifecycle-review-request-0-" + challenge.BindingSHA256,
		"antiartificial (ID 3674118)",
		"decision=approve or deny",
		"Submit only the human decision run ID",
		"never submit the bot request run",
		"not an environment approval and does not execute anything",
	} {
		if !strings.Contains(guidance.String(), required) {
			t.Fatalf("missing %q in guidance: %s", required, guidance.String())
		}
	}
	for _, mutate := range []func(*api.FleetLifecycleApprovalChallenge){
		func(c *api.FleetLifecycleApprovalChallenge) { c.Binding.Target.Provider = "other" },
		func(c *api.FleetLifecycleApprovalChallenge) { c.Binding.Target.ProviderAccount = "other" },
		func(c *api.FleetLifecycleApprovalChallenge) { c.Binding.Target.StateBackend = "s3://other/state" },
		func(c *api.FleetLifecycleApprovalChallenge) { c.Binding.SourceCommit = "invalid" },
	} {
		other := challenge
		mutate(&other)
		if isWorkStagingLifecycleReview(&other) {
			t.Fatal("foreign review binding accepted")
		}
	}
}

func TestExternalRemovalReviewGuidanceRequiresWorkStagingBinding(t *testing.T) {
	const account = "17f40050233d1cd4962b44050e82a0dd01f8dff7"
	const backend = "norn-work-fleet-state/staging/nyc3/terraform.tfstate"
	for _, test := range []struct {
		name, boundAccount, boundBackend, boundSource string
		want                                          bool
	}{
		{"exact", account, backend, strings.Repeat("a", 40), true},
		{"other-account", "other", backend, strings.Repeat("a", 40), false},
		{"other-backend", account, "other", strings.Repeat("a", 40), false},
		{"other-source", account, backend, strings.Repeat("b", 40), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"op-1","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"sourceCommit":%q,"plan":{"digest":"plan","account":%q,"resourceReviewSha256":"review","state":{"lineage":"lineage","serial":1,"backendVersion":"v1"}},"planReview":{"schemaVersion":"norn.external-removal-plan-review/v1","reviewSha256":"review","resources":[{"address":"droplet.a","type":"digitalocean_droplet","id":"1","change":"state_forget_external_absence"}],"outputs":[],"databaseAddresses":[]},"approvalRequest":{"schemaVersion":"norn.external-removal-approval-request/v1","operationId":"op-1","binding":{"operationId":"op-1","targetId":"target","accountId":%q,"backend":%q,"stateBackendURI":%q,"sourceCommit":%q,"planBinarySHA256":"plan","hostId":"host","invocationId":"run","spacesWriterKeySHA256":%q,"sourceManifestSHA256":%q},"approvalBindingSHA256":%q,"recordedAt":"now","authorizesApply":false,"requiresFreshVerification":true}}`, strings.Repeat("a", 40), account, test.boundAccount, test.boundBackend, "s3://"+backend, test.boundSource, strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64))
			}))
			defer srv.Close()
			previous := client
			client = api.New(srv.URL)
			defer func() { client = previous }()
			out, _, err := frRun(t, fleetLifecycleCmd, "op-1")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "work-staging-external-removal-review.yml") != test.want {
				t.Fatalf("unexpected guidance: %s", out)
			}
			if test.want {
				for _, required := range []string{"binding_sha256=" + strings.Repeat("d", 64) + ", decision=request, request_run_id=0", "external-removal-review-request-0-" + strings.Repeat("d", 64), "antiartificial (ID 3674118)", "Submit only the human decision run ID", "never submit the bot request run"} {
					if !strings.Contains(out, required) {
						t.Fatalf("missing %q in guidance: %s", required, out)
					}
				}
			}
			if !test.want && !strings.Contains(out, "reconciliation review guidance is unavailable") {
				t.Fatalf("missing unavailable state: %s", out)
			}
		})
	}
}

func TestFleetLifecycleShowsBoundedStageDiagnostic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"requested","revision":1,"stageRequests":[{"request":{"operationId":"operation-1","targetId":"target","stage":"plan","requestedAt":"2026-12-23T12:00:00Z","authorizesApply":false},"claim":{"operationId":"operation-1","stage":"plan","claimedAt":"2026-12-23T12:00:01Z","authorizesApply":false},"observation":{"operationId":"operation-1","stage":"plan","code":"broker_auth_rejected","recordedAt":"2026-12-23T12:00:02Z","authorizesApply":false},"status":"dispatch_unconfirmed","authorizesApply":false}]}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "local broker returned an authentication rejection") || !strings.Contains(out, "before retrying") {
		t.Fatalf("diagnostic: %s %v", out, err)
	}
}

func TestFleetLifecycleShowsHistoricalAdmissionWait(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"requested","revision":1,"stageRequests":[{"request":{"operationId":"operation-1","targetId":"target","stage":"admit","requestedAt":"now","authorizesApply":false},"waitObservation":{"schemaVersion":"norn.external-removal-stage-wait/v1","operationId":"operation-1","stage":"admit","code":"implementation_unavailable","reportedBy":"verifier","recordedAt":"then","authorizesApply":false},"status":"queued","authorizesApply":false}]}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleCmd, "operation-1")
	if err != nil || !strings.Contains(out, "reported the containment implementation unavailable") || !strings.Contains(out, "historical; current readiness is unconfirmed") {
		t.Fatalf("admission wait: %s %v", out, err)
	}
}

func TestFleetLifecycleStageQueuesWithoutAnApplyGrant(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/operation-1/external-removal-stages/plan" || r.ContentLength != 0 {
			t.Errorf("unexpected stage request: %s %s %d", r.Method, r.URL.Path, r.ContentLength)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"request":{"operationId":"operation-1","targetId":"target","stage":"plan","requestedAt":"2026-12-23T12:00:00Z","authorizesApply":false},"status":"queued","authorizesApply":false}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleStageCmd, "operation-1", "plan")
	if err != nil || !strings.Contains(out, "queued") || !strings.Contains(out, "does not approve or apply") {
		t.Fatalf("stage: %s %v", out, err)
	}
}

func TestFleetLifecycleRequestReportsInertIntentAndStableRetryKey(t *testing.T) {
	var seenKey, method, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		seenKey = r.Header.Get("Idempotency-Key")
		data, _ := io.ReadAll(r.Body)
		body = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target-1","action":"refresh","sourceCommit":"` + strings.Repeat("a", 40) + `","phase":"requested","revision":1,"progress":{"schemaVersion":"norn.fleet-lifecycle-progress/v1","code":"intent_recorded","message":"The request is recorded. A plan has not yet been verified.","authorizesApply":false,"releasesFence":false}}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, errout, err := frRun(t, fleetLifecycleRequestCmd, "target-1", "--action", "refresh", "--source-commit", strings.Repeat("a", 40), "--idempotency-key", "same-key")
	if err != nil {
		t.Fatal(err)
	}
	if method != "POST" || seenKey != "same-key" || !strings.Contains(body, `"targetId":"target-1"`) || !strings.Contains(errout, "same-key") || !strings.Contains(out, "no plan or provider effect is implied") || !strings.Contains(out, "At this authority read: The request is recorded. A plan has not yet been verified.") {
		t.Fatalf("request %s %s %s %s %s", method, seenKey, body, errout, out)
	}
}

func TestFleetLifecycleRetryFileBindsActorAcrossLostResponse(t *testing.T) {
	actor := strings.Repeat("a", 64)
	current := actor
	target := "tgt_" + strings.Repeat("b", 64)
	commit := strings.Repeat("c", 40)
	path := filepath.Join(t.TempDir(), "request.json")
	gets, posts := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/fleet/lifecycle/request-actor" {
			gets++
			fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-request-actor/v1","actorSha256":%q,"authorizesApply":false}`, current)
			return
		}
		posts++
		if _, err := os.Stat(path); err != nil {
			t.Errorf("request sent before custody: %v", err)
		}
		if r.Header.Get("X-Norn-Lifecycle-Request-Actor") != actor || r.Header.Get("Idempotency-Key") != "same-key" {
			t.Error("retry binding changed")
		}
		if posts == 1 {
			http.Error(w, "response lost", http.StatusServiceUnavailable)
			return
		}
		if current != actor {
			http.Error(w, "actor changed", http.StatusConflict)
			return
		}
		fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":%q,"action":"refresh","sourceCommit":%q,"phase":"requested","revision":1,"requestActorSha256":%q}`, target, commit, actor)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	args := []string{target, "--action", "refresh", "--source-commit", commit, "--idempotency-key", "same-key", "--retry-file", path}
	if _, _, err := frRun(t, fleetLifecycleRequestCmd, args...); err == nil {
		t.Fatal("lost response was confirmed")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private retry file: %v", err)
	}
	current = strings.Repeat("d", 64)
	if _, _, err := frRun(t, fleetLifecycleRequestCmd, args...); err == nil {
		t.Fatal("different actor was accepted")
	}
	current = actor
	if _, _, err := frRun(t, fleetLifecycleRequestCmd, args...); err != nil {
		t.Fatal(err)
	}
	if gets != 1 || posts != 3 {
		t.Fatalf("unexpected reads or submissions: %d %d", gets, posts)
	}
	changed := []string{target, "--action", "teardown", "--source-commit", commit, "--idempotency-key", "same-key", "--retry-file", path}
	if _, _, err := frRun(t, fleetLifecycleRequestCmd, changed...); err == nil || posts != 3 {
		t.Fatalf("changed request sent: %v posts=%d", err, posts)
	}
}

func TestFleetLifecycleRetryFileRejectsMissingEchoAndUnsafeFile(t *testing.T) {
	actor := strings.Repeat("a", 64)
	target := "tgt_" + strings.Repeat("b", 64)
	commit := strings.Repeat("c", 40)
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/fleet/lifecycle/request-actor" {
			fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-request-actor/v1","actorSha256":%q,"authorizesApply":false}`, actor)
			return
		}
		posts++
		fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":%q,"action":"refresh","sourceCommit":%q,"phase":"requested","revision":1}`, target, commit)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	path := filepath.Join(t.TempDir(), "request.json")
	args := []string{target, "--action", "refresh", "--source-commit", commit, "--retry-file", path}
	if _, _, err := frRun(t, fleetLifecycleRequestCmd, args...); err == nil || posts != 1 {
		t.Fatalf("missing echo was accepted: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := frRun(t, fleetLifecycleRequestCmd, args...); err == nil || posts != 1 {
		t.Fatalf("unsafe retry file sent a request: %v", err)
	}
}

func TestLifecycleRetryCustodyRejectsAmbiguousOrLinkedFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "request.json")
	value := lifecycleRequestCustody{SchemaVersion: "norn.cli-lifecycle-request/v1", Authority: "https://authority.example", TargetID: "tgt_" + strings.Repeat("a", 64), Action: "refresh", SourceCommit: strings.Repeat("b", 40), IdempotencyKey: "request-key", ActorSHA256: strings.Repeat("c", 64)}
	if err := createLifecycleRequestCustody(path, value); err != nil {
		t.Fatal(err)
	}
	if got, err := readLifecycleRequestCustody(path); err != nil || got != value {
		t.Fatalf("custody readback: %+v %v", got, err)
	}
	link := filepath.Join(root, "linked")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readLifecycleRequestCustody(link); err == nil {
		t.Fatal("symlink accepted")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte(`{"schemaVersion":"other",`), raw[1:]...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLifecycleRequestCustody(path); err == nil {
		t.Fatal("duplicate field accepted")
	}
	value.Authority = "https://user:secret@authority.example"
	if value.valid() {
		t.Fatal("credential-bearing authority accepted")
	}
}

func TestFleetLifecycleInspectionRequestKeepsAttemptAndPrior(t *testing.T) {
	const attempt = "01234567-89ab-4cde-8123-456789abcdef"
	const prior = "12345678-89ab-4cde-8123-456789abcdef"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/operation-1/external-removal-inspection" || r.Header.Get("Idempotency-Key") != attempt {
			t.Errorf("wrong inspection request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]string
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["replacesAttemptId"] != prior {
			t.Errorf("wrong prior: %+v", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"request":{"schemaVersion":"norn.external-removal-inspection-request/v1","operationId":"operation-1","targetId":"target","attemptId":%q,"replacesAttemptId":%q,"writerGeneration":5,"requestedBy":"operator","requestedAt":"now","authorizesRelease":false},"status":"queued","authorizesRelease":false}`, attempt, prior)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleInspectCmd, "operation-1", attempt, prior)
	if err != nil || !strings.Contains(out, "queued") || !strings.Contains(out, "does not authorize release") {
		t.Fatalf("inspection: %s %v", out, err)
	}
}

func TestFleetRequestExecutionUsesReviewedOperationAndDoesNotRepost(t *testing.T) {
	const id = "operation-1"
	const attempt = "11111111-1111-4111-8111-111111111111"
	plan := map[string]any{"digest": "plan", "account": "account", "sourceCommit": "source", "databaseScopeSha256": "scope", "resourceReviewSha256": "review", "state": map[string]any{"lineage": "lineage", "serial": 1, "backendVersion": "v1", "snapshotSha256": "state"}}
	plan["sourceManifestSha256"] = strings.Repeat("c", 64)
	binding := map[string]any{"schemaVersion": "norn.fleet-lifecycle-approval-binding/v1", "operationId": id, "targetId": "target", "target": map[string]any{"provider": "digitalocean", "providerAccount": "account", "stateBackend": "s3://bucket/state"}, "action": "refresh", "sourceCommit": "source", "planRunId": 123, "verificationAttemptId": attempt, "plan": plan}
	raw, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	challenge := hex.EncodeToString(sum[:])
	req := map[string]any{"schemaVersion": "norn.fleet-lifecycle-plan-verification-request/v1", "operationId": id, "targetId": "target", "planRunId": 123, "requestedBy": "operator", "requestedAt": "now", "authorizesApply": false}
	op := map[string]any{"schemaVersion": "norn.fleet-lifecycle-operation/v1", "id": id, "targetId": "target", "action": "refresh", "phase": "planned", "revision": 2, "sourceCommit": "source", "plan": plan,
		"planSelection":           map[string]any{"schemaVersion": "norn.fleet-lifecycle-plan-selection/v1", "operationId": id, "targetId": "target", "action": "refresh", "sourceCommit": "source", "planRunId": 123, "requestedBy": "operator", "requestedAt": "now", "authorizesApply": false},
		"planVerification":        map[string]any{"request": req, "claim": map[string]any{"schemaVersion": "norn.fleet-lifecycle-plan-verification-claim/v1", "operationId": id, "planRunId": 123, "attemptId": attempt, "generation": 1, "claimedBy": "verifier", "claimedAt": "now", "authorizesApply": false}, "status": "review_recorded", "authorizesApply": false},
		"lifecyclePlanReview":     map[string]any{"schemaVersion": "norn.fleet-lifecycle-plan-review/v1", "reviewSha256": "review", "action": "refresh", "planRunId": 123, "verificationAttemptId": attempt, "outcome": "no_changes", "resources": []any{}, "outputs": []any{}, "databaseAddresses": []any{}},
		"approvalChallenge":       map[string]any{"schemaVersion": "norn.fleet-lifecycle-approval-challenge/v1", "binding": binding, "bindingJson": string(raw), "bindingSha256": challenge, "requestedBy": "operator", "requestedAt": "now", "requiresFreshStateVerification": true, "approved": false, "authorizesApply": false},
		"approvalReviewSelection": map[string]any{"schemaVersion": "norn.fleet-lifecycle-approval-review-selection/v1", "operationId": id, "targetId": "target", "challengeSha256": challenge, "reviewRunId": 200, "requestedBy": "operator", "requestedAt": "now", "authorizesApply": false},
		"approvalReview":          map[string]any{"challengeSha256": challenge, "reviewRunId": 200, "githubRunUrl": "https://github.com/antiartificial/norn-fleet/actions/runs/200", "observedAt": "now", "recordedAt": "now", "requiresFreshStateVerification": true, "authorizesApply": false}}
	execution := map[string]any{"request": map[string]any{"schemaVersion": "norn.fleet-lifecycle-execution-request/v1", "operationId": id, "targetId": "target", "action": "refresh", "planDigest": "plan", "challengeSha256": challenge, "reviewRunId": 200, "requestedBy": "operator", "requestedAt": "now", "authorizesApply": false}, "status": "queued", "reviewCurrent": true, "authorizesApply": false}
	withdrawal := map[string]any{"schemaVersion": "norn.fleet-lifecycle-execution-withdrawal/v1", "operationId": id, "targetId": "target", "challengeSha256": challenge, "reviewRunId": 200, "withdrawnBy": "operator", "withdrawnAt": "now", "authorizesApply": false}
	withdrawn := map[string]any{"request": execution["request"], "withdrawal": withdrawal, "status": "withdrawn", "reviewCurrent": true, "authorizesApply": false}
	posts := 0
	retirementPosts := 0
	withdrawalPosts := 0
	withdrawResponse := withdrawn
	var retirementResponse map[string]any
	retirementLost := false
	already := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			if already {
				op["executionRequest"] = execution
			}
			_ = json.NewEncoder(w).Encode(op)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/execution-request/retire-claim") {
			retirementPosts++
			var body map[string]string
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["attemptId"] != attempt {
				t.Errorf("wrong retirement body: %+v", body)
			}
			if retirementLost {
				execution = retirementResponse
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(retirementResponse)
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/execution-request/withdraw") {
			withdrawalPosts++
			_ = json.NewEncoder(w).Encode(withdrawResponse)
			return
		}
		posts++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/"+id+"/execution-request" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewEncoder(w).Encode(execution)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	op["phase"] = "failed"
	_, _, err = frRun(t, fleetLifecycleExecutionRequestCmd, id)
	if err == nil || !strings.Contains(err.Error(), "this lifecycle request was not sent") || strings.Contains(err.Error(), "request unconfirmed") || posts != 0 {
		t.Fatalf("local refusal: posts=%d err=%v", posts, err)
	}
	op["phase"] = "planned"
	out, _, err := frRun(t, fleetLifecycleExecutionRequestCmd, id)
	if err != nil || posts != 1 || !strings.Contains(out, "Execution request queued") {
		t.Fatalf("out=%s posts=%d err=%v", out, posts, err)
	}
	already = true
	_, _, err = frRun(t, fleetLifecycleExecutionRequestCmd, id)
	if err == nil || posts != 1 || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("repost posts=%d err=%v", posts, err)
	}
	op["executionPreflight"] = map[string]any{"schemaVersion": "norn.fleet-lifecycle-execution-preflight/v1", "operationId": id, "targetId": "target", "challengeSha256": challenge, "reviewRunId": 200, "code": "state_unconfirmed", "reportedBy": "controller", "recordedAt": "now", "authorizesApply": false}
	out, _, err = frRun(t, fleetLifecycleCmd, id)
	if err != nil || !strings.Contains(out, "Last controller check at now: the reviewed state could not be verified") || !strings.Contains(out, "historical observation") || !strings.Contains(out, "controller activity is unconfirmed") {
		t.Fatalf("preflight display out=%s err=%v", out, err)
	}
	for code, message := range map[string]string{
		"executor_unavailable":        "executor readiness could not be confirmed; check the executor listener",
		"executor_not_ready":          "the executor reported it was not ready; check its runtime and containment readiness",
		"broker_unavailable":          "the admission listener could not be reached",
		"containment_unavailable":     "the verifier reported that continuous writer and credential-issuer containment is unavailable",
		"containment_unconfirmed":     "the controller could not confirm whether the containment implementation is available",
		"load_balancer_vpc_unknown":   "load balancer VPC association was unknown or missing",
		"load_balancer_vpc_protected": "load balancer association with a protected VPC",
	} {
		preflight := op["executionPreflight"].(map[string]any)
		preflight["code"] = code
		delete(preflight, "detail")
		if strings.HasPrefix(code, "containment_") {
			preflight["code"] = "isolation_unconfirmed"
			preflight["detail"] = code
		} else if strings.HasPrefix(code, "load_balancer_vpc_") {
			preflight["code"] = "protected_scope_unconfirmed"
			preflight["detail"] = code
		}
		out, _, err = frRun(t, fleetLifecycleCmd, id)
		if err != nil || !strings.Contains(out, message) {
			t.Fatalf("readiness display for %s: out=%s err=%v", code, out, err)
		}
	}
	delete(op["executionPreflight"].(map[string]any), "detail")
	op["executionPreflight"].(map[string]any)["code"] = "state_unconfirmed"
	op["executionPreflight"].(map[string]any)["detail"] = "containment_unavailable"
	if _, _, err = frRun(t, fleetLifecycleCmd, id); err == nil {
		t.Fatal("accepted containment detail on unrelated diagnostic")
	}
	op["executionPreflight"].(map[string]any)["code"] = "isolation_unconfirmed"
	op["executionPreflight"].(map[string]any)["detail"] = "load_balancer_vpc_protected"
	if _, _, err = frRun(t, fleetLifecycleCmd, id); err == nil {
		t.Fatal("accepted protection detail on unrelated diagnostic")
	}
	delete(op["executionPreflight"].(map[string]any), "detail")
	op["executionPreflight"].(map[string]any)["code"] = "isolation_unconfirmed"
	out, _, err = frRun(t, fleetLifecycleCmd, id)
	if err != nil || !strings.Contains(out, "executor identity and writer isolation could not be confirmed") {
		t.Fatalf("isolation display out=%s err=%v", out, err)
	}
	op["executionPreflight"].(map[string]any)["code"] = "protected_scope_unconfirmed"
	out, _, err = frRun(t, fleetLifecycleCmd, id)
	if err != nil || !strings.Contains(out, "protected management resources could not be verified against the plan") ||
		!strings.Contains(out, "inspect management-scope evidence and the plan's VPC and tag associations; the cause was not reported") {
		t.Fatalf("protected scope display out=%s err=%v", out, err)
	}
	op["executionPreflight"].(map[string]any)["code"] = "raw-secret"
	if _, _, err = frRun(t, fleetLifecycleCmd, id); err == nil {
		t.Fatal("accepted unbounded diagnostic")
	}
	delete(op, "executionPreflight")
	op["progress"] = map[string]any{"schemaVersion": "norn.fleet-lifecycle-progress/v1", "code": "execution_queued", "message": "The execution request is queued. Current controller readiness is unconfirmed.", "authorizesApply": false, "releasesFence": false}
	out, _, err = frRun(t, fleetLifecycleCmd, id)
	if err != nil || !strings.Contains(out, "At this authority read: The execution request is queued") {
		t.Fatalf("authority progress: %s %v", out, err)
	}
	op["progress"].(map[string]any)["authorizesApply"] = true
	if _, _, err = frRun(t, fleetLifecycleCmd, id); err == nil {
		t.Fatal("accepted authorizing progress summary")
	}
	op["progress"].(map[string]any)["authorizesApply"] = false
	op["progress"].(map[string]any)["releasesFence"] = true
	if _, _, err = frRun(t, fleetLifecycleCmd, id); err == nil {
		t.Fatal("accepted fence-releasing progress summary")
	}
	delete(op, "progress")
	out, _, err = frRun(t, fleetLifecycleExecutionWithdrawCmd, id)
	if err != nil || !strings.Contains(out, "withdrawn before claim") {
		t.Fatalf("withdrawal: %s %v", out, err)
	}
	withdrawal["targetId"] = "different"
	if _, _, err = frRun(t, fleetLifecycleExecutionWithdrawCmd, id); err == nil {
		t.Fatal("accepted mismatched withdrawal")
	}
	withdrawal["targetId"] = "target"
	claim := map[string]any{"schemaVersion": "norn.fleet-lifecycle-execution-claim/v1", "operationId": id, "attemptId": attempt, "claimedBy": "controller", "claimedAt": "now", "authorizesApply": false}
	execution = map[string]any{"request": execution["request"], "claim": claim, "status": "dispatch_unconfirmed", "reviewCurrent": true, "authorizesApply": false}
	beforeWithdrawal := withdrawalPosts
	if _, _, err = frRun(t, fleetLifecycleExecutionWithdrawCmd, id); err == nil || !strings.Contains(err.Error(), "this lifecycle request was not sent") || strings.Contains(err.Error(), "withdrawal unconfirmed") || withdrawalPosts != beforeWithdrawal {
		t.Fatalf("claimed withdrawal local refusal: posts=%d err=%v", withdrawalPosts, err)
	}
	retirementWithdrawal := map[string]any{"schemaVersion": "norn.fleet-lifecycle-execution-withdrawal/v1", "operationId": id, "targetId": "target", "challengeSha256": challenge, "reviewRunId": 200, "withdrawnBy": "operator", "withdrawnAt": "now", "retiredClaimSha256": strings.Repeat("d", 64), "authorizesApply": false}
	retirementResponse = map[string]any{"request": execution["request"], "retiredClaim": claim, "withdrawal": retirementWithdrawal, "status": "withdrawn", "reviewCurrent": true, "authorizesApply": false}
	if _, _, err = frRun(t, fleetLifecycleRetireClaimCmd, id, "22222222-2222-4222-8222-222222222222"); err == nil || retirementPosts != 0 {
		t.Fatalf("wrong claim sent: %d %v", retirementPosts, err)
	}
	retirementLost = true
	if _, _, err = frRun(t, fleetLifecycleRetireClaimCmd, id, attempt); err == nil || !strings.Contains(err.Error(), "retirement unconfirmed") || retirementPosts != 1 {
		t.Fatalf("lost response: %d %v", retirementPosts, err)
	}
	out, _, err = frRun(t, fleetLifecycleRetireClaimCmd, id, attempt)
	if err != nil || retirementPosts != 1 || !strings.Contains(out, "already retired") {
		t.Fatalf("readback: %s %d %v", out, retirementPosts, err)
	}
	before := withdrawalPosts
	out, _, err = frRun(t, fleetLifecycleExecutionWithdrawCmd, id)
	if err != nil || withdrawalPosts != before || !strings.Contains(out, "was retired before reservation") || strings.Contains(out, "before claim") {
		t.Fatalf("retired withdrawal readback: %s %d %v", out, withdrawalPosts, err)
	}
	execution = map[string]any{"request": retirementResponse["request"], "status": "queued", "reviewCurrent": true, "authorizesApply": false}
	withdrawResponse = retirementResponse
	out, _, err = frRun(t, fleetLifecycleExecutionWithdrawCmd, id)
	if err != nil || withdrawalPosts != before+1 || !strings.Contains(out, "was retired before reservation") || strings.Contains(out, "before claim") {
		t.Fatalf("claim retirement won withdrawal race: %s %d %v", out, withdrawalPosts, err)
	}
}

func TestFleetInterruptionInspectionUsesDurableAttempt(t *testing.T) {
	const id = "operation-1"
	const attempt = "01234567-89ab-4cde-8123-456789abcdef"
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/"+id+"/external-removal-interruption-inspection" || r.Header.Get("Idempotency-Key") != attempt {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"request":{"schemaVersion":"norn.external-removal-interruption-inspection-request/v1","operationId":"operation-1","targetId":"target","attemptId":"` + attempt + `","replacesAttemptId":"","writerGeneration":5,"requestedBy":"operator","requestedAt":"now","authorizesRelease":false},"status":"queued","authorizesRelease":false}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleInterruptionInspectCmd, id, attempt)
	if err != nil || posts != 1 || !strings.Contains(out, "Interruption inspection") || !strings.Contains(out, "does not authorize retry or release") {
		t.Fatalf("out=%s posts=%d err=%v", out, posts, err)
	}
}

func TestFleetReviewedLifecycleInterruptionInspectionUsesDurableAttempt(t *testing.T) {
	const id = "operation-1"
	const attempt = "01234567-89ab-4cde-8123-456789abcdef"
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/"+id+"/interruption-inspection" || r.Header.Get("Idempotency-Key") != attempt {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"request":{"schemaVersion":"norn.reviewed-lifecycle-interruption-inspection-request/v1","operationId":"operation-1","targetId":"target","attemptId":"` + attempt + `","replacesAttemptId":"","writerGeneration":5,"requestedBy":"operator","requestedAt":"now","authorizesRelease":false},"status":"queued","authorizesRelease":false}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetReviewedLifecycleInterruptionInspectCmd, id, attempt)
	if err != nil || posts != 1 || !strings.Contains(out, "interruption inspection") || !strings.Contains(out, "does not authorize retry or release") {
		t.Fatalf("out=%s posts=%d err=%v", out, posts, err)
	}
}

func TestFleetLifecycleRequestsExternalRemovalExecution(t *testing.T) {
	const id = "01234567-89ab-4cde-8123-456789abcdef"
	const holder = "12345678-89ab-4cde-8123-456789abcdef"
	hash := strings.Repeat("a", 64)
	operation := `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"` + id + `","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"plan":{"digest":"plan","resourceReviewSha256":"review"},"planReview":{"schemaVersion":"norn.external-removal-plan-review/v1","reviewSha256":"review","resources":[{"address":"droplet.a","type":"digitalocean_droplet","id":"1","change":"state_forget_external_absence"}],"outputs":[],"databaseAddresses":[]},"approvalRequest":{"schemaVersion":"norn.external-removal-approval-request/v1","operationId":"` + id + `","binding":{"operationId":"` + id + `","targetId":"target","planBinarySHA256":"plan","hostId":"host","invocationId":"run","sourceManifestSHA256":"` + hash + `"},"approvalBindingSHA256":"` + hash + `","recordedAt":"now","authorizesApply":false,"requiresFreshVerification":true},"admissionObservation":{"recordedAt":"now","journalAdmittedAt":"now","journalExpiresAt":"later","observedAt":"now","writerGeneration":5,"backendFenceHeldAtObservation":true,"expired":false,"authorizesApply":false},"reservationObservation":{"status":"held","observedAt":"now","fenceGeneration":3,"authorityEpoch":2,"authorizesApply":false}}`
	request := `{"schemaVersion":"norn.external-removal-execution-request/v1","operationId":"` + id + `","targetId":"target","planDigest":"plan","bindingSha256":"` + hash + `","writerGeneration":5,"writerHolder":"` + holder + `","requestedBy":"operator","requestedAt":"now","authorizesApply":false}`
	withdrawal := `{"schemaVersion":"norn.external-removal-execution-withdrawal/v1","operationId":"` + id + `","targetId":"target","planDigest":"plan","bindingSha256":"` + hash + `","writerGeneration":5,"writerHolder":"` + holder + `","withdrawnBy":"operator","withdrawnAt":"now","authorizesApply":false,"releasesFence":false}`
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet:
			_, _ = w.Write([]byte(operation))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/external-removal-execution-request"):
			calls++
			_, _ = w.Write([]byte(request))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/external-removal-execution-request/withdraw"):
			_, _ = w.Write([]byte(withdrawal))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	original := operation
	operation = strings.Replace(operation, `"phase":"planned"`, `"phase":"failed"`, 1)
	_, _, err := frRun(t, fleetLifecycleExecutionRequestCmd, id)
	if err == nil || !strings.Contains(err.Error(), "this lifecycle request was not sent") || strings.Contains(err.Error(), "request unconfirmed") || calls != 0 {
		t.Fatalf("local refusal: calls=%d err=%v", calls, err)
	}
	operation = original
	out, _, err := frRun(t, fleetLifecycleExecutionRequestCmd, id)
	if err != nil || calls != 1 || !strings.Contains(out, "separately configured verifier") {
		t.Fatalf("output=%s calls=%d err=%v", out, calls, err)
	}
	preflight := `{"schemaVersion":"norn.external-removal-execution-preflight/v1","operationId":"` + id + `","targetId":"target","bindingSha256":"` + hash + `","writerGeneration":5,"code":"containment_unavailable","reportedBy":"verifier","recordedAt":"now","authorizesApply":false}`
	operation = strings.TrimSuffix(operation, "}") + `,"externalRemovalExecutionRequest":` + request + `,"externalRemovalExecutionPreflight":` + preflight + `}`
	out, _, err = frRun(t, fleetLifecycleCmd, id)
	if err != nil || !strings.Contains(out, "containment implementation was unavailable") || !strings.Contains(out, "historical observation") {
		t.Fatalf("preflight view: %s %v", out, err)
	}
	out, _, err = frRun(t, fleetLifecycleExecutionWithdrawCmd, id)
	if err != nil || !strings.Contains(out, "does not release fences") {
		t.Fatalf("withdrawal: %s %v", out, err)
	}
	withdrawal = strings.Replace(withdrawal, `"writerGeneration":5`, `"writerGeneration":6`, 1)
	if _, _, err = frRun(t, fleetLifecycleExecutionWithdrawCmd, id); err == nil {
		t.Fatal("accepted different withdrawal generation")
	}
	dispatch := `{"schemaVersion":"norn.external-removal-execution-dispatch/v1","operationId":"` + id + `","targetId":"target","planDigest":"plan","bindingSha256":"` + hash + `","writerGeneration":5,"writerHolder":"` + holder + `","dispatchId":"` + id + `","recordedBy":"verifier","recordedAt":"now","deliveryConfirmed":false,"authorizesApply":false}`
	operation = strings.TrimSuffix(operation, "}") + `,"externalRemovalExecutionDispatch":` + dispatch + `}`
	out, _, err = frRun(t, fleetLifecycleCmd, id)
	if err != nil || !strings.Contains(out, "delivery and effect are unconfirmed") || !strings.Contains(out, "Do not resend") {
		t.Fatalf("dispatch view: %s %v", out, err)
	}
}

func TestFleetLifecycleAdmissionExplainsHistoricalMissingManifest(t *testing.T) {
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts++
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2}`))
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	_, _, err := frRun(t, fleetLifecycleStageCmd, "operation-1", "admit")
	if err == nil || !strings.Contains(err.Error(), "inspect any held fences") || posts != 0 {
		t.Fatalf("err=%v posts=%d", err, posts)
	}
}

func TestFleetTargetRegistrationRetryFileBindsToken(t *testing.T) {
	actor := strings.Repeat("a", 64)
	current := actor
	id := "tgt_" + strings.Repeat("b", 64)
	path := filepath.Join(t.TempDir(), "registration.json")
	gets, posts, reads := 0, 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/fleet/target-registration-actor":
			gets++
			fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-target-registration-actor/v1","actorSha256":%q,"authorizesApply":false}`, current)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/targets":
			posts++
			if _, err := os.Stat(path); err != nil {
				t.Errorf("sent before custody: %v", err)
			}
			if r.Header.Get("X-Norn-Target-Registration-Actor") != actor || r.Header.Get("Idempotency-Key") != "same-key" {
				t.Error("binding changed")
			}
			if posts == 1 {
				http.Error(w, "response lost", http.StatusServiceUnavailable)
				return
			}
			if current != actor {
				http.Error(w, "actor changed", http.StatusConflict)
				return
			}
			fmt.Fprintf(w, `{"id":"registration","kind":"fleet.target.register","status":"succeeded","ref":%q,"targetActorSha256":%q}`, id, actor)
		case r.URL.Path == "/api/v1/fleet/targets/"+id:
			reads++
			fmt.Fprintf(w, `{"targetId":%q,"provider":"digitalocean","providerAccount":"account","stateBackend":"s3://bucket/state","aliases":["environment:test"]}`, id)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	args := []string{"--account", "account", "--state-backend", "s3://bucket/state", "--alias", "environment:test", "--idempotency-key", "same-key", "--retry-file", path}
	if _, _, err := frRun(t, fleetLifecycleRegisterTargetCmd, args...); err == nil {
		t.Fatal("lost response confirmed")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("private custody: %v", err)
	}
	current = strings.Repeat("c", 64)
	if _, _, err := frRun(t, fleetLifecycleRegisterTargetCmd, args...); err == nil {
		t.Fatal("different token accepted")
	}
	current = actor
	if _, _, err := frRun(t, fleetLifecycleRegisterTargetCmd, args...); err != nil {
		t.Fatal(err)
	}
	if gets != 1 || posts != 3 || reads != 1 {
		t.Fatalf("requests: %d %d %d", gets, posts, reads)
	}
	changed := []string{"--account", "other", "--state-backend", "s3://bucket/state", "--alias", "environment:test", "--retry-file", path}
	if _, _, err := frRun(t, fleetLifecycleRegisterTargetCmd, changed...); err == nil || posts != 3 {
		t.Fatalf("changed request sent: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := frRun(t, fleetLifecycleRegisterTargetCmd, args...); err == nil || posts != 3 {
		t.Fatalf("unsafe custody accepted: %v", err)
	}
}

func TestFleetTargetRegistrationRetryRejectsMissingEcho(t *testing.T) {
	actor := strings.Repeat("a", 64)
	posts, reads := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/fleet/target-registration-actor":
			fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-target-registration-actor/v1","actorSha256":%q,"authorizesApply":false}`, actor)
		case "/api/v1/fleet/targets":
			posts++
			fmt.Fprintf(w, `{"id":"registration","kind":"fleet.target.register","status":"succeeded","ref":%q}`, "tgt_"+strings.Repeat("b", 64))
		default:
			reads++
		}
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	args := []string{"--account", "account", "--state-backend", "s3://bucket/state", "--alias", "environment:test", "--retry-file", filepath.Join(t.TempDir(), "registration.json")}
	if _, _, err := frRun(t, fleetLifecycleRegisterTargetCmd, args...); err == nil || posts != 1 || reads != 0 {
		t.Fatalf("missing echo accepted: %v; %d posts, %d reads", err, posts, reads)
	}
}

func TestTargetRegistrationCustodyRejectsUnsafeAndAmbiguousFiles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "registration.json")
	value := targetRegistrationCustody{SchemaVersion: "norn.cli-target-registration/v1", Authority: "https://authority.example", Account: "account", Backend: "s3://bucket/state", Alias: "environment:test", IdempotencyKey: "key", ActorSHA256: strings.Repeat("a", 64)}
	if !value.valid() {
		t.Fatal("valid custody rejected")
	}
	if err := createPrivateRetryFile(path, value); err != nil {
		t.Fatal(err)
	}
	if got, err := readTargetRegistrationCustody(path); err != nil || got != value {
		t.Fatalf("readback: %+v %v", got, err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readTargetRegistrationCustody(link); err == nil {
		t.Fatal("symlink accepted")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append([]byte(" "), raw...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readTargetRegistrationCustody(path); err == nil {
		t.Fatal("noncanonical custody accepted")
	}
	value.Backend = "s3://user:secret@bucket/state"
	if value.valid() {
		t.Fatal("credential-bearing URI accepted")
	}
	value.Backend = "s3://bucket/state?"
	if value.valid() {
		t.Fatal("query URI accepted")
	}
}

func TestFleetChangeRequestExplainsSourceConfiguration(t *testing.T) {
	target := "tgt_" + strings.Repeat("b", 64)
	source := strings.Repeat("a", 40)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation-1","targetId":%q,"action":"change","sourceCommit":%q,"phase":"requested","revision":1}`, target, source)
	}))
	defer srv.Close()
	previous := client
	client = api.New(srv.URL)
	t.Cleanup(func() { client = previous })
	out, _, err := frRun(t, fleetLifecycleRequestCmd, target, "--action", "change", "--source-commit", source, "--idempotency-key", "change-key")
	if err != nil || !strings.Contains(out, "reviewed commit must contain the intended Fleet configuration change") || !strings.Contains(out, "protected main") {
		t.Fatalf("change guidance: %q %v", out, err)
	}
}
