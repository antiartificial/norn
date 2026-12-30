// norn-preflight evaluates synthetic offline fixtures. It has no live authority.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"norn/v2/api/internal/labbootstrap"
	"norn/v2/api/internal/labretire"
)

var areas = []string{"identity", "budget", "runtime", "dns_oidc", "db", "enrollment", "routes", "callback", "recovery", "retirement"}

const maxAge = 5 * time.Minute

type binding struct {
	Run       string `json:"run"`
	Candidate string `json:"candidate"`
	Target    string `json:"target"`
}
type proof struct {
	Area       string    `json:"area"`
	Binding    binding   `json:"binding"`
	ObservedAt time.Time `json:"observed_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Status     string    `json:"status"`
	Evidence   string    `json:"evidence"`
}
type fixture struct {
	RunnerSHA256 map[string]string `json:"runner_sha256,omitempty"`
	Version      int               `json:"version"`
	Mode         string            `json:"mode"`
	Binding      binding           `json:"binding"`
	Proofs       []proof           `json:"proofs"`
}
type localResults struct {
	Bootstrap  string `json:"bootstrap"`
	Retirement string `json:"retirement"`
}

type report struct {
	RunnerBundle          string        `json:"runner_bundle,omitempty"`
	Local                 *localResults `json:"local_checks,omitempty"`
	Mode                  string        `json:"mode"`
	EvaluatedAt           time.Time     `json:"evaluated_at"`
	LiveActionsAuthorized bool          `json:"live_actions_authorized"`
	FixtureConsistent     bool          `json:"fixture_consistent"`
	Blockers              []string      `json:"blockers"`
}

func evaluate(f fixture, now time.Time) report {
	r := report{Mode: "offline-fixture-only", EvaluatedAt: now, Blockers: []string{}}
	block := func(s string) { r.Blockers = append(r.Blockers, s) }
	if f.Version != 1 {
		block("fixture: unsupported version (expected 1)")
	}
	if f.Mode != "synthetic" {
		block("fixture: mode must be synthetic")
	}
	if strings.TrimSpace(f.Binding.Run) == "" || strings.TrimSpace(f.Binding.Candidate) == "" || strings.TrimSpace(f.Binding.Target) == "" {
		block("fixture: missing run, candidate or target binding")
	}
	known := map[string]bool{}
	for _, a := range areas {
		known[a] = true
	}
	counts := map[string]int{}
	for _, p := range f.Proofs {
		if !known[p.Area] {
			block("fixture: unknown proof area")
			continue
		}
		counts[p.Area]++
		if counts[p.Area] > 1 {
			block(p.Area + ": duplicate proof")
		}
		if p.Binding != f.Binding {
			block(p.Area + ": mixed run, candidate or target")
		}
		if p.Status != "pass" {
			block(p.Area + ": proof is not pass")
		}
		if strings.TrimSpace(p.Evidence) == "" {
			block(p.Area + ": missing fixture evidence reference")
		}
		if p.ObservedAt.IsZero() || p.ExpiresAt.IsZero() {
			block(p.Area + ": missing proof timestamps")
		} else if p.ObservedAt.After(now) || !p.ExpiresAt.After(p.ObservedAt) {
			block(p.Area + ": invalid proof time window")
		} else if !now.Before(p.ExpiresAt) || now.Sub(p.ObservedAt) >= maxAge {
			block(p.Area + ": stale proof")
		}
	}
	for _, a := range areas {
		if counts[a] == 0 {
			block(a + ": missing proof")
		}
	}
	r.FixtureConsistent = len(r.Blockers) == 0
	return r
}

// Reject duplicate keys before decoding so ambiguous evidence cannot overwrite proof.
func uniqueJSON(d *json.Decoder) error {
	t, err := d.Token()
	if err != nil {
		return err
	}
	delim, ok := t.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			if err != nil {
				return err
			}
			s, ok := key.(string)
			if !ok || seen[s] {
				return fmt.Errorf("duplicate or invalid JSON key")
			}
			seen[s] = true
			if err := uniqueJSON(d); err != nil {
				return err
			}
		}
	case '[':
		for d.More() {
			if err := uniqueJSON(d); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unexpected JSON delimiter")
	}
	_, err = d.Token()
	return err
}

func decode(data []byte) (fixture, error) {
	var f fixture
	if err := uniqueJSON(json.NewDecoder(bytes.NewReader(data))); err != nil {
		return f, err
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return f, err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return f, fmt.Errorf("expected exactly one JSON document")
	}
	return f, nil
}

type localCheck func(context.Context, string) error

// Keep cleanup independent even if enrollment times out. Neither check is
// allowed to turn synthetic evidence into permission for a live action.
func (r *report) rehearse(id string, bootstrap, retirement localCheck) {
	if !r.FixtureConsistent {
		return
	}
	check := func(area string, fn localCheck) string {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := fn(ctx, id); err != nil || ctx.Err() != nil {
			r.Blockers = append(r.Blockers, area+": local rehearsal failed")
			return "failed"
		}
		return "passed"
	}
	r.Local = &localResults{Bootstrap: check("bootstrap", bootstrap), Retirement: check("retirement", retirement)}
}

func run(args []string, out, errOut io.Writer, now time.Time) int {
	fs := flag.NewFlagSet("norn-preflight", flag.ContinueOnError)
	fs.SetOutput(errOut)
	bundle := fs.String("bundle", "", "absolute path to an immutable offline runner bundle")
	exercise := fs.Bool("rehearse", false, "exercise disposable local bootstrap and retirement after fixture checks")
	path := fs.String("evidence", "", "explicit synthetic fixture JSON path (required)")
	at := fs.String("at", "", "offline evaluation time in RFC3339 (default: current UTC time)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *path == "" || fs.NArg() != 0 {
		fmt.Fprintln(errOut, "usage: norn-preflight -evidence fixture.json [-at RFC3339] [-rehearse] [-bundle /absolute/path]; offline only, never authorizes live actions")
		return 2
	}
	if *at != "" {
		var err error
		now, err = time.Parse(time.RFC3339, *at)
		if err != nil {
			fmt.Fprintln(errOut, "invalid -at: expected RFC3339")
			return 2
		}
	}
	file, err := os.Open(*path)
	if err != nil {
		fmt.Fprintln(errOut, "cannot open evidence file")
		return 2
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, (1<<20)+1))
	if err != nil || len(data) > 1<<20 {
		fmt.Fprintln(errOut, "evidence unreadable or exceeds 1 MiB")
		return 2
	}
	f, err := decode(data)
	if err != nil {
		fmt.Fprintln(errOut, "invalid evidence JSON (strict schema, unique keys and one document required)")
		return 2
	}
	r := evaluate(f, now.UTC())
	if r.FixtureConsistent && (*bundle != "" || f.RunnerSHA256 != nil) {
		if checkBundle(*bundle, f) != nil {
			r.RunnerBundle = "failed"
			r.Blockers = append(r.Blockers, "runner bundle: check staging path, private materials, permissions and pinned digests")
		} else {
			r.RunnerBundle = "passed"
		}
	}
	if *exercise && len(r.Blockers) == 0 {
		r.rehearse(f.Binding.Run, labbootstrap.RunLocal, labretire.RunLocal)
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		return 2
	}
	if len(r.Blockers) > 0 {
		return 1
	}
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, time.Now())) }
