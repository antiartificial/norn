package etcdstore

// A signed inspection receipt is historical evidence, never a retry or release grant.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
	"time"
)

type ExternalRemovalInterruptionEvidence struct {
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
	TargetFenceHeld           *bool     `json:"targetFenceHeld"`
	BackendFenceHeld          *bool     `json:"backendFenceHeld"`
	ObservedAt                time.Time `json:"observedAt"`
}
type ExternalRemovalInterruptionObservation struct {
	SchemaVersion              string                              `json:"schemaVersion"`
	OperationID                string                              `json:"operationId"`
	TargetID                   string                              `json:"targetId"`
	FenceGeneration            int64                               `json:"fenceGeneration"`
	AuthorityEpoch             int64                               `json:"authorityEpoch"`
	PlanDigest                 string                              `json:"planDigest"`
	InspectedBy                string                              `json:"inspectedBy"`
	Evidence                   ExternalRemovalInterruptionEvidence `json:"evidence"`
	RecordedAt                 time.Time                           `json:"recordedAt"`
	AuthorizesApply            bool                                `json:"authorizesApply"`
	AuthorizesRetry            bool                                `json:"authorizesRetry"`
	ReleasesFence              bool                                `json:"releasesFence"`
	ProviderAbsenceEstablished bool                                `json:"providerAbsenceEstablished"`
	ProtectedDestroyPerformed  bool                                `json:"protectedDestroyPerformed"`
}
type interruptionObservationProof struct {
	Material  ExternalRemovalInterruptionObservation `json:"material"`
	Signature store.AcceptanceSignature              `json:"signature"`
}

func (s *V3OperationStore) externalRemovalInterruptionObservationAttemptKey(id, attempt string) string {
	return s.prefix + "/v3/fleet-lifecycle/interruption-inspection-observations/" + id + "/" + attempt
}
func validInterruptionEvidence(e ExternalRemovalInterruptionEvidence) bool {
	if uuid.Validate(e.AttemptID) != nil || uuid.Validate(e.WriterHolder) != nil || e.WriterGeneration < 1 || e.WriterGeneration > 9007199254740991 || !lifecycleSHA.MatchString(e.BindingSHA256) || !lifecycleSHA.MatchString(e.ObservedStateSHA256) || !safeReviewIdentity(e.ObservedBackendVersionID, 1024) || e.ObservedAt.IsZero() || e.AuthorityStartObserved == nil || e.JournalStartObserved == nil || e.AuthorityTerminalObserved == nil || e.JournalCompletionObserved == nil || e.ObservationsConsistent == nil || e.TargetFenceHeld == nil || !*e.TargetFenceHeld || e.BackendFenceHeld == nil || !*e.BackendFenceHeld {
		return false
	}
	if e.StateRelation != "matches_authority_terminal" && e.StateRelation != "matches_reviewed_state" && e.StateRelation != "same_bytes_different_version" && e.StateRelation != "different_state" {
		return false
	}
	if *e.ObservationsConsistent && ((*e.JournalStartObserved && !*e.AuthorityStartObserved) || (*e.JournalCompletionObserved && (!*e.JournalStartObserved || !*e.AuthorityTerminalObserved)) || (*e.AuthorityTerminalObserved && !*e.AuthorityStartObserved)) {
		return false
	}
	action := "inspect_unconfirmed_start"
	if !*e.ObservationsConsistent {
		action = "investigate_conflicting_records"
	} else if *e.AuthorityTerminalObserved && e.StateRelation != "matches_authority_terminal" {
		action = "investigate_current_state"
	} else if *e.AuthorityTerminalObserved && *e.JournalCompletionObserved {
		action = "review_held_fence_recovery"
	} else if *e.AuthorityTerminalObserved {
		action = "inspect_terminal_and_journal"
	} else if *e.AuthorityStartObserved || *e.JournalStartObserved {
		action = "inspect_interrupted_effect"
	}
	// Historical receipts used inspect_unconfirmed_start even when state had
	// changed. Accept both descriptions for this specific observation so a
	// newer inspector can call attention to the state without invalidating
	// existing signed receipts or requiring an atomic inspector rollout.
	changedWithoutStart := action == "inspect_unconfirmed_start" && e.StateRelation != "matches_reviewed_state"
	return e.NextAction == action || (changedWithoutStart && e.NextAction == "investigate_current_state")
}

// Apply stricter consistency rules only to new reports. Existing signed
// historical observations must remain readable under their original contract.
func validNewInterruptionEvidence(e ExternalRemovalInterruptionEvidence) bool {
	return validInterruptionEvidence(e) && !(*e.ObservationsConsistent && *e.AuthorityTerminalObserved && !*e.JournalStartObserved)
}

// Match the shared lifecycle observer's bounded clock-skew allowance. This
// applies to new publications; historical signed evidence remains readable.
func externalInterruptionChronologyValid(observed time.Time, start *LifecycleEffectStart, terminal *ExternalRemovalTerminalReceipt) bool {
	if start != nil && (start.RecordedAt.IsZero() || start.RecordedAt.After(observed.Add(5*time.Second))) {
		return false
	}
	if terminal != nil && (terminal.RecordedAt.IsZero() || terminal.RecordedAt.After(observed.Add(5*time.Second))) {
		return false
	}
	return true
}

func (s *V3OperationStore) RecordExternalRemovalInterruptionObservation(ctx context.Context, id, inspector string, e ExternalRemovalInterruptionEvidence) (ExternalRemovalInterruptionObservation, error) {
	var zero ExternalRemovalInterruptionObservation
	now := time.Now().UTC().Truncate(time.Microsecond)
	if s == nil || uuid.Validate(id) != nil || !validLifecycleDispatcher(inspector) || !validNewInterruptionEvidence(e) || e.ObservedAt.Before(now.Add(-2*time.Minute)) || e.ObservedAt.After(now.Add(30*time.Second)) {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadExternalRemovalInterruptionInspection(ctx, id)
	if err != nil || view.Status != "inspection_unconfirmed" || view.Request.AttemptID != e.AttemptID || view.Request.WriterGeneration != e.WriterGeneration || view.Claim == nil || view.Claim.ClaimedBy != inspector || e.ObservedAt.Before(view.Claim.ClaimedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	admission, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil {
		return zero, err
	}
	request, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil {
		return zero, err
	}
	if admission.TargetID != reservation.TargetID || admission.FenceGeneration != reservation.FenceGeneration || admission.AuthorityEpoch != reservation.AuthorityEpoch || admission.PlanDigest != reservation.PlanDigest || admission.Evidence.BindingSHA256 != e.BindingSHA256 || admission.Evidence.WriterGeneration != e.WriterGeneration || admission.Evidence.WriterHolder != e.WriterHolder || !admission.Evidence.BackendFenceHeld || admission.AuthorizesApply || admission.ReleasesFence {
		return zero, ErrLifecycleReservationConflict
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id), s.externalRemovalAdmissionKey(id), s.externalRemovalApprovalRequestKey(id), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID), s.interruptionInspectionCurrentKey(id), s.interruptionInspectionRequestKey(id, e.AttemptID), s.interruptionInspectionClaimKey(id, e.AttemptID), s.lifecycleEffectStartKey(id), s.externalRemovalTerminalKey(id), s.externalRemovalExecutionWithdrawalKey(id)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for i, row := range rows.Responses {
		n := len(row.GetResponseRange().Kvs)
		if (i < 11 && n != 1) || (i >= 11 && n > 1) {
			return zero, ErrLifecycleReservationConflict
		}
	}
	startValues := rows.Responses[11].GetResponseRange().Kvs
	withdrawals := rows.Responses[13].GetResponseRange().Kvs
	startExists := len(startValues) == 1
	if len(withdrawals) == 1 {
		if len(startValues) != 1 || !bytes.Equal(startValues[0].Value, withdrawals[0].Value) {
			return zero, ErrLifecycleReservationConflict
		}
		if _, err = s.ReadExternalRemovalExecutionWithdrawal(ctx, id); err != nil {
			return zero, err
		}
		startExists = false
	}
	terminalExists := len(rows.Responses[12].GetResponseRange().Kvs) == 1
	if startExists != *e.AuthorityStartObserved || terminalExists != *e.AuthorityTerminalObserved {
		return zero, ErrLifecycleReservationConflict
	}
	var start *LifecycleEffectStart
	if startExists {
		value, readErr := s.ReadExternalRemovalEffectStart(ctx, id)
		if readErr != nil {
			return zero, readErr
		}
		start = &value
	}
	var terminal ExternalRemovalTerminalReceipt
	var terminalForChronology *ExternalRemovalTerminalReceipt
	if terminalExists {
		terminal, err = s.ReadExternalRemovalTerminal(ctx, id)
		if err != nil {
			return zero, err
		}
		terminalForChronology = &terminal
	}
	if !externalInterruptionChronologyValid(e.ObservedAt, start, terminalForChronology) {
		return zero, ErrLifecycleReservationConflict
	}
	terminalMatch := terminalExists && terminal.Evidence.PostStateSHA256 == e.ObservedStateSHA256 && terminal.Evidence.PostBackendVersionID == e.ObservedBackendVersionID
	reviewedMatch := request.Binding.StateSHA256 == e.ObservedStateSHA256 && request.Binding.BackendVersionID == e.ObservedBackendVersionID
	expected := "different_state"
	if terminalMatch {
		expected = "matches_authority_terminal"
	} else if reviewedMatch {
		expected = "matches_reviewed_state"
	} else if request.Binding.StateSHA256 == e.ObservedStateSHA256 {
		expected = "same_bytes_different_version"
	}
	if e.StateRelation != expected {
		return zero, ErrLifecycleReservationConflict
	}
	checked, err := s.ReadExternalRemovalInterruptionInspection(ctx, id)
	if err != nil || checked.Status != "inspection_unconfirmed" || checked.Request != view.Request || checked.Claim == nil || *checked.Claim != *view.Claim {
		return zero, ErrLifecycleReservationConflict
	}
	checkedAdmission, err := s.ReadExternalRemovalAdmission(ctx, id)
	if err != nil || checkedAdmission != admission {
		return zero, ErrLifecycleReservationConflict
	}
	checkedRequest, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
	if err != nil || checkedRequest != request {
		return zero, ErrLifecycleReservationConflict
	}
	checkedReservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checkedReservation != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	result := ExternalRemovalInterruptionObservation{SchemaVersion: "norn.external-removal-interruption-observation/v1", OperationID: id, TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch, PlanDigest: reservation.PlanDigest, InspectedBy: inspector, Evidence: e, RecordedAt: now}
	raw, err := json.Marshal(result)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(interruptionObservationProof{Material: result, Signature: sig})
	if err != nil {
		return zero, err
	}
	cmps := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		values := rows.Responses[i].GetResponseRange().Kvs
		if len(values) == 0 {
			cmps = append(cmps, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else {
			cmps = append(cmps, clientv3.Compare(clientv3.ModRevision(key), "=", values[0].ModRevision))
		}
	}
	attemptKey := s.externalRemovalInterruptionObservationAttemptKey(id, e.AttemptID)
	cmps = append(cmps, clientv3.Compare(clientv3.CreateRevision(attemptKey), "=", 0), clientv3.Compare(clientv3.CreateRevision(s.interruptionInspectionFailureKey(id, e.AttemptID)), "=", 0))
	tx, err := s.kv.Txn(ctx).If(cmps...).Then(clientv3.OpPut(attemptKey, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return result, nil
}
func (s *V3OperationStore) ReadExternalRemovalInterruptionObservationAttempt(ctx context.Context, id, attempt string) (ExternalRemovalInterruptionObservation, error) {
	var zero ExternalRemovalInterruptionObservation
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(attempt) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalInterruptionObservationAttemptKey(id, attempt))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var proof interruptionObservationProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	v := proof.Material
	if v.SchemaVersion != "norn.external-removal-interruption-observation/v1" || v.OperationID != id || v.Evidence.AttemptID != attempt || v.TargetID == "" || v.FenceGeneration < 1 || v.AuthorityEpoch < 1 || !lifecycleSHA.MatchString(v.PlanDigest) || !validLifecycleDispatcher(v.InspectedBy) || !validInterruptionEvidence(v.Evidence) || v.RecordedAt.IsZero() || v.AuthorizesApply || v.AuthorizesRetry || v.ReleasesFence || v.ProviderAbsenceEstablished || v.ProtectedDestroyPerformed {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	request, err := s.readInterruptionInspectionRequest(ctx, id, attempt)
	if err != nil {
		return zero, err
	}
	claim, err := s.readInterruptionInspectionClaim(ctx, id, attempt)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	if err != nil || request.TargetID != v.TargetID || request.WriterGeneration != v.Evidence.WriterGeneration || claim.ClaimedBy != v.InspectedBy || v.Evidence.ObservedAt.Before(claim.ClaimedAt) || v.RecordedAt.Before(v.Evidence.ObservedAt.Add(-30*time.Second)) {
		return zero, ErrLifecycleReservationConflict
	}
	return v, nil
}
