// Package launchservice assembles a review from operator-owned inputs.
// It has no deployment authority.
package launchservice

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"norn/v2/api/internal/launchcompiler"
	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchdiscovery"
	"norn/v2/api/internal/launchevidence"
	"norn/v2/api/internal/launchreadiness"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/internal/launchsource"
)

type Config struct {
	Operators   map[string]string `json:"operators"`
	StateDir    string            `json:"stateDir"`
	EvidenceDir string            `json:"evidenceDir"`
	Sources     map[string]string `json:"sources"`
}

var label = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,62}$")

func (cfg Config) Validate() error {
	if !filepath.IsAbs(cfg.StateDir) || !filepath.IsAbs(cfg.EvidenceDir) || filepath.Clean(cfg.StateDir) == filepath.Clean(cfg.EvidenceDir) || len(cfg.Sources) == 0 {
		return errors.New("launch requires separate absolute state and evidence directories and authorized sources")
	}
	return nil
}
func (cfg Config) Plan(ctx context.Context, req launchreview.Request) (c.Scenario, []string, error) {
	var s c.Scenario
	i := req.Intent
	i.Workloads = append([]c.Workload(nil), i.Workloads...)
	if !label.MatchString(i.Name) || !label.MatchString(i.Environment) || len(i.Workloads) > 64 || len(req.Mappings) > 64 || len(req.Ref) > 256 {
		return s, nil, errors.New("invalid launch inputs")
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if !strings.Contains(i.Source, ":") {
		i.Source = "https://github.com/" + i.Source
	}
	if !strings.HasSuffix(i.Source, ".git") {
		i.Source += ".git"
	}
	dir, sha, clean, err := launchsource.Checkout(ctx, i.Source, req.Ref, cfg.Sources)
	if err != nil {
		return s, nil, fmt.Errorf("checkout: %w", err)
	}
	defer clean()
	if i.Revision != "" && i.Revision != sha {
		return s, nil, errors.New("source changed; reanalyze")
	}
	i.Revision = sha
	d, files, err := launchdiscovery.Selected(dir, req.Mappings, i.Workloads)
	if err != nil {
		return s, nil, err
	}
	// A client may choose a discovered name, never supply a new process definition.
	byName := map[string]c.Workload{}
	for _, w := range d.Workloads {
		byName[w.Name] = w
	}
	for j, choice := range i.Workloads {
		w, ok := byName[choice.Name]
		if !ok {
			return s, nil, errors.New("unknown or duplicate workload")
		}
		i.Workloads[j] = w
		delete(byName, choice.Name)
	}
	plan, err := launchcompiler.Compile(i, d)
	if err != nil {
		return s, nil, err
	}
	checks, err := launchevidence.CollectSnapshot(ctx, dir, plan, cfg.EvidenceDir, time.Now().UTC(), sha)
	if err != nil {
		return s, nil, err
	}
	ready := launchreadiness.Evaluate(plan, checks)
	s = c.Scenario{Version: c.Version, Discovery: d, Plan: plan, Checks: checks, Readiness: ready, Verification: c.Report{Status: "unknown", Findings: []c.Finding{}}, Observations: []c.Observation{}}
	normalize(&s)
	if files == nil {
		files = []string{}
	}
	return s, files, ctx.Err()
}
func nonNil[T any](xs []T) []T {
	if xs == nil {
		return []T{}
	}
	return xs
}

func normalize(s *c.Scenario) {
	s.Discovery.Workloads = nonNil(s.Discovery.Workloads)
	s.Discovery.SecretKeys = nonNil(s.Discovery.SecretKeys)
	s.Discovery.Evidence = nonNil(s.Discovery.Evidence)
	s.Discovery.Findings = nonNil(s.Discovery.Findings)
	s.Plan.Intent.Workloads = nonNil(s.Plan.Intent.Workloads)
	s.Plan.SecretKeys = nonNil(s.Plan.SecretKeys)
	s.Plan.Findings = nonNil(s.Plan.Findings)
	s.Checks.AvailableKeys = nonNil(s.Checks.AvailableKeys)
	if s.Checks.Results == nil {
		s.Checks.Results = map[string]string{}
	}
	s.Observations = nonNil(s.Observations)
	s.Readiness.Findings = nonNil(s.Readiness.Findings)
	s.Verification.Findings = nonNil(s.Verification.Findings)
}
