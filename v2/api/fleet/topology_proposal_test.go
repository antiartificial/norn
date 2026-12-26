package fleet

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

const proposalFixture = `apiVersion: norn.dev/fleet/v1
kind: Cluster
metadata:
  repository: example/fleet
  environment: staging
cluster:
  name: example
  provider: digitalocean
  region: nyc3
nodePools:
  control:
    size: s-2vcpu-4gb
    min: 3
    desired: 3
    max: 3
    labels:
      workload: control
    replacement:
      strategy: rolling
  app:
    # Keep this operator note.
    size: s-2vcpu-4gb
    min: 2
    desired: 2
    max: 3
    labels:
      workload: app
    replacement:
      strategy: rolling
`

func proposalInt(v int) *int { return &v }

func TestProposePoolEditPreservesUnselectedConfiguration(t *testing.T) {
	source := []byte(proposalFixture)
	result, err := ProposePoolEdit(source, Digest(source), PoolProposal{Pool: "app", Desired: proposalInt(3)})
	if err != nil {
		t.Fatal(err)
	}
	if result.AuthorizesApply || !reflect.DeepEqual(result.Changes, []PoolFieldChange{{Field: "desired", Before: 2, After: 3}}) {
		t.Fatal("proposal change summary or authorization differs")
	}
	before, _ := Parse(source)
	after, report := ParseAndValidate(result.Document)
	if !report.Valid || result.SourceDigest != Digest(source) || result.ResultDigest != Digest(result.Document) || result.ResultDigest == result.SourceDigest {
		t.Fatal("proposal digest or validation differs")
	}
	if after.NodePools["app"].Desired != 3 || !reflect.DeepEqual(after.NodePools["control"], before.NodePools["control"]) {
		t.Fatal("selected capacity or control pool changed")
	}
	if after.Metadata != before.Metadata || after.Cluster != before.Cluster || after.NodePools["app"].Labels["workload"] != "app" || !bytes.Contains(result.Document, []byte("Keep this operator note")) {
		t.Fatal("unselected configuration or comment changed")
	}
}

func TestProposePoolEditReportsOnlyChangedFieldsInStableOrder(t *testing.T) {
	source := []byte(proposalFixture)
	size := "s-4vcpu-8gb"
	result, err := ProposePoolEdit(source, Digest(source), PoolProposal{Pool: "app", Size: &size, Min: proposalInt(2), Desired: proposalInt(3), Max: proposalInt(4)})
	if err != nil {
		t.Fatal(err)
	}
	want := []PoolFieldChange{{Field: "size", Before: "s-2vcpu-4gb", After: size}, {Field: "desired", Before: 2, After: 3}, {Field: "max", Before: 3, After: 4}}
	if !reflect.DeepEqual(result.Changes, want) {
		t.Fatalf("changes = %#v", result.Changes)
	}
}

func TestProposePoolEditRejectsStaleUnsafeAndAmbiguousInputs(t *testing.T) {
	source := []byte(proposalFixture)
	cases := []struct {
		name   string
		src    []byte
		digest string
		change PoolProposal
	}{
		{"stale", source, "sha256:stale", PoolProposal{Pool: "app", Desired: proposalInt(3)}},
		{"unknown pool", source, Digest(source), PoolProposal{Pool: "missing", Desired: proposalInt(3)}},
		{"empty", source, Digest(source), PoolProposal{Pool: "app"}},
		{"no-op", source, Digest(source), PoolProposal{Pool: "app", Desired: proposalInt(2)}},
		{"bounds", source, Digest(source), PoolProposal{Pool: "app", Desired: proposalInt(4)}},
		{"quorum", source, Digest(source), PoolProposal{Pool: "control", Desired: proposalInt(2), Min: proposalInt(2)}},
	}
	anchored := []byte(strings.Replace(proposalFixture, "size: s-2vcpu-4gb", "size: &shared s-2vcpu-4gb", 1))
	cases = append(cases, struct {
		name   string
		src    []byte
		digest string
		change PoolProposal
	}{"anchor", anchored, Digest(anchored), PoolProposal{Pool: "app", Desired: proposalInt(3)}})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ProposePoolEdit(tc.src, tc.digest, tc.change); err == nil {
				t.Fatal("expected refusal")
			}
		})
	}
}
