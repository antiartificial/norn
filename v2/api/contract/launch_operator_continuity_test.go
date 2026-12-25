package contract

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLaunchReviewListsShareM5SummaryContract(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	paths := document["paths"].(map[string]interface{})
	for _, path := range []string{"/api/v1/launch/reviews", "/api/v1/launch/inbox"} {
		operation := paths[path].(map[string]interface{})["get"].(map[string]interface{})
		responseSchema := operation["responses"].(map[string]interface{})["200"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
		if responseSchema["$ref"] != "#/components/schemas/LaunchReviewSummaryList" {
			t.Errorf("%s response schema = %v", path, responseSchema["$ref"])
		}
		description := strings.ToLower(operation["description"].(string))
		for _, required := range []string{"newest", "must not poll", "hidden", "no automatic writes", "review get", "actions"} {
			if !strings.Contains(description, required) {
				t.Errorf("%s description must state %q", path, required)
			}
		}
	}

	inbox := paths["/api/v1/launch/inbox"].(map[string]interface{})["get"].(map[string]interface{})
	inboxDescription := strings.ToLower(inbox["description"].(string))
	for _, required := range []string{"pending", "other operators", "independent admins", "not configured"} {
		if !strings.Contains(inboxDescription, required) {
			t.Errorf("inbox description must state %q", required)
		}
	}
	assertLaunchResponseCodes(t, "launch inbox", inbox, []string{"200", "403", "503"})

	schemas := document["components"].(map[string]interface{})["schemas"].(map[string]interface{})
	list := schemas["LaunchReviewSummaryList"].(map[string]interface{})
	assertStrictLaunchSchema(t, "LaunchReviewSummaryList", list, []string{"reviews"})
	reviews := list["properties"].(map[string]interface{})["reviews"].(map[string]interface{})
	if reviews["type"] != "array" || reviews["maxItems"] != 100 {
		t.Errorf("LaunchReviewSummaryList.reviews = %v, want array limited to 100", reviews)
	}
	if reviews["items"].(map[string]interface{})["$ref"] != "#/components/schemas/LaunchReviewSummary" {
		t.Error("LaunchReviewSummaryList.reviews must contain LaunchReviewSummary")
	}

	summary := schemas["LaunchReviewSummary"].(map[string]interface{})
	if summary["additionalProperties"] != false {
		t.Error("LaunchReviewSummary must reject unknown fields")
	}
	assertLaunchRequiredFields(t, "LaunchReviewSummary", summary, []string{"reviewId", "app", "environment", "revision", "status"})
	properties := summary["properties"].(map[string]interface{})
	assertLaunchEnum(t, "LaunchReviewSummary.status", properties["status"].(map[string]interface{})["enum"], []string{"draft", "pending", "approved", "rejected", "cancelled", "rehearsed", "unavailable"})
	assertLaunchEnum(t, "LaunchReviewSummary.rehearsalStatus", properties["rehearsalStatus"].(map[string]interface{})["enum"], []string{"verified", "rolled-back", "blocked", "interrupted"})
	for _, field := range []string{"requester", "rehearsalStatus", "activeRevision", "observedAt"} {
		if properties[field].(map[string]interface{})["type"] != "string" {
			t.Errorf("LaunchReviewSummary.%s must be a string", field)
		}
		if containsRequiredField(summary["required"].([]interface{}), field) {
			t.Errorf("LaunchReviewSummary.%s must remain optional", field)
		}
	}
	if properties["observedAt"].(map[string]interface{})["format"] != "date-time" {
		t.Error("LaunchReviewSummary.observedAt must use date-time format")
	}
}

func TestLaunchReviewHistoryM5Contract(t *testing.T) {
	var document map[string]interface{}
	if err := yaml.Unmarshal(controlV1, &document); err != nil {
		t.Fatal(err)
	}

	operation := document["paths"].(map[string]interface{})["/api/v1/launch/reviews/{id}/history"].(map[string]interface{})["get"].(map[string]interface{})
	if !hasRequiredLaunchParameter(operation["parameters"], "id", "path") {
		t.Error("launch review history must require the review id path parameter")
	}
	assertLaunchResponseCodes(t, "launch review history", operation, []string{"200", "403", "404", "503"})
	description := strings.ToLower(operation["description"].(string))
	for _, required := range []string{"100", "local simulation", "newest first", "owner", "independent admin", "no writes", "never observes deployed operations", "not configured"} {
		if !strings.Contains(description, required) {
			t.Errorf("history description must state %q", required)
		}
	}

	responseSchema := operation["responses"].(map[string]interface{})["200"].(map[string]interface{})["content"].(map[string]interface{})["application/json"].(map[string]interface{})["schema"].(map[string]interface{})
	if responseSchema["$ref"] != "#/components/schemas/LaunchRehearsalHistory" {
		t.Errorf("history response schema = %v", responseSchema["$ref"])
	}

	schema := document["components"].(map[string]interface{})["schemas"].(map[string]interface{})["LaunchRehearsalHistory"].(map[string]interface{})
	assertStrictLaunchSchema(t, "LaunchRehearsalHistory", schema, []string{"results"})
	results := schema["properties"].(map[string]interface{})["results"].(map[string]interface{})
	if results["type"] != "array" || results["maxItems"] != 100 {
		t.Errorf("LaunchRehearsalHistory.results = %v, want array limited to 100", results)
	}
	if results["items"].(map[string]interface{})["$ref"] != "#/components/schemas/LaunchRehearsalResult" {
		t.Error("LaunchRehearsalHistory.results must use the GET rehearsals item schema")
	}
}

func assertStrictLaunchSchema(t *testing.T, name string, schema map[string]interface{}, required []string) {
	t.Helper()
	if schema["additionalProperties"] != false {
		t.Errorf("%s must reject unknown fields", name)
	}
	assertLaunchRequiredFields(t, name, schema, required)
}

func assertLaunchResponseCodes(t *testing.T, name string, operation map[string]interface{}, want []string) {
	t.Helper()
	responses := operation["responses"].(map[string]interface{})
	for _, code := range want {
		if _, ok := responses[code]; !ok {
			t.Errorf("%s must define %s", name, code)
		}
	}
}
