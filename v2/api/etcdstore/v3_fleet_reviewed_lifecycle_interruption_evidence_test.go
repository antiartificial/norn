package etcdstore

import (
	"strings"
	"testing"
	"time"

	"norn/v2/api/fleet/operator"
)

func TestReviewedLifecycleInterruptionEvidence(t *testing.T) {
	now := time.Now().UTC()
	no, yes := false, true
	sha := strings.Repeat("a", 64)
	state := operator.StateVersion{Lineage: "lineage", Serial: 1, BackendVersion: "v1", SnapshotSHA256: sha}
	e := ReviewedLifecycleInterruptionEvidence{AttemptID: "01234567-89ab-4cde-8123-456789abcdef", BindingSHA256: sha,
		WriterGeneration: 4, WriterHolder: "11111111-1111-4111-8111-111111111111", AuthorityStartObserved: &no, JournalStartObserved: &no,
		AuthorityTerminalObserved: &no, JournalCompletionObserved: &no, ObservationsConsistent: &yes,
		StateRelation: "matches_reviewed_state", ObservedStateSHA256: sha, ObservedBackendVersionID: "v1",
		NextAction: "inspect_unconfirmed_start", ObservedAt: now, TargetFenceHeld: &yes, BackendFenceHeld: &yes}
	validate := func(value ReviewedLifecycleInterruptionEvidence, prior operator.StateVersion, start *ReviewedLifecycleEffectStart, terminal *ReviewedLifecycleTerminalReceipt) error {
		return validateReviewedLifecycleInterruption(value, sha, 4, e.WriterHolder, prior, start, terminal, now)
	}
	if err := validate(e, state, nil, nil); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*ReviewedLifecycleInterruptionEvidence){
		"missing boolean":   func(v *ReviewedLifecycleInterruptionEvidence) { v.JournalStartObserved = nil },
		"released fence":    func(v *ReviewedLifecycleInterruptionEvidence) { v.BackendFenceHeld = &no },
		"wrong generation":  func(v *ReviewedLifecycleInterruptionEvidence) { v.WriterGeneration++ },
		"stale observation": func(v *ReviewedLifecycleInterruptionEvidence) { v.ObservedAt = now.Add(-3 * time.Minute) },
		"incorrect state":   func(v *ReviewedLifecycleInterruptionEvidence) { v.StateRelation = "different_state" },
		"false next step":   func(v *ReviewedLifecycleInterruptionEvidence) { v.NextAction = "review_held_fence_recovery" },
		"unpaired state":    func(v *ReviewedLifecycleInterruptionEvidence) { v.ObservedBackendVersionID = "" },
		"false consistency": func(v *ReviewedLifecycleInterruptionEvidence) { v.JournalStartObserved = &yes },
	} {
		t.Run(name, func(t *testing.T) {
			value := e
			mutate(&value)
			if validate(value, state, nil, nil) == nil {
				t.Fatal("invalid evidence accepted")
			}
		})
	}
	start := &ReviewedLifecycleEffectStart{RecordedAt: now}
	running := e
	running.AuthorityStartObserved = &yes
	running.JournalStartObserved = &yes
	running.NextAction = "inspect_interrupted_effect"
	if err := validate(running, state, start, nil); err != nil {
		t.Fatal(err)
	}
	conflict := running
	conflict.ObservationsConsistent = &no
	conflict.NextAction = "investigate_conflicting_records"
	if err := validate(conflict, state, start, nil); err != nil {
		t.Fatal(err)
	}
	terminal := &ReviewedLifecycleTerminalReceipt{RecordedAt: now, Evidence: ReviewedLifecycleTerminalEvidence{PostStateSHA256: strings.Repeat("b", 64), PostBackendVersionID: "v2"}}
	completed := running
	completed.AuthorityTerminalObserved = &yes
	completed.JournalCompletionObserved = &yes
	completed.ObservedStateSHA256 = terminal.Evidence.PostStateSHA256
	completed.ObservedBackendVersionID = "v2"
	completed.StateRelation = "matches_authority_terminal"
	completed.NextAction = "review_held_fence_recovery"
	if err := validate(completed, state, start, terminal); err != nil {
		t.Fatal(err)
	}
	completed.JournalStartObserved = &no
	if validate(completed, state, start, terminal) == nil {
		t.Fatal("completion without journal start accepted")
	}
	legacy := completed
	legacy.JournalCompletionObserved = &no
	legacy.NextAction = "inspect_terminal_and_journal"
	if validate(legacy, state, start, terminal) != nil {
		t.Fatal("historical terminal observation should remain readable")
	}
	if consistentNewReviewedLifecycleInterruption(legacy) {
		t.Fatal("new terminal observation without journal start accepted as consistent")
	}
	legacy.ObservationsConsistent = &no
	legacy.NextAction = "investigate_conflicting_records"
	if validate(legacy, state, start, terminal) != nil || !consistentNewReviewedLifecycleInterruption(legacy) {
		t.Fatal("explicit conflict should be accepted")
	}
	absent := e
	absent.ObservedStateSHA256 = ""
	absent.ObservedBackendVersionID = ""
	if err := validate(absent, operator.StateVersion{Absent: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	absent.StateRelation = "state_absent"
	if err := validate(absent, state, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, observed := range []ReviewedLifecycleInterruptionEvidence{
		absent,
		func() ReviewedLifecycleInterruptionEvidence {
			v := e
			v.ObservedBackendVersionID = "v2"
			v.StateRelation = "same_bytes_different_version"
			return v
		}(),
		func() ReviewedLifecycleInterruptionEvidence {
			v := e
			v.ObservedStateSHA256 = strings.Repeat("b", 64)
			v.StateRelation = "different_state"
			return v
		}(),
	} {
		for _, action := range []string{"inspect_unconfirmed_start", "investigate_current_state"} {
			observed.NextAction = action
			if err := validate(observed, state, nil, nil); err != nil {
				t.Fatalf("%s with %s: %v", observed.StateRelation, action, err)
			}
		}
	}
	unchanged := e
	unchanged.NextAction = "investigate_current_state"
	if validate(unchanged, state, nil, nil) == nil {
		t.Fatal("unchanged state accepted changed-state guidance")
	}
}
