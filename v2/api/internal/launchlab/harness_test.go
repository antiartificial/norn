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

// TestGuidedReviewRegression exercises the complete read-only review pipeline
// against every fixture repository. The authored JSON uses friendly workload
// names, so observations are rebound by required signal to the names discovered
// from source. Checks and observations remain inputs; the expected reports are
// not fed back into the pipeline.
func TestGuidedReviewRegression(t *testing.T) {
	now, err := time.Parse(time.RFC3339, fixtureClock)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		readiness        string
		verification     string
		readinessCode    string
		verificationCode string
	}{
		"ambiguous-repo":   {"blocked", "unknown", "discovery.build.ambiguous", "verification.plan.blocked"},
		"combined":         {"blocked", "unknown", "discovery.build.ambiguous", "verification.plan.blocked"},
		"failed-canary":    {"ready", "failed", "", "verification.evidence.failed"},
		"go-http":          {"ready", "verified", "", ""},
		"missing-evidence": {"ready", "unknown", "", "verification.evidence.missing"},
		"missing-secret":   {"blocked", "verified", "readiness.keys.missing", ""},
		"python-worker":    {"ready", "verified", "", ""},
		"stale-evidence":   {"ready", "unknown", "", "verification.evidence.stale"},
		"wrong-revision":   {"blocked", "unknown", "readiness.checks.mismatch", "verification.evidence.revision"},
	}
	for _, name := range fixtureNames(t) {
		t.Run(name, func(t *testing.T) {
			fixture := loadFixture(t, name)
			d, err := launchdiscovery.Discover(filepath.Join("testdata", name, "repo"))
			if err != nil {
				t.Fatal(err)
			}
			intent := fixture.Plan.Intent
			intent.Workloads = nil
			plan, err := launchcompiler.Compile(intent, d)
			if err != nil {
				t.Fatal(err)
			}
			observations := bindObservations(t, fixture.Observations, d.Workloads)
			readiness := launchreadiness.Evaluate(plan, fixture.Checks)
			verification := launchverification.Verify(plan, observations, now, freshness)
			expected, ok := want[name]
			if !ok {
				t.Fatalf("fixture %q has no regression outcome", name)
			}
			if readiness.Status != expected.readiness || verification.Status != expected.verification {
				t.Fatalf("want %s/%s, got %+v / %+v", expected.readiness, expected.verification, readiness, verification)
			}
			assertFindingCode(t, readiness, expected.readinessCode)
			assertFindingCode(t, verification, expected.verificationCode)
			if plan.Intent.Revision != fixture.Plan.Intent.Revision || len(plan.Intent.Revision) != 40 {
				t.Fatalf("compiler did not preserve the resolved full revision: %q", plan.Intent.Revision)
			}
			if name == "combined" || name == "ambiguous-repo" {
				// Automatic analysis has no explicit workload-to-Dockerfile mapping.
				// One InfraSpec cannot safely represent these two image builds.
				if len(intent.Workloads) != 0 || len(d.Workloads) != 2 || plan.SpecYAML != "" {
					t.Fatalf("unsafe automatic multi-image plan: discovery=%+v plan=%+v", d, plan)
				}
			}
			if name == "missing-secret" && !reflect.DeepEqual(plan.SecretKeys, []string{"DATABASE_URL"}) {
				t.Fatal("missing secret was not discovered")
			}
		})
	}
}

func bindObservations(t *testing.T, observations []c.Observation, workloads []c.Workload) []c.Observation {
	t.Helper()
	bySignal := map[string]string{}
	for _, workload := range workloads {
		signal := map[string]string{"endpoint": "route", "worker": "canary"}[workload.Kind]
		if signal == "" {
			continue
		}
		if prior := bySignal[signal]; prior != "" && prior != workload.Name {
			t.Fatalf("fixture has multiple %s workloads; observation binding would be ambiguous", signal)
		}
		bySignal[signal] = workload.Name
	}
	bound := append([]c.Observation{}, observations...)
	for i := range bound {
		name := bySignal[bound[i].Signal]
		if name == "" {
			t.Fatalf("fixture observation has no discovered workload for signal %q", bound[i].Signal)
		}
		bound[i].Name = name
	}
	return bound
}

func assertFindingCode(t *testing.T, report c.Report, code string) {
	t.Helper()
	if code == "" {
		return
	}
	for _, finding := range report.Findings {
		if finding.Code == code {
			return
		}
	}
	t.Fatalf("missing finding %q in %+v", code, report)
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
