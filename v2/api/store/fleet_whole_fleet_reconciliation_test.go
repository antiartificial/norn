package store

import (
	"encoding/json"
	"strings"
	"testing"

	"norn/v2/api/fleet"
	"norn/v2/api/model"
)

func TestWholeFleetCheckpointMatchesOnlyWholeFleetPlan(t *testing.T) {
	const planID = "11111111-1111-4111-8111-111111111111"
	const attemptID = "22222222-2222-4222-8222-222222222222"
	commit := strings.Repeat("a", 40)
	planSHA := strings.Repeat("b", 64)
	counts := map[string]int{
		"digitalocean_database_cluster": 1, "digitalocean_droplet": 7,
		"digitalocean_firewall": 0, "digitalocean_loadbalancer": 0,
		"digitalocean_project": 0, "digitalocean_vpc": 0,
		"digitalocean_vpc_peering": 0,
	}
	ids := map[string][]string{}
	for kind := range counts {
		ids[kind] = []string{}
	}
	ids["digitalocean_database_cluster"] = []string{"db-1"}
	ids["digitalocean_droplet"] = []string{"100", "101", "102", "103", "104", "105", "106"}
	pre := &fleet.ProtectedFleetApplyPrestate{
		ProviderAccountUUID: "work-account",
		Spaces: fleet.ProtectedApplyStateSpaces{
			Bucket: "norn-work-fleet-state", Key: "staging/nyc3/terraform.tfstate",
			Lineage: "33333333-3333-4333-8333-333333333333",
			Serial:  24, VersionID: "before", RawSHA256: strings.Repeat("c", 64),
		},
		ProviderInventorySHA256: strings.Repeat("d", 64),
		TopologyApprovalSHA256:  strings.Repeat("e", 64),
	}
	postSpaces := pre.Spaces
	postSpaces.Serial, postSpaces.VersionID, postSpaces.RawSHA256 = 27, "after", strings.Repeat("f", 64)
	post := &fleet.ObservedProtectedFleetApplyPoststate{
		ProviderAccountUUID: "work-account", Spaces: postSpaces,
		ProviderInventorySHA256: strings.Repeat("0", 64), ResourceIDs: ids,
	}
	rule := &fleet.ProtectedFleetApplyRule{StateChange: "write", ExpectedCounts: counts}
	intent, err := fleet.BuildProtectedFleetApplyTerminalIntent(pre, rule, post, planID, attemptID, commit, planSHA)
	if err != nil {
		t.Fatal(err)
	}
	planBytes, err := json.Marshal(fleet.CapacityPlan{
		ProtectedFleetApplyPrestate: pre, ProtectedFleetApplyRule: rule,
	})
	if err != nil {
		t.Fatal(err)
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(planBytes, &payload); err != nil {
		t.Fatal(err)
	}
	payload["action"] = "scale"
	payload["current"] = map[string]interface{}{"desired": 0}
	payload["proposed"] = map[string]interface{}{"desired": 3}
	plan := &model.Operation{ID: planID, Payload: payload}
	request := fleet.ReconciliationRequest{
		Phase: "postchange_verified", Status: "succeeded",
		AttemptID: attemptID, CommitSHA: commit, PlanSHA256: planSHA,
		ObservedProtectedFleetApplyPoststate: post,
		ProtectedFleetApplyTerminalDigest:    intent.CanonicalDigest,
	}
	existing := []model.Operation{{Status: model.OperationSucceeded,
		Payload: map[string]interface{}{
			"phase": "readiness_verified", "commitSha": commit, "planSha256": planSHA,
		}}}
	if err := ValidateFleetReconciliationAdmissionTransition(plan, existing, request); err != nil {
		t.Fatalf("whole-fleet checkpoint rejected: %v", err)
	}
	request.ProtectedFleetApplyTerminalDigest = "sha256:" + strings.Repeat("9", 64)
	if err := ValidateFleetReconciliationAdmissionTransition(plan, existing, request); err == nil {
		t.Fatal("wrong whole-fleet digest accepted")
	}
	request.ProtectedFleetApplyTerminalDigest = intent.CanonicalDigest
	plan.Payload["protectedFleetApplyRule"] = nil
	if err := ValidateFleetReconciliationAdmissionTransition(plan, existing, request); err == nil {
		t.Fatal("partial whole-fleet plan accepted")
	}
}
