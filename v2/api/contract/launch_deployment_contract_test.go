package contract

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLaunchDeploymentPathIsExplicitLocalExecution(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	path := document["paths"].(map[string]interface{})["/api/v1/launch/reviews/{id}/deployment"].(map[string]interface{})
	get := path["get"].(map[string]interface{})
	post := path["post"].(map[string]interface{})

	for method, operation := range map[string]map[string]interface{}{"GET": get, "POST": post} {
		if operation["x-required-capability"] != "launch-executor-local-v1" {
			t.Errorf("%s must be gated by launch-executor-local-v1", method)
		}
		if !hasRequiredLaunchParameter(operation["parameters"], "id", "path") {
			t.Errorf("%s must require the review id", method)
		}
		assertLaunchDeploymentResponseCodes(t, method, operation)
		response := operation["responses"].(map[string]interface{})["200"].(map[string]interface{})
		schema := response["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
		if schema["$ref"] != "#/components/schemas/LaunchDeploymentResult" {
			t.Errorf("%s response schema = %v", method, schema["$ref"])
		}
	}

	parameters := post["parameters"].([]interface{})
	if len(parameters) != 2 || parameters[1].(map[string]interface{})["$ref"] != "#/components/parameters/LaunchDeploymentAttemptKey" {
		t.Fatal("deployment POST must require its explicit-attempt Idempotency-Key")
	}
	requestSchema := post["requestBody"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
	if requestSchema["$ref"] != "#/components/schemas/LaunchDeploymentRequest" {
		t.Errorf("POST request schema = %v", requestSchema["$ref"])
	}

	for name, operation := range map[string]map[string]interface{}{"GET": get, "POST": post} {
		description := strings.ToLower(operation["description"].(string))
		for _, required := range []string{"launch-executor-local-v1", "operator-provisioned grant", "review digest", "revision", "artifact", "requester", "local-guest", "expiry"} {
			if !strings.Contains(description, required) {
				t.Errorf("%s description must state %q", name, required)
			}
		}
	}

	postDescription := strings.ToLower(post["description"].(string))
	for _, required := range []string{"explicit operator confirmation", "rehearsed approval alone is insufficient", "never post automatically", "unique idempotency-key", "transport retries", "lost reply", "reconcile with get", "never connects to fleet", "staging", "external services", "never performs arbitrary builds", "does not change rehearsal semantics"} {
		if !strings.Contains(postDescription, required) {
			t.Errorf("POST description must state %q", required)
		}
	}
	getDescription := strings.ToLower(get["description"].(string))
	for _, required := range []string{"timeline", "historical", "newest first", "this revision", "candeploy", "canrecover", "never post automatically"} {
		if !strings.Contains(getDescription, required) {
			t.Errorf("GET description must state %q", required)
		}
	}
}

func TestLaunchDeploymentAttemptKeyContract(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	parameter := document["components"].(map[string]interface{})["parameters"].(map[string]interface{})["LaunchDeploymentAttemptKey"].(map[string]interface{})
	if parameter["name"] != "Idempotency-Key" || parameter["in"] != "header" || parameter["required"] != true {
		t.Errorf("deployment attempt parameter = %v", parameter)
	}
	description := strings.ToLower(parameter["description"].(string))
	for _, required := range []string{"unique", "explicit confirmed", "transport retries", "exact attempt"} {
		if !strings.Contains(description, required) {
			t.Errorf("Idempotency-Key description must state %q", required)
		}
	}
}

func TestLaunchDeploymentSchemasAreExactAndLocalOnly(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	schemas := document["components"].(map[string]interface{})["schemas"].(map[string]interface{})
	request := schemas["LaunchDeploymentRequest"].(map[string]interface{})
	assertStrictLaunchSchema(t, "LaunchDeploymentRequest", request, []string{"action", "digest", "revision", "artifact", "target"})
	requestProperties := request["properties"].(map[string]interface{})
	assertLaunchEnum(t, "LaunchDeploymentRequest.action", requestProperties["action"].(map[string]interface{})["enum"], []string{"deploy", "recover"})
	assertLaunchDeploymentIdentityProperties(t, "LaunchDeploymentRequest", requestProperties)

	result := schemas["LaunchDeploymentResult"].(map[string]interface{})
	assertStrictLaunchSchema(t, "LaunchDeploymentResult", result, []string{"reviewId", "digest", "revision", "artifact", "target", "status", "operationId", "activeRevision", "observedAt", "reason", "canDeploy", "canRecover"})
	properties := result["properties"].(map[string]interface{})
	assertLaunchDeploymentIdentityProperties(t, "LaunchDeploymentResult", properties)
	assertLaunchEnum(t, "LaunchDeploymentResult.status", properties["status"].(map[string]interface{})["enum"], []string{"ready", "running", "verified", "rolled-back", "blocked", "attention", "interrupted"})

	for _, field := range []string{"reviewId", "digest", "revision", "artifact", "target", "status", "operationId", "activeRevision", "observedAt", "reason"} {
		if properties[field].(map[string]interface{})["type"] != "string" {
			t.Errorf("LaunchDeploymentResult.%s must be a string", field)
		}
	}
	for _, field := range []string{"canDeploy", "canRecover"} {
		if properties[field].(map[string]interface{})["type"] != "boolean" {
			t.Errorf("LaunchDeploymentResult.%s must be a boolean", field)
		}
	}
	timeline := properties["timeline"].(map[string]interface{})
	if timeline["type"] != "array" || timeline["maxItems"] != 32 || timeline["items"].(map[string]interface{})["$ref"] != "#/components/schemas/LaunchDeploymentEvent" {
		t.Errorf("LaunchDeploymentResult.timeline = %v", timeline)
	}
	diagnosticsRef := properties["diagnostics"].(map[string]interface{})["$ref"]
	if diagnosticsRef != "#/components/schemas/LaunchDeploymentDiagnostics" {
		t.Errorf("LaunchDeploymentResult.diagnostics = %v", properties["diagnostics"])
	}
	diagnostics := schemas["LaunchDeploymentDiagnostics"].(map[string]interface{})
	assertStrictLaunchSchema(t, "LaunchDeploymentDiagnostics", diagnostics, []string{"health", "checkedAt", "repair", "alert"})
	diagnosticProperties := diagnostics["properties"].(map[string]interface{})
	assertLaunchEnum(t, "LaunchDeploymentDiagnostics.health", diagnosticProperties["health"].(map[string]interface{})["enum"], []string{"healthy", "unhealthy", "unknown", "idle"})
	assertLaunchEnum(t, "LaunchDeploymentDiagnostics.repair", diagnosticProperties["repair"].(map[string]interface{})["enum"], []string{"manual", "enabled", "paused", "unknown"})
	assertLaunchEnum(t, "LaunchDeploymentDiagnostics.alert", diagnosticProperties["alert"].(map[string]interface{})["enum"], []string{"none", "verified", "rollback", "attention", "blocked", "unhealthy", "repair-paused", "unavailable"})
	if pattern := diagnosticProperties["checkedAt"].(map[string]interface{})["pattern"].(string); !strings.HasSuffix(pattern, "Z$") {
		t.Errorf("LaunchDeploymentDiagnostics.checkedAt must be RFC3339 UTC, got %q", pattern)
	}

	event := schemas["LaunchDeploymentEvent"].(map[string]interface{})
	assertStrictLaunchSchema(t, "LaunchDeploymentEvent", event, []string{"operationId", "stage", "observedAt", "reason"})
	eventProperties := event["properties"].(map[string]interface{})
	operationID := eventProperties["operationId"].(map[string]interface{})
	if operationID["pattern"] != "^[A-Za-z0-9._:-]+$" || operationID["minLength"] != 1 || operationID["maxLength"] != 128 {
		t.Errorf("LaunchDeploymentEvent.operationId = %v", operationID)
	}
	assertLaunchEnum(t, "LaunchDeploymentEvent.stage", eventProperties["stage"].(map[string]interface{})["enum"], []string{"starting", "verifying", "promoting", "verified", "rolled-back", "blocked", "attention", "interrupted"})
	if eventProperties["reason"].(map[string]interface{})["pattern"] != "^(?:|[a-z0-9][a-z0-9_-]{0,62})$" {
		t.Errorf("LaunchDeploymentEvent.reason = %v", eventProperties["reason"])
	}
	if pattern := eventProperties["observedAt"].(map[string]interface{})["pattern"].(string); !strings.HasSuffix(pattern, "Z$") {
		t.Errorf("LaunchDeploymentEvent.observedAt must be RFC3339 UTC, got %q", pattern)
	}
	for field, pattern := range map[string]string{
		"reviewId":       "^[0-9a-f]{32}$",
		"digest":         "^sha256:[0-9a-f]{64}$",
		"revision":       "^[0-9a-f]{40}$",
		"artifact":       "^sha256:[0-9a-f]{64}$",
		"activeRevision": "^(?:|[0-9a-f]{40})$",
		"reason":         "^(?:|[a-z][a-z0-9_]{0,127})$",
	} {
		if properties[field].(map[string]interface{})["pattern"] != pattern {
			t.Errorf("LaunchDeploymentResult.%s pattern = %v, want %s", field, properties[field].(map[string]interface{})["pattern"], pattern)
		}
	}
	observedAt := properties["observedAt"].(map[string]interface{})
	if pattern := observedAt["pattern"].(string); !strings.HasPrefix(pattern, "^(?:|") || !strings.HasSuffix(pattern, "Z)$") {
		t.Errorf("observedAt must allow only empty or RFC3339 UTC, got %q", pattern)
	}
}

func assertLaunchDeploymentResponseCodes(t *testing.T, method string, operation map[string]interface{}) {
	t.Helper()
	responses := operation["responses"].(map[string]interface{})
	if len(responses) != 4 {
		t.Errorf("%s response codes = %v, want only 200, 404, 409, 503", method, responses)
	}
	for _, code := range []string{"200", "404", "409", "503"} {
		if responses[code] == nil {
			t.Errorf("%s must define %s", method, code)
		}
	}
}

func assertLaunchDeploymentIdentityProperties(t *testing.T, name string, properties map[string]interface{}) {
	t.Helper()
	for field, pattern := range map[string]string{
		"digest":   "^sha256:[0-9a-f]{64}$",
		"revision": "^[0-9a-f]{40}$",
		"artifact": "^sha256:[0-9a-f]{64}$",
	} {
		if properties[field].(map[string]interface{})["pattern"] != pattern {
			t.Errorf("%s.%s must bind %s", name, field, pattern)
		}
	}
	if properties["target"].(map[string]interface{})["const"] != "local-guest" {
		t.Errorf("%s.target must be fixed to local-guest", name)
	}
}
