// Package launchhealth summarizes a supplied disposable-guest checkpoint.
//
// API rehearsal history is simulated, historical evidence and does not report
// live health. A launchcheckpoint State records actual isolated guest fixtures,
// but it is still not evidence of a shared deployment or its current health.
// This package performs no I/O and never returns checkpoint reason text.
package launchhealth

import (
	"regexp"
	"strings"
	"time"

	"norn/v2/api/internal/launchcheckpoint"
)

const stalledAfter = 2 * time.Minute

var (
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// Report is an operator-safe summary of one supplied checkpoint observation.
type Report struct {
	Status string `json:"status"`
	Next   string `json:"next"`
}

// Assess classifies state as of now. It does not inspect a guest, deployment,
// API, or other resource, so even a verified result is an observation only.
func Assess(state launchcheckpoint.State, now time.Time) Report {
	if state == (launchcheckpoint.State{}) {
		return Report{
			Status: "absent",
			Next:   "Run the authorized isolated-fixture rehearsal to create a checkpoint.",
		}
	}
	if !validState(state, now) {
		return Report{
			Status: "invalid",
			Next:   "Stop and inspect the isolated-fixture checkpoint before retrying.",
		}
	}

	switch state.Stage {
	case "starting", "verifying", "promoting":
		if now.Sub(state.UpdatedAt) >= stalledAfter {
			return Report{
				Status: "stalled",
				Next:   "Recover the stalled isolated-fixture attempt before retrying.",
			}
		}
		return Report{
			Status: state.Stage,
			Next:   "Wait for the isolated-fixture checkpoint to advance.",
		}
	case "attention":
		return Report{
			Status: "rollback-failed",
			Next:   "Inspect the retained fixture bindings, then retry isolated recovery.",
		}
	case "interrupted":
		return Report{
			Status: "interrupted",
			Next:   "Recover the interrupted isolated-fixture attempt before retrying.",
		}
	case "verified":
		return Report{
			Status: "verified",
			Next:   "Re-probe the isolated fixture; this observation does not establish shared deployment health.",
		}
	case "rolled-back":
		return Report{
			Status: "rolled-back",
			Next:   "Review the isolated-fixture result before another rehearsal.",
		}
	default: // blocked
		return Report{
			Status: "blocked",
			Next:   "Establish a verified isolated-fixture baseline before retrying.",
		}
	}
}

func validState(state launchcheckpoint.State, now time.Time) bool {
	if now.IsZero() || state.UpdatedAt.IsZero() || state.UpdatedAt.After(now) ||
		!validTarget(state.Active) || !validTarget(state.Pending) {
		return false
	}

	active := state.Active != (launchcheckpoint.Target{})
	pending := state.Pending != (launchcheckpoint.Target{})
	switch state.Stage {
	case "starting", "verifying", "promoting", "interrupted", "attention":
		if !pending {
			return false
		}
	case "verified", "rolled-back":
		if !active || pending {
			return false
		}
	case "blocked":
		if active || pending {
			return false
		}
	default:
		return false
	}

	return !active || !pending || validPair(state.Active, state.Pending)
}

func validTarget(target launchcheckpoint.Target) bool {
	if target == (launchcheckpoint.Target{}) {
		return true
	}
	if !safeBinding(target.OperationID) || !revisionPattern.MatchString(target.Revision) ||
		!digestPattern.MatchString(target.Digest) {
		return false
	}
	if target.Endpoint == "" && target.Worker == "" {
		return false
	}
	if target.Endpoint != "" && (!safeBinding(target.Endpoint) || target.Port < 20000 || target.Port > 49999) {
		return false
	}
	if target.Worker != "" && (!safeBinding(target.Worker) || target.Endpoint == target.Worker) {
		return false
	}
	return target.Endpoint != "" || target.Port == 0
}

func validPair(active, pending launchcheckpoint.Target) bool {
	if active.OperationID == pending.OperationID ||
		(active.Endpoint == "") != (pending.Endpoint == "") ||
		(active.Worker == "") != (pending.Worker == "") {
		return false
	}
	if pending.Endpoint != "" && (pending.Endpoint == active.Endpoint || pending.Endpoint == active.Worker || pending.Port == active.Port) {
		return false
	}
	return pending.Worker == "" || pending.Worker != active.Worker && pending.Worker != active.Endpoint
}

func safeBinding(value string) bool {
	if value == "" || strings.TrimSpace(value) != value {
		return false
	}
	return strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) == -1
}
