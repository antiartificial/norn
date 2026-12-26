package etcdstore

import (
	"encoding/json"
	"strings"
	"testing"

	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func TestLifecycleChallengeBindsInitializedSourceManifest(t *testing.T) {
	legacy := LifecycleApprovalBinding{SchemaVersion: "norn.fleet-lifecycle-approval-binding/v1", Plan: operator.Plan{}}
	legacyBytes, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacyBytes), "sourceManifestSha256") {
		t.Fatal("legacy approval binding encoding changed")
	}
	first := legacy
	first.Plan.SourceManifestSHA256 = strings.Repeat("a", 64)
	second := first
	second.Plan.SourceManifestSHA256 = strings.Repeat("b", 64)
	one, err := lifecycleApprovalBindingDigest(first)
	if err != nil {
		t.Fatal(err)
	}
	two, err := lifecycleApprovalBindingDigest(second)
	if err != nil {
		t.Fatal(err)
	}
	if one == two {
		t.Fatal("approval challenge did not bind the initialized source")
	}
}

func TestReviewedLifecycleAdmissionRequiresManifestInSignedChallenge(t *testing.T) {
	hash := strings.Repeat("a", 64)
	reservation := ReviewedLifecycleReservation{OperationID: "op", TargetID: "target", PlanDigest: hash, ChallengeSHA256: hash, ReviewRunID: 1, FenceGeneration: 1, AuthorityEpoch: 1}
	binding := ReviewedLifecycleExecutionBinding{SchemaVersion: "norn.lifecycle-admission/v1", OperationID: "op", TargetID: "target", Account: "account", Backend: "bucket/state", Action: operator.Refresh, SourceCommit: "source", PlanDigest: hash, ChallengeSHA256: hash, ReviewRunID: 1, FenceGeneration: 1, AuthorityEpoch: 1, HostID: "host", InvocationID: "invocation", WriterKeySHA256: hash}
	challenge := LifecycleApprovalChallenge{Binding: LifecycleApprovalBinding{Target: lifecycle.TargetIdentity{ProviderAccount: "account", StateBackend: "s3://bucket/state"}, Action: operator.Refresh, SourceCommit: "source"}}
	if reviewedLifecycleBindingMatches(binding, reservation, challenge) {
		t.Fatal("legacy challenge admitted a new effect")
	}
	challenge.Binding.Plan.SourceManifestSHA256 = "invalid"
	if reviewedLifecycleBindingMatches(binding, reservation, challenge) {
		t.Fatal("invalid source manifest admitted")
	}
	challenge.Binding.Plan.SourceManifestSHA256 = hash
	if !reviewedLifecycleBindingMatches(binding, reservation, challenge) {
		t.Fatal("reviewed source manifest refused")
	}
	challenge.Binding.Plan.TeardownOverlaySHA256 = hash
	if reviewedLifecycleBindingMatches(binding, reservation, challenge) {
		t.Fatal("unqualified overlay accepted for effect start")
	}
}

func TestLifecycleChallengeBindsTeardownOverlay(t *testing.T) {
	first := LifecycleApprovalBinding{SchemaVersion: "norn.fleet-lifecycle-approval-binding/v1", Plan: operator.Plan{}}
	legacy, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(legacy), "teardownOverlaySha256") {
		t.Fatal("legacy binding changed")
	}
	first.Plan.TeardownOverlaySHA256 = strings.Repeat("a", 64)
	second := first
	second.Plan.TeardownOverlaySHA256 = strings.Repeat("b", 64)
	one, err := lifecycleApprovalBindingDigest(first)
	if err != nil {
		t.Fatal(err)
	}
	two, err := lifecycleApprovalBindingDigest(second)
	if err != nil {
		t.Fatal(err)
	}
	if one == two {
		t.Fatal("approval did not bind teardown overlay")
	}
}
