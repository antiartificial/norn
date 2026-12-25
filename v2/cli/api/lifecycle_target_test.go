package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegisterLifecycleTargetConfirmsReadback(t *testing.T) {
	id := "tgt_" + strings.Repeat("a", 64)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/fleet/targets":
			var body struct {
				Provider string   `json:"provider"`
				Account  string   `json:"providerAccount"`
				Backend  string   `json:"stateBackend"`
				Aliases  []string `json:"aliases"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Provider != "digitalocean" || body.Account != "account" || body.Backend != "s3://bucket/state" || len(body.Aliases) != 1 || body.Aliases[0] != "environment:staging/nyc3" || r.Header.Get("Idempotency-Key") != "retry-key" {
				t.Errorf("unexpected registration: %+v", body)
			}
			fmt.Fprintf(w, `{"id":"registration","kind":"fleet.target.register","status":"succeeded","ref":%q}`, id)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/fleet/targets/"+id:
			fmt.Fprintf(w, `{"targetId":%q,"provider":"digitalocean","providerAccount":"account","stateBackend":"s3://bucket/state","aliases":["environment:staging/nyc3"]}`, id)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	target, err := New(srv.URL).RegisterLifecycleTarget("ACCOUNT", "s3://BUCKET/state/", "environment:staging/nyc3", "retry-key")
	if err != nil || target.TargetID != id || calls != 2 {
		t.Fatalf("target=%+v calls=%d err=%v", target, calls, err)
	}
}

func TestRegisterLifecycleTargetRejectsCredentialsBeforeTransport(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true }))
	defer srv.Close()
	_, err := New(srv.URL).RegisterLifecycleTarget("account", "s3://key:secret@bucket/state", "cluster:staging", "retry-key")
	if err == nil || called {
		t.Fatalf("credential-bearing URI reached transport: %v", err)
	}
}

func TestFleetTargetsRejectsUnsafeBackendAndMalformedCursor(t *testing.T) {
	id := "tgt_" + strings.Repeat("a", 64)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprintf(w, `{"schemaVersion":"norn.fleet-target-directory/v1","items":[{"targetId":%q,"provider":"digitalocean","providerAccount":"account","stateBackend":"s3://user:secret@bucket/state","aliases":[],"createdAt":"2026-12-23T12:00:00Z"}],"nextCursor":""}`, id)
	}))
	defer srv.Close()
	client := New(srv.URL)
	if _, err := client.FleetTargets("../bad"); err == nil || calls != 0 {
		t.Fatal("invalid cursor reached authority")
	}
	if _, err := client.FleetTargets(""); err == nil || calls != 1 {
		t.Fatal("credential-bearing target accepted")
	}
}

func TestLifecycleRejectsReviewBoundToDifferentAttempt(t *testing.T) {
	raw := `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"op-1","targetId":"target","action":"install","phase":"planned","revision":2,"sourceCommit":"source","plan":{"digest":"plan","account":"account","resourceReviewSha256":"review","state":{"absent":true,"lineage":"","serial":0,"backendVersion":"","snapshotSha256":""}},"planSelection":{"schemaVersion":"norn.fleet-lifecycle-plan-selection/v1","operationId":"op-1","targetId":"target","action":"install","sourceCommit":"source","planRunId":123,"requestedBy":"operator","requestedAt":"now","authorizesApply":false},"planVerification":{"request":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-request/v1","operationId":"op-1","targetId":"target","planRunId":123,"requestedBy":"operator","requestedAt":"now","authorizesApply":false},"claim":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-claim/v1","operationId":"op-1","planRunId":123,"attemptId":"11111111-1111-4111-8111-111111111111","generation":1,"claimedBy":"verifier","claimedAt":"now","authorizesApply":false},"status":"review_recorded","authorizesApply":false},"lifecyclePlanReview":{"schemaVersion":"norn.fleet-lifecycle-plan-review/v1","reviewSha256":"review","action":"install","planRunId":123,"verificationAttemptId":"22222222-2222-4222-8222-222222222222","outcome":"no_changes","resources":[],"outputs":[],"databaseAddresses":[]}}`
	var op FleetLifecycleOperation
	if err := json.Unmarshal([]byte(raw), &op); err != nil {
		t.Fatal(err)
	}
	if validLifecycleEvidence(op) {
		t.Fatal("review for a different attempt accepted")
	}
	op.LifecyclePlanReview.VerificationAttemptID = op.PlanVerification.Claim.AttemptID
	if !validLifecycleEvidence(op) {
		t.Fatal("matching review rejected")
	}
}
