package handler

import (
	"strings"
	"testing"
	"time"

	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

func TestLifecycleProgressDistinguishesRecordedEvidenceFromOutcome(t *testing.T) {
	plan := &operator.Plan{}
	for _, tc := range []struct {
		name, code string
		view       fleetLifecycleView
	}{
		{"intent", "intent_recorded", fleetLifecycleView{}},
		{"launch queued", "plan_launch_queued", fleetLifecycleView{PlanLaunch: &etcdstore.LifecyclePlanLaunchView{Status: "queued"}}},
		{"launch lost", "plan_dispatch_unconfirmed", fleetLifecycleView{PlanLaunch: &etcdstore.LifecyclePlanLaunchView{Status: "dispatch_unconfirmed"}}},
		{"run selected", "plan_selected", fleetLifecycleView{PlanSelection: &etcdstore.LifecyclePlanSelection{}}},
		{"plan retained", "plan_recorded", fleetLifecycleView{Operation: operator.Operation{Plan: plan}}},
		{"review observed", "approval_observed", fleetLifecycleView{ApprovalReview: &fleetLifecycleApprovalReviewView{}}},
		{"claim response unconfirmed", "execution_claimed", fleetLifecycleView{ExecutionRequest: &etcdstore.LifecycleExecutionRequestView{Status: "dispatch_unconfirmed"}}},
		{"reservation unconfirmed", "reservation_unconfirmed", fleetLifecycleView{ExecutionRequest: &etcdstore.LifecycleExecutionRequestView{Status: "dispatch_unconfirmed"}, ReservationObservation: &fleetLifecycleReservationView{Status: "unconfirmed"}}},
		{"withdrawn", "execution_withdrawn", fleetLifecycleView{ExecutionRequest: &etcdstore.LifecycleExecutionRequestView{Status: "withdrawn"}}},
		{"expired admission", "admission_expired", fleetLifecycleView{AdmissionObservation: &fleetLifecycleAdmissionView{Expired: true}}},
		{"start dominates expired admission", "effect_outcome_unconfirmed", fleetLifecycleView{AdmissionObservation: &fleetLifecycleAdmissionView{Expired: true}, EffectStart: &fleetLifecycleEffectStartView{Status: "outcome_unknown"}}},
		{"returned is not verified", "execution_returned", fleetLifecycleView{EffectStart: &fleetLifecycleEffectStartView{Status: "outcome_unknown"}, ExecutionReturned: &etcdstore.LifecycleExecutionReturned{}}},
		{"scoped result", "scope_verified", fleetLifecycleView{EffectStart: &fleetLifecycleEffectStartView{Status: "scope_verified"}, ScopedTerminalObservation: &fleetLifecycleScopedTerminalView{}}},
		{"reconciliation result", "poststate_verified", fleetLifecycleView{EffectStart: &fleetLifecycleEffectStartView{Status: "poststate_verified"}, TerminalObservation: &fleetLifecycleTerminalView{}}},
		{"reconciliation stage", "stage_unconfirmed", fleetLifecycleView{Operation: operator.Operation{Action: operator.ReconcileExternal}, StageRequests: []etcdstore.ExternalRemovalStageView{{Request: etcdstore.ExternalRemovalStageRequest{Stage: "plan"}, Status: "dispatch_unconfirmed"}}}},
		{"stage evidence unavailable", "stage_unconfirmed", fleetLifecycleView{Operation: operator.Operation{Action: operator.ReconcileExternal}, StageRequests: []etcdstore.ExternalRemovalStageView{{Request: etcdstore.ExternalRemovalStageRequest{Stage: "plan"}, Status: "evidence_unconfirmed"}}}},
		{"expired approval dominates queued admission", "approval_expired", fleetLifecycleView{Operation: operator.Operation{Action: operator.ReconcileExternal, Plan: plan}, ApprovalObservation: &fleetLifecycleApprovalView{Expired: true}, StageRequests: []etcdstore.ExternalRemovalStageView{{Request: etcdstore.ExternalRemovalStageRequest{Stage: "admit"}, Status: "queued"}}}},
		{"historical plan stage", "plan_recorded", fleetLifecycleView{Operation: operator.Operation{Action: operator.ReconcileExternal, Plan: plan}, StageRequests: []etcdstore.ExternalRemovalStageView{{Request: etcdstore.ExternalRemovalStageRequest{Stage: "plan"}, Status: "dispatch_unconfirmed"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := lifecycleProgress(tc.view)
			if got == nil || got.SchemaVersion != "norn.fleet-lifecycle-progress/v1" || got.Code != tc.code || got.Message == "" || len(got.Message) > 512 || got.AuthorizesApply || got.ReleasesFence {
				t.Fatalf("unexpected progress: %+v", got)
			}
		})
	}
	got := lifecycleProgress(fleetLifecycleView{ScopedTerminalObservation: &fleetLifecycleScopedTerminalView{}})
	if !strings.Contains(got.Message, "workload readiness") || !strings.Contains(got.Message, "fence release") {
		t.Fatalf("scoped evidence overclaims: %+v", got)
	}
	got = lifecycleProgress(fleetLifecycleView{ExecutionReturned: &etcdstore.LifecycleExecutionReturned{}})
	if !strings.Contains(got.Message, "controller reported") || !strings.Contains(got.Message, "verification") {
		t.Fatalf("return attribution or scope differs: %+v", got)
	}
}

func TestLifecycleProgressDoesNotHideLaterInspectionWarnings(t *testing.T) {
	now := time.Now().UTC()
	yes, no := true, false
	terminal := &fleetLifecycleTerminalView{RecordedAt: now}
	evidence := etcdstore.ExternalRemovalInterruptionEvidence{ObservedAt: now.Add(time.Second), ObservationsConsistent: &yes, AuthorityTerminalObserved: &yes, JournalStartObserved: &yes, JournalCompletionObserved: &yes, StateRelation: "matches_authority_terminal"}
	view := fleetLifecycleView{TerminalObservation: terminal, InterruptionObservation: &etcdstore.ExternalRemovalInterruptionObservation{Evidence: evidence}}
	if got := lifecycleProgress(view); got.Code != "poststate_verified" {
		t.Fatalf("matching observation: %+v", got)
	}
	for _, test := range []struct {
		name   string
		change func(*etcdstore.ExternalRemovalInterruptionEvidence)
		phrase string
	}{
		{"state changed", func(e *etcdstore.ExternalRemovalInterruptionEvidence) { e.StateRelation = "different_state" }, "state differing"},
		{"conflict", func(e *etcdstore.ExternalRemovalInterruptionEvidence) { e.ObservationsConsistent = &no }, "conflicting records"},
		{"legacy terminal without journal start", func(e *etcdstore.ExternalRemovalInterruptionEvidence) { e.JournalStartObserved = &no }, "conflicting records"},
		{"incomplete journal", func(e *etcdstore.ExternalRemovalInterruptionEvidence) { e.JournalCompletionObserved = &no }, "unconfirmed journal completion"},
	} {
		t.Run(test.name, func(t *testing.T) {
			e := evidence
			test.change(&e)
			view.InterruptionObservation.Evidence = e
			got := lifecycleProgress(view)
			if got.Code != "inspection_attention" || !strings.Contains(got.Message, test.phrase) || got.AuthorizesApply || got.ReleasesFence {
				t.Fatalf("warning: %+v", got)
			}
		})
	}
	evidence.StateRelation = "different_state"
	evidence.ObservedAt = now.Add(-10 * time.Second)
	view.InterruptionObservation.Evidence = evidence
	view.InterruptionObservation.RecordedAt = now.Add(-10 * time.Second)
	if got := lifecycleProgress(view); got.Code != "poststate_verified" {
		t.Fatalf("older inspection displaced later terminal: %+v", got)
	}
	for _, tc := range []struct {
		name               string
		observed, recorded time.Time
	}{
		{"inspector clock behind", now.Add(-time.Second), now.Add(time.Second)},
		{"authority clocks close", now.Add(-10 * time.Second), now.Add(-time.Second)},
		{"late publication", now.Add(-10 * time.Second), now.Add(time.Second)},
		{"publication time unavailable", now.Add(-10 * time.Second), time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view.InterruptionObservation.Evidence.ObservedAt = tc.observed
			view.InterruptionObservation.RecordedAt = tc.recorded
			if got := lifecycleProgress(view); got.Code != "inspection_attention" {
				t.Fatalf("ambiguous ordering hid inspection: %+v", got)
			}
		})
	}
	reviewed := etcdstore.ReviewedLifecycleInterruptionEvidence{ObservedAt: now.Add(time.Second), ObservationsConsistent: &yes, AuthorityTerminalObserved: &yes, JournalStartObserved: &yes, JournalCompletionObserved: &yes, StateRelation: "different_state"}
	other := fleetLifecycleView{ScopedTerminalObservation: &fleetLifecycleScopedTerminalView{RecordedAt: now}, LifecycleInterruptionObservation: &etcdstore.ReviewedLifecycleInterruptionObservation{Evidence: reviewed}}
	if got := lifecycleProgress(other); got.Code != "inspection_attention" || !strings.Contains(got.Message, "state differing") {
		t.Fatalf("reviewed warning: %+v", got)
	}
}

func TestLifecycleProgressDoesNotHideInspectionWithoutTerminal(t *testing.T) {
	now := time.Now().UTC()
	yes, no := true, false
	external := fleetLifecycleView{TerminalObservation: &fleetLifecycleTerminalView{RecordedAt: now},
		InterruptionObservation: &etcdstore.ExternalRemovalInterruptionObservation{RecordedAt: now.Add(time.Second),
			Evidence: etcdstore.ExternalRemovalInterruptionEvidence{ObservedAt: now.Add(-time.Second), ObservationsConsistent: &yes,
				AuthorityTerminalObserved: &no, JournalStartObserved: &yes, JournalCompletionObserved: &no, StateRelation: "matches_reviewed_state"}}}
	reviewed := fleetLifecycleView{ScopedTerminalObservation: &fleetLifecycleScopedTerminalView{RecordedAt: now},
		LifecycleInterruptionObservation: &etcdstore.ReviewedLifecycleInterruptionObservation{RecordedAt: now.Add(time.Second),
			Evidence: etcdstore.ReviewedLifecycleInterruptionEvidence{ObservedAt: now.Add(-time.Second), ObservationsConsistent: &yes,
				AuthorityTerminalObserved: &no, JournalStartObserved: &yes, JournalCompletionObserved: &no, StateRelation: "matches_reviewed_state"}}}
	for _, view := range []fleetLifecycleView{external, reviewed} {
		got := lifecycleProgress(view)
		if got.Code != "inspection_attention" || !strings.Contains(got.Message, "terminal receipt") || got.AuthorizesApply || got.ReleasesFence {
			t.Fatalf("ambiguous inspection hidden: %+v", got)
		}
	}
	external.InterruptionObservation.Evidence.ObservedAt = now.Add(-10 * time.Second)
	external.InterruptionObservation.RecordedAt = now.Add(-10 * time.Second)
	if got := lifecycleProgress(external); got.Code != "poststate_verified" {
		t.Fatalf("clearly older inspection displaced terminal: %+v", got)
	}
	external.TerminalObservation = nil
	external.EffectStart = &fleetLifecycleEffectStartView{RecordedAt: now}
	if got := lifecycleProgress(external); got.Code != "effect_outcome_unconfirmed" {
		t.Fatalf("inspection invented a terminal receipt: %+v", got)
	}
}

func TestLifecycleProgressShowsUnfinishedInspectionsAfterTerminalEvidence(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct{ status, phrase string }{
		{"queued", "inspection is queued"},
		{"inspection_unconfirmed", "result is unconfirmed"},
		{"inspection_failed", "reported failure"},
		{"publication_unconfirmed", "publication is unconfirmed"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			external := fleetLifecycleView{TerminalObservation: &fleetLifecycleTerminalView{RecordedAt: now},
				InterruptionInspection: &etcdstore.ExternalRemovalInterruptionInspectionView{Status: tc.status,
					Request: etcdstore.ExternalRemovalInterruptionInspectionRequest{RequestedAt: now.Add(time.Second)}}}
			reviewed := fleetLifecycleView{ScopedTerminalObservation: &fleetLifecycleScopedTerminalView{RecordedAt: now},
				LifecycleInterruptionInspection: &etcdstore.ReviewedLifecycleInterruptionInspectionView{Status: tc.status,
					Request: etcdstore.ReviewedLifecycleInterruptionInspectionRequest{RequestedAt: now.Add(time.Second)}}}
			for _, view := range []fleetLifecycleView{external, reviewed} {
				got := lifecycleProgress(view)
				if got.Code != "inspection_attention" || !strings.Contains(got.Message, tc.phrase) || got.AuthorizesApply || got.ReleasesFence {
					t.Fatalf("unfinished inspection hidden: %+v", got)
				}
			}
			external.InterruptionInspection.Request.RequestedAt = now.Add(-10 * time.Second)
			if got := lifecycleProgress(external); got.Code != "inspection_attention" || !strings.Contains(got.Message, tc.phrase) {
				t.Fatalf("unfinished older inspection hidden by terminal: %+v", got)
			}
			reviewed.LifecycleInterruptionInspection.Request.RequestedAt = now.Add(-10 * time.Second)
			if got := lifecycleProgress(reviewed); got.Code != "inspection_attention" || !strings.Contains(got.Message, tc.phrase) {
				t.Fatalf("unfinished older reviewed inspection hidden by terminal: %+v", got)
			}
			external.InterruptionInspection.Claim = &etcdstore.ExternalRemovalInterruptionInspectionClaim{ClaimedAt: now.Add(time.Second)}
			if got := lifecycleProgress(external); got.Code != "inspection_attention" {
				t.Fatalf("later claim hidden: %+v", got)
			}
		})
	}
}

func TestLifecycleProgressExplainsPlanDiagnosticWithoutSuggestingRetry(t *testing.T) {
	for _, tc := range []struct{ code, phrase string }{
		{"plan_checks_unqualified", "failed, unresolved or unsupported plan checks"},
		{"plan_state_review_required", "state change requiring separate review"},
		{"plan_inputs_changed", "input changed during plan verification"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			view := fleetLifecycleView{PlanVerification: &etcdstore.LifecyclePlanVerificationView{
				Status: "dispatch_unconfirmed", Diagnostic: &etcdstore.LifecyclePlanVerificationDiagnostic{Code: tc.code},
			}}
			got := lifecycleProgress(view)
			if got.Code != "plan_verification_unconfirmed" || !strings.Contains(got.Message, tc.phrase) ||
				!strings.Contains(got.Message, "No verified review") || strings.Contains(got.Message, "retry") || got.AuthorizesApply || got.ReleasesFence {
				t.Fatalf("diagnostic progress: %+v", got)
			}
		})
	}
}

func TestQueuedProgressIncludesHistoricalPreflightWithoutClaimingCurrentReadiness(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 20, 30, 0, time.UTC)
	for _, tc := range []struct {
		name, phrase string
		view         fleetLifecycleView
	}{
		{"reviewed containment detail", "credential-issuer containment was unavailable", fleetLifecycleView{
			ExecutionRequest: &etcdstore.LifecycleExecutionRequestView{Status: "queued"},
			ExecutionPreflight: &fleetLifecycleExecutionPreflightView{LifecycleExecutionPreflightObservation: etcdstore.LifecycleExecutionPreflightObservation{
				Code: "isolation_unconfirmed", RecordedAt: at}, Detail: "containment_unavailable"},
		}},
		{"reviewed executor", "executor reported it was not ready", fleetLifecycleView{
			ExecutionRequest: &etcdstore.LifecycleExecutionRequestView{Status: "queued"},
			ExecutionPreflight: &fleetLifecycleExecutionPreflightView{LifecycleExecutionPreflightObservation: etcdstore.LifecycleExecutionPreflightObservation{
				Code: "executor_not_ready", RecordedAt: at}},
		}},
		{"external containment", "credential-issuer containment could not be confirmed", fleetLifecycleView{
			AdmissionObservation: &fleetLifecycleAdmissionView{}, ExternalRemovalExecutionRequest: &etcdstore.ExternalRemovalExecutionRequest{},
			ExternalRemovalExecutionPreflight: &etcdstore.ExternalRemovalExecutionPreflight{Code: "containment_unconfirmed", RecordedAt: at},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := lifecycleProgress(tc.view)
			if got.Code != "execution_queued" || !strings.Contains(got.Message, tc.phrase) ||
				!strings.Contains(got.Message, "2026-12-24T10:20:30Z") || !strings.Contains(got.Message, "historical") ||
				!strings.Contains(got.Message, "current readiness is unconfirmed") || got.AuthorizesApply || got.ReleasesFence {
				t.Fatalf("queued diagnostic: %+v", got)
			}
		})
	}
	view := fleetLifecycleView{
		ExecutionRequest: &etcdstore.LifecycleExecutionRequestView{Status: "dispatch_unconfirmed"},
		ExecutionPreflight: &fleetLifecycleExecutionPreflightView{LifecycleExecutionPreflightObservation: etcdstore.LifecycleExecutionPreflightObservation{
			Code: "executor_not_ready", RecordedAt: at}},
	}
	if got := lifecycleProgress(view); got.Code != "execution_claimed" || strings.Contains(got.Message, "queued") {
		t.Fatalf("older preflight obscured later claim: %+v", got)
	}
	if got := queuedExecutionMessage(at, "unrecognized"); strings.Contains(got, "controller reported") {
		t.Fatalf("unrecognized diagnostic was presented as a fact: %s", got)
	}
}
