package labretire

import "encoding/json"

// Fixture makes independent disposable examples. Modify a copy to inject
// a fault, then pass both roots to Check. No values are live credentials.
func Fixture(run, region string) (fleet, management Proof) {
	root := func(role string) Proof {
		shown := map[string]string{"run_id": run, "expires_at": "2026-01-01T00:00:00Z", "aggregate_budget_contract_sha256": hash([]byte(run))}
		if role == "fleet" {
			shown["management_run_id"] = run
		}
		types := map[string]string{}
		for k := range shown {
			types[k] = "string"
		}
		raw, _ := json.Marshal(map[string]any{"type": []any{"object", types}, "value": shown})
		export, _ := json.Marshal(map[string]any{"run": run, "role": role, "resources": []string{}})
		key := stateKey(run, role)
		read := func(id string) Read {
			return Read{ID: role + "-" + id, Region: region, Bucket: bucket(run, role), Complete: true, Resources: []string{}, Objects: []Object{
				{Kind: "current", Key: key}, {Kind: "version", Key: key, Version: "v1"},
				{Kind: "marker", Key: key + ".tflock", Version: "v3"}, {Kind: "version", Key: key + ".tflock", Version: "v2"},
			}}
		}
		return Proof{Run: run, Role: role, Admission: raw, Shown: shown, Export: export, ExportSHA256: hash(export), Reads: []Read{read("1"), read("2")}}
	}
	return root("fleet"), root("management")
}
