package config

import (
	"strings"
	"testing"
)

func TestFleetLifecycleWorkloadPinsAreStrictAndDefaultOff(t *testing.T) {
	t.Setenv("NORN_FLEET_LIFECYCLE_WORKLOAD_TARGET_ID", "")
	t.Setenv("NORN_FLEET_LIFECYCLE_WORKLOAD_CONTRACT_SHA256", "")
	if Load().FleetLifecycleWorkloadPinsValid() {
		t.Fatal("workload observation pins enabled by default")
	}
	target := "tgt_" + strings.Repeat("a", 64)
	contract := strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, target, contract string
		valid                  bool
	}{
		{"exact", target, contract, true},
		{"missing target", "", contract, false},
		{"missing contract", target, "", false},
		{"short target", "tgt_" + strings.Repeat("a", 63), contract, false},
		{"upper target", "tgt_" + strings.Repeat("A", 64), contract, false},
		{"upper contract", target, strings.Repeat("B", 64), false},
		{"padded target", " " + target, contract, false},
		{"padded contract", target, contract + " ", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NORN_FLEET_LIFECYCLE_WORKLOAD_TARGET_ID", tc.target)
			t.Setenv("NORN_FLEET_LIFECYCLE_WORKLOAD_CONTRACT_SHA256", tc.contract)
			cfg := Load()
			if cfg.FleetLifecycleWorkloadTargetID != tc.target || cfg.FleetLifecycleWorkloadContractSHA256 != tc.contract {
				t.Fatal("workload pins were normalized")
			}
			if got := cfg.FleetLifecycleWorkloadPinsValid(); got != tc.valid {
				t.Fatalf("pins valid=%t want=%t", got, tc.valid)
			}
		})
	}
}
