package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestLifecycleTerminalEvidenceCompatibility(t *testing.T) {
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for _, tc := range []struct {
		name, fields string
		valid        bool
	}{
		{"legacy", "", true},
		{"complete", fmt.Sprintf(`,"postVersion":4,"firstProviderZeroSha256":%q,"secondProviderZeroSha256":%q`, first, second), true},
		{"partial", `,"postVersion":4`, false},
		{"same observation", fmt.Sprintf(`,"postVersion":4,"firstProviderZeroSha256":%q,"secondProviderZeroSha256":%q`, first, first), false},
		{"bad format version", fmt.Sprintf(`,"postVersion":0,"firstProviderZeroSha256":%q,"secondProviderZeroSha256":%q`, first, second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"schemaVersion":"norn.fleet-lifecycle-operation/v1","id":"operation","targetId":"target","action":"reconcile_external_removal","phase":"planned","revision":2,"effectStart":{"status":"poststate_verified","recordedAt":"now","fenceGeneration":3,"authorityEpoch":2},"terminalObservation":{"recordedAt":"now","postLineage":"lineage","postSerial":4,"postBackendVersionId":"v2","postStateSha256":"state","terminalEvidenceSha256":"evidence","receiptReleasesFence":false,"protectedDestroyPerformed":false` + tc.fields + `}}`
			var operation FleetLifecycleOperation
			if err := json.Unmarshal([]byte(raw), &operation); err != nil {
				t.Fatal(err)
			}
			if got := validLifecycleEvidence(operation); got != tc.valid {
				t.Fatalf("valid=%v, want %v", got, tc.valid)
			}
		})
	}
}
