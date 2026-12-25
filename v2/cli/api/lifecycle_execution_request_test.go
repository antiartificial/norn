package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWithdrawalLocalPreflightDoesNotSend(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	c := New(srv.URL)
	if _, err := c.WithdrawLifecycleExecution(FleetLifecycleOperation{}); !errors.Is(err, ErrLifecycleRequestNotSent) {
		t.Fatalf("general withdrawal refusal: %v", err)
	}
	if _, err := c.WithdrawExternalRemovalExecution(FleetLifecycleOperation{}); !errors.Is(err, ErrLifecycleRequestNotSent) {
		t.Fatalf("reconciliation withdrawal refusal: %v", err)
	}
	if calls != 0 {
		t.Fatalf("local refusal sent %d requests", calls)
	}
}

func TestLifecycleExecutionRequestBindsReviewAndNeverRetries(t *testing.T) {
	const id = "01234567-89ab-4cde-8123-456789abcdef"
	const challenge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	var op FleetLifecycleOperation
	raw := `{"id":"` + id + `","targetId":"target","action":"refresh","phase":"planned","plan":{"digest":"plan","sourceManifestSha256":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"},"approvalChallenge":{"bindingSha256":"` + challenge + `"},"approvalReviewSelection":{"reviewRunId":200},"approvalReview":{"reviewRunId":200,"challengeSha256":"` + challenge + `"}}`
	if err := json.Unmarshal([]byte(raw), &op); err != nil {
		t.Fatal(err)
	}
	result := `{"request":{"schemaVersion":"norn.fleet-lifecycle-execution-request/v1","operationId":"` + id + `","targetId":"target","action":"refresh","planDigest":"plan","challengeSha256":"` + challenge + `","reviewRunId":200,"requestedBy":"operator","requestedAt":"now","authorizesApply":false},"status":"queued","reviewCurrent":true,"authorizesApply":false}`
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/"+id+"/execution-request" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(result))
	}))
	defer srv.Close()
	c := New(srv.URL)
	op.Plan.SourceManifestSHA256 = ""
	if _, err := c.RequestLifecycleExecution(op); err == nil || calls != 0 {
		t.Fatalf("legacy review submitted: calls=%d err=%v", calls, err)
	}
	op.Plan.SourceManifestSHA256 = strings.Repeat("c", 64)
	op.Phase = "failed"
	if _, err := c.RequestLifecycleExecution(op); !errors.Is(err, ErrLifecycleRequestNotSent) || calls != 0 {
		t.Fatalf("phase refusal is not identified as unsent: calls=%d err=%v", calls, err)
	}
	op.Phase = "planned"
	op.Plan.TeardownOverlaySHA256 = strings.Repeat("e", 64)
	if _, err := c.RequestLifecycleExecution(op); err == nil || calls != 0 {
		t.Fatalf("unqualified overlay submitted: calls=%d err=%v", calls, err)
	}
	op.Plan.TeardownOverlaySHA256 = ""
	got, err := c.RequestLifecycleExecution(op)
	if err != nil || got.Status != "queued" || calls != 1 {
		t.Fatalf("request=%+v calls=%d err=%v", got, calls, err)
	}
	result = strings.Replace(result, `"planDigest":"plan"`, `"planDigest":"different"`, 1)
	if _, err := c.RequestLifecycleExecution(op); err == nil || calls != 2 {
		t.Fatalf("accepted different plan: %v", err)
	}
	result = strings.Replace(result, `"planDigest":"different"`, `"planDigest":"plan"`, 1)
	result = strings.Replace(result, `"authorizesApply":false}`, `"authorizesApply":true}`, 1)
	if _, err := c.RequestLifecycleExecution(op); err == nil || calls != 3 {
		t.Fatalf("accepted authorization claim: %v", err)
	}
	result = strings.Replace(result, `"authorizesApply":true}`, `"authorizesApply":false}`, 1)
	result = strings.Replace(result, `"reviewRunId":200`, `"reviewRunId":201`, 1)
	result = strings.Replace(result, `"status":"queued","reviewCurrent":true`, `"status":"review_superseded","reviewCurrent":false`, 1)
	if _, err := c.RequestLifecycleExecution(op); err == nil || calls != 4 {
		t.Fatalf("accepted a superseded request for a different review: %v", err)
	}
	op.ExecutionRequest = got
	if _, err := c.RequestLifecycleExecution(op); err == nil || calls != 4 {
		t.Fatalf("reposted existing request: %v", err)
	}
}

func TestLifecycleExecutionRequestTransportFailureIsNotRetried(t *testing.T) {
	var op FleetLifecycleOperation
	raw := `{"id":"op","targetId":"target","action":"refresh","phase":"planned","plan":{"digest":"plan","sourceManifestSha256":"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"},"approvalChallenge":{"bindingSha256":"challenge"},"approvalReviewSelection":{"reviewRunId":200},"approvalReview":{"reviewRunId":200,"challengeSha256":"challenge"}}`
	if err := json.Unmarshal([]byte(raw), &op); err != nil {
		t.Fatal(err)
	}
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		http.Error(w, "unconfirmed", http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	if _, err := New(srv.URL).RequestLifecycleExecution(op); err == nil || errors.Is(err, ErrLifecycleRequestNotSent) || calls != 1 {
		t.Fatalf("transport failure must stay unconfirmed: calls=%d err=%v", calls, err)
	}
}

func TestInterruptionObservationRequiresBoundNonAuthorizingEvidence(t *testing.T) {
	const id = "01234567-89ab-4cde-8123-456789abcdef"
	const attempt = "12345678-89ab-4cde-8123-456789abcdef"
	hash := strings.Repeat("a", 64)
	raw := `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"` + id + `","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"sourceCommit":"source","plan":{"digest":"plan","account":"account","resourceReviewSha256":"review","state":{"lineage":"lineage","serial":1,"backendVersion":"v1"}},"planReview":{"schemaVersion":"norn.external-removal-plan-review/v1","reviewSha256":"review","resources":[{"address":"droplet.a","type":"digitalocean_droplet","id":"1","change":"state_forget_external_absence"}],"outputs":[],"databaseAddresses":[]},"approvalRequest":{"schemaVersion":"norn.external-removal-approval-request/v1","operationId":"` + id + `","binding":{"operationId":"` + id + `","targetId":"target","planBinarySHA256":"plan","hostId":"host","invocationId":"run"},"approvalBindingSHA256":"` + hash + `","recordedAt":"now","authorizesApply":false,"requiresFreshVerification":true},"admissionObservation":{"recordedAt":"now","journalAdmittedAt":"now","journalExpiresAt":"later","observedAt":"now","writerGeneration":5,"backendFenceHeldAtObservation":true,"expired":false,"authorizesApply":false},"interruptionInspection":{"request":{"schemaVersion":"norn.external-removal-interruption-inspection-request/v1","operationId":"` + id + `","targetId":"target","attemptId":"` + attempt + `","replacesAttemptId":"","writerGeneration":5,"requestedBy":"operator","requestedAt":"now","authorizesRelease":false},"claim":{"schemaVersion":"norn.external-removal-interruption-inspection-claim/v1","operationId":"` + id + `","attemptId":"` + attempt + `","claimedBy":"inspector","claimedAt":"now","authorizesRelease":false},"status":"observed","authorizesRelease":false},"interruptionObservation":{"schemaVersion":"norn.external-removal-interruption-observation/v1","operationId":"` + id + `","targetId":"target","fenceGeneration":3,"authorityEpoch":2,"planDigest":"plan","inspectedBy":"inspector","recordedAt":"now","authorizesApply":false,"authorizesRetry":false,"releasesFence":false,"providerAbsenceEstablished":false,"protectedDestroyPerformed":false,"evidence":{"attemptId":"` + attempt + `","bindingSha256":"` + hash + `","writerGeneration":5,"writerHolder":"holder","authorityStartObserved":false,"journalStartObserved":false,"authorityTerminalObserved":false,"journalCompletionObserved":false,"observationsConsistent":true,"stateRelation":"matches_reviewed_state","observedStateSha256":"` + hash + `","observedBackendVersionId":"v1","nextAction":"inspect_unconfirmed_start","targetFenceHeld":true,"backendFenceHeld":true,"observedAt":"now"}}}`
	var op FleetLifecycleOperation
	if err := json.Unmarshal([]byte(raw), &op); err != nil {
		t.Fatal(err)
	}
	if !validLifecycleEvidence(op) {
		t.Fatal("matching historical observation rejected")
	}
	yes := true
	op.InterruptionObservation.AuthorizesRetry = &yes
	if validLifecycleEvidence(op) {
		t.Fatal("retry grant accepted")
	}
}
