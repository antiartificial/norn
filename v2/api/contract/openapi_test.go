package contract

import (
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestControlOpenAPIParsesAndLocalRefsResolve(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	if document["openapi"] != "3.1.0" {
		t.Fatalf("openapi version = %v", document["openapi"])
	}
	paths, ok := document["paths"].(map[string]interface{})
	if !ok || len(paths) < 15 {
		t.Fatalf("expected versioned paths, got %T (%d)", document["paths"], len(paths))
	}
	for _, required := range []string{
		"/api/v1/apps", "/api/v1/apps/{id}/deployment",
		"/api/v1/apps/{id}/snapshots", "/api/v1/apps/{id}/snapshots/retention", "/api/v1/apps/{id}/snapshots/{snapshot}/restore",
		"/api/v1/apps/{id}/migrations", "/api/v1/apps/{id}/rollbacks",
		"/api/v1/enrollments", "/api/v1/events/info", "/api/v1/operations", "/api/v1/operations/active", "/api/v1/operations/{id}/cancel",
		"/api/v1/apps/{id}/exec-sessions", "/api/v1/exec-sessions/{id}/stream", "/api/v1/host/metrics", "/api/v1/host/runtime",
		"/api/v1/production/readiness",
		"/api/v1/audit/mutations", "/api/v1/production/drills", "/api/v1/production/drills/{id}/complete",
		"/api/v1/validate/infraspec", "/api/v1/fleet/validate", "/api/v1/fleet/node-pools", "/api/v1/fleet/plans", "/api/v1/fleet/node-pools/{pool}/plan",
		"/api/v1/fleet/plans/{planID}/reconciliations", "/api/v1/fleet/github",
		"/api/v1/fleet/plans/{planID}/attempts", "/api/v1/fleet/plans/{planID}/attempts/{attemptID}",
		"/api/v1/fleet/offline/plans/{planID}/attempt", "/api/v1/fleet/offline/enrollments", "/api/v1/fleet/offline/enrollments/approve", "/api/v1/fleet/offline/enrollments/{id}/exchange", "/api/v1/fleet/offline/devices/{id}",
		"/api/v1/fleet/plans/{planID}/attempts/{attemptID}/heartbeat", "/api/v1/fleet/plans/{planID}/attempts/{attemptID}/advance",
		"/api/v1/fleet/plans/{planID}/attempts/{attemptID}/cancel",
		"/api/v1/deployments", "/api/v1/deployments/{id}", "/api/v1/deployments/{id}/steps", "/api/v1/services/manifest",
		"/api/v1/apps/{id}/private-attestations",
		"/api/v1/apps/{id}/external-deployments/begin", "/api/v1/apps/{id}/external-deployments/resume",
		"/api/v1/apps/{id}/external-deployments/admit", "/api/v1/apps/{id}/external-deployments/cleanup",
		"/api/v1/apps/{id}/external-deployments/reconcile",
		"/api/v1/apps/{id}/external-deployments/context/{admissionId}",
		"/api/v1/fleet/plans/{planID}/github/pull-request", "/api/v1/fleet/plans/{planID}/github/dispatch", "/api/v1/fleet/plans/{planID}/github/prepare", "/api/v1/fleet/plans/{planID}/github/prepare/reset", "/api/v1/fleet/plans/{planID}/github/execute", "/api/v1/fleet/plans/{planID}/github/rerun", "/api/v1/fleet/plans/{planID}/github/reconcile",
	} {
		if _, ok := paths[required]; !ok {
			t.Errorf("missing path %s", required)
		}
	}
	components := document["components"].(map[string]interface{})
	schemas := components["schemas"].(map[string]interface{})
	appStatus := schemas["AppStatus"].(map[string]interface{})["properties"].(map[string]interface{})
	infraSpec := appStatus["spec"].(map[string]interface{})["properties"].(map[string]interface{})
	placement := infraSpec["placement"].(map[string]interface{})["properties"].(map[string]interface{})
	distinctHosts := placement["distinctHosts"].(map[string]interface{})["description"].(string)
	if !strings.Contains(distinctHosts, "two replicas plus one live canary requires three eligible clients") {
		t.Error("InfraSpec distinctHosts must document rollout headroom for two replicas and one canary")
	}
	for schemaName, fields := range map[string][]string{
		"ReleaseRequest":       {"sourceSha", "artifact", "candidate"},
		"ReleaseCandidate":     {"repositoryVisibility", "signerWorkflowRef", "signerWorkflowSha", "attestation"},
		"ReleaseQualification": {"issuedAt", "expiresAt", "keyId", "signature", "candidate", "dsse"},
	} {
		schema := schemas[schemaName].(map[string]interface{})
		required, _ := schema["required"].([]interface{})
		for _, field := range fields {
			if !containsRequiredField(required, field) {
				t.Errorf("%s must require %s", schemaName, field)
			}
		}
	}
	releaseCandidate := schemas["ReleaseCandidate"].(map[string]interface{})["properties"].(map[string]interface{})
	for _, field := range []string{"repositoryVisibility", "signerWorkflowRef", "signerWorkflowSha"} {
		if releaseCandidate[field].(map[string]interface{})["readOnly"] != true {
			t.Errorf("ReleaseCandidate.%s must be server-derived/readOnly", field)
		}
	}
	attestation := schemas["ReleaseAttestationIdentity"].(map[string]interface{})["properties"].(map[string]interface{})
	for _, field := range []string{"mode", "verifier"} {
		if attestation[field].(map[string]interface{})["readOnly"] != true {
			t.Errorf("ReleaseAttestationIdentity.%s must be server-derived/readOnly", field)
		}
	}
	runnerAttempt := schemas["FleetRunnerAttempt"].(map[string]interface{})
	if !containsRequiredField(runnerAttempt["required"].([]interface{}), "rootAttemptId") {
		t.Error("FleetRunnerAttempt must require server-owned rootAttemptId")
	}
	if runnerAttempt["properties"].(map[string]interface{})["rootAttemptId"].(map[string]interface{})["readOnly"] != true {
		t.Error("FleetRunnerAttempt.rootAttemptId must be server-derived/readOnly")
	}
	for _, field := range []string{"sourceDispatchRunId", "pilotRunId", "recovery"} {
		if runnerAttempt["properties"].(map[string]interface{})[field].(map[string]interface{})["readOnly"] != true {
			t.Errorf("FleetRunnerAttempt.%s must be server-derived/readOnly", field)
		}
	}
	if runnerAttempt["properties"].(map[string]interface{})["phaseStartedAt"].(map[string]interface{})["readOnly"] != true {
		t.Error("FleetRunnerAttempt.phaseStartedAt must be server-owned/readOnly")
	}
	if _, ok := runnerAttempt["properties"].(map[string]interface{})["timing"]; !ok {
		t.Error("FleetRunnerAttempt must expose additive advisory timing")
	}
	runnerStart := schemas["FleetRunnerAttemptStartRequest"].(map[string]interface{})
	for _, field := range []string{"dispatchNonce", "sourceDispatchRunId", "pilotRunId"} {
		if !containsRequiredField(runnerStart["required"].([]interface{}), field) {
			t.Errorf("FleetRunnerAttemptStartRequest must require %s", field)
		}
	}
	if runnerStart["properties"].(map[string]interface{})["dispatchNonce"].(map[string]interface{})["writeOnly"] != true {
		t.Error("FleetRunnerAttemptStartRequest.dispatchNonce must be write-only")
	}
	for _, field := range []string{"operationClass", "createdNodeCount"} {
		if _, ok := runnerStart["properties"].(map[string]interface{})[field]; !ok {
			t.Errorf("FleetRunnerAttemptStartRequest must expose optional %s", field)
		}
	}
	for _, field := range []string{"approvalEnvelopeSHA256", "consumptionReceiptSHA256"} {
		if _, ok := runnerStart["properties"].(map[string]interface{})[field]; !ok {
			t.Errorf("FleetRunnerAttemptStartRequest must expose external-Mac %s", field)
		}
	}
	preparation := schemas["FleetGitHubPreparation"].(map[string]interface{})
	if _, ok := preparation["properties"].(map[string]interface{})["approvalEnvelopeSHA256"]; !ok {
		t.Error("FleetGitHubPreparation must expose its immutable approval envelope digest")
	}
	reset := schemas["FleetGitHubPrepareResetRequest"].(map[string]interface{})
	for _, field := range []string{"allowDestructive", "confirmLostNonce"} {
		if !containsRequiredField(reset["required"].([]interface{}), field) {
			t.Errorf("FleetGitHubPrepareResetRequest must require %s", field)
		}
	}
	operationClass := runnerStart["properties"].(map[string]interface{})["operationClass"].(map[string]interface{})
	if !containsRequiredField(operationClass["enum"].([]interface{}), "cold_start") || !containsRequiredField(operationClass["enum"].([]interface{}), "unknown") {
		t.Error("FleetRunnerAttemptStartRequest.operationClass must permit cold_start and conservative unknown")
	}
	timing := schemas["FleetRunnerTiming"].(map[string]interface{})
	if !containsRequiredField(timing["required"].([]interface{}), "provenance") {
		t.Error("FleetRunnerTiming must require provenance")
	}
	reconciliation := schemas["FleetReconciliationRequest"].(map[string]interface{})
	if !containsRequiredField(reconciliation["required"].([]interface{}), "attemptId") {
		t.Error("FleetReconciliationRequest must require an attemptId in the protected runner rollout")
	}
	exchange := paths["/api/v1/auth/github-actions/exchange"].(map[string]interface{})["post"].(map[string]interface{})
	exchangeSchema := exchange["requestBody"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
	if containsRequiredField(exchangeSchema["required"].([]interface{}), "app") {
		t.Error("fleet OIDC exchange must permit an omitted app")
	}
	walkRefs(t, document, document)
}

func TestFleetGitHubReconcileContractCarriesExactRunIdentity(t *testing.T) {
	source := string(controlV1)
	for _, field := range []string{"exactRunId", "exactRunAttempt"} {
		if !strings.Contains(source, field) {
			t.Fatalf("Fleet GitHub reconcile contract is missing %s", field)
		}
	}
}

func containsRequiredField(fields []interface{}, want string) bool {
	for _, field := range fields {
		if field == want {
			return true
		}
	}
	return false
}

func walkRefs(t *testing.T, root map[string]interface{}, value interface{}) {
	t.Helper()
	switch typed := value.(type) {
	case map[string]interface{}:
		for key, child := range typed {
			if key == "$ref" {
				ref, ok := child.(string)
				if !ok || !strings.HasPrefix(ref, "#/") {
					t.Fatalf("unsupported ref %v", child)
				}
				if _, ok := resolveRef(root, ref); !ok {
					t.Errorf("unresolved ref %s", ref)
				}
				continue
			}
			walkRefs(t, root, child)
		}
	case []interface{}:
		for _, child := range typed {
			walkRefs(t, root, child)
		}
	}
}

func resolveRef(root map[string]interface{}, ref string) (interface{}, bool) {
	var current interface{} = root
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		object, ok := current.(map[string]interface{})
		if !ok {
			return nil, false
		}
		current, ok = object[strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")]
		if !ok {
			return nil, false
		}
	}
	if current == nil {
		return nil, false
	}
	_ = fmt.Sprintf("%v", current)
	return current, true
}

func TestIdempotentOperationAcceptancePublishesReplayExpiry(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatalf("parse OpenAPI: %v", err)
	}
	errorCode, ok := resolveRef(document, "#/components/schemas/ErrorCode")
	if !ok {
		t.Fatal("missing ErrorCode schema")
	}
	enum := errorCode.(map[string]interface{})["x-extensible-enum"].([]interface{})
	foundCode := false
	for _, value := range enum {
		foundCode = foundCode || value == "idempotency_window_expired"
	}
	if !foundCode {
		t.Fatal("ErrorCode omits idempotency_window_expired")
	}

	covered := 0
	for path, rawPath := range document["paths"].(map[string]interface{}) {
		for method, rawOperation := range rawPath.(map[string]interface{}) {
			operation, ok := rawOperation.(map[string]interface{})
			if !ok || !hasRequiredIdempotencyKey(operation["parameters"]) {
				continue
			}
			covered++
			responses, ok := operation["responses"].(map[string]interface{})
			if !ok || responses["410"] == nil {
				t.Errorf("%s %s omits the 410 replay-expiry response", strings.ToUpper(method), path)
			}
		}
	}
	if covered < 15 {
		t.Fatalf("only %d idempotent acceptance operations were checked", covered)
	}
}

func hasRequiredIdempotencyKey(raw interface{}) bool {
	parameters, _ := raw.([]interface{})
	for _, rawParameter := range parameters {
		parameter, _ := rawParameter.(map[string]interface{})
		if parameter["$ref"] == "#/components/parameters/RequiredIdempotencyKey" || parameter["name"] == "Idempotency-Key" && parameter["required"] == true {
			return true
		}
	}
	return false
}
