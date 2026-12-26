package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLifecyclePlanPreservesInitializedSourceManifest(t *testing.T) {
	const prefix = `{"plan":{"digest":"plan","account":"account","sourceCommit":"source","databaseScopeSha256":"db","resourceReviewSha256":"review","state":{"lineage":"lineage","serial":1,"backendVersion":"v1","snapshotSha256":"state"}`
	for _, manifest := range []string{"", strings.Repeat("c", 64), "invalid"} {
		input := prefix
		if manifest != "" {
			input += `,"sourceManifestSha256":"` + manifest + `"`
		}
		input += "}}"
		var record FleetLifecycleOperation
		if err := json.Unmarshal([]byte(input), &record); err != nil {
			t.Fatal(err)
		}
		if record.Plan.SourceManifestSHA256 != manifest {
			t.Fatal("manifest was not retained")
		}
		if validLifecycleEvidence(record) != (manifest != "invalid") {
			t.Fatal("manifest validation differs")
		}
		raw, err := json.Marshal(record.Plan)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "sourceManifestSha256") != (manifest != "") {
			t.Fatal("legacy or manifest-bearing plan encoding differs")
		}
	}
}
