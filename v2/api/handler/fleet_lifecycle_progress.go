package handler

import (
	"norn/v2/api/fleet/operator"
	"time"
)

// Progress is a read-time interpretation of verified records, not another
// durable transition. It does not establish present provider state, liveness,
// workload readiness, permission to apply, or permission to release fences.
type fleetLifecycleProgressView struct {
	SchemaVersion   string `json:"schemaVersion"`
	Code            string `json:"code"`
	Message         string `json:"message"`
	AuthorizesApply bool   `json:"authorizesApply"`
	ReleasesFence   bool   `json:"releasesFence"`
}

// Preflight reports explain a queued request, but do not prove that the
// reported condition still holds. Keep the existing progress code so older
// clients can display the more useful message without a contract upgrade.
func queuedExecutionMessage(at time.Time, code string) string {
	conditions := map[string]string{
		"review_unconfirmed":          "the protected review could not be verified",
		"broker_unavailable":          "the admission listener could not be reached",
		"containment_unavailable":     "continuous writer and credential-issuer containment was unavailable",
		"containment_unconfirmed":     "continuous writer and credential-issuer containment could not be confirmed",
		"isolation_unconfirmed":       "executor identity and writer isolation could not be confirmed",
		"protected_scope_unconfirmed": "the protected management scope could not be verified",
		"load_balancer_vpc_unknown":   "a load balancer VPC association was unknown",
		"load_balancer_vpc_protected": "a load balancer was associated with a protected VPC",
		"executor_unavailable":        "executor readiness could not be confirmed",
		"executor_not_ready":          "the executor reported it was not ready",
		"source_unconfirmed":          "the protected source could not be verified",
		"state_unconfirmed":           "the reviewed state could not be verified",
		"authority_changed":           "the authority or target could not be confirmed or had changed",
		"authority_unconfirmed":       "the operation or reservation could not be confirmed",
		"admission_expired":           "the backend admission had expired",
	}
	condition, ok := conditions[code]
	if !ok || at.IsZero() {
		return "The execution request is queued. Current controller readiness is unconfirmed."
	}
	return "The execution request is queued. At " + at.UTC().Format(time.RFC3339) +
		", the controller reported that " + condition + ". This is historical; current readiness is unconfirmed."
}

func lifecycleProgress(v fleetLifecycleView) *fleetLifecycleProgressView {
	result := func(code, message string) *fleetLifecycleProgressView {
		return &fleetLifecycleProgressView{SchemaVersion: "norn.fleet-lifecycle-progress/v1", Code: code, Message: message}
	}
	// An inspection is historical, but it must not be hidden by an older
	// positive receipt when it found a disagreement or a different state.
	var after time.Time
	if v.EffectStart != nil {
		after = v.EffectStart.RecordedAt
	}
	if v.ScopedTerminalObservation != nil {
		after = v.ScopedTerminalObservation.RecordedAt
	}
	if v.TerminalObservation != nil {
		after = v.TerminalObservation.RecordedAt
	}
	inspectionWarning := func(observed, recorded time.Time, consistent, terminal, journalStart, journalComplete *bool, relation string) string {
		if observed.IsZero() || consistent == nil || terminal == nil || journalStart == nil || journalComplete == nil {
			return ""
		}
		// The inspector and authority clocks may differ, and separate
		// authority replicas can have a small clock skew. Suppress an older
		// warning only when both observation and publication clearly precede
		// the later evidence by more than the accepted five-second skew.
		if !after.IsZero() && !recorded.IsZero() && observed.Before(after.Add(-5*time.Second)) && recorded.Before(after.Add(-5*time.Second)) {
			return ""
		}
		if !*consistent || (*terminal && !*journalStart) {
			return "conflicting records"
		}
		if !*terminal && (v.TerminalObservation != nil || v.ScopedTerminalObservation != nil) {
			return "that no terminal receipt was observed"
		}
		if *terminal && relation != "matches_authority_terminal" {
			return "state differing from the terminal receipt"
		}
		if *terminal && !*journalComplete {
			return "an unconfirmed journal completion"
		}
		if !*terminal && (relation == "different_state" || relation == "same_bytes_different_version" || relation == "state_absent") {
			return "state differing from the reviewed state"
		}
		return ""
	}
	warning := ""
	if v.InterruptionObservation != nil {
		e := v.InterruptionObservation.Evidence
		warning = inspectionWarning(e.ObservedAt, v.InterruptionObservation.RecordedAt, e.ObservationsConsistent, e.AuthorityTerminalObserved, e.JournalStartObserved, e.JournalCompletionObserved, e.StateRelation)
	}
	if v.LifecycleInterruptionObservation != nil {
		e := v.LifecycleInterruptionObservation.Evidence
		warning = inspectionWarning(e.ObservedAt, v.LifecycleInterruptionObservation.RecordedAt, e.ObservationsConsistent, e.AuthorityTerminalObserved, e.JournalStartObserved, e.JournalCompletionObserved, e.StateRelation)
	}
	if warning != "" {
		return result("inspection_attention", "An interruption inspection reported "+warning+". This is historical evidence; reopen the operation and inspect the journal and current state before any recovery action.")
	}
	// The current inspection attempt remains queued, unresolved or failed
	// until its status changes, even if a terminal receipt was recorded later.
	// It does not invalidate that receipt or establish current provider state.
	inspectionPending := func(status string) *fleetLifecycleProgressView {
		switch status {
		case "queued":
			return result("inspection_attention", "An interruption inspection is queued; its result and current state are unconfirmed. Any terminal evidence remains historical.")
		case "inspection_unconfirmed":
			return result("inspection_attention", "An interruption inspection was claimed, but its result is unconfirmed. Inspect the attempt and journal before recovery.")
		case "inspection_failed":
			return result("inspection_attention", "An interruption inspection reported failure. Inspect the attempt and journal; current state remains unconfirmed.")
		case "publication_unconfirmed":
			return result("inspection_attention", "An interruption inspection's publication is unconfirmed. Reopen the attempt and inspect the journal before recovery.")
		}
		return nil
	}
	if v.InterruptionInspection != nil {
		i := v.InterruptionInspection
		if pending := inspectionPending(i.Status); pending != nil {
			return pending
		}
	}
	if v.LifecycleInterruptionInspection != nil {
		i := v.LifecycleInterruptionInspection
		if pending := inspectionPending(i.Status); pending != nil {
			return pending
		}
	}
	if v.ScopedTerminalObservation != nil {
		return result("scope_verified", "The terminal verifier recorded the reviewed infrastructure scope as verified. Current state, workload readiness and fence release remain unconfirmed.")
	}
	if v.TerminalObservation != nil {
		return result("poststate_verified", "The terminal verifier recorded reconciled state and provider absence as verified. Current state is unconfirmed; this does not release a fence or establish protected teardown.")
	}
	if v.ExecutionReturned != nil {
		return result("execution_returned", "The controller reported that the effect returned. Infrastructure verification and workload readiness are unconfirmed.")
	}
	if v.EffectStart != nil {
		return result("effect_outcome_unconfirmed", "An effect start was recorded; its outcome is unconfirmed. Inspect the operation and journal before any retry.")
	}
	if v.ExternalRemovalExecutionWithdrawal != nil || (v.ExecutionRequest != nil && v.ExecutionRequest.Status == "withdrawn") {
		return result("execution_withdrawn", "The execution request was withdrawn. No effect was cancelled and no fence was released.")
	}
	if v.ExternalRemovalExecutionDispatch != nil || v.ExecutionDispatch != nil {
		return result("dispatch_unconfirmed", "Dispatch was recorded, but delivery and effect are unconfirmed. Inspect the operation and journal before recovery.")
	}
	if v.ReservationObservation != nil && v.ReservationObservation.Status == "unconfirmed" {
		return result("reservation_unconfirmed", "The target reservation could not be confirmed. Inspect the authority and journal before another action.")
	}
	if v.AdmissionObservation != nil {
		if v.AdmissionObservation.Expired {
			return result("admission_expired", "The recorded backend admission has expired. Inspect both fences and the journal; do not repeat an effect.")
		}
		if v.ExternalRemovalExecutionRequest != nil {
			if v.ExternalRemovalExecutionPreflight != nil {
				return result("execution_queued", queuedExecutionMessage(v.ExternalRemovalExecutionPreflight.RecordedAt, v.ExternalRemovalExecutionPreflight.Code))
			}
			return result("execution_queued", "The reconciliation execution request is queued. Current controller readiness is unconfirmed.")
		}
		return result("admission_observed", "Backend admission was observed. An effect start is not recorded; inspect current evidence before proceeding.")
	}
	if v.ExecutionRequest != nil {
		switch v.ExecutionRequest.Status {
		case "queued":
			if v.ExecutionPreflight != nil {
				code := v.ExecutionPreflight.Code
				if v.ExecutionPreflight.Detail != "" {
					code = v.ExecutionPreflight.Detail
				}
				return result("execution_queued", queuedExecutionMessage(v.ExecutionPreflight.RecordedAt, code))
			}
			return result("execution_queued", queuedExecutionMessage(time.Time{}, ""))
		case "dispatch_unconfirmed":
			if v.ReservationObservation != nil && v.ReservationObservation.Status == "held" {
				return result("reservation_observed", "The execution request was claimed and the target reservation was observed held. Backend admission is not recorded.")
			}
			return result("execution_claimed", "The controller claimed the execution request; dispatch is unconfirmed. Inspect the operation and journal before retrying.")
		case "review_superseded":
			return result("review_superseded", "The selected review changed before this request was claimed. Inspect the current review before creating another request.")
		}
	}
	if v.Action == operator.ReconcileExternal {
		if v.ApprovalObservation != nil && v.ApprovalObservation.Expired {
			return result("approval_expired", "The recorded reconciliation approval has expired. Inspect the review and fences before proceeding.")
		}
		// Ignore earlier stage requests once their corresponding durable result
		// exists; retained attempts are history, not the current step.
		for i := len(v.StageRequests) - 1; i >= 0; i-- {
			stage := v.StageRequests[i]
			if (stage.Request.Stage == "refresh-inputs" || stage.Request.Stage == "plan") && v.Plan != nil ||
				stage.Request.Stage == "reserve" && v.ReservationObservation != nil && v.ReservationObservation.Status == "held" ||
				stage.Request.Stage == "approval-request" && v.ApprovalRequest != nil {
				continue
			}
			switch stage.Status {
			case "queued":
				return result("stage_queued", "A reconciliation preparation stage is queued. Inspect its recorded stage and current verifier readiness.")
			case "dispatch_unconfirmed":
				return result("stage_unconfirmed", "A reconciliation preparation stage was claimed; its outcome is unconfirmed. Inspect its evidence before retrying.")
			case "evidence_unconfirmed":
				return result("stage_unconfirmed", "A reconciliation preparation stage could not be verified. Inspect its evidence and authority before retrying.")
			}
		}
		if v.ApprovalObservation != nil {
			return result("approval_observed", "A protected reconciliation review was observed. Fresh checks and separate admission remain required.")
		}
		if v.ApprovalRequest != nil {
			return result("approval_pending", "The reconciliation review handoff is recorded; protected approval is not yet observed.")
		}
		if v.ReservationObservation != nil && v.ReservationObservation.Status == "held" {
			return result("reservation_observed", "The target reservation was observed held. Inspect the review and prepare the protected approval handoff.")
		}
	} else {
		if v.ApprovalDenial != nil {
			return result("approval_denied", "The reviewer denied this plan. Execution is blocked. Start a new operation for any revised plan.")
		}
		if v.ApprovalReview != nil {
			return result("approval_observed", "A protected review was observed. Fresh state checks, admission and fencing remain required.")
		}
		if v.ApprovalReviewSelection != nil || v.ApprovalChallenge != nil {
			return result("approval_pending", "The review handoff is prepared; independent approval has not yet been observed.")
		}
	}
	if v.Plan != nil {
		return result("plan_recorded", "A plan is recorded. Inspect its review and scope before preparing a protected approval handoff.")
	}
	if v.PlanVerification != nil {
		switch v.PlanVerification.Status {
		case "queued", "retry_queued":
			return result("plan_verification_queued", "Plan verification is queued. A verified review is not yet recorded.")
		case "dispatch_unconfirmed":
			if v.PlanVerification.Diagnostic != nil {
				switch v.PlanVerification.Diagnostic.Code {
				case "plan_checks_unqualified":
					return result("plan_verification_unconfirmed", "The verifier reported failed, unresolved or unsupported plan checks. No verified review was recorded; inspect the protected plan before preparing a corrected operation.")
				case "plan_state_review_required":
					return result("plan_verification_unconfirmed", "The verifier reported a state change requiring separate review. No verified review was recorded; inspect the protected plan before another action.")
				case "plan_inputs_changed":
					return result("plan_verification_unconfirmed", "The verifier reported that an input changed during plan verification. No verified review was recorded; inspect the operation, target, source and current state before preparing another plan.")
				}
			}
			return result("plan_verification_unconfirmed", "Plan verification was claimed; its outcome is unconfirmed. Inspect the attempt before retrying.")
		}
	}
	if v.PlanSelection != nil {
		return result("plan_selected", "A protected plan run is selected; independent verification is not yet recorded.")
	}
	if v.PlanLaunch != nil {
		switch v.PlanLaunch.Status {
		case "queued":
			return result("plan_launch_queued", "A plan launch request is queued. Current launcher activity is unconfirmed.")
		case "dispatch_unconfirmed":
			return result("plan_dispatch_unconfirmed", "A plan launch was claimed; GitHub dispatch is unconfirmed. Inspect the operation and GitHub before another launch.")
		case "dispatch_reported":
			return result("plan_run_reported", "The launcher reported a plan run. Its result and plan have not been independently verified.")
		}
	}
	return result("intent_recorded", "The request is recorded. A plan has not yet been verified.")
}
