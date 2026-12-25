package contract

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLaunchApprovalAndStatusPaths(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	paths := document["paths"].(map[string]interface{})
	actions := paths["/api/v1/launch/reviews/{id}/actions"].(map[string]interface{})["post"].(map[string]interface{})
	status := paths["/api/v1/launch/reviews/{id}/status"].(map[string]interface{})["get"].(map[string]interface{})

	if !hasRequiredLaunchParameter(actions["parameters"], "id", "path") {
		t.Error("launch review actions must require the review id path parameter")
	}
	if !hasRequiredLaunchParameter(actions["parameters"], "Idempotency-Key", "header") {
		t.Error("launch review actions must require Idempotency-Key")
	}
	if !hasRequiredLaunchParameter(status["parameters"], "id", "path") {
		t.Error("launch review status must require the review id path parameter")
	}

	wantReceipt := "#/components/schemas/LaunchReviewReceipt"
	for name, operation := range map[string]map[string]interface{}{"actions": actions, "status": status} {
		responses := operation["responses"].(map[string]interface{})
		response := responses["200"].(map[string]interface{})
		schema := response["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
		if schema["$ref"] != wantReceipt {
			t.Errorf("%s response schema = %v, want %s", name, schema["$ref"], wantReceipt)
		}
	}

	description := actions["description"].(string)
	for _, required := range []string{"self-approval is forbidden", "revalidate", "only when the review environment is local", "never enqueues work", "deploys anything"} {
		if !strings.Contains(description, required) {
			t.Errorf("launch action description must state %q", required)
		}
	}
	if !strings.Contains(status["description"].(string), "admin") {
		t.Error("launch review status must document independent admin read access")
	}
}

func TestLaunchApprovalRequestAndReceiptSchemas(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	schemas := document["components"].(map[string]interface{})["schemas"].(map[string]interface{})
	request := schemas["LaunchReviewActionRequest"].(map[string]interface{})
	if request["additionalProperties"] != false {
		t.Error("LaunchReviewActionRequest must reject unknown fields")
	}
	assertLaunchRequiredFields(t, "LaunchReviewActionRequest", request, []string{"action", "digest"})
	assertLaunchEnum(t, "LaunchReviewActionRequest.action", request["properties"].(map[string]interface{})["action"].(map[string]interface{})["enum"], []string{"request", "approve", "reject", "submit", "cancel"})

	receipt := schemas["LaunchReviewReceipt"].(map[string]interface{})
	if receipt["additionalProperties"] != false {
		t.Error("LaunchReviewReceipt must reject unknown fields")
	}
	assertLaunchRequiredFields(t, "LaunchReviewReceipt", receipt, []string{"reviewId", "digest", "status", "requester", "updatedAt"})
	properties := receipt["properties"].(map[string]interface{})
	assertLaunchEnum(t, "LaunchReviewReceipt.status", properties["status"].(map[string]interface{})["enum"], []string{"pending", "approved", "rejected", "rehearsed", "cancelled"})
	if properties["updatedAt"].(map[string]interface{})["format"] != "date-time" {
		t.Error("LaunchReviewReceipt.updatedAt must use the RFC3339 date-time format")
	}
	for _, field := range []string{"reviewId", "digest", "status", "requester", "decider", "operationId", "updatedAt"} {
		if properties[field].(map[string]interface{})["type"] != "string" {
			t.Errorf("LaunchReviewReceipt.%s must be a string", field)
		}
	}
}

func hasRequiredLaunchParameter(raw interface{}, name, location string) bool {
	parameters, _ := raw.([]interface{})
	for _, rawParameter := range parameters {
		parameter, _ := rawParameter.(map[string]interface{})
		if parameter["name"] == name && parameter["in"] == location && parameter["required"] == true {
			return true
		}
	}
	return false
}

func assertLaunchRequiredFields(t *testing.T, name string, schema map[string]interface{}, want []string) {
	t.Helper()
	required, _ := schema["required"].([]interface{})
	if len(required) != len(want) {
		t.Errorf("%s required fields = %v, want %v", name, required, want)
	}
	for _, field := range want {
		if !containsRequiredField(required, field) {
			t.Errorf("%s must require %s", name, field)
		}
	}
}

func assertLaunchEnum(t *testing.T, name string, raw interface{}, want []string) {
	t.Helper()
	values, _ := raw.([]interface{})
	if len(values) != len(want) {
		t.Errorf("%s = %v, want %v", name, values, want)
	}
	for _, value := range want {
		if !containsRequiredField(values, value) {
			t.Errorf("%s must include %s", name, value)
		}
	}
}
