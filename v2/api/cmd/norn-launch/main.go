// Command norn-launch produces an offline review report. It has no apply path.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"time"

	"norn/v2/api/internal/launchcompiler"
	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchdiscovery"
	"norn/v2/api/internal/launchreadiness"
	"norn/v2/api/internal/launchverification"
)

type request struct {
	Intent       c.Intent        `json:"intent"`
	Checks       c.Checks        `json:"checks"`
	Observations []c.Observation `json:"observations"`
}

func run(root string, input io.Reader, output io.Writer, now time.Time) error {
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(input, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return errors.New("launch input exceeds 1 MiB")
	}
	var req request
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("expected one launch request")
	}
	keyName := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	for _, key := range req.Checks.AvailableKeys {
		if !keyName.MatchString(key) {
			return errors.New("provide available key names only")
		}
	}
	d, err := launchdiscovery.Discover(root)
	if err != nil {
		return err
	}
	plan, err := launchcompiler.Compile(req.Intent, d)
	if err != nil {
		return err
	}
	// Do not echo rejected URLs that might contain credentials.
	for _, finding := range plan.Findings {
		if finding.Code == "input.source.invalid" {
			plan.Intent.Source = ""
		}
	}
	ready := launchreadiness.Evaluate(plan, req.Checks)
	verified := c.Report{Status: "unknown", Findings: []c.Finding{}}
	if ready.Status == "ready" {
		verified = launchverification.Verify(plan, req.Observations, now, 5*time.Minute)
	}
	s := c.Scenario{Version: c.Version, Discovery: d, Plan: plan, Checks: req.Checks, Observations: req.Observations, Readiness: ready, Verification: verified}
	normalize(&s)
	return json.NewEncoder(output).Encode(s)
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

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: norn-launch LOCAL_REPO < request.json")
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Stdin, os.Stdout, time.Now().UTC()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
