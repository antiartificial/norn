package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func workloadObservationJSON() string {
	return `{"schemaVersion":"norn.fleet-lifecycle-workload-observation/v1","operationId":"operation","targetId":"target","planDigest":"` + strings.Repeat("a", 64) + `","postStateSha256":"` + strings.Repeat("b", 64) + `","terminalEvidenceSha256":"` + strings.Repeat("c", 64) + `","contractSha256":"` + strings.Repeat("d", 64) + `","observationSha256":"` + strings.Repeat("e", 64) + `","nonceSha256":"` + strings.Repeat("f", 64) + `","responseSha256":"` + strings.Repeat("1", 64) + `","observedAt":"2026-12-26T12:00:30.5Z","recordedAt":"2026-12-26T12:01:00Z","applicationRequestVerified":true,"currentReadinessEstablished":false,"authorizesApply":false,"releasesFence":false}`
}

func workloadOperation(t *testing.T) FleetLifecycleOperation {
	t.Helper()
	raw := `{"id":"operation","targetId":"target","action":"install","plan":{"digest":"` + strings.Repeat("a", 64) + `"},"effectStart":{"status":"scope_verified"},"scopedTerminalObservation":{"recordedAt":"2026-12-26T12:00:00Z","postStateSha256":"` + strings.Repeat("b", 64) + `","terminalEvidenceSha256":"` + strings.Repeat("c", 64) + `","workloadReadiness":"not_checked"},"workloadObservation":` + workloadObservationJSON() + `}`
	var operation FleetLifecycleOperation
	if err := json.Unmarshal([]byte(raw), &operation); err != nil {
		t.Fatal(err)
	}
	return operation
}

func TestLifecycleWorkloadObservationRequiresExactObject(t *testing.T) {
	valid := workloadObservationJSON()
	for _, tc := range []struct {
		name string
		raw  string
		ok   bool
	}{
		{"exact", valid, true},
		{"unknown member", strings.TrimSuffix(valid, "}") + `,"extra":false}`, false},
		{"missing member", strings.Replace(valid, `,"releasesFence":false`, "", 1), false},
		{"duplicate member", strings.Replace(valid, `"schemaVersion":`, `"schemaVersion":"norn.fleet-lifecycle-workload-observation/v1","schemaVersion":`, 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observation FleetLifecycleWorkloadObservation
			err := json.Unmarshal([]byte(tc.raw), &observation)
			if (err == nil) != tc.ok {
				t.Fatalf("unmarshal error=%v, want success=%v", err, tc.ok)
			}
		})
	}
}

func TestLifecycleWorkloadObservationBindsHistoricalScope(t *testing.T) {
	if operation := workloadOperation(t); !validLifecycleWorkloadObservation(operation) {
		t.Fatal("exact historical workload observation rejected")
	}
	if !validLifecycleWorkloadObservation(FleetLifecycleOperation{}) {
		t.Fatal("operation without additive observation rejected")
	}
	boundary := workloadOperation(t)
	boundary.WorkloadObservation.RecordedAt = "2026-12-26T12:02:30.5Z"
	if !validLifecycleWorkloadObservation(boundary) {
		t.Fatal("120-second observation-to-recording boundary rejected")
	}
	for _, tc := range []struct {
		name   string
		mutate func(*FleetLifecycleOperation)
	}{
		{"action", func(o *FleetLifecycleOperation) { o.Action = "refresh" }},
		{"effect status", func(o *FleetLifecycleOperation) { o.EffectStart.Status = "outcome_unknown" }},
		{"readiness", func(o *FleetLifecycleOperation) { o.ScopedTerminalObservation.WorkloadReadiness = "ready" }},
		{"schema", func(o *FleetLifecycleOperation) { o.WorkloadObservation.SchemaVersion = "v2" }},
		{"operation binding", func(o *FleetLifecycleOperation) { o.WorkloadObservation.OperationID = "other" }},
		{"target binding", func(o *FleetLifecycleOperation) { o.WorkloadObservation.TargetID = "other" }},
		{"plan binding", func(o *FleetLifecycleOperation) { o.WorkloadObservation.PlanDigest = strings.Repeat("2", 64) }},
		{"post-state binding", func(o *FleetLifecycleOperation) { o.WorkloadObservation.PostStateSHA256 = strings.Repeat("2", 64) }},
		{"terminal binding", func(o *FleetLifecycleOperation) {
			o.WorkloadObservation.TerminalEvidenceSHA256 = strings.Repeat("2", 64)
		}},
		{"digest format", func(o *FleetLifecycleOperation) { o.WorkloadObservation.ContractSHA256 = strings.Repeat("A", 64) }},
		{"before terminal", func(o *FleetLifecycleOperation) { o.WorkloadObservation.ObservedAt = "2026-12-26T11:59:59Z" }},
		{"after recording", func(o *FleetLifecycleOperation) { o.WorkloadObservation.ObservedAt = "2026-12-26T12:01:01Z" }},
		{"recording delay", func(o *FleetLifecycleOperation) { o.WorkloadObservation.RecordedAt = "2026-12-26T12:02:31Z" }},
		{"sub-nanosecond time", func(o *FleetLifecycleOperation) { o.WorkloadObservation.ObservedAt = "2026-12-26T12:00:30.5000000001Z" }},
		{"non-UTC timestamp", func(o *FleetLifecycleOperation) { o.WorkloadObservation.ObservedAt = "2026-12-26T12:00:30+00:00" }},
		{"request not verified", func(o *FleetLifecycleOperation) {
			value := false
			o.WorkloadObservation.ApplicationRequestVerified = &value
		}},
		{"missing request verdict", func(o *FleetLifecycleOperation) { o.WorkloadObservation.ApplicationRequestVerified = nil }},
		{"readiness established", func(o *FleetLifecycleOperation) {
			value := true
			o.WorkloadObservation.CurrentReadinessEstablished = &value
		}},
		{"authorizes apply", func(o *FleetLifecycleOperation) { value := true; o.WorkloadObservation.AuthorizesApply = &value }},
		{"releases fence", func(o *FleetLifecycleOperation) { value := true; o.WorkloadObservation.ReleasesFence = &value }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			operation := workloadOperation(t)
			tc.mutate(&operation)
			if validLifecycleWorkloadObservation(operation) {
				t.Fatal("invalid workload observation accepted")
			}
		})
	}
}

func TestLifecycleWorkloadObservationOmissionOnly(t *testing.T) {
	var operation FleetLifecycleOperation
	if err := json.Unmarshal([]byte(`{"id":"legacy"}`), &operation); err != nil || operation.ID != "legacy" || operation.WorkloadObservation != nil {
		t.Fatal("legacy operation decoding changed")
	}
	for _, invalid := range []string{"null", "[]", "false", "{}"} {
		if err := json.Unmarshal([]byte(`{"workloadObservation":`+invalid+`}`), &operation); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
}
