package operator

import (
	"strings"
	"testing"
)

func TestExternalRemovalPlanReviewRejectsLeaksAndScopeChanges(t *testing.T) {
	plan := Plan{ResourceReviewSHA256: strings.Repeat("a", 64)}
	review := PlanReview{SchemaVersion: "norn.external-removal-plan-review/v1", ReviewSHA256: plan.ResourceReviewSHA256,
		Resources:         []ReviewResource{{Address: "db.main", Type: "digitalocean_database_cluster", ID: "db-1", Change: "state_forget_external_absence"}},
		Outputs:           []ReviewOutput{{Name: "endpoint", BeforeJSON: `"old"`, AfterJSON: `null`}, {Name: "secret", Sensitive: true}},
		DatabaseAddresses: []string{"db.main"}}
	if err := review.ValidateExternalRemovalReview(plan); err != nil {
		t.Fatal(err)
	}
	leak := review
	leak.Outputs = append([]ReviewOutput(nil), review.Outputs...)
	leak.Outputs[1].BeforeJSON = `"secret"`
	if leak.ValidateExternalRemovalReview(plan) == nil {
		t.Fatal("sensitive value accepted")
	}
	mismatch := review
	mismatch.DatabaseAddresses = []string{}
	if mismatch.ValidateExternalRemovalReview(plan) == nil {
		t.Fatal("incomplete database scope accepted")
	}
	invalid := review
	invalid.ReviewSHA256 = strings.Repeat("b", 64)
	if invalid.ValidateExternalRemovalReview(plan) == nil {
		t.Fatal("different review digest accepted")
	}
	unknown := review
	unknown.Resources = append([]ReviewResource(nil), review.Resources...)
	unknown.Resources[0].Type = "unmodeled"
	if unknown.ValidateExternalRemovalReview(plan) == nil {
		t.Fatal("unmodeled resource accepted")
	}
}
