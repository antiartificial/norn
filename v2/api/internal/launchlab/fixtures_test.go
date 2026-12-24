package launchlab

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/model"
)

func TestFixtureCoverage(t *testing.T) {
	want := []string{"ambiguous-repo", "combined", "failed-canary", "go-http", "missing-evidence", "missing-secret", "python-worker", "stale-evidence", "wrong-revision"}
	if got := fixtureNames(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("coverage: got %v want %v", got, want)
	}
}

func TestFixtures(t *testing.T) {
	statuses := map[string][2]string{"go-http": {"ready", "verified"}, "python-worker": {"ready", "verified"}, "combined": {"ready", "verified"}, "missing-secret": {"blocked", "verified"}, "ambiguous-repo": {"blocked", "unknown"}, "wrong-revision": {"blocked", "unknown"}, "failed-canary": {"ready", "failed"}, "stale-evidence": {"ready", "unknown"}, "missing-evidence": {"ready", "unknown"}}
	sha := regexp.MustCompile(`^[0-9a-f]{40}$`)
	key := regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	code := regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9]*)+$`)
	for _, name := range fixtureNames(t) {
		t.Run(name, func(t *testing.T) {
			s := loadFixture(t, name)
			if got := [2]string{s.Readiness.Status, s.Verification.Status}; got != statuses[name] {
				t.Fatalf("statuses %v, want %v", got, statuses[name])
			}
			root := filepath.Join("testdata", name, "repo")
			checkSorted(t, s.Discovery.Evidence)
			files := []string{}
			err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if !d.IsDir() {
					rel, err := filepath.Rel(root, p)
					if err != nil {
						return err
					}
					files = append(files, filepath.ToSlash(rel))
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(files)
			if !reflect.DeepEqual(files, s.Discovery.Evidence) {
				t.Fatal("evidence does not match repository files")
			}
			for _, p := range s.Discovery.Evidence {
				checkPath(t, root, p)
			}
			for _, keys := range [][]string{s.Discovery.SecretKeys, s.Plan.SecretKeys, s.Checks.AvailableKeys} {
				checkSorted(t, keys)
				for _, k := range keys {
					if !key.MatchString(k) {
						t.Fatal("expected key name only", k)
					}
				}
			}
			if !reflect.DeepEqual(s.Discovery.SecretKeys, s.Plan.SecretKeys) {
				t.Fatal("discovery and plan keys differ")
			}
			if !sha.MatchString(s.Plan.Intent.Revision) || !sha.MatchString(s.Checks.Revision) {
				t.Fatal("revision must be full lowercase Git SHA")
			}
			if s.Plan.Intent.Name != name || s.Plan.Intent.Environment != "qualification" || s.Plan.Intent.Source != "https://example.invalid/launchlab/"+name+".git" {
				t.Fatal("unexpected fixture identity")
			}
			if !reflect.DeepEqual(s.Discovery.Workloads, s.Plan.Intent.Workloads) {
				t.Fatal("fixture discovery and intent differ")
			}
			names := []string{}
			signals := map[string]string{}
			for _, w := range s.Plan.Intent.Workloads {
				names = append(names, w.Name)
				checkPath(t, root, w.Dockerfile)
				switch w.Kind {
				case "endpoint":
					signals[w.Name] = "route"
					if w.Port < 1 || w.Port > 65535 {
						t.Fatal("invalid port")
					}
				case "worker":
					signals[w.Name] = "canary"
					if w.Port != 0 {
						t.Fatal("worker has port")
					}
				default:
					t.Fatal("invalid kind")
				}
			}
			checkSorted(t, names)
			checks := []string{}
			for k, v := range s.Checks.Results {
				checks = append(checks, k)
				checkResult(t, v)
			}
			slices.Sort(checks)
			if !reflect.DeepEqual(checks, []string{"admission", "build", "capacity", "dependencies", "source"}) {
				t.Fatal("required check set differs")
			}
			obsNames := []string{}
			for _, o := range s.Observations {
				obsNames = append(obsNames, o.Name)
				if signals[o.Name] != o.Signal || !sha.MatchString(o.Revision) {
					t.Fatal("invalid observation identity")
				}
				checkResult(t, o.Result)
				at, err := time.Parse(time.RFC3339, o.ObservedAt)
				if err != nil || !strings.HasSuffix(o.ObservedAt, "Z") {
					t.Fatal("expected RFC3339 UTC")
				}
				now, _ := time.Parse(time.RFC3339, fixtureClock)
				if at.After(now) {
					t.Fatal("future observation")
				}
			}
			checkSorted(t, obsNames)
			for _, findings := range [][]c.Finding{s.Discovery.Findings, s.Plan.Findings, s.Readiness.Findings, s.Verification.Findings} {
				codes := []string{}
				for _, f := range findings {
					codes = append(codes, f.Code)
					if !code.MatchString(f.Code) || !slices.Contains([]string{"block", "warn", "info"}, f.Severity) || strings.TrimSpace(f.Message) == "" || strings.TrimSpace(f.Action) == "" {
						t.Fatalf("invalid finding %+v", f)
					}
				}
				checkSorted(t, codes)
			}
			if s.Plan.SpecYAML != "" {
				spec, err := model.ParseInfraSpecDocument([]byte(s.Plan.SpecYAML))
				if err != nil {
					t.Fatal(err)
				}
				if spec.App != name || spec.Deploy || len(spec.Processes) != len(names) {
					t.Fatal("spec identity, deployment flag or processes differ")
				}
				for _, w := range s.Plan.Intent.Workloads {
					p, ok := spec.Processes[w.Name]
					if !ok || p.Port != w.Port {
						t.Fatal("spec process mismatch")
					}
				}
				if !slices.Equal(spec.Secrets, s.Plan.SecretKeys) {
					t.Fatal("spec secret keys differ")
				}
			} else if name != "ambiguous-repo" {
				t.Fatal("missing InfraSpec")
			}
			data, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeScenario(data)
			if err != nil || !reflect.DeepEqual(got, s) {
				t.Fatal("round trip failed")
			}
		})
	}
}

func checkSorted(t *testing.T, values []string) {
	t.Helper()
	if !slices.IsSorted(values) {
		t.Fatal("unstable ordering", values)
	}
	for i, v := range values {
		if v == "" || (i > 0 && v == values[i-1]) {
			t.Fatal("empty or duplicate item", values)
		}
	}
}
func checkResult(t *testing.T, v string) {
	t.Helper()
	if !slices.Contains([]string{"pass", "fail", "unknown"}, v) {
		t.Fatal("invalid result", v)
	}
}
func checkPath(t *testing.T, root, p string) {
	t.Helper()
	if !fs.ValidPath(p) || p == "." || strings.Contains(p, "\\") {
		t.Fatal("unsafe path", p)
	}
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(p)))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatal("not a regular file", p)
	}
}

func TestStrictDecoding(t *testing.T) {
	data, err := os.ReadFile("testdata/go-http/expected.json")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"unknown":          bytes.Replace(data, []byte(`"version":`), []byte(`"extra": true, "version":`), 1),
		"case":             bytes.Replace(data, []byte(`"version":`), []byte(`"Version":`), 1),
		"duplicate":        bytes.Replace(data, []byte(`"version":`), []byte(`"version": "norn.launch/v1", "version":`), 1),
		"nested duplicate": bytes.Replace(data, []byte(`"source": "pass"`), []byte(`"source": "pass", "source": "fail"`), 1),
		"null array":       bytes.Replace(data, []byte(`"secretKeys": []`), []byte(`"secretKeys": null`), 1),
		"missing":          bytes.Replace(data, []byte(`"secretKeys": [],`), nil, 1),
		"version":          bytes.Replace(data, []byte(c.Version), []byte("norn.launch/v2"), 1),
		"trailing":         append(bytes.Clone(data), []byte(`{}`)...),
		"type":             bytes.Replace(data, []byte(`"port": 8080`), []byte(`"port": "8080"`), 1),
		"truncated":        data[:len(data)/2],
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if bytes.Equal(input, data) {
				t.Fatal("mutation did not change fixture")
			}
			if _, err := decodeScenario(input); err == nil {
				t.Fatal("accepted malformed scenario")
			}
		})
	}
}

// Pin authored inputs without implementing a readiness or verification evaluator.
func TestScenarioStimuli(t *testing.T) {
	now, _ := time.Parse(time.RFC3339, fixtureClock)
	t.Run("positive languages", func(t *testing.T) {
		for _, x := range []struct {
			name, file string
			count      int
		}{{"go-http", "main.go", 1}, {"python-worker", "worker.py", 1}, {"combined", "main.go", 2}, {"combined", "worker.py", 2}} {
			s := loadFixture(t, x.name)
			checkPath(t, filepath.Join("testdata", x.name, "repo"), x.file)
			if len(s.Plan.Intent.Workloads) != x.count || len(s.Observations) != x.count {
				t.Fatal("wrong workload or observation count")
			}
			for _, o := range s.Observations {
				at, _ := time.Parse(time.RFC3339, o.ObservedAt)
				if o.Result != "pass" || o.Revision != s.Plan.Intent.Revision || now.Sub(at) > freshness {
					t.Fatal("invalid positive stimulus")
				}
			}
		}
	})
	t.Run("missing secret", func(t *testing.T) {
		s := loadFixture(t, "missing-secret")
		if !reflect.DeepEqual(s.Plan.SecretKeys, []string{"DATABASE_URL"}) || len(s.Checks.AvailableKeys) != 0 {
			t.Fatal("missing secret stimulus lost")
		}
	})
	t.Run("ambiguous", func(t *testing.T) {
		s := loadFixture(t, "ambiguous-repo")
		if len(s.Plan.Intent.Workloads) != 0 || len(s.Discovery.Findings) == 0 {
			t.Fatal("ambiguity lost")
		}
		for _, p := range []string{"main.go", "worker.py"} {
			checkPath(t, "testdata/ambiguous-repo/repo", p)
		}
	})
	t.Run("wrong revision", func(t *testing.T) {
		s := loadFixture(t, "wrong-revision")
		if s.Checks.Revision == s.Plan.Intent.Revision || s.Observations[0].Revision == s.Plan.Intent.Revision {
			t.Fatal("mismatch lost")
		}
	})
	t.Run("failed canary", func(t *testing.T) {
		o := loadFixture(t, "failed-canary").Observations[0]
		if o.Signal != "canary" || o.Result != "fail" {
			t.Fatal("failed canary lost")
		}
	})
	t.Run("stale", func(t *testing.T) {
		o := loadFixture(t, "stale-evidence").Observations[0]
		at, _ := time.Parse(time.RFC3339, o.ObservedAt)
		if now.Sub(at) != freshness+time.Second {
			t.Fatal("stale stimulus must be one second beyond window")
		}
	})
	t.Run("missing", func(t *testing.T) {
		if len(loadFixture(t, "missing-evidence").Observations) != 0 {
			t.Fatal("missing evidence lost")
		}
	})
}
