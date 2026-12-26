package operator

import (
	"strings"
	"testing"
)

func TestLifecyclePlanReviewDistinguishesActionsUnknownsAndSensitiveOutputs(t *testing.T) {
	plan := Plan{ResourceReviewSHA256: strings.Repeat("a", 64)}
	base := LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: plan.ResourceReviewSHA256,
		Action: Change, PlanRunID: 123, VerificationAttemptID: "01234567-89ab-4cde-8123-456789abcdef", Outcome: "changes", Resources: []LifecycleResourceChange{{Address: "digitalocean_database_cluster.main", Type: "digitalocean_database_cluster", Change: "update", BeforeID: "db-1", AfterID: "db-1"}},
		Outputs: []LifecycleReviewOutput{{Name: "password", Sensitive: true}}, DatabaseAddresses: []string{"digitalocean_database_cluster.main"}}
	if err := base.Validate(plan, Change); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*LifecyclePlanReview){
		"missing database scope": func(r *LifecyclePlanReview) { r.DatabaseAddresses = []string{} },
		"leaked secret": func(r *LifecyclePlanReview) {
			r.Outputs = []LifecycleReviewOutput{{Name: "password", Sensitive: true, BeforeJSON: `"secret"`}}
		},
		"update changes identity": func(r *LifecyclePlanReview) {
			r.Resources = []LifecycleResourceChange{{Address: "digitalocean_database_cluster.main", Type: "digitalocean_database_cluster", Change: "update", BeforeID: "one", AfterID: "two"}}
		},
		"outcome hides changes": func(r *LifecyclePlanReview) { r.Outcome = "no_changes" },
		"different action":      func(r *LifecyclePlanReview) { r.Action = Install },
	} {
		t.Run(name, func(t *testing.T) {
			value := base
			mutate(&value)
			if value.Validate(plan, Change) == nil {
				t.Fatal("invalid review accepted")
			}
		})
	}
	for _, action := range []Action{Install, Change, Refresh, Teardown} {
		noop := LifecyclePlanReview{SchemaVersion: base.SchemaVersion, ReviewSHA256: base.ReviewSHA256, Action: action, PlanRunID: 123, VerificationAttemptID: base.VerificationAttemptID, Outcome: "no_changes",
			Resources: []LifecycleResourceChange{}, Outputs: []LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
		if err := noop.Validate(plan, action); err != nil {
			t.Fatalf("%s no-op: %v", action, err)
		}
		unknown := noop
		unknown.Outcome = "unknown"
		unknown.Resources = []LifecycleResourceChange{{Address: "node.main", Type: "digitalocean_droplet", Change: "unknown"}}
		if err := unknown.Validate(plan, action); err != nil {
			t.Fatalf("%s unknown: %v", action, err)
		}
	}
	refresh := base
	refresh.Action = Refresh
	if refresh.Validate(plan, Refresh) == nil {
		t.Fatal("provider mutation accepted in refresh review")
	}
	teardown := base
	teardown.Action = Teardown
	if teardown.Validate(plan, Teardown) == nil {
		t.Fatal("update accepted in teardown review")
	}
	install := base
	install.Action = Install
	install.Resources = []LifecycleResourceChange{{Address: "digitalocean_database_cluster.main", Type: "digitalocean_database_cluster", Change: "delete", BeforeID: "db-1"}}
	if install.Validate(plan, Install) == nil {
		t.Fatal("delete accepted in install review")
	}
}

func TestLifecyclePlanReviewUnknownOutputIsNotPresentedAsKnown(t *testing.T) {
	plan := Plan{ResourceReviewSHA256: strings.Repeat("a", 64)}
	r := LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: plan.ResourceReviewSHA256, Action: Install, PlanRunID: 123, VerificationAttemptID: "01234567-89ab-4cde-8123-456789abcdef", Outcome: "unknown", Resources: []LifecycleResourceChange{}, Outputs: []LifecycleReviewOutput{{Name: "endpoint", BeforeJSON: "null", AfterUnknown: true}}, DatabaseAddresses: []string{}}
	if err := r.Validate(plan, Install); err != nil {
		t.Fatal(err)
	}
	r.Outcome = "changes"
	if r.Validate(plan, Install) == nil {
		t.Fatal("unknown output hidden by changes outcome")
	}
	r.Outcome = "unknown"
	r.Outputs[0].AfterJSON = `"invented"`
	if r.Validate(plan, Install) == nil {
		t.Fatal("unknown output presented as known")
	}
}

func TestLifecycleTopologyReviewRejectsUnsafeAndMalformedDetails(t *testing.T) {
	plan := Plan{ResourceReviewSHA256: "review"}
	review := LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: "review", Action: Change, PlanRunID: 1, VerificationAttemptID: "01234567-89ab-4cde-8123-456789abcdef", Outcome: "changes", Resources: []LifecycleResourceChange{{Address: "digitalocean_droplet.example", Type: "digitalocean_droplet", Change: "update", BeforeID: "1", AfterID: "1", TopologyDetails: []LifecycleTopologyDetail{{Field: "size", BeforeJSON: `"small"`, AfterJSON: `"large"`}}}}, Outputs: []LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
	if err := review.Validate(plan, Change); err != nil {
		t.Fatalf("valid detail: %v", err)
	}
	for name, detail := range map[string]LifecycleTopologyDetail{
		"unsupported field":  {Field: "user_data", BeforeJSON: `"secret"`, AfterJSON: `"secret"`},
		"object value":       {Field: "size", BeforeJSON: `{"secret":"x"}`, AfterJSON: `"large"`},
		"unknown with value": {Field: "size", BeforeJSON: `"small"`, AfterJSON: `"large"`, AfterUnknown: true},
		"invalid json":       {Field: "size", BeforeJSON: `bad`, AfterJSON: `"large"`},
	} {
		t.Run(name, func(t *testing.T) {
			copy := review
			copy.Resources = append([]LifecycleResourceChange(nil), review.Resources...)
			copy.Resources[0].TopologyDetails = []LifecycleTopologyDetail{detail}
			if copy.Validate(plan, Change) == nil {
				t.Fatal("invalid detail accepted")
			}
		})
	}
}
