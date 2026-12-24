// Package launchpolicy enforces the offline approval boundary for guided launch.
package launchpolicy

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
)

var requiredChecks = [...]string{"source", "build", "capacity", "dependencies", "admission"}

// Recheck recreates a stored review from current local inputs and fails closed
// if any approval-relevant result has changed. It performs no launch operation.
func Recheck(
	ctx context.Context,
	stored launchreview.Review,
	req launchreview.Request,
	plan func(context.Context, launchreview.Request) (launchcontract.Scenario, []string, error),
) error {
	if plan == nil {
		return errors.New("launch recheck planner is unavailable")
	}
	if req.Intent.Environment != "local" || stored.Scenario.Plan.Intent.Environment != "local" {
		return errors.New("launch rehearsal is restricted to the local environment")
	}
	if req.Intent.Revision != "" && req.Intent.Revision != stored.Scenario.Plan.Intent.Revision {
		return errors.New("launch revision changed; request a new review")
	}

	fresh, candidates, err := plan(ctx, req)
	if err != nil {
		return fmt.Errorf("replan launch review: %w", err)
	}
	if fresh.Plan.Intent.Environment != "local" {
		return errors.New("launch rehearsal is restricted to the local environment")
	}
	if fresh.Version != launchcontract.Version || fresh.Version != stored.Scenario.Version {
		return errors.New("launch contract changed; request a new review")
	}
	if fresh.Plan.Intent.Revision != stored.Scenario.Plan.Intent.Revision {
		return errors.New("launch branch head changed; request a new review")
	}
	if fresh.Plan.Intent.Source != stored.Scenario.Plan.Intent.Source {
		return errors.New("launch source changed; request a new review")
	}
	if !sameSelection(fresh.Plan.Intent.Workloads, stored.Scenario.Plan.Intent.Workloads) {
		return errors.New("launch workload selection changed; request a new review")
	}
	if !sameBuildMappings(fresh.Plan.Intent.Workloads, stored.Scenario.Plan.Intent.Workloads) {
		return errors.New("launch build mapping changed; request a new review")
	}
	if !reflect.DeepEqual(fresh.Plan, stored.Scenario.Plan) {
		return errors.New("launch plan changed; request a new review")
	}
	if !reflect.DeepEqual(fresh.Discovery, stored.Scenario.Discovery) || !slices.Equal(candidates, stored.Candidates) {
		return errors.New("launch selection changed; request a new review")
	}
	if !reflect.DeepEqual(fresh.Checks, stored.Scenario.Checks) {
		return errors.New("launch readiness checks changed; request a new review")
	}
	if fresh.Checks.Revision != fresh.Plan.Intent.Revision {
		return errors.New("launch readiness evidence is not bound to the reviewed revision")
	}
	for _, name := range requiredChecks {
		if fresh.Checks.Results[name] != "pass" {
			return fmt.Errorf("launch readiness evidence %q is missing, stale, or failed", name)
		}
	}
	if !reflect.DeepEqual(fresh.Readiness, stored.Scenario.Readiness) {
		return errors.New("launch readiness changed; request a new review")
	}
	if fresh.Readiness.Status != "ready" {
		return errors.New("launch is not ready for local rehearsal")
	}
	for _, finding := range fresh.Readiness.Findings {
		if finding.Severity == "block" {
			return errors.New("launch readiness contains a blocking finding")
		}
	}
	return nil
}

func sameSelection(a, b []launchcontract.Workload) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Kind != b[i].Kind || a[i].Port != b[i].Port {
			return false
		}
	}
	return true
}

func sameBuildMappings(a, b []launchcontract.Workload) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Dockerfile != b[i].Dockerfile {
			return false
		}
	}
	return true
}
