package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDraftRevisionRequestEvidenceRejectsMismatches(t *testing.T) {
	old, draft, next := "01234567-89ab-4cde-8123-456789abcdef", "11234567-89ab-4cde-8123-456789abcdef", "21234567-89ab-4cde-8123-456789abcdef"
	binding := &FleetDraftRevisionRequestBinding{Draft: &FleetTopologyDraft{OperationID: old, DraftID: draft, TargetID: stagingTopologyTarget, ResultDigest: "sha256:" + strings.Repeat("a", 64)}, Successor: &FleetLifecycleOperation{ID: next, SourceCommit: strings.Repeat("b", 40)}}
	value := map[string]any{"schemaVersion": "norn.fleet-lifecycle-draft-revision-request/v1", "predecessorId": old, "draftId": draft, "successorId": next, "targetId": stagingTopologyTarget, "sourceCommit": binding.Successor.SourceCommit, "documentDigest": binding.Draft.ResultDigest, "requestedBy": "operator", "requestedAt": "2026-12-23T12:00:00Z", "authorizesPlan": false, "authorizesApply": false, "releasesFence": false}
	encode := func() []byte { b, _ := json.Marshal(value); return b }
	if _, err := decodeDraftRevisionRequest(encode(), binding); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		key string
		bad any
	}{{"documentDigest", "sha256:" + strings.Repeat("0", 64)}, {"successorId", old}, {"authorizesApply", true}, {"releasesFence", nil}, {"extra", true}} {
		t.Run(tc.key, func(t *testing.T) {
			v, exists := value[tc.key]
			value[tc.key] = tc.bad
			defer func() {
				if exists {
					value[tc.key] = v
				} else {
					delete(value, tc.key)
				}
			}()
			if _, err := decodeDraftRevisionRequest(encode(), binding); err == nil {
				t.Fatal("invalid evidence accepted")
			}
		})
	}
	raw := encode()
	raw = append(raw[:len(raw)-1], []byte(`,"authorizesApply":false}`)...)
	if _, err := decodeDraftRevisionRequest(raw, binding); err == nil {
		t.Fatal("duplicate key accepted")
	}
}
