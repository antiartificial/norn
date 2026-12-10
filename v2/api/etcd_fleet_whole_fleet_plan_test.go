package main

import (
	"strings"
	"testing"

	"norn/v2/api/fleet"
)

func TestEtcdCapacityPlanKeepsWholeFleetTerminalAuthority(t *testing.T) {
	counts := map[string]int{
		"digitalocean_database_cluster": 1,
		"digitalocean_droplet":          7,
		"digitalocean_firewall":         0,
		"digitalocean_loadbalancer":     0,
		"digitalocean_project":          0,
		"digitalocean_vpc":              0,
		"digitalocean_vpc_peering":      0,
	}
	pre := &fleet.ProtectedFleetApplyPrestate{
		ProviderAccountUUID: "work-account",
		Spaces: fleet.ProtectedApplyStateSpaces{
			Bucket: "norn-work-fleet-state", Key: "staging/nyc3/terraform.tfstate",
			Lineage: "11111111-1111-4111-8111-111111111111",
			Serial:  24, VersionID: "before", RawSHA256: strings.Repeat("a", 64),
		},
		ProviderInventorySHA256: strings.Repeat("b", 64),
		TopologyApprovalSHA256:  strings.Repeat("c", 64),
	}
	pool := fleet.NodePool{Size: "small", Min: 0, Desired: 0, Max: 3}
	inventory := &fleet.Inventory{
		Digest:   "sha256:source",
		Document: &fleet.Document{Cluster: fleet.Cluster{Name: "staging"}},
	}
	desired := 3
	plan, err := buildEtcdCapacityPlan(inventory, "control", pool,
		fleet.PlanRequest{Desired: &desired,
			ProtectedFleetApplyPrestate: pre,
			ProtectedFleetApplyRule: &fleet.ProtectedFleetApplyRule{
				StateChange: "write", ExpectedCounts: counts,
			}}, "audit-key")
	if err != nil {
		t.Fatalf("whole-fleet plan rejected: %v", err)
	}
	if plan.ProtectedApplyPrestate != nil || plan.ProtectedApplyTransitionRule != nil ||
		plan.ProtectedFleetApplyPrestate.TopologyApprovalSHA256 != strings.Repeat("c", 64) ||
		plan.ProtectedFleetApplyRule.ExpectedCounts["digitalocean_droplet"] != 7 {
		t.Fatal("whole-fleet authority did not survive plan construction")
	}
}
