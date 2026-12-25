package cmd

import (
	"strings"
	"testing"
)

func TestInterruptionInterpretationFlagsHistoricalMissingJournalStart(t *testing.T) {
	status, next := interruptionInterpretation(true, false, true, "inspect_terminal_and_journal", "different_state")
	if status != "conflict: terminal recorded without a journal start" || next != interruptionGuidance("investigate_conflicting_records") {
		t.Fatalf("unexpected interpretation: %q %q", status, next)
	}
	status, next = interruptionInterpretation(true, true, true, "inspect_terminal_and_journal", "matches_authority_terminal")
	if status != "consistent" || next != interruptionGuidance("inspect_terminal_and_journal") {
		t.Fatalf("changed matching observation: %q %q", status, next)
	}
	_, next = interruptionInterpretation(false, false, true, "inspect_unconfirmed_start", "different_state")
	if next != interruptionGuidance("investigate_current_state") {
		t.Fatalf("changed state not surfaced: %q", next)
	}
}

func TestInterruptionGuidanceDoesNotSuggestRetryOrRelease(t *testing.T) {
	for _, action := range []string{"inspect_unconfirmed_start", "inspect_interrupted_effect", "inspect_terminal_and_journal", "review_held_fence_recovery", "investigate_current_state", "investigate_conflicting_records", "unrecognized"} {
		if got := interruptionGuidance(action); got == "" || got == action || strings.Contains(got, "retry") || strings.Contains(got, "release") {
			t.Fatalf("missing guidance for %q: %q", action, got)
		}
	}
}
