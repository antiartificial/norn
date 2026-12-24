// Package launchrecovery decides the outcome of an offline launch rehearsal.
// It performs no rollout, rollback, persistence, or network operation.
package launchrecovery

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchverification"
	"norn/v2/api/model"
)

const verificationMaxAge = 5 * time.Minute

// Decision is the deterministic disposition of a local-only rehearsal.
type Decision struct {
	Status         string
	ActiveRevision string
	Verification   launchcontract.Report
	Events         []string
}

// Decide evaluates supplied observations and chooses the revision that a local
// simulation would retain. previousRevision is treated as the caller's known-
// good revision only when it is a lowercase full Git SHA. Decide never changes
// a running service or any persisted state.
func Decide(previousRevision string, plan launchcontract.Plan, observations []launchcontract.Observation, now time.Time) Decision {
	report := launchverification.Verify(plan, observations, now, verificationMaxAge)
	if !validLocalPlan(plan) {
		addFinding(&report, launchcontract.Finding{
			Code:     "recovery.plan.local_spec",
			Severity: "block",
			Message:  "The rehearsal requires a valid deployment-disabled local InfraSpec matching the plan.",
			Action:   "Regenerate and review the disabled local InfraSpec before rehearsing recovery.",
		})
	}

	if report.Status == "verified" {
		return Decision{
			Status:         "verified",
			ActiveRevision: plan.Intent.Revision,
			Verification:   report,
			Events: []string{
				fmt.Sprintf("local simulation: verified candidate revision %s", plan.Intent.Revision),
			},
		}
	}

	if validRevision(previousRevision) {
		return Decision{
			Status:         "rolled-back",
			ActiveRevision: previousRevision,
			Verification:   report,
			Events: []string{
				fmt.Sprintf("local simulation: verification %s; rolled back to known-good revision %s", report.Status, previousRevision),
			},
		}
	}

	if previousRevision != "" {
		addFinding(&report, launchcontract.Finding{
			Code:     "recovery.previous.revision",
			Severity: "block",
			Message:  "The previous revision is not a lowercase full Git SHA and cannot be treated as known good.",
			Action:   "Supply an exact previously verified 40-character lowercase Git SHA.",
		})
	}
	return Decision{
		Status:         "blocked",
		ActiveRevision: "",
		Verification:   report,
		Events: []string{
			fmt.Sprintf("local simulation: verification %s; blocked because no known-good revision is available", report.Status),
		},
	}
}

func addFinding(report *launchcontract.Report, finding launchcontract.Finding) {
	report.Findings = append(report.Findings, finding)
	if report.Status == "verified" {
		report.Status = "unknown"
	}
	sort.SliceStable(report.Findings, func(i, j int) bool {
		if report.Findings[i].Code != report.Findings[j].Code {
			return report.Findings[i].Code < report.Findings[j].Code
		}
		return report.Findings[i].Message < report.Findings[j].Message
	})
}

func validLocalPlan(plan launchcontract.Plan) bool {
	if plan.Intent.Environment != "local" || hasBlockingFinding(plan.Findings) {
		return false
	}
	spec, err := model.ParseInfraSpecDocument([]byte(plan.SpecYAML))
	if err != nil || spec.Deploy || spec.App != plan.Intent.Name || spec.Repo == nil || spec.Repo.AutoDeploy || spec.Repo.URL != plan.Intent.Source || spec.Repo.Branch != plan.Intent.Revision {
		return false
	}
	if len(spec.Processes) != len(plan.Intent.Workloads) || !slices.Equal(sortedUnique(spec.Secrets), sortedUnique(plan.SecretKeys)) {
		return false
	}
	dockerfiles := map[string]struct{}{}
	for _, workload := range plan.Intent.Workloads {
		process, ok := spec.Processes[workload.Name]
		if !ok || process.Port != workload.Port {
			return false
		}
		if workload.Dockerfile != "" {
			dockerfiles[workload.Dockerfile] = struct{}{}
		}
	}
	if len(dockerfiles) > 1 {
		return false
	}
	if len(dockerfiles) == 0 {
		if spec.Build != nil && spec.Build.Dockerfile != "" {
			return false
		}
	} else {
		for dockerfile := range dockerfiles {
			if spec.Build == nil || spec.Build.Dockerfile != dockerfile {
				return false
			}
		}
	}
	return model.ValidateSpecWithOptions(spec, model.ValidationOptions{NetworkMode: "local"}).Valid
}

func hasBlockingFinding(findings []launchcontract.Finding) bool {
	for _, finding := range findings {
		if finding.Severity == "block" {
			return true
		}
	}
	return false
}

func sortedUnique(values []string) []string {
	result := slices.Clone(values)
	slices.Sort(result)
	return slices.Compact(result)
}

func validRevision(revision string) bool {
	return len(revision) == 40 && strings.IndexFunc(revision, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) == -1
}
