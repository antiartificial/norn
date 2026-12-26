package api

import (
	"encoding/json"
	"testing"
)

func TestPlanWaitDiagnosticIsBoundToPlanStage(t *testing.T) {
	raw := []byte(`{"request":{"operationId":"op","targetId":"target","stage":"plan","requestedAt":"time","authorizesApply":false},"waitObservation":{"schemaVersion":"norn.external-removal-stage-wait/v1","operationId":"op","stage":"plan","code":"broker_auth_rejected","reportedBy":"verifier","recordedAt":"time","authorizesApply":false},"status":"queued","authorizesApply":false}`)
	var stage FleetLifecycleStage
	if err := json.Unmarshal(raw, &stage); err != nil {
		t.Fatal(err)
	}
	if !validLifecycleStage(stage, "op", "target") {
		t.Fatal("valid plan wait rejected")
	}
	stage.Request.Stage = "admit"
	stage.WaitObservation.Stage = "admit"
	if validLifecycleStage(stage, "op", "target") {
		t.Fatal("plan-only wait accepted for admission")
	}
}

func TestPlanProgressRequiresClaimAndNonAuthorizingEvidence(t *testing.T) {
	raw := []byte(`{"request":{"operationId":"op","targetId":"target","stage":"plan","requestedAt":"time","authorizesApply":false},"claim":{"operationId":"op","stage":"plan","claimedAt":"time","authorizesApply":false},"progress":{"schemaVersion":"norn.external-removal-stage-progress/v1","operationId":"op","stage":"plan","reportedBy":"verifier","recordedAt":"time","authorizesApply":false},"progressRecent":true,"status":"dispatch_unconfirmed","authorizesApply":false}`)
	var stage FleetLifecycleStage
	if err := json.Unmarshal(raw, &stage); err != nil {
		t.Fatal(err)
	}
	if !validLifecycleStage(stage, "op", "target") {
		t.Fatal("valid heartbeat rejected")
	}
	stage.Claim = nil
	if validLifecycleStage(stage, "op", "target") {
		t.Fatal("unclaimed heartbeat accepted")
	}
}

func TestPlanVerificationDiagnosticMustMatchAttempt(t *testing.T) {
	raw := []byte(`{"request":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-request/v1","operationId":"op","targetId":"target","planRunId":123,"requestedBy":"operator","requestedAt":"time","authorizesApply":false},"claim":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-claim/v1","operationId":"op","planRunId":123,"attemptId":"attempt","generation":1,"claimedBy":"verifier","claimedAt":"time","authorizesApply":false},"diagnostic":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-diagnostic/v1","operationId":"op","planRunId":123,"attemptId":"attempt","generation":1,"code":"plan_checks_unqualified","reportedBy":"verifier","recordedAt":"time","authorizesApply":false},"status":"dispatch_unconfirmed","authorizesApply":false}`)
	var view FleetLifecyclePlanVerification
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	if !validPlanVerification(&view, "op", "target", 123) {
		t.Fatal("valid diagnostic rejected")
	}
	view.Diagnostic.Code = "plan_state_review_required"
	if !validPlanVerification(&view, "op", "target", 123) {
		t.Fatal("valid state review diagnostic rejected")
	}
	view.Diagnostic.Code = "plan_inputs_changed"
	if !validPlanVerification(&view, "op", "target", 123) {
		t.Fatal("valid plan input diagnostic rejected")
	}
	view.Diagnostic.Code = "unknown"
	if validPlanVerification(&view, "op", "target", 123) {
		t.Fatal("unknown diagnostic accepted")
	}
	view.Diagnostic.Code = "plan_state_review_required"
	view.Diagnostic.AttemptID = "other"
	if validPlanVerification(&view, "op", "target", 123) {
		t.Fatal("foreign attempt diagnostic accepted")
	}
}

func TestClaimedRetryMustMatchCurrentVerificationClaim(t *testing.T) {
	raw := []byte(`{"request":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-request/v1","operationId":"op","targetId":"target","planRunId":123,"requestedBy":"operator","requestedAt":"time","authorizesApply":false},"claim":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-claim/v1","operationId":"op","planRunId":123,"attemptId":"current","generation":2,"claimedBy":"verifier","claimedAt":"time","authorizesApply":false},"claimedRetry":{"schemaVersion":"norn.fleet-lifecycle-plan-verification-retry/v1","operationId":"op","planRunId":123,"generation":2,"previousAttemptId":"previous","requestedBy":"operator","requestedAt":"time","authorizesApply":false},"status":"dispatch_unconfirmed","authorizesApply":false}`)
	var view FleetLifecyclePlanVerification
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	if !validPlanVerification(&view, "op", "target", 123) {
		t.Fatal("matching claimed retry rejected")
	}
	view.ClaimedRetry.Generation++
	if validPlanVerification(&view, "op", "target", 123) {
		t.Fatal("different generation accepted")
	}
	view.ClaimedRetry.Generation--
	view.ClaimedRetry.PreviousAttemptID = view.Claim.AttemptID
	if validPlanVerification(&view, "op", "target", 123) {
		t.Fatal("same predecessor accepted")
	}
}
