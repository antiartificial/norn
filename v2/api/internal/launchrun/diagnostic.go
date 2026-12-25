package launchrun

import (
	"errors"
	"fmt"
	"regexp"
	"time"
)

const maxDiagnosticObservations = 64

var (
	diagnosticIDPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,199}$`)
	diagnosticRevisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Diagnostic is an allowlisted summary of saved API rehearsal history. It
// describes a past local simulation, not current health or a guest checkpoint.
type Diagnostic struct {
	ReviewID       string   `json:"reviewId"`
	OperationID    string   `json:"operationId"`
	Revision       string   `json:"revision"`
	ActiveRevision string   `json:"activeRevision"`
	Status         string   `json:"status"`
	ObservedAt     string   `json:"observedAt"`
	Signals        []string `json:"signals"`
	Next           string   `json:"next"`
	Simulation     bool     `json:"simulation"`
}

// Diagnostics converts a saved rehearsal result into a bounded, allowlisted
// operator summary. Free-form findings, events, workload names, and errors are
// deliberately excluded.
func Diagnostics(r Result) (Diagnostic, error) {
	if !diagnosticIDPattern.MatchString(r.ReviewID) || !diagnosticIDPattern.MatchString(r.OperationID) ||
		!diagnosticRevisionPattern.MatchString(r.Revision) ||
		(r.ActiveRevision != "" && !diagnosticRevisionPattern.MatchString(r.ActiveRevision)) ||
		len(r.Observations) > maxDiagnosticObservations {
		return Diagnostic{}, errors.New("invalid rehearsal result for diagnostics")
	}
	observedAt, err := time.Parse(time.RFC3339Nano, r.UpdatedAt)
	if err != nil || observedAt.Location() != time.UTC {
		return Diagnostic{}, errors.New("invalid rehearsal result for diagnostics")
	}

	next, err := validateDiagnosticDisposition(r)
	if err != nil {
		return Diagnostic{}, err
	}

	type counts struct{ pass, fail, unknown int }
	candidate := map[string]*counts{"route": {}, "canary": {}}
	retained := map[string]*counts{"route": {}, "canary": {}}
	for _, observation := range r.Observations {
		at, parseErr := time.Parse(time.RFC3339Nano, observation.ObservedAt)
		if parseErr != nil || at.Location() != time.UTC || at.After(observedAt) {
			return Diagnostic{}, errors.New("invalid rehearsal result for diagnostics")
		}
		if observation.Signal != "route" && observation.Signal != "canary" {
			return Diagnostic{}, errors.New("invalid rehearsal result for diagnostics")
		}
		if observation.Result != "pass" && observation.Result != "fail" && observation.Result != "unknown" {
			return Diagnostic{}, errors.New("invalid rehearsal result for diagnostics")
		}
		var group map[string]*counts
		switch observation.Revision {
		case r.Revision:
			group = candidate
		case r.ActiveRevision:
			if r.Status != "rolled-back" {
				return Diagnostic{}, errors.New("invalid rehearsal result for diagnostics")
			}
			group = retained
		default:
			return Diagnostic{}, errors.New("invalid rehearsal result for diagnostics")
		}
		value := group[observation.Signal]
		switch observation.Result {
		case "pass":
			value.pass++
		case "fail":
			value.fail++
		case "unknown":
			value.unknown++
		}
	}

	signals := []string{
		"Saved local simulation",
		"Observations were recorded at observedAt",
		"candidate verification: " + r.Verification.Status,
	}
	for _, signal := range []string{"route", "canary"} {
		if count := candidate[signal]; count.pass+count.fail+count.unknown != 0 {
			signals = append(signals, formatDiagnosticCounts("candidate", signal, count.pass, count.fail, count.unknown))
		}
	}
	if r.Status == "rolled-back" {
		signals = append(signals, "The candidate was not retained. The previous verified revision is active.")
		for _, signal := range []string{"route", "canary"} {
			if count := retained[signal]; count.pass+count.fail+count.unknown != 0 {
				signals = append(signals, formatDiagnosticCounts("retained checkpoint", signal, count.pass, count.fail, count.unknown))
			}
		}
	} else if r.Status == "verified" {
		signals = append(signals, "disposition: candidate became the saved active rehearsal revision")
	}

	return Diagnostic{
		ReviewID:       r.ReviewID,
		OperationID:    r.OperationID,
		Revision:       r.Revision,
		ActiveRevision: r.ActiveRevision,
		Status:         r.Status,
		ObservedAt:     observedAt.Format(time.RFC3339Nano),
		Signals:        signals,
		Next:           next,
		Simulation:     true,
	}, nil
}

func validateDiagnosticDisposition(r Result) (string, error) {
	if r.Verification.Status != "verified" && r.Verification.Status != "failed" && r.Verification.Status != "unknown" {
		return "", errors.New("invalid rehearsal result for diagnostics")
	}
	switch r.Status {
	case "verified":
		if r.ActiveRevision != r.Revision || r.Verification.Status != "verified" {
			break
		}
		return "Check the live deployment separately before acting on this saved result.", nil
	case "rolled-back":
		if r.ActiveRevision == "" || r.ActiveRevision == r.Revision || r.Verification.Status == "verified" {
			break
		}
		return "Review the candidate evidence and retained checkpoint before another bounded local rehearsal.", nil
	case "blocked":
		if r.ActiveRevision != "" || r.Verification.Status == "verified" {
			break
		}
		return "Correct the candidate evidence and establish a verified local checkpoint before rehearsing again.", nil
	case "interrupted":
		if r.Verification.Status != "unknown" || len(r.Observations) != 0 {
			break
		}
		return "Refresh this review before retrying. The interruption is not a health result.", nil
	}
	return "", errors.New("invalid rehearsal result for diagnostics")
}

func formatDiagnosticCounts(role, signal string, pass, fail, unknown int) string {
	return fmt.Sprintf("%s %s: pass=%d fail=%d unknown=%d", role, signal, pass, fail, unknown)
}
