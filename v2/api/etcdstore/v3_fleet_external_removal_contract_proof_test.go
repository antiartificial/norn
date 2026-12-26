package etcdstore

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExternalRemovalLegacyEvidenceEncodingUnchanged(t *testing.T) {
	legacy := `{"bindingSha256":"","postLineage":"","postSerial":0,"postVersion":0,"postBackendVersionId":"","postStateSha256":"","firstProviderZeroSha256":"","secondProviderZeroSha256":"","terminalEvidenceSha256":""}`
	var evidence ExternalRemovalTerminalEvidence
	if err := json.Unmarshal([]byte(legacy), &evidence); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(evidence)
	if err != nil || string(encoded) != legacy {
		t.Fatalf("legacy signed evidence encoding changed: %s, %v", encoded, err)
	}
}

func TestExternalRemovalContractDisclosureBindsBothDigests(t *testing.T) {
	encode := func(value any) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	plan, state, first, second := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	observation := map[string]any{"schemaVersion": "norn.external-removal-fleet-contract-observation/v1", "planJSONSHA256": plan,
		"postStateSHA256": state, "instances": []string{"terraform_data.fleet_contract"}, "status": "passed", "authorizesApply": false, "releasesFence": false}
	observationJSON := encode(observation)
	validation := map[string]any{"schemaVersion": "norn.external-removal-terminal-validation/v1", "postLineage": "lineage", "postSerial": uint64(8),
		"postVersion": 4, "postBackendVersionId": "v2", "postStateSHA256": state, "firstProviderZeroSHA256": first,
		"secondProviderZeroSHA256": second, "protectedDestroyPerformed": false, "authorizesApply": false,
		"fleetContractSHA256": disclosureSHA(observationJSON)}
	validationJSON := encode(validation)
	e := ExternalRemovalTerminalEvidence{PostLineage: "lineage", PostSerial: 8, PostVersion: 4, PostBackendVersionID: "v2",
		PostStateSHA256: state, FirstProviderZeroSHA256: first, SecondProviderZeroSHA256: second, TerminalEvidenceSHA256: disclosureSHA(validationJSON)}
	d := ExternalRemovalContractDisclosure{ValidationJSON: validationJSON, ObservationJSON: observationJSON}
	if err := validateExternalRemovalContractDisclosure(d, e, plan); err != nil {
		t.Fatal(err)
	}
	if report, err := e.ContractReport(plan); err != nil || report != nil {
		t.Fatalf("legacy evidence produced a report: %+v %v", report, err)
	}
	e.ContractDisclosure = &d
	report, err := e.ContractReport(plan)
	if err != nil || report == nil || report.Status != "reported_passed" || report.PlanJSONSHA256 != plan || report.PostStateSHA256 != state || report.InstanceCount != 1 {
		t.Fatalf("contract report differs: %+v %v", report, err)
	}
	if _, err := e.ContractReport(strings.Repeat("e", 64)); err == nil {
		t.Fatal("report accepted a different reviewed plan")
	}
	for name, mutate := range map[string]func(*ExternalRemovalContractDisclosure, *ExternalRemovalTerminalEvidence, *string){
		"changed plan": func(_ *ExternalRemovalContractDisclosure, _ *ExternalRemovalTerminalEvidence, p *string) {
			*p = strings.Repeat("e", 64)
		},
		"changed post state": func(_ *ExternalRemovalContractDisclosure, e *ExternalRemovalTerminalEvidence, _ *string) {
			e.PostStateSHA256 = strings.Repeat("e", 64)
		},
		"changed terminal digest": func(_ *ExternalRemovalContractDisclosure, e *ExternalRemovalTerminalEvidence, _ *string) {
			e.TerminalEvidenceSHA256 = strings.Repeat("e", 64)
		},
		"changed observation": func(d *ExternalRemovalContractDisclosure, _ *ExternalRemovalTerminalEvidence, _ *string) {
			d.ObservationJSON = strings.Replace(d.ObservationJSON, `"passed"`, `"failed"`, 1)
		},
		"duplicate field": func(d *ExternalRemovalContractDisclosure, _ *ExternalRemovalTerminalEvidence, _ *string) {
			d.ObservationJSON = strings.Replace(d.ObservationJSON, `{`, `{"status":"passed",`, 1)
		},
		"unknown field": func(d *ExternalRemovalContractDisclosure, _ *ExternalRemovalTerminalEvidence, _ *string) {
			d.ObservationJSON = strings.Replace(d.ObservationJSON, `{`, `{"extra":true,`, 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			copyD, copyE, copyPlan := d, e, plan
			mutate(&copyD, &copyE, &copyPlan)
			if validateExternalRemovalContractDisclosure(copyD, copyE, copyPlan) == nil {
				t.Fatal("invalid disclosure accepted")
			}
		})
	}
	// Even a self-consistent rehashed disclosure may not authorize an effect or
	// identify an unrelated check.
	for name, change := range map[string]func(map[string]any){
		"grants apply":   func(v map[string]any) { v["authorizesApply"] = true },
		"releases fence": func(v map[string]any) { v["releasesFence"] = true },
		"wrong instance": func(v map[string]any) { v["instances"] = []string{"terraform_data.other"} },
		"duplicates": func(v map[string]any) {
			v["instances"] = []string{"terraform_data.fleet_contract", "terraform_data.fleet_contract"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := map[string]any{}
			for k, v := range observation {
				changed[k] = v
			}
			change(changed)
			updated := map[string]any{}
			for k, v := range validation {
				updated[k] = v
			}
			candidate := ExternalRemovalContractDisclosure{ObservationJSON: encode(changed)}
			updated["fleetContractSHA256"] = disclosureSHA(candidate.ObservationJSON)
			candidate.ValidationJSON = encode(updated)
			candidateEvidence := e
			candidateEvidence.TerminalEvidenceSHA256 = disclosureSHA(candidate.ValidationJSON)
			if validateExternalRemovalContractDisclosure(candidate, candidateEvidence, plan) == nil {
				t.Fatal("unsafe disclosure accepted")
			}
		})
	}
}
