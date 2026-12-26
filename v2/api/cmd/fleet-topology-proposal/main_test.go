package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"norn/v2/api/fleet"
)

const source = `apiVersion: norn.dev/fleet/v1
kind: Cluster
cluster: {name: example, provider: digitalocean, region: nyc3}
nodePools:
  app:
    size: s-2vcpu-4gb
    min: 2
    desired: 2
    max: 3
    labels: {workload: app}
    replacement: {strategy: rolling}
`

func TestDraftProtocol(t *testing.T) {
	desired := 3
	input, _ := json.Marshal(request{Source: []byte(source), SourceDigest: fleet.Digest([]byte(source)), Pool: "app", Desired: &desired})
	var output bytes.Buffer
	if err := run(bytes.NewReader(input), &output); err != nil {
		t.Fatal(err)
	}
	var result response
	if err := json.Unmarshal(output.Bytes(), &result); err != nil || result.SchemaVersion != "norn.fleet-topology-proposal/v1" || result.AuthorizesApply || result.AuthorizesPlan || result.SourceDigest != fleet.Digest([]byte(source)) || result.ResultDigest != fleet.Digest(result.Document) || len(result.Changes) != 1 {
		t.Fatalf("response differs: %v %#v", err, result)
	}
}
func TestRejectMalformedOrOversizedRequests(t *testing.T) {
	for _, raw := range []string{`{"unknown":true}`, `{} {}`, strings.Repeat(" ", 2*1024*1024+1), `{"source":"!!!"}`} {
		var output bytes.Buffer
		if run(strings.NewReader(raw), &output) == nil || output.Len() != 0 {
			t.Fatal("invalid request accepted")
		}
	}
}
