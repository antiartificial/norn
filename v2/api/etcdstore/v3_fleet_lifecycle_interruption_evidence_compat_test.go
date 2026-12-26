package etcdstore

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestNewInterruptionEvidenceRejectsTerminalWithoutJournalStart(t *testing.T) {
	yes, no := true, false
	e := ExternalRemovalInterruptionEvidence{
		AttemptID: uuid.NewString(), WriterHolder: uuid.NewString(), WriterGeneration: 1,
		BindingSHA256: strings.Repeat("a", 64), ObservedStateSHA256: strings.Repeat("b", 64),
		ObservedBackendVersionID: "v2", ObservedAt: time.Now(), TargetFenceHeld: &yes, BackendFenceHeld: &yes,
		AuthorityStartObserved: &yes, JournalStartObserved: &no, AuthorityTerminalObserved: &yes,
		JournalCompletionObserved: &no, ObservationsConsistent: &yes,
		StateRelation: "matches_authority_terminal", NextAction: "inspect_terminal_and_journal",
	}
	if !validInterruptionEvidence(e) {
		t.Fatal("historical observation must remain readable")
	}
	if validNewInterruptionEvidence(e) {
		t.Fatal("new terminal observation without journal start was accepted as consistent")
	}
	e.ObservationsConsistent = &no
	e.NextAction = "investigate_conflicting_records"
	if !validNewInterruptionEvidence(e) {
		t.Fatal("explicit conflicting observation rejected")
	}
	e.JournalStartObserved = &yes
	e.ObservationsConsistent = &yes
	e.NextAction = "inspect_terminal_and_journal"
	if !validNewInterruptionEvidence(e) {
		t.Fatal("terminal with started journal rejected")
	}
}

func TestExternalInterruptionEvidenceChecksAuthorityRecordChronology(t *testing.T) {
	observed := time.Now().UTC()
	start := &LifecycleEffectStart{RecordedAt: observed.Add(-time.Second)}
	terminal := &ExternalRemovalTerminalReceipt{RecordedAt: observed.Add(5 * time.Second)}
	if !externalInterruptionChronologyValid(observed, start, terminal) {
		t.Fatal("valid observation or bounded clock skew rejected")
	}
	terminal.RecordedAt = observed.Add(5*time.Second + time.Nanosecond)
	if externalInterruptionChronologyValid(observed, start, terminal) {
		t.Fatal("terminal recorded after observation accepted")
	}
	terminal.RecordedAt = observed
	start.RecordedAt = observed.Add(6 * time.Second)
	if externalInterruptionChronologyValid(observed, start, terminal) {
		t.Fatal("start recorded after observation accepted")
	}
	start.RecordedAt = time.Time{}
	if externalInterruptionChronologyValid(observed, start, nil) {
		t.Fatal("missing start timestamp accepted")
	}
	if !externalInterruptionChronologyValid(observed, nil, nil) {
		t.Fatal("absence of authority records rejected")
	}
}

func TestExternalInterruptionChangedStateWithoutStartAcceptsOldAndNewGuidance(t *testing.T) {
	yes, no := true, false
	e := ExternalRemovalInterruptionEvidence{AttemptID: uuid.NewString(), WriterHolder: uuid.NewString(), WriterGeneration: 1,
		BindingSHA256: strings.Repeat("a", 64), ObservedStateSHA256: strings.Repeat("b", 64), ObservedBackendVersionID: "v2",
		ObservedAt: time.Now(), TargetFenceHeld: &yes, BackendFenceHeld: &yes, AuthorityStartObserved: &no,
		JournalStartObserved: &no, AuthorityTerminalObserved: &no, JournalCompletionObserved: &no, ObservationsConsistent: &yes}
	for _, relation := range []string{"different_state", "same_bytes_different_version"} {
		e.StateRelation = relation
		for _, action := range []string{"inspect_unconfirmed_start", "investigate_current_state"} {
			e.NextAction = action
			if !validNewInterruptionEvidence(e) {
				t.Fatalf("%s with %s rejected", relation, action)
			}
		}
	}
	e.StateRelation = "matches_reviewed_state"
	if validNewInterruptionEvidence(e) {
		t.Fatal("unchanged state accepted changed-state guidance")
	}
}
