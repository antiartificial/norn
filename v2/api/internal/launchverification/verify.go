// Package launchverification evaluates supplied functional evidence without live requests.
package launchverification

import (
	"fmt"
	"slices"
	"strings"
	"time"

	c "norn/v2/api/internal/launchcontract"
)

// Verify requires the latest required signal for each workload at the intended
// revision. Evidence at now and now-maxAge is fresh. Equal-time duplicates are
// harmless; different revisions or results at that time are conflicting.
// Malformed timestamps and future evidence cannot safely be ordered and block
// verification even when another observation passes. A fresh, latest explicit
// failure at the intended revision takes precedence over unknown evidence.
// A verified report describes only supplied evidence, never approval to mutate.
func Verify(p c.Plan, observations []c.Observation, now time.Time, maxAge time.Duration) c.Report {
	r := c.Report{Status: "verified", Findings: []c.Finding{}}
	add := func(code, message, action string) {
		r.Findings = append(r.Findings, c.Finding{Code: "verification." + code, Severity: "block", Message: message, Action: action})
		if r.Status != "failed" {
			r.Status = "unknown"
		}
	}
	if now.IsZero() || maxAge < 0 {
		add("window.invalid", "The evidence freshness window is invalid.", "Supply a nonzero current time and a nonnegative maximum age.")
		return r
	}
	if !validRevision(p.Intent.Revision) {
		add("plan.revision", "The intended revision is not a lowercase full Git SHA.", "Supply the intended 40-character lowercase hexadecimal Git SHA.")
	}
	if len(p.Intent.Workloads) == 0 {
		add("plan.empty", "The plan contains no workloads to verify.", "Supply a plan with at least one intended workload.")
	}
	for _, finding := range p.Findings {
		if finding.Severity == "block" {
			add("plan.blocked", "The plan contains blocking findings.", "Resolve the plan's blocking findings before accepting verification.")
			break
		}
	}
	workloads := slices.Clone(p.Intent.Workloads)
	slices.SortFunc(workloads, func(a, b c.Workload) int { return strings.Compare(a.Name, b.Name) })
	byName := make(map[string][]c.Observation)
	for _, observation := range observations {
		byName[observation.Name] = append(byName[observation.Name], observation)
	}
	for i, workload := range workloads {
		label := fmt.Sprintf("Workload %q", workload.Name)
		if strings.TrimSpace(workload.Name) == "" {
			add("workload.name", "A workload has an empty name.", "Give every intended workload a unique nonempty name.")
			continue
		}
		if (i > 0 && workloads[i-1].Name == workload.Name) || (i+1 < len(workloads) && workloads[i+1].Name == workload.Name) {
			if i == 0 || workloads[i-1].Name != workload.Name {
				add("workload.duplicate", label+" occurs more than once in the plan.", "Give every intended workload a unique name.")
			}
			continue
		}
		var signal string
		switch workload.Kind {
		case "endpoint":
			signal = "route"
		case "worker":
			signal = "canary"
		default:
			add("workload.kind", label+" has an unsupported kind.", "Use endpoint or worker as the workload kind.")
			continue
		}
		var latest time.Time
		var candidates []c.Observation
		badTime, future, badSignal := false, false, false
		for _, observation := range byName[workload.Name] {
			if observation.Signal != signal {
				badSignal = true
				continue
			}
			at, err := time.Parse(time.RFC3339Nano, observation.ObservedAt)
			_, offset := at.Zone()
			if err != nil || at.IsZero() || offset != 0 {
				badTime = true
				continue
			}
			if at.After(now) {
				future = true
				continue
			}
			if latest.IsZero() || at.After(latest) {
				latest = at
				candidates = candidates[:0]
			}
			if at.Equal(latest) {
				candidates = append(candidates, observation)
			}
		}
		if badSignal {
			add("evidence.signal", label+" has evidence with an unsupported signal for its kind.", "Supply only "+signal+" evidence for this workload.")
		}
		if badTime {
			add("evidence.timestamp", label+" has evidence without a valid UTC timestamp.", "Supply RFC3339 UTC timestamps for the required signal.")
		}
		if future {
			add("evidence.future", label+" has evidence dated after the current time.", "Correct the evidence clock and supply a current observation.")
		}
		if len(candidates) == 0 {
			add("evidence.missing", label+" has no usable "+signal+" evidence.", "Supply a fresh "+signal+" observation at the intended revision.")
			continue
		}
		if latest.Before(now.Add(-maxAge)) {
			add("evidence.stale", label+" has only stale "+signal+" evidence.", "Collect a fresh observation at the intended revision.")
			continue
		}
		conflict, mismatch, unknown, invalid, failed := false, false, false, false, false
		first := candidates[0]
		for _, observation := range candidates {
			conflict = conflict || observation.Revision != first.Revision || observation.Result != first.Result
			if !validRevision(observation.Revision) || observation.Revision != p.Intent.Revision {
				mismatch = true
				continue
			}
			switch observation.Result {
			case "pass":
			case "fail":
				failed = true
			case "unknown":
				unknown = true
			default:
				invalid = true
			}
		}
		if conflict {
			add("evidence.conflict", label+" has conflicting latest observations.", "Supply a newer authoritative observation resolving the conflicting evidence.")
		}
		if mismatch {
			add("evidence.revision", label+" has latest evidence for a different or invalid revision.", "Supply newer evidence for the intended full Git SHA.")
		}
		if unknown {
			add("evidence.unknown", label+" has an unknown latest result.", "Collect a conclusive result for the required signal.")
		}
		if invalid {
			add("evidence.result", label+" has an unsupported latest result.", "Use pass, fail, or unknown for the observation result.")
		}
		if failed {
			add("evidence.failed", label+" failed its latest "+signal+" verification.", "Investigate the failure and collect fresh evidence after fixing it.")
			r.Status = "failed"
		}
	}
	slices.SortFunc(r.Findings, func(a, b c.Finding) int {
		if order := strings.Compare(a.Code, b.Code); order != 0 {
			return order
		}
		return strings.Compare(a.Message, b.Message)
	})
	return r
}

func validRevision(revision string) bool {
	return len(revision) == 40 && strings.IndexFunc(revision, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) == -1
}
