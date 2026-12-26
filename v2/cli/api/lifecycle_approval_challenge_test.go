package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLifecycleApprovalChallengeBindsExactBytesAndRemainsUnapproved(t *testing.T) {
	const id = "01234567-89ab-4cde-8123-456789abcdef"
	binding := `{"schemaVersion":"norn.fleet-lifecycle-approval-binding/v1","operationId":"` + id + `","targetId":"target","target":{"provider":"digitalocean","providerAccount":"account","stateBackend":"s3://bucket/state"},"action":"refresh","sourceCommit":"abc","planRunId":123,"verificationAttemptId":"22222222-2222-4222-8222-222222222222","plan":{"digest":"plan"}}`
	sum := sha256.Sum256([]byte(binding))
	var parsed any
	if err := json.Unmarshal([]byte(binding), &parsed); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{"schemaVersion": "norn.fleet-lifecycle-approval-challenge/v1", "binding": parsed, "bindingJson": binding, "bindingSha256": hex.EncodeToString(sum[:]), "requestedBy": "operator", "requestedAt": "now", "requiresFreshStateVerification": true, "approved": false, "authorizesApply": false}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/"+id+"/approval-challenge" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer srv.Close()
	c := New(srv.URL)
	challenge, err := c.RequestLifecycleApprovalChallenge(id)
	if err != nil || challenge.BindingSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("challenge: %+v %v", challenge, err)
	}
	body["approved"] = true
	if _, err = c.RequestLifecycleApprovalChallenge(id); err == nil {
		t.Fatal("accepted approval claim")
	}
	body["approved"] = false
	body["bindingJson"] = binding + " "
	if _, err = c.RequestLifecycleApprovalChallenge(id); err == nil {
		t.Fatal("accepted changed binding bytes")
	}
}

func TestLifecycleApprovalReviewSelectionBindsCurrentRun(t *testing.T) {
	const id = "01234567-89ab-4cde-8123-456789abcdef"
	const challenge = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input map[string]uint64
		if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&input) != nil || input["reviewRunId"] != 201 || input["replacesReviewRunId"] != 200 {
			t.Errorf("unexpected review selection: %+v", input)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"schemaVersion": "norn.fleet-lifecycle-approval-review-selection/v1", "operationId": id, "targetId": "target", "challengeSha256": challenge, "reviewRunId": 201, "replacesReviewRunId": 200, "requestedBy": "operator", "requestedAt": "now", "authorizesApply": false})
	}))
	defer srv.Close()
	result, err := New(srv.URL).SelectLifecycleApprovalReview(id, challenge, 201, 200)
	if err != nil || result.ReviewRunID != 201 || result.ReplacesReviewRunID != 200 {
		t.Fatalf("review selection: %+v %v", result, err)
	}
}
