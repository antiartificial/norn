// Package labretire rehearses retirement using synthetic, offline evidence.
// It cannot authorize a provider operation. The simulator supplies read IDs.
package labretire

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"strings"
	"time"
)

// Object represents one listing entry in the bucket named by its Read.
// Kind is current, version or marker. A current lock is never retained.
type Object struct {
	Kind, Key, Version string
}

// Read is one complete observation. Resources must explicitly be empty.
// The simulator assigns a fresh ID for each independent collection.
type Read struct {
	ID, Bucket, Region string
	Complete           bool
	Resources          []string
	Objects            []Object
}

// Proof is a serializable input checkpoint for one root. Admission contains
// OpenTofu's raw typed input. Shown is the independently decoded input.
type Proof struct {
	Run, Role    string
	Admission    []byte
	Shown        map[string]string
	Export       []byte
	ExportSHA256 string
	Reads        []Read
}

var label = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
var digest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func bucket(run, role string) string { return "norn-pilot-state-" + run + "-" + role }
func stateKey(run, role string) string {
	return "disposable/" + run + "/" + role + "/terraform.tfstate"
}
func hash(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }

// Check replays the complete pair without mutating either checkpoint. A nil
// result means that simulated backend cleanup can proceed, never that the
// buckets are gone. The original inventories remain available for that step.
func Check(run, region string, fleet, management Proof) error {
	if !label.MatchString(run) || !label.MatchString(region) {
		return fmt.Errorf("invalid lab scope")
	}
	seen := map[string]bool{}
	for idx, p := range []Proof{fleet, management} {
		role := []string{"fleet", "management"}[idx]
		if p.Run != run || p.Role != role {
			return fmt.Errorf("%s: wrong root", role)
		}
		if err := checkInput(p); err != nil {
			return fmt.Errorf("%s: %w", role, err)
		}
		// The lab export format intentionally carries its root binding alongside the state.
		export, err := object(p.Export)
		resources, ok := export["resources"].([]any)
		if err != nil || !ok || len(resources) != 0 || len(export) != 3 || export["run"] != run || export["role"] != role || hash(p.Export) != p.ExportSHA256 {
			return fmt.Errorf("%s: missing, changed or nonempty final state", role)
		}
		if len(p.Reads) != 2 {
			return fmt.Errorf("%s: need two independent reads", role)
		}
		first := make(map[Object]bool)
		for n, r := range p.Reads {
			if r.ID == "" || strings.TrimSpace(r.ID) != r.ID || seen[r.ID] {
				return fmt.Errorf("%s: missing or replayed read", role)
			}
			seen[r.ID] = true
			if !r.Complete || r.Resources == nil || len(r.Resources) != 0 || r.Bucket != bucket(run, role) || r.Region != region {
				return fmt.Errorf("%s: incomplete, foreign or nonempty inventory", role)
			}
			if n == 1 && len(first) != len(r.Objects) {
				return fmt.Errorf("%s: retained inventory changed", role)
			}
			for _, entry := range r.Objects {
				if n == 1 && !first[entry] {
					return fmt.Errorf("%s: retained inventory changed", role)
				}
				first[entry] = true
			}
			if err := checkObjects(r.Objects, stateKey(run, role)); err != nil {
				return fmt.Errorf("%s: %w", role, err)
			}
		}
	}
	if fleet.Shown["aggregate_budget_contract_sha256"] != management.Shown["aggregate_budget_contract_sha256"] {
		return fmt.Errorf("budget mismatch")
	}
	return nil
}

func checkObjects(entries []Object, key string) error {
	seen := map[[2]string]bool{}
	current, versioned := false, false
	for _, item := range entries {
		id := [2]string{item.Key, item.Version}
		if seen[id] {
			return fmt.Errorf("duplicate backend entry")
		}
		seen[id] = true
		switch item.Kind {
		case "current":
			if item.Key != key || item.Version != "" {
				return fmt.Errorf("active lock or unexpected current object")
			}
			current = true
		case "version", "marker":
			if (item.Key != key && item.Key != key+".tflock") || strings.TrimSpace(item.Version) == "" {
				return fmt.Errorf("unexpected history")
			}
			if item.Kind == "version" && item.Key == key {
				versioned = true
			}
		default:
			return fmt.Errorf("unexpected backend object")
		}
	}
	if !current || !versioned {
		return fmt.Errorf("missing versioned state")
	}
	return nil
}

func checkInput(p Proof) error {
	raw, err := object(p.Admission)
	typ, ok := raw["type"].([]any)
	if err != nil || len(raw) != 2 || !ok || len(typ) != 2 || typ[0] != "object" {
		return fmt.Errorf("invalid admission wrapper")
	}
	fields, typesOK := typ[1].(map[string]any)
	values, valuesOK := raw["value"].(map[string]any)
	expected := map[string]any{"run_id": "string", "aggregate_budget_contract_sha256": "string", "expires_at": "string"}
	if p.Role == "fleet" {
		expected["management_run_id"] = "string"
	}
	if !typesOK || !valuesOK || !maps.Equal(fields, expected) || len(values) != len(expected) || len(p.Shown) != len(expected) {
		return fmt.Errorf("invalid admission fields")
	}
	for name := range expected {
		v, ok := values[name].(string)
		if !ok || v == "" || p.Shown[name] != v {
			return fmt.Errorf("independent admission mismatch")
		}
	}
	if values["run_id"] != p.Run || (p.Role == "fleet" && values["management_run_id"] != p.Run) || !digest.MatchString(p.Shown["aggregate_budget_contract_sha256"]) {
		return fmt.Errorf("admission identity mismatch")
	}
	// Expiry describes the original creation, so historical timestamps are valid.
	if _, err := time.Parse(time.RFC3339, p.Shown["expires_at"]); err != nil {
		return fmt.Errorf("invalid admission timestamp")
	}
	return nil
}

// Reject duplicate fields at any nesting level before comparing typed values.
func object(b []byte) (map[string]any, error) {
	if len(b) > 65536 {
		return nil, fmt.Errorf("oversize fixture")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	v, err := value(d, 0)
	if err != nil {
		return nil, err
	}
	m, ok := v.(map[string]any)
	if _, err = d.Token(); !ok || err != io.EOF {
		return nil, fmt.Errorf("expected one object")
	}
	return m, nil
}

func value(d *json.Decoder, depth int) (any, error) {
	if depth > 6 {
		return nil, fmt.Errorf("deep fixture")
	}
	tok, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		m := map[string]any{}
		for d.More() {
			k, err := d.Token()
			if err != nil {
				return nil, err
			}
			key, ok := k.(string)
			if _, exists := m[key]; exists || !ok {
				return nil, fmt.Errorf("ambiguous field")
			}
			if m[key], err = value(d, depth+1); err != nil {
				return nil, err
			}
		}
		_, err = d.Token()
		return m, err
	case json.Delim('['):
		var a []any
		for d.More() {
			v, err := value(d, depth+1)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		_, err = d.Token()
		return a, err
	default:
		return tok, nil
	}
}
