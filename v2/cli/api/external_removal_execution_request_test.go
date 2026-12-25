package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExternalRemovalExecutionRequestBindsAdmissionAndNeverRetries(t *testing.T) {
	const id = "01234567-89ab-4cde-8123-456789abcdef"
	const holder = "12345678-89ab-4cde-8123-456789abcdef"
	hash := strings.Repeat("a", 64)
	raw := `{"id":"` + id + `","targetId":"target","action":"reconcile_external_removal","phase":"planned","plan":{"digest":"plan","resourceReviewSha256":"review"},"planReview":{"schemaVersion":"norn.external-removal-plan-review/v1","reviewSha256":"review","resources":[{"address":"droplet.a","type":"digitalocean_droplet","id":"1","change":"state_forget_external_absence"}],"outputs":[],"databaseAddresses":[]},"approvalRequest":{"schemaVersion":"norn.external-removal-approval-request/v1","operationId":"` + id + `","binding":{"operationId":"` + id + `","targetId":"target","planBinarySHA256":"plan","hostId":"host","invocationId":"run","sourceManifestSHA256":"` + hash + `"},"approvalBindingSHA256":"` + hash + `","recordedAt":"now","authorizesApply":false,"requiresFreshVerification":true},"admissionObservation":{"recordedAt":"now","journalAdmittedAt":"now","journalExpiresAt":"later","observedAt":"now","writerGeneration":5,"backendFenceHeldAtObservation":true,"expired":false,"authorizesApply":false},"reservationObservation":{"status":"held","observedAt":"now","fenceGeneration":3,"authorityEpoch":2,"authorizesApply":false}}`
	var op FleetLifecycleOperation
	if err := json.Unmarshal([]byte(raw), &op); err != nil {
		t.Fatal(err)
	}
	if !validLifecycleEvidence(op) {
		t.Fatal("invalid test operation")
	}
	response := `{"schemaVersion":"norn.external-removal-execution-request/v1","operationId":"` + id + `","targetId":"target","planDigest":"plan","bindingSha256":"` + hash + `","writerGeneration":5,"writerHolder":"` + holder + `","requestedBy":"operator","requestedAt":"now","authorizesApply":false}`
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/fleet/lifecycle/operations/"+id+"/external-removal-execution-request" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(response))
	}))
	defer srv.Close()
	c := New(srv.URL)
	nonplanned := op
	nonplanned.Phase = "failed"
	if _, err := c.RequestExternalRemovalExecution(nonplanned); !errors.Is(err, ErrLifecycleRequestNotSent) || calls != 0 {
		t.Fatalf("phase refusal is not identified as unsent: calls=%d err=%v", calls, err)
	}
	got, err := c.RequestExternalRemovalExecution(op)
	if err != nil || calls != 1 || got.WriterGeneration != 5 {
		t.Fatalf("request=%+v calls=%d err=%v", got, calls, err)
	}
	legacy := op
	legacyRequest := *op.ApprovalRequest
	legacyRequest.Binding.SourceManifestSHA256 = ""
	legacy.ApprovalRequest = &legacyRequest
	if _, err = c.RequestExternalRemovalExecution(legacy); err == nil || calls != 1 {
		t.Fatalf("legacy request without manifest was sent: %v", err)
	}
	response = strings.Replace(response, `"writerGeneration":5`, `"writerGeneration":6`, 1)
	if _, err = c.RequestExternalRemovalExecution(op); err == nil || calls != 2 {
		t.Fatalf("accepted changed generation: %v", err)
	}
	op.ExternalRemovalExecutionRequest = got
	if _, err = c.RequestExternalRemovalExecution(op); err == nil || calls != 2 {
		t.Fatalf("reposted existing request: %v", err)
	}
	falseValue := false
	trueValue := true
	op.ExternalRemovalExecutionDispatch = &FleetExternalRemovalExecutionDispatch{SchemaVersion: "norn.external-removal-execution-dispatch/v1", OperationID: id, TargetID: "target", PlanDigest: "plan", BindingSHA256: hash, WriterGeneration: 5, WriterHolder: holder, DispatchID: id, RecordedBy: "verifier", RecordedAt: "now", DeliveryConfirmed: &falseValue, AuthorizesApply: &falseValue}
	if !validLifecycleEvidence(op) {
		t.Fatal("bound unconfirmed dispatch rejected")
	}
	op.ExternalRemovalExecutionDispatch.DeliveryConfirmed = &trueValue
	if validLifecycleEvidence(op) {
		t.Fatal("accepted claimed delivery")
	}
}
