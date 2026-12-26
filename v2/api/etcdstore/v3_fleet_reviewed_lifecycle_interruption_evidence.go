package etcdstore

// Reviewed lifecycle interruption evidence is a historical inspection, not
// permission to retry, release a fence, or claim workload readiness.
import (
	"time"

	"github.com/google/uuid"
	"norn/v2/api/fleet/operator"
)

type ReviewedLifecycleInterruptionEvidence struct {
	AttemptID                 string    `json:"attemptId"`
	BindingSHA256             string    `json:"bindingSha256"`
	WriterGeneration          int64     `json:"writerGeneration"`
	WriterHolder              string    `json:"writerHolder"`
	AuthorityStartObserved    *bool     `json:"authorityStartObserved"`
	JournalStartObserved      *bool     `json:"journalStartObserved"`
	AuthorityTerminalObserved *bool     `json:"authorityTerminalObserved"`
	JournalCompletionObserved *bool     `json:"journalCompletionObserved"`
	ObservationsConsistent    *bool     `json:"observationsConsistent"`
	StateRelation             string    `json:"stateRelation"`
	ObservedStateSHA256       string    `json:"observedStateSha256"`
	ObservedBackendVersionID  string    `json:"observedBackendVersionId"`
	NextAction                string    `json:"nextAction"`
	ObservedAt                time.Time `json:"observedAt"`
	TargetFenceHeld           *bool     `json:"targetFenceHeld"`
	BackendFenceHeld          *bool     `json:"backendFenceHeld"`
}

// New publications cannot label terminal evidence consistent without a
// journal start. Keep the historical validation unchanged for signed records.
func consistentNewReviewedLifecycleInterruption(e ReviewedLifecycleInterruptionEvidence) bool {
	return e.ObservationsConsistent != nil && e.AuthorityTerminalObserved != nil && e.JournalStartObserved != nil &&
		!(*e.ObservationsConsistent && *e.AuthorityTerminalObserved && !*e.JournalStartObserved)
}

// validateReviewedLifecycleInterruption checks all relationships that the
// authority can independently establish. Journal-only assertions remain the
// responsibility of the separately authenticated read-only inspector.
func validateReviewedLifecycleInterruption(e ReviewedLifecycleInterruptionEvidence, bindingSHA string, generation int64, holder string,
	state operator.StateVersion, start *ReviewedLifecycleEffectStart, terminal *ReviewedLifecycleTerminalReceipt, now time.Time) error {
	if uuid.Validate(e.AttemptID) != nil || !lifecycleSHA.MatchString(e.BindingSHA256) || e.BindingSHA256 != bindingSHA ||
		e.WriterGeneration < 1 || e.WriterGeneration > 1<<53-1 || e.WriterGeneration != generation || uuid.Validate(e.WriterHolder) != nil || e.WriterHolder != holder ||
		e.AuthorityStartObserved == nil || e.JournalStartObserved == nil || e.AuthorityTerminalObserved == nil ||
		e.JournalCompletionObserved == nil || e.ObservationsConsistent == nil || e.TargetFenceHeld == nil || e.BackendFenceHeld == nil ||
		!*e.TargetFenceHeld || !*e.BackendFenceHeld || e.ObservedAt.IsZero() || e.ObservedAt.Before(now.Add(-2*time.Minute)) || e.ObservedAt.After(now.Add(30*time.Second)) {
		return operator.ErrInvalid
	}
	if *e.AuthorityStartObserved != (start != nil) || *e.AuthorityTerminalObserved != (terminal != nil) || (terminal != nil && start == nil) {
		return ErrLifecycleReservationConflict
	}
	if (start != nil && (start.RecordedAt.IsZero() || start.RecordedAt.After(e.ObservedAt.Add(5*time.Second)))) ||
		(terminal != nil && (terminal.RecordedAt.IsZero() || terminal.RecordedAt.After(e.ObservedAt.Add(5*time.Second)))) {
		return ErrLifecycleReservationConflict
	}
	if (e.ObservedStateSHA256 == "") != (e.ObservedBackendVersionID == "") ||
		(e.ObservedStateSHA256 != "" && (!lifecycleSHA.MatchString(e.ObservedStateSHA256) || e.ObservedBackendVersionID == "null" || len(e.ObservedBackendVersionID) > 1024)) {
		return operator.ErrInvalid
	}
	for _, r := range e.ObservedBackendVersionID {
		if r < 0x21 || r > 0x7e {
			return operator.ErrInvalid
		}
	}
	relation := "different_state"
	if e.ObservedStateSHA256 == "" {
		if state.Absent {
			relation = "matches_reviewed_state"
		} else {
			relation = "state_absent"
		}
	} else if terminal != nil && e.ObservedStateSHA256 == terminal.Evidence.PostStateSHA256 && e.ObservedBackendVersionID == terminal.Evidence.PostBackendVersionID {
		relation = "matches_authority_terminal"
	} else if !state.Absent && e.ObservedStateSHA256 == state.SnapshotSHA256 && e.ObservedBackendVersionID == state.BackendVersion {
		relation = "matches_reviewed_state"
	} else if !state.Absent && e.ObservedStateSHA256 == state.SnapshotSHA256 {
		relation = "same_bytes_different_version"
	}
	if e.StateRelation != relation {
		return ErrLifecycleReservationConflict
	}
	if *e.ObservationsConsistent && ((*e.JournalStartObserved && start == nil) || (*e.JournalCompletionObserved && (!*e.JournalStartObserved || terminal == nil))) {
		return ErrLifecycleReservationConflict
	}
	next := "inspect_unconfirmed_start"
	if !*e.ObservationsConsistent {
		next = "investigate_conflicting_records"
	} else if terminal != nil && relation != "matches_authority_terminal" {
		next = "investigate_current_state"
	} else if terminal != nil && *e.JournalCompletionObserved {
		next = "review_held_fence_recovery"
	} else if terminal != nil {
		next = "inspect_terminal_and_journal"
	} else if start != nil || *e.JournalStartObserved {
		next = "inspect_interrupted_effect"
	}
	// Preserve historical receipts and allow a newer inspector to surface a
	// changed state when neither authority nor journal has a recorded start.
	changedWithoutStart := next == "inspect_unconfirmed_start" && relation != "matches_reviewed_state"
	if e.NextAction != next && !(changedWithoutStart && e.NextAction == "investigate_current_state") {
		return ErrLifecycleReservationConflict
	}
	return nil
}
