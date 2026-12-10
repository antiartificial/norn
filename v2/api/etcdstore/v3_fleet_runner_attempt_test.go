package etcdstore

import (
	"strings"
	"testing"

	"norn/v2/api/fleet"
)

func TestFleetTerminalPlanRequiresCompleteProtectedPrestatePair(t *testing.T) {
	spaces := fleet.ProtectedApplyStateSpaces{Bucket: "bucket", Key: "key",
		Lineage: "lineage", Serial: 1, VersionID: "before", RawSHA256: strings.Repeat("a", 64)}
	prestate := &fleet.ProtectedApplyPrestate{ProviderAccountUUID: "account",
		ProviderTargetID: "target", ProviderTargetState: "absent", Spaces: spaces}
	rule := &fleet.ProtectedApplyTransitionRule{ProviderTargetState: "present", StateChange: "write"}
	counts := map[string]int{
		"digitalocean_database_cluster": 1, "digitalocean_droplet": 7,
		"digitalocean_firewall": 0, "digitalocean_loadbalancer": 0,
		"digitalocean_project": 0, "digitalocean_vpc": 0, "digitalocean_vpc_peering": 0,
	}
	wholePre := &fleet.ProtectedFleetApplyPrestate{ProviderAccountUUID: "account",
		Spaces: spaces, ProviderInventorySHA256: strings.Repeat("b", 64),
		TopologyApprovalSHA256: strings.Repeat("c", 64)}
	wholeRule := &fleet.ProtectedFleetApplyRule{StateChange: "write", ExpectedCounts: counts}
	for name, plan := range map[string]fleet.CapacityPlan{
		"legacy":          {},
		"complete pair":   {ProtectedApplyPrestate: prestate, ProtectedApplyTransitionRule: rule},
		"whole fleet":     {ProtectedFleetApplyPrestate: wholePre, ProtectedFleetApplyRule: wholeRule},
		"mixed":           {ProtectedApplyPrestate: prestate, ProtectedApplyTransitionRule: rule, ProtectedFleetApplyPrestate: wholePre, ProtectedFleetApplyRule: wholeRule},
		"prestate only":   {ProtectedApplyPrestate: prestate},
		"transition only": {ProtectedApplyTransitionRule: rule},
	} {
		t.Run(name, func(t *testing.T) {
			hasPrestate, err := fleetTerminalPlanHasProtectedPrestate(plan)
			if name == "prestate only" || name == "transition only" || name == "mixed" {
				if err == nil {
					t.Fatal("partial protected plan was accepted as legacy")
				}
				return
			}
			if err != nil || hasPrestate != (name == "complete pair" || name == "whole fleet") {
				t.Fatalf("hasPrestate=%v err=%v", hasPrestate, err)
			}
		})
	}
}
