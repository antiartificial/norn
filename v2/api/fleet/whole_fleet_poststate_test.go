package fleet

import (
	"strings"
	"testing"
)

func wholeFleetFixture() (*ProtectedFleetApplyPrestate, *ProtectedFleetApplyRule, *ObservedProtectedFleetApplyPoststate) {
	ids := map[string][]string{}
	counts := map[string]int{}
	for _, kind := range fleetResourceTypes {
		ids[kind] = []string{}
		counts[kind] = 0
	}
	ids["digitalocean_droplet"] = []string{"100", "101", "102", "103", "104", "105", "106"}
	ids["digitalocean_database_cluster"] = []string{"db-1"}
	counts["digitalocean_droplet"] = 7
	counts["digitalocean_database_cluster"] = 1
	spaces := ProtectedApplyStateSpaces{
		Bucket: "norn-work-fleet-state", Key: "staging/nyc3/terraform.tfstate",
		Lineage: "11111111-1111-4111-8111-111111111111",
		Serial:  24, VersionID: "before", RawSHA256: strings.Repeat("a", 64),
	}
	pre := &ProtectedFleetApplyPrestate{
		ProviderAccountUUID: "work-account", Spaces: spaces,
		ProviderInventorySHA256: strings.Repeat("b", 64),
		TopologyApprovalSHA256:  strings.Repeat("c", 64),
	}
	spaces.Serial, spaces.VersionID, spaces.RawSHA256 = 27, "after", strings.Repeat("d", 64)
	post := &ObservedProtectedFleetApplyPoststate{
		ProviderAccountUUID: "work-account", Spaces: spaces,
		ProviderInventorySHA256: strings.Repeat("e", 64), ResourceIDs: ids,
	}
	return pre, &ProtectedFleetApplyRule{StateChange: "write", ExpectedCounts: counts}, post
}

func TestProtectedFleetApplyTerminalBindsWholeTopologyAndAttempt(t *testing.T) {
	pre, rule, post := wholeFleetFixture()
	first, err := BuildProtectedFleetApplyTerminalIntent(
		pre, rule, post,
		"22222222-2222-4222-8222-222222222222",
		"33333333-3333-4333-8333-333333333333",
		strings.Repeat("f", 40), strings.Repeat("0", 64))
	if err != nil || !first.Valid() {
		t.Fatalf("whole-fleet terminal intent rejected: %v", err)
	}
	// Python's protected_fleet_apply_poststate._canonical computes this digest
	// for the same fixture, including nested struct order and resource ID maps.
	const pythonGolden = "sha256:57b9dbd2a62134b820d2e5c4387d8a2b7f5b376e490c4dc2a79722a22056ada3"
	if first.CanonicalDigest != pythonGolden {
		t.Fatalf("whole-fleet digest = %s, Python golden = %s", first.CanonicalDigest, pythonGolden)
	}
	second, err := BuildProtectedFleetApplyTerminalIntent(
		pre, rule, post, first.PlanID,
		"44444444-4444-4444-8444-444444444444",
		first.SourceCommit, first.PlanSHA256)
	if err != nil || first.CanonicalDigest == second.CanonicalDigest {
		t.Fatal("terminal digest did not bind exact attempt")
	}
	first.ObservedPoststate.ResourceIDs["digitalocean_droplet"][0] = "099"
	if first.Valid() {
		t.Fatal("terminal digest accepted a changed provider ID")
	}
}

func TestProtectedFleetApplyTransitionRejectsPartialOrAmbiguousFleet(t *testing.T) {
	pre, rule, post := wholeFleetFixture()
	post.ResourceIDs["digitalocean_droplet"] = post.ResourceIDs["digitalocean_droplet"][:6]
	if ValidateProtectedFleetApplyTransition(pre, rule, post) == nil {
		t.Fatal("partial seven-node create was accepted")
	}
	_, rule, post = wholeFleetFixture()
	post.ResourceIDs["digitalocean_droplet"][1] = post.ResourceIDs["digitalocean_droplet"][0]
	if ValidateProtectedFleetApplyTransition(pre, rule, post) == nil {
		t.Fatal("duplicate provider ID was accepted")
	}
	_, rule, post = wholeFleetFixture()
	delete(rule.ExpectedCounts, "digitalocean_database_cluster")
	if ValidateProtectedFleetApplyTransition(pre, rule, post) == nil {
		t.Fatal("incomplete expected counts were accepted")
	}
	_, rule, post = wholeFleetFixture()
	post.Spaces.Serial = pre.Spaces.Serial
	if ValidateProtectedFleetApplyTransition(pre, rule, post) == nil {
		t.Fatal("unchanged backend serial was accepted")
	}
}

func TestPlanRequestCannotMixTerminalForms(t *testing.T) {
	pre, rule, _ := wholeFleetFixture()
	request := PlanRequest{ProtectedFleetApplyPrestate: pre, ProtectedFleetApplyRule: rule}
	if form, err := request.ProtectedTerminalForm(); err != nil || form != "whole-fleet" {
		t.Fatalf("whole-fleet plan form=%q err=%v", form, err)
	}
	request.ProtectedApplyPrestate = &ProtectedApplyPrestate{}
	request.ProtectedApplyTransitionRule = &ProtectedApplyTransitionRule{}
	if _, err := request.ProtectedTerminalForm(); err == nil {
		t.Fatal("mixed single-target and whole-fleet plan was accepted")
	}
	request.ProtectedApplyPrestate, request.ProtectedApplyTransitionRule = nil, nil
	request.ProtectedFleetApplyRule = nil
	if _, err := request.ProtectedTerminalForm(); err == nil {
		t.Fatal("partial whole-fleet plan was accepted")
	}
}
