package contract

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLaunchRehearsalPath(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	path := document["paths"].(map[string]interface{})["/api/v1/launch/reviews/{id}/rehearsals"].(map[string]interface{})
	post := path["post"].(map[string]interface{})
	get := path["get"].(map[string]interface{})

	if !hasRequiredLaunchParameter(post["parameters"], "id", "path") {
		t.Error("launch rehearsal POST must require the review id path parameter")
	}
	if !hasRequiredLaunchParameter(post["parameters"], "Idempotency-Key", "header") {
		t.Error("launch rehearsal POST must require Idempotency-Key")
	}
	if !hasRequiredLaunchParameter(get["parameters"], "id", "path") {
		t.Error("launch rehearsal GET must require the review id path parameter")
	}

	requestSchema := post["requestBody"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
	if requestSchema["$ref"] != "#/components/schemas/LaunchRehearsalRequest" {
		t.Errorf("POST request schema = %v", requestSchema["$ref"])
	}

	wantResult := "#/components/schemas/LaunchRehearsalResult"
	for method, operation := range map[string]map[string]interface{}{"POST": post, "GET": get} {
		responses := operation["responses"].(map[string]interface{})
		response := responses["200"].(map[string]interface{})
		schema := response["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
		if schema["$ref"] != wantResult {
			t.Errorf("%s response schema = %v, want %s", method, schema["$ref"], wantResult)
		}
		if !strings.Contains(strings.ToLower(operation["description"].(string)), "local simulation") {
			t.Errorf("%s description must say local simulation", method)
		}
	}

	notFound, ok := get["responses"].(map[string]interface{})["404"].(map[string]interface{})
	if !ok {
		t.Error("launch rehearsal GET must return 404 before any run")
	} else if !strings.Contains(strings.ToLower(notFound["description"].(string)), "has run") {
		t.Error("launch rehearsal GET 404 must describe the before-any-run case")
	}
	postDescription := strings.ToLower(post["description"].(string))
	for _, required := range []string{"m2 rehearsed status", "local toy service and worker only", "never performs a real rollout"} {
		if !strings.Contains(postDescription, required) {
			t.Errorf("POST description must state %q", required)
		}
	}
}

func TestLaunchRehearsalSchemas(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	schemas := document["components"].(map[string]interface{})["schemas"].(map[string]interface{})
	request := schemas["LaunchRehearsalRequest"].(map[string]interface{})
	assertStrictLaunchRehearsalSchema(t, "LaunchRehearsalRequest", request, []string{"operationId", "mode"})
	requestProperties := request["properties"].(map[string]interface{})
	if requestProperties["operationId"].(map[string]interface{})["type"] != "string" {
		t.Error("LaunchRehearsalRequest.operationId must be a string")
	}
	assertLaunchEnum(t, "LaunchRehearsalRequest.mode", requestProperties["mode"].(map[string]interface{})["enum"], []string{"healthy", "failed-canary", "failed-route", "stale", "interrupted"})

	result := schemas["LaunchRehearsalResult"].(map[string]interface{})
	resultFields := []string{"reviewId", "operationId", "revision", "mode", "status", "activeRevision", "observations", "verification", "events", "updatedAt"}
	assertStrictLaunchRehearsalSchema(t, "LaunchRehearsalResult", result, resultFields)
	resultProperties := result["properties"].(map[string]interface{})
	for _, field := range []string{"reviewId", "operationId", "revision", "mode", "status", "activeRevision", "updatedAt"} {
		if resultProperties[field].(map[string]interface{})["type"] != "string" {
			t.Errorf("LaunchRehearsalResult.%s must be a string", field)
		}
	}
	assertLaunchEnum(t, "LaunchRehearsalResult.mode", resultProperties["mode"].(map[string]interface{})["enum"], []string{"healthy", "failed-canary", "failed-route", "stale", "interrupted"})
	assertLaunchEnum(t, "LaunchRehearsalResult.status", resultProperties["status"].(map[string]interface{})["enum"], []string{"verified", "rolled-back", "blocked", "interrupted"})
	assertStringArray(t, "LaunchRehearsalResult.events", resultProperties["events"].(map[string]interface{}))
	if resultProperties["observations"].(map[string]interface{})["items"].(map[string]interface{})["$ref"] != "#/components/schemas/LaunchRehearsalObservation" {
		t.Error("LaunchRehearsalResult.observations must contain LaunchRehearsalObservation")
	}
	if resultProperties["verification"].(map[string]interface{})["$ref"] != "#/components/schemas/LaunchRehearsalVerification" {
		t.Error("LaunchRehearsalResult.verification must use LaunchRehearsalVerification")
	}

	observation := schemas["LaunchRehearsalObservation"].(map[string]interface{})
	assertStrictLaunchRehearsalSchema(t, "LaunchRehearsalObservation", observation, []string{"name", "revision", "signal", "result", "observedAt"})
	observationProperties := observation["properties"].(map[string]interface{})
	for _, field := range []string{"name", "revision", "signal", "result", "observedAt"} {
		if observationProperties[field].(map[string]interface{})["type"] != "string" {
			t.Errorf("LaunchRehearsalObservation.%s must be a string", field)
		}
	}
	assertLaunchEnum(t, "LaunchRehearsalObservation.signal", observationProperties["signal"].(map[string]interface{})["enum"], []string{"route", "canary"})
	assertLaunchEnum(t, "LaunchRehearsalObservation.result", observationProperties["result"].(map[string]interface{})["enum"], []string{"pass", "fail"})

	verification := schemas["LaunchRehearsalVerification"].(map[string]interface{})
	assertStrictLaunchRehearsalSchema(t, "LaunchRehearsalVerification", verification, []string{"status", "findings"})
	verificationProperties := verification["properties"].(map[string]interface{})
	if verificationProperties["status"].(map[string]interface{})["type"] != "string" {
		t.Error("LaunchRehearsalVerification.status must be a string")
	}
	assertLaunchEnum(t, "LaunchRehearsalVerification.status", verificationProperties["status"].(map[string]interface{})["enum"], []string{"verified", "failed", "unknown"})
	if verificationProperties["findings"].(map[string]interface{})["type"] != "array" {
		t.Error("LaunchRehearsalVerification.findings must be an array")
	}
	if verificationProperties["findings"].(map[string]interface{})["items"].(map[string]interface{})["$ref"] != "#/components/schemas/LaunchRehearsalFinding" {
		t.Error("LaunchRehearsalVerification.findings must contain LaunchRehearsalFinding")
	}

	finding := schemas["LaunchRehearsalFinding"].(map[string]interface{})
	assertStrictLaunchRehearsalSchema(t, "LaunchRehearsalFinding", finding, []string{"code", "severity", "message", "action"})
	for field, property := range finding["properties"].(map[string]interface{}) {
		if property.(map[string]interface{})["type"] != "string" {
			t.Errorf("LaunchRehearsalFinding.%s must be a string", field)
		}
	}
}

func assertStrictLaunchRehearsalSchema(t *testing.T, name string, schema map[string]interface{}, fields []string) {
	t.Helper()
	if schema["additionalProperties"] != false {
		t.Errorf("%s must reject unknown fields", name)
	}
	assertLaunchRequiredFields(t, name, schema, fields)
	if properties := schema["properties"].(map[string]interface{}); len(properties) != len(fields) {
		t.Errorf("%s properties = %v, want exactly %v", name, properties, fields)
	}
}

func assertStringArray(t *testing.T, name string, schema map[string]interface{}) {
	t.Helper()
	if schema["type"] != "array" || schema["items"].(map[string]interface{})["type"] != "string" {
		t.Errorf("%s must be an array of strings", name)
	}
}
