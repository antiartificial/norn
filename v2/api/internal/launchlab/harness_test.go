package launchlab

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"norn/v2/api/internal/launchcompiler"
	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchdiscovery"
	"norn/v2/api/internal/launchreadiness"
	"norn/v2/api/internal/launchverification"
)

const fixtureClock = "2026-12-24T12:00:00Z"
const freshness = 5 * time.Minute

// TestQualification exercises actual discovery and compilation. Synthetic contract
// examples use friendly names, so remap observations by signal (one per kind).
func TestQualification(t *testing.T) {
	now, err := time.Parse(time.RFC3339, fixtureClock)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range fixtureNames(t) {
		t.Run(name, func(t *testing.T) {
			s := loadFixture(t, name)
			d, err := launchdiscovery.Discover(filepath.Join("testdata", name, "repo"))
			if err != nil {
				t.Fatal(err)
			}
			intent := s.Plan.Intent
			intent.Workloads = nil
			plan, err := launchcompiler.Compile(intent, d)
			if err != nil {
				t.Fatal(err)
			}
			for i, o := range s.Observations {
				for _, w := range d.Workloads {
					if (w.Kind == "endpoint" && o.Signal == "route") || (w.Kind == "worker" && o.Signal == "canary") {
						s.Observations[i].Name = w.Name
					}
				}
			}
			r := launchreadiness.Evaluate(plan, s.Checks)
			v := launchverification.Verify(plan, s.Observations, now, freshness)
			wantR, wantV := s.Readiness.Status, s.Verification.Status
			if name == "combined" || name == "ambiguous-repo" {
				// InfraSpec has a single build. Both fixtures offer two competing images.
				wantR, wantV = "blocked", "unknown"
				if len(d.Workloads) != 2 || plan.SpecYAML != "" {
					t.Fatalf("unsafe multi-image plan: %+v", plan)
				}
			}
			if name == "missing-secret" && !reflect.DeepEqual(plan.SecretKeys, []string{"DATABASE_URL"}) {
				t.Fatal("missing secret was not discovered")
			}
			if r.Status != wantR || v.Status != wantV {
				t.Fatalf("want %s/%s, got %+v / %+v", wantR, wantV, r, v)
			}
		})
	}
}

func fixtureNames(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		if !entry.IsDir() {
			t.Fatalf("unexpected testdata file %s", entry.Name())
		}
		names = append(names, entry.Name())
	}
	return names
}

func loadFixture(t *testing.T, name string) c.Scenario {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name, "expected.json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := decodeScenario(data)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Read tokens against the contract's JSON tags: encoding/json alone accepts
// duplicate keys, case-insensitive field names, null slices and missing fields.
func strictValue(d *json.Decoder, typ reflect.Type) error {
	tok, err := d.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return fmt.Errorf("null is not permitted for %s", typ)
	}
	switch typ.Kind() {
	case reflect.Struct, reflect.Map:
		if tok != json.Delim('{') {
			return fmt.Errorf("expected object for %s", typ)
		}
		fields := map[string]reflect.StructField{}
		if typ.Kind() == reflect.Struct {
			for i := 0; i < typ.NumField(); i++ {
				f := typ.Field(i)
				fields[strings.Split(f.Tag.Get("json"), ",")[0]] = f
			}
		}
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			k, ok := key.(string)
			if !ok {
				return fmt.Errorf("invalid object key")
			}
			if seen[k] {
				return fmt.Errorf("duplicate field %s", k)
			}
			seen[k] = true
			var child reflect.Type
			if typ.Kind() == reflect.Map {
				child = typ.Elem()
			} else {
				f, ok := fields[k]
				if !ok {
					return fmt.Errorf("unknown field %s", k)
				}
				child = f.Type
			}
			if err := strictValue(d, child); err != nil {
				return fmt.Errorf("%s: %w", k, err)
			}
		}
		if _, err := d.Token(); err != nil {
			return err
		}
		for k, f := range fields {
			if !seen[k] && !strings.Contains(f.Tag.Get("json"), ",omitempty") {
				return fmt.Errorf("missing field %s", k)
			}
		}
	case reflect.Slice:
		if tok != json.Delim('[') {
			return fmt.Errorf("expected array for %s", typ)
		}
		for d.More() {
			if err := strictValue(d, typ.Elem()); err != nil {
				return err
			}
		}
		_, err = d.Token()
		return err
	case reflect.String:
		if _, ok := tok.(string); !ok {
			return fmt.Errorf("expected string")
		}
	case reflect.Int:
		n, ok := tok.(json.Number)
		if !ok {
			return fmt.Errorf("expected integer")
		}
		if _, err := n.Int64(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported contract type %s", typ)
	}
	return nil
}

func decodeScenario(data []byte) (c.Scenario, error) {
	var s c.Scenario
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if err := strictValue(d, reflect.TypeOf(s)); err != nil {
		return s, err
	}
	if _, err := d.Token(); err != io.EOF {
		return s, fmt.Errorf("expected one JSON document")
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	if s.Version != c.Version {
		return s, fmt.Errorf("unsupported version %q", s.Version)
	}
	return s, nil
}
