package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func TestLifecycleReservationExcludesOtherWritersAndGenericRelease(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:recovery"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	create := func(key string) operator.Operation {
		req := LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: key, Action: operator.ReconcileExternal, SourceCommit: strings.Repeat("a", 40)}
		op, _, err := signedLifecycle(h, h.ctx(), req)
		if err != nil {
			t.Fatal(err)
		}
		hash := strings.Repeat("b", 64)
		plan := operator.Plan{Digest: hash, Account: "account", SourceCommit: req.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 1, BackendVersion: "v1", SnapshotSHA256: hash}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash}
		review := operator.PlanReview{SchemaVersion: "norn.external-removal-plan-review/v1", ReviewSHA256: hash,
			Resources: []operator.ReviewResource{{Address: "digitalocean_droplet.example", Type: "digitalocean_droplet", ID: "1", Change: "state_forget_external_absence"}},
			Outputs:   []operator.ReviewOutput{}, DatabaseAddresses: []string{}}
		planned, err := h.s.RecordVerifiedExternalRemovalPlan(h.ctx(), op.ID, 1, plan, review)
		if err != nil {
			t.Fatal(err)
		}
		return planned
	}
	a, b := create("one"), create("two")
	ids := []string{a.ID, b.ID}
	results := make([]LifecycleReservation, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = h.s.ReserveExternalRemovalFence(context.Background(), ids[i])
		}(i)
	}
	wg.Wait()
	winner := -1
	for i := range errs {
		if errs[i] == nil {
			if winner != -1 {
				t.Fatal("two reservations acquired one fence")
			}
			winner = i
		}
	}
	if winner < 0 {
		t.Fatalf("no reservation acquired: %v", errs)
	}
	reservation := results[winner]
	read, err := h.s.ReadLifecycleReservation(h.ctx(), reservation.OperationID)
	if err != nil || read != reservation {
		t.Fatalf("read: %+v %v", read, err)
	}
	fence, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = lifecycle.DecideAcquire(fence, reservation.OperationID, reservation.NonceSHA256, time.Now(), reservation.AuthorityEpoch); err == nil {
		t.Fatal("generic acquire accepted lifecycle holder")
	}
	if _, err = lifecycle.DecideBind(fence, reservation.OperationID, reservation.NonceSHA256, reservation.AuthorityEpoch); err == nil {
		t.Fatal("generic bind accepted lifecycle holder")
	}
	if err = lifecycle.DecideEvidenceWrite(fence, reservation.OperationID, reservation.AuthorityEpoch, lifecycle.EvidenceAdvance); err == nil {
		t.Fatal("generic evidence accepted lifecycle holder")
	}
	for _, mode := range []lifecycle.ReleaseMode{lifecycle.ReleaseModeSucceeded, lifecycle.ReleaseModeDispatchNotSubmitted, lifecycle.ReleaseModeTerminal, lifecycle.ReleaseModeAbandon} {
		if _, err = lifecycle.DecideRelease(fence, lifecycle.HolderFacts{}, mode, &lifecycle.TerminalProof{BoundApplyRunCompleted: true, ListingSnapshotSHA256: "snapshot"}, time.Now()); !errors.Is(err, lifecycle.ErrFleetTargetLifecycleRecoveryRequired) {
			t.Fatalf("generic release %s: %v", mode, err)
		}
	}
	if _, err = h.s.planFleetTargetRelease(h.ctx(), target.TargetID, fence.Generation, lifecycle.ReleaseModeTerminal, &lifecycle.TerminalProof{BoundApplyRunCompleted: true}, uuid.NewString(), time.Now()); !errors.Is(err, lifecycle.ErrFleetTargetLifecycleRecoveryRequired) {
		t.Fatalf("target release: %v", err)
	}
	occupancy, reason, err := h.s.FleetTargetOutcome(h.ctx(), target.TargetID, time.Now())
	if err != nil || occupancy != lifecycle.OccupancyUncertain || reason != lifecycle.ReasonLifecycleReserved {
		t.Fatalf("occupancy: %s %s %v", occupancy, reason, err)
	}
	if _, err = h.s.RecordExternalRemovalEffectStart(h.ctx(), reservation.OperationID, strings.Repeat("c", 64), strings.Repeat("d", 64), time.Now().Add(30*time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("start without approval accepted: %v", err)
	}
	winningOperation := []operator.Operation{a, b}[winner]
	beforeRequest := ExternalRemovalApprovalEvidence{Plan: *winningOperation.Plan, BindingSHA256: strings.Repeat("c", 64), ApprovalBindingSHA256: strings.Repeat("e", 64), OwnerApprovalSHA256: strings.Repeat("f", 64), GitHubReviewSHA256: strings.Repeat("1", 64), GitHubRunID: 123, PreflightSHA256: strings.Repeat("d", 64), ExpiresAt: time.Now().UTC().Add(45 * time.Second)}
	if _, err = h.s.RecordExternalRemovalApproval(h.ctx(), reservation.OperationID, beforeRequest); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("approval without request accepted: %v", err)
	}
	plan := winningOperation.Plan
	requestBinding := ExternalRemovalReviewBinding{SchemaVersion: "norn.external-removal-admission/v1", OperationID: reservation.OperationID,
		AccountID: reservation.Account, Backend: "fixture/state", StateBackendURI: reservation.StateBackend, SourceCommit: reservation.SourceCommit,
		InvocationID: "protected-invocation", HostID: "protected-host", TargetID: reservation.TargetID, TargetFenceGeneration: reservation.FenceGeneration,
		AuthorityEpoch: reservation.AuthorityEpoch, StateLineage: plan.State.Lineage, StateSerial: plan.State.Serial, StateVersion: 4,
		BackendVersionID: plan.State.BackendVersion, StateSHA256: plan.State.SnapshotSHA256, PlanBinarySHA256: plan.Digest,
		PlanJSONSHA256: strings.Repeat("2", 64), ReviewSHA256: plan.ResourceReviewSHA256, SourceOverlaySHA256: strings.Repeat("3", 64),
		ProviderScopeSHA256: strings.Repeat("4", 64), ProviderEvidenceSHA256: strings.Repeat("5", 64), SpacesWriterKeySHA256: strings.Repeat("6", 64), SourceManifestSHA256: strings.Repeat("7", 64)}
	legacyRequest := requestBinding
	legacyRequest.SpacesWriterKeySHA256 = ""
	if _, err = h.s.RecordExternalRemovalApprovalRequest(h.ctx(), reservation.OperationID, legacyRequest); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("new request without writer identity accepted: %v", err)
	}
	legacyRequest = requestBinding
	legacyRequest.SourceManifestSHA256 = ""
	if _, err = h.s.RecordExternalRemovalApprovalRequest(h.ctx(), reservation.OperationID, legacyRequest); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("new request without source manifest accepted: %v", err)
	}
	request, err := h.s.RecordExternalRemovalApprovalRequest(h.ctx(), reservation.OperationID, requestBinding)
	if err != nil || request.AuthorizesApply || !request.RequiresFreshVerification {
		t.Fatalf("approval request: %+v %v", request, err)
	}
	if _, err = h.s.RecordExternalRemovalApprovalRequest(h.ctx(), reservation.OperationID, requestBinding); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("request replay: %v", err)
	}
	requestKey := h.s.externalRemovalApprovalRequestKey(reservation.OperationID)
	requestRows, err := h.s.kv.Get(h.ctx(), requestKey)
	if err != nil || len(requestRows.Kvs) != 1 {
		t.Fatalf("request proof: %v", err)
	}
	var requestProof externalRemovalApprovalRequestProof
	if err = json.Unmarshal(requestRows.Kvs[0].Value, &requestProof); err != nil {
		t.Fatal(err)
	}
	requestProof.Material.Binding.HostID = "forged-host"
	forgedRequest, _ := json.Marshal(requestProof)
	if _, err = h.s.kv.Put(h.ctx(), requestKey, string(forgedRequest)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalApprovalRequest(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged review request accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), requestKey, string(requestRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	fullBinding, err := requestBinding.canonicalDigest(strings.Repeat("f", 64))
	if err != nil {
		t.Fatal(err)
	}
	approvalEvidence := ExternalRemovalApprovalEvidence{Plan: *winningOperation.Plan, BindingSHA256: fullBinding,
		ApprovalBindingSHA256: request.ApprovalBindingSHA256, OwnerApprovalSHA256: strings.Repeat("f", 64), GitHubReviewSHA256: strings.Repeat("1", 64),
		GitHubRunID: 123, PreflightSHA256: strings.Repeat("d", 64), ExpiresAt: time.Now().UTC().Add(45 * time.Second)}
	if _, err = h.s.RecordExternalRemovalApproval(h.ctx(), reservation.OperationID, approvalEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("approval without admission accepted: %v", err)
	}
	observedAt := time.Now().UTC().Truncate(time.Microsecond)
	admissionEvidence := ExternalRemovalAdmissionEvidence{BindingSHA256: fullBinding, OwnerApprovalSHA256: approvalEvidence.OwnerApprovalSHA256,
		PreAdmissionEvidenceSHA256: strings.Repeat("6", 64), WriterGeneration: 1, WriterHolder: uuid.NewString(), JournalAdmittedAt: observedAt.Add(-time.Second),
		JournalExpiresAt: observedAt.Add(4 * time.Minute), ObservedAt: observedAt, BackendFenceHeld: true}
	historicalApproval := request
	historicalApproval.Binding.SourceManifestSHA256 = ""
	historicalApproval.ApprovalBindingSHA256, err = historicalApproval.Binding.canonicalDigest("")
	if err != nil {
		t.Fatal(err)
	}
	historicalRaw, _ := json.Marshal(historicalApproval)
	historicalSignature, err := h.s.signer.Sign(h.ctx(), historicalRaw)
	if err != nil {
		t.Fatal(err)
	}
	historicalProof, _ := json.Marshal(externalRemovalApprovalRequestProof{Material: historicalApproval, Signature: historicalSignature})
	if _, err = h.s.kv.Put(h.ctx(), requestKey, string(historicalProof)); err != nil {
		t.Fatal(err)
	}
	if read, err := h.s.ReadExternalRemovalApprovalRequest(h.ctx(), reservation.OperationID); err != nil || read.Binding.SourceManifestSHA256 != "" {
		t.Fatalf("historical request unreadable: %+v %v", read, err)
	}
	if _, err = h.s.RecordExternalRemovalAdmission(h.ctx(), reservation.OperationID, admissionEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("historical request admitted without manifest: %v", err)
	}
	if _, err = h.s.kv.Put(h.ctx(), requestKey, string(requestRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	badAdmission := admissionEvidence
	badAdmission.BindingSHA256 = strings.Repeat("9", 64)
	if _, err = h.s.RecordExternalRemovalAdmission(h.ctx(), reservation.OperationID, badAdmission); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("mismatched admission accepted: %v", err)
	}
	admission, err := h.s.RecordExternalRemovalAdmission(h.ctx(), reservation.OperationID, admissionEvidence)
	if err != nil || admission.AuthorizesApply || admission.ReleasesFence {
		t.Fatalf("admission observation: %+v %v", admission, err)
	}
	if _, err = h.s.RecordExternalRemovalAdmission(h.ctx(), reservation.OperationID, admissionEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("admission replay: %v", err)
	}
	admissionKey := h.s.externalRemovalAdmissionKey(reservation.OperationID)
	admissionRows, err := h.s.kv.Get(h.ctx(), admissionKey)
	if err != nil || len(admissionRows.Kvs) != 1 {
		t.Fatalf("admission proof: %v", err)
	}
	var admissionProof externalRemovalAdmissionProof
	if err = json.Unmarshal(admissionRows.Kvs[0].Value, &admissionProof); err != nil {
		t.Fatal(err)
	}
	admissionProof.Material.Evidence.WriterGeneration++
	forgedAdmission, _ := json.Marshal(admissionProof)
	if _, err = h.s.kv.Put(h.ctx(), admissionKey, string(forgedAdmission)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalAdmission(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged admission accepted")
	}
	if _, err = h.s.RecordExternalRemovalApproval(h.ctx(), reservation.OperationID, approvalEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("approval with forged admission: %v", err)
	}
	if _, err = h.s.kv.Put(h.ctx(), admissionKey, string(admissionRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordExternalRemovalExecutionDispatch(h.ctx(), reservation.OperationID, "verifier"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("dispatch without request: %v", err)
	}
	type executionDelivery struct {
		request ExternalRemovalExecutionRequest
		err     error
	}
	deliveries := make([]executionDelivery, 8)
	startDeliveries := make(chan struct{})
	var deliveryWait sync.WaitGroup
	for i := range deliveries {
		deliveryWait.Add(1)
		go func(i int) {
			defer deliveryWait.Done()
			<-startDeliveries
			deliveries[i].request, deliveries[i].err = h.s.RequestExternalRemovalExecution(context.Background(), reservation.OperationID, "operator")
		}(i)
	}
	close(startDeliveries)
	deliveryWait.Wait()
	var execution ExternalRemovalExecutionRequest
	created := 0
	for _, delivery := range deliveries {
		if delivery.err == nil {
			created++
			execution = delivery.request
		} else if !errors.Is(delivery.err, ErrLifecycleReservationConflict) {
			t.Fatalf("unexpected execution delivery error: %v", delivery.err)
		}
	}
	if created != 1 || execution.AuthorizesApply || execution.BindingSHA256 != admissionEvidence.BindingSHA256 {
		t.Fatalf("execution deliveries created=%d request=%+v", created, execution)
	}
	if readback, e := h.s.ReadExternalRemovalExecutionRequest(h.ctx(), reservation.OperationID); e != nil || readback != execution {
		t.Fatalf("execution readback: %+v %v", readback, e)
	}
	if _, err = h.s.RequestExternalRemovalExecution(h.ctx(), reservation.OperationID, "operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("execution request replay: %v", err)
	}
	preflight, err := h.s.RecordExternalRemovalExecutionPreflight(h.ctx(), reservation.OperationID, "verifier", "containment_unavailable")
	if err != nil || preflight.AuthorizesApply || preflight.BindingSHA256 != execution.BindingSHA256 {
		t.Fatalf("execution preflight: %+v %v", preflight, err)
	}
	if replay, err := h.s.RecordExternalRemovalExecutionPreflight(h.ctx(), reservation.OperationID, "verifier", "containment_unavailable"); err != nil || replay != preflight {
		t.Fatalf("preflight replay: %+v %v", replay, err)
	}
	if _, err = h.s.RecordExternalRemovalExecutionPreflight(h.ctx(), reservation.OperationID, "verifier", "authorize_apply"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("invalid preflight: %v", err)
	}
	preflight, err = h.s.RecordExternalRemovalExecutionPreflight(h.ctx(), reservation.OperationID, "verifier", "executor_not_ready")
	if err != nil || preflight.Code != "executor_not_ready" || preflight.AuthorizesApply {
		t.Fatalf("explicitly unready preflight: %+v %v", preflight, err)
	}
	if readback, e := h.s.ReadExternalRemovalExecutionPreflight(h.ctx(), reservation.OperationID); e != nil || readback != preflight {
		t.Fatalf("explicitly unready preflight readback: %+v %v", readback, e)
	}
	preflightKey := h.s.externalRemovalExecutionPreflightKey(reservation.OperationID)
	preflightRows, err := h.s.kv.Get(h.ctx(), preflightKey)
	if err != nil || len(preflightRows.Kvs) != 1 {
		t.Fatalf("preflight proof: %v", err)
	}
	var executionPreflightProof externalRemovalExecutionPreflightProof
	if err = json.Unmarshal(preflightRows.Kvs[0].Value, &executionPreflightProof); err != nil {
		t.Fatal(err)
	}
	executionPreflightProof.Material.Code = "executor_unavailable"
	forgedExecutionPreflight, _ := json.Marshal(executionPreflightProof)
	if _, err = h.s.kv.Put(h.ctx(), preflightKey, string(forgedExecutionPreflight)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalExecutionPreflight(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged preflight accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), preflightKey, string(preflightRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	queue, next, err := h.s.ListExternalRemovalExecutionRequests(h.ctx(), "")
	if err != nil || next != "" || len(queue) != 1 || queue[0] != execution {
		t.Fatalf("execution queue: %+v %q %v", queue, next, err)
	}
	if _, _, err = h.s.ListExternalRemovalExecutionRequests(h.ctx(), "bad"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("invalid queue cursor: %v", err)
	}
	// This fixture resets its synthetic etcd records between cases. Real
	// withdrawals are immutable and must never be removed to retry an effect.
	withdrawal, replay, err := h.s.WithdrawExternalRemovalExecution(h.ctx(), reservation.OperationID, "operator")
	if err != nil || replay || withdrawal.AuthorizesApply || withdrawal.ReleasesFence || withdrawal.WriterGeneration != execution.WriterGeneration {
		t.Fatalf("withdrawal: %+v %v %v", withdrawal, replay, err)
	}
	if again, replay, e := h.s.WithdrawExternalRemovalExecution(h.ctx(), reservation.OperationID, "operator"); e != nil || !replay || again != withdrawal {
		t.Fatalf("withdrawal replay: %+v %v %v", again, replay, e)
	}
	if _, e := h.s.RecordExternalRemovalExecutionDispatch(h.ctx(), reservation.OperationID, "verifier"); !errors.Is(e, ErrLifecycleReservationConflict) {
		t.Fatalf("withdrawn dispatch: %v", e)
	}
	legacy, e := h.s.kv.Txn(h.ctx()).If(clientv3.Compare(clientv3.CreateRevision(h.s.lifecycleEffectStartKey(reservation.OperationID)), "=", 0)).Then(clientv3.OpPut(h.s.prefix+"/fixture-legacy-start", "would-start")).Commit()
	if e != nil || legacy.Succeeded {
		t.Fatalf("legacy absent-start compare passed after withdrawal: %v", e)
	}
	if _, e := h.s.ReadExternalRemovalEffectStart(h.ctx(), reservation.OperationID); !errors.Is(e, ErrNotFound) {
		t.Fatalf("withdrawal mistaken for effect start: %v", e)
	}
	if _, e := h.s.RecordExternalRemovalExecutionPreflight(h.ctx(), reservation.OperationID, "verifier", "executor_unavailable"); !errors.Is(e, ErrLifecycleReservationConflict) {
		t.Fatalf("withdrawn preflight: %v", e)
	}
	if queue, _, e := h.s.ListExternalRemovalExecutionRequests(h.ctx(), ""); e != nil || len(queue) != 0 {
		t.Fatalf("withdrawn queue: %+v %v", queue, e)
	}
	if _, e := h.s.ReadLifecycleReservation(h.ctx(), reservation.OperationID); e != nil {
		t.Fatalf("withdrawal released reservation: %v", e)
	}
	if _, e := h.s.ReadExternalRemovalAdmission(h.ctx(), reservation.OperationID); e != nil {
		t.Fatalf("withdrawal altered admission: %v", e)
	}
	{
		key := h.s.externalRemovalExecutionWithdrawalKey(reservation.OperationID)
		rows, e := h.s.kv.Get(h.ctx(), key)
		if e != nil || len(rows.Kvs) != 1 {
			t.Fatalf("withdrawal proof: %v", e)
		}
		var forged externalRemovalExecutionWithdrawalProof
		if e = json.Unmarshal(rows.Kvs[0].Value, &forged); e != nil {
			t.Fatal(e)
		}
		forged.Material.WriterGeneration++
		bad, e := json.Marshal(forged)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.kv.Put(h.ctx(), key, string(bad)); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.kv.Put(h.ctx(), h.s.lifecycleEffectStartKey(reservation.OperationID), string(bad)); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.ReadExternalRemovalExecutionWithdrawal(h.ctx(), reservation.OperationID); e == nil {
			t.Fatal("tampered withdrawal accepted")
		}
		if _, e = h.s.kv.Put(h.ctx(), key, string(rows.Kvs[0].Value)); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.kv.Put(h.ctx(), h.s.lifecycleEffectStartKey(reservation.OperationID), string(rows.Kvs[0].Value)); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.kv.Delete(h.ctx(), h.s.lifecycleEffectStartKey(reservation.OperationID)); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.ReadExternalRemovalExecutionWithdrawal(h.ctx(), reservation.OperationID); e == nil {
			t.Fatal("withdrawal without legacy tombstone accepted")
		}
		if _, e = h.s.kv.Put(h.ctx(), h.s.lifecycleEffectStartKey(reservation.OperationID), string(rows.Kvs[0].Value)); e != nil {
			t.Fatal(e)
		}
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.externalRemovalExecutionWithdrawalKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.lifecycleEffectStartKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	var raceDispatchErr, raceWithdrawErr error
	var race sync.WaitGroup
	race.Add(2)
	go func() {
		defer race.Done()
		_, raceDispatchErr = h.s.RecordExternalRemovalExecutionDispatch(context.Background(), reservation.OperationID, "verifier")
	}()
	go func() {
		defer race.Done()
		_, _, raceWithdrawErr = h.s.WithdrawExternalRemovalExecution(context.Background(), reservation.OperationID, "operator")
	}()
	race.Wait()
	if (raceDispatchErr == nil) == (raceWithdrawErr == nil) {
		t.Fatalf("dispatch and withdrawal must have one winner: %v %v", raceDispatchErr, raceWithdrawErr)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.externalRemovalExecutionWithdrawalKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.lifecycleEffectStartKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.externalRemovalExecutionDispatchKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	dispatches := make([]ExternalRemovalExecutionDispatch, 2)
	dispatchErrors := make([]error, 2)
	var dispatchWG sync.WaitGroup
	for i := range dispatches {
		dispatchWG.Add(1)
		go func(i int) {
			defer dispatchWG.Done()
			dispatches[i], dispatchErrors[i] = h.s.RecordExternalRemovalExecutionDispatch(h.ctx(), reservation.OperationID, "verifier")
		}(i)
	}
	dispatchWG.Wait()
	var dispatch ExternalRemovalExecutionDispatch
	successes := 0
	for i, failure := range dispatchErrors {
		if failure == nil {
			successes++
			dispatch = dispatches[i]
		} else if !errors.Is(failure, ErrLifecycleReservationConflict) {
			t.Fatalf("dispatch race: %v", failure)
		}
	}
	if successes != 1 || dispatch.AuthorizesApply || dispatch.WriterHolder != admissionEvidence.WriterHolder {
		t.Fatalf("execution dispatch race: successes=%d dispatch=%+v errors=%v", successes, dispatch, dispatchErrors)
	}
	if _, err = h.s.RecordExternalRemovalExecutionPreflight(h.ctx(), reservation.OperationID, "verifier", "executor_unavailable"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("preflight after dispatch: %v", err)
	}
	if _, err = h.s.RecordExternalRemovalExecutionDispatch(h.ctx(), reservation.OperationID, "verifier"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("execution dispatch replay: %v", err)
	}
	queue, _, err = h.s.ListExternalRemovalExecutionRequests(h.ctx(), "")
	if err != nil || len(queue) != 0 {
		t.Fatalf("dispatched request in queue: %+v %v", queue, err)
	}
	if read, err := h.s.ReadExternalRemovalExecutionDispatch(h.ctx(), reservation.OperationID); err != nil || read != dispatch {
		t.Fatalf("read execution dispatch: %+v %v", read, err)
	}
	dispatchKey := h.s.externalRemovalExecutionDispatchKey(reservation.OperationID)
	dispatchRows, err := h.s.kv.Get(h.ctx(), dispatchKey)
	if err != nil || len(dispatchRows.Kvs) != 1 {
		t.Fatalf("dispatch proof: %v", err)
	}
	var dispatchProof externalRemovalExecutionDispatchProof
	if err = json.Unmarshal(dispatchRows.Kvs[0].Value, &dispatchProof); err != nil {
		t.Fatal(err)
	}
	dispatchProof.Material.WriterGeneration++
	forgedDispatch, _ := json.Marshal(dispatchProof)
	if _, err = h.s.kv.Put(h.ctx(), dispatchKey, string(forgedDispatch)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalExecutionDispatch(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged dispatch accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), dispatchKey, string(dispatchRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	executionRequestKey := h.s.externalRemovalExecutionRequestKey(reservation.OperationID)
	executionRequestRows, err := h.s.kv.Get(h.ctx(), executionRequestKey)
	if err != nil || len(executionRequestRows.Kvs) != 1 {
		t.Fatalf("execution request proof: %v", err)
	}
	if _, err = h.s.kv.Delete(h.ctx(), executionRequestKey); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalExecutionDispatch(h.ctx(), reservation.OperationID); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("orphaned dispatch: %v", err)
	}
	if _, err = h.s.kv.Put(h.ctx(), executionRequestKey, string(executionRequestRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	interruptionAttempt := uuid.NewString()
	interruption, replay, err := h.s.RequestExternalRemovalInterruptionInspection(h.ctx(), reservation.OperationID, interruptionAttempt, "", "operator")
	if err != nil || replay || interruption.Status != "queued" || interruption.Request.WriterGeneration != admissionEvidence.WriterGeneration {
		t.Fatalf("interruption request: %+v %v", interruption, err)
	}
	if _, replay, err = h.s.RequestExternalRemovalInterruptionInspection(h.ctx(), reservation.OperationID, interruptionAttempt, "", "operator"); err != nil || !replay {
		t.Fatalf("interruption request replay: %v %v", replay, err)
	}
	claimedInterruption, err := h.s.ClaimExternalRemovalInterruptionInspection(h.ctx(), reservation.OperationID, interruptionAttempt, "inspector")
	if err != nil || claimedInterruption.Status != "inspection_unconfirmed" {
		t.Fatalf("interruption claim: %+v %v", claimedInterruption, err)
	}
	if _, err = h.s.ClaimExternalRemovalInterruptionInspection(h.ctx(), reservation.OperationID, interruptionAttempt, "inspector"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("duplicate interruption claim: %v", err)
	}
	yes, no := true, false
	interruptionEvidence := ExternalRemovalInterruptionEvidence{AttemptID: interruptionAttempt, BindingSHA256: fullBinding, WriterGeneration: admissionEvidence.WriterGeneration, WriterHolder: admissionEvidence.WriterHolder,
		AuthorityStartObserved: &no, JournalStartObserved: &no, AuthorityTerminalObserved: &no, JournalCompletionObserved: &no, ObservationsConsistent: &yes, StateRelation: "matches_reviewed_state", ObservedStateSHA256: requestBinding.StateSHA256, ObservedBackendVersionID: requestBinding.BackendVersionID, NextAction: "inspect_unconfirmed_start", TargetFenceHeld: &yes, BackendFenceHeld: &yes, ObservedAt: time.Now().UTC()}
	badInterruption := interruptionEvidence
	badInterruption.AuthorityStartObserved = &yes
	badInterruption.NextAction = "inspect_interrupted_effect"
	if _, err = h.s.RecordExternalRemovalInterruptionObservation(h.ctx(), reservation.OperationID, "inspector", badInterruption); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("invented authority start accepted: %v", err)
	}
	badInterruption = interruptionEvidence
	badInterruption.NextAction = "retry_apply"
	if _, err = h.s.RecordExternalRemovalInterruptionObservation(h.ctx(), reservation.OperationID, "inspector", badInterruption); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("authorizing action accepted: %v", err)
	}
	observedInterruption, err := h.s.RecordExternalRemovalInterruptionObservation(h.ctx(), reservation.OperationID, "inspector", interruptionEvidence)
	if err != nil || observedInterruption.AuthorizesRetry || observedInterruption.AuthorizesApply || observedInterruption.ReleasesFence {
		t.Fatalf("interruption observation: %+v %v", observedInterruption, err)
	}
	if view, err := h.s.ReadExternalRemovalInterruptionInspection(h.ctx(), reservation.OperationID); err != nil || view.Status != "observed" {
		t.Fatalf("interruption view: %+v %v", view, err)
	}
	{
		key := h.s.externalRemovalInterruptionObservationAttemptKey(reservation.OperationID, interruptionAttempt)
		rows, err := h.s.kv.Get(h.ctx(), key)
		if err != nil || len(rows.Kvs) != 1 {
			t.Fatalf("interruption proof: %v", err)
		}
		var proof interruptionObservationProof
		if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
			t.Fatal(err)
		}
		proof.Material.Evidence.ObservedStateSHA256 = strings.Repeat("e", 64)
		bad, err := json.Marshal(proof)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(bad)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadExternalRemovalInterruptionObservationAttempt(h.ctx(), reservation.OperationID, interruptionAttempt); err == nil {
			t.Fatal("tampered observation accepted")
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(rows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = h.s.RecordExternalRemovalInterruptionObservation(h.ctx(), reservation.OperationID, "inspector", interruptionEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("interruption receipt replay: %v", err)
	}
	replacementAttempt := uuid.NewString()
	if _, _, err = h.s.RequestExternalRemovalInterruptionInspection(h.ctx(), reservation.OperationID, replacementAttempt, interruptionAttempt, "operator"); err != nil {
		t.Fatalf("interruption replacement: %v", err)
	}
	if _, err = h.s.ReadExternalRemovalInterruptionObservationAttempt(h.ctx(), reservation.OperationID, interruptionAttempt); err != nil {
		t.Fatalf("historical interruption receipt: %v", err)
	}
	if _, err = h.s.RecordExternalRemovalInterruptionObservation(h.ctx(), reservation.OperationID, "inspector", interruptionEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("superseded receipt accepted: %v", err)
	}
	if _, err = h.s.ClaimExternalRemovalInterruptionInspection(h.ctx(), reservation.OperationID, replacementAttempt, "inspector"); err != nil {
		t.Fatalf("replacement claim: %v", err)
	}
	thirdAttempt := uuid.NewString()
	if _, _, err = h.s.RequestExternalRemovalInterruptionInspection(h.ctx(), reservation.OperationID, thirdAttempt, replacementAttempt, "operator"); err != nil {
		t.Fatalf("unconfirmed claim replacement: %v", err)
	}
	late := interruptionEvidence
	late.AttemptID = replacementAttempt
	late.ObservedAt = time.Now().UTC()
	if _, err = h.s.RecordExternalRemovalInterruptionObservation(h.ctx(), reservation.OperationID, "inspector", late); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("late replaced observation accepted: %v", err)
	}
	if _, err = h.s.RecordExternalRemovalInterruptionInspectionFailure(h.ctx(), reservation.OperationID, replacementAttempt, "inspector", "inspection_failed"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("late replaced failure accepted: %v", err)
	}
	wrongApproval := approvalEvidence
	wrongApproval.Plan.State.Serial++
	if _, err = h.s.RecordExternalRemovalApproval(h.ctx(), reservation.OperationID, wrongApproval); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("stale approval accepted: %v", err)
	}
	wrongApproval = approvalEvidence
	wrongApproval.OwnerApprovalSHA256 = strings.Repeat("7", 64)
	if _, err = h.s.RecordExternalRemovalApproval(h.ctx(), reservation.OperationID, wrongApproval); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("approval for different owner envelope accepted: %v", err)
	}
	approval, err := h.s.RecordExternalRemovalApproval(h.ctx(), reservation.OperationID, approvalEvidence)
	if err != nil || approval.AuthorizesApply {
		t.Fatalf("approval: %+v %v", approval, err)
	}
	if _, err = h.s.RecordExternalRemovalApproval(h.ctx(), reservation.OperationID, approvalEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("approval replay: %v", err)
	}
	if _, err = h.s.RecordExternalRemovalEffectStart(h.ctx(), reservation.OperationID, strings.Repeat("9", 64), strings.Repeat("d", 64), time.Now().Add(30*time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("wrong approval binding accepted: %v", err)
	}
	if _, err = h.s.RecordExternalRemovalEffectStart(h.ctx(), reservation.OperationID, approvalEvidence.BindingSHA256, approvalEvidence.PreflightSHA256, approvalEvidence.ExpiresAt.Add(time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("start outlives approval: %v", err)
	}
	approvalKey := h.s.externalRemovalApprovalKey(reservation.OperationID)
	approvalRows, err := h.s.kv.Get(h.ctx(), approvalKey)
	if err != nil || len(approvalRows.Kvs) != 1 {
		t.Fatalf("approval proof: %v", err)
	}
	var approvalProof externalRemovalApprovalProof
	if err = json.Unmarshal(approvalRows.Kvs[0].Value, &approvalProof); err != nil {
		t.Fatal(err)
	}
	approvalProof.Material.Evidence.GitHubRunID++
	forgedApproval, _ := json.Marshal(approvalProof)
	if _, err = h.s.kv.Put(h.ctx(), approvalKey, string(forgedApproval)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalApproval(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged approval accepted")
	}
	if _, err = h.s.RecordExternalRemovalEffectStart(h.ctx(), reservation.OperationID, approvalEvidence.BindingSHA256, approvalEvidence.PreflightSHA256, time.Now().Add(30*time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("start with forged approval: %v", err)
	}
	if _, err = h.s.kv.Put(h.ctx(), approvalKey, string(approvalRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	// Recreate the pre-dispatch fixture to qualify the independent start path.
	// The real service has no deletion or reset route for these receipts.
	retainedDispatch, err := h.s.kv.Get(h.ctx(), h.s.externalRemovalExecutionDispatchKey(reservation.OperationID))
	if err != nil || len(retainedDispatch.Kvs) != 1 {
		t.Fatalf("dispatch fixture: %v", err)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.externalRemovalExecutionDispatchKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.WithdrawExternalRemovalExecution(h.ctx(), reservation.OperationID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordExternalRemovalEffectStart(h.ctx(), reservation.OperationID, approvalEvidence.BindingSHA256, approvalEvidence.PreflightSHA256, time.Now().Add(30*time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("withdrawn request admitted a start: %v", err)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.externalRemovalExecutionWithdrawalKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.lifecycleEffectStartKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	var raceStartErr, raceWithdrawalErr error
	var startRace sync.WaitGroup
	startRace.Add(2)
	go func() {
		defer startRace.Done()
		_, raceStartErr = h.s.RecordExternalRemovalEffectStart(context.Background(), reservation.OperationID, approvalEvidence.BindingSHA256, approvalEvidence.PreflightSHA256, time.Now().Add(30*time.Second))
	}()
	go func() {
		defer startRace.Done()
		_, _, raceWithdrawalErr = h.s.WithdrawExternalRemovalExecution(context.Background(), reservation.OperationID, "operator")
	}()
	startRace.Wait()
	if (raceStartErr == nil) == (raceWithdrawalErr == nil) {
		t.Fatalf("start and withdrawal must have one winner: %v %v", raceStartErr, raceWithdrawalErr)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.externalRemovalExecutionWithdrawalKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.lifecycleEffectStartKey(reservation.OperationID)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Put(h.ctx(), h.s.externalRemovalExecutionDispatchKey(reservation.OperationID), string(retainedDispatch.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	var startResults [2]LifecycleEffectStart
	var startErrors [2]error
	var starts sync.WaitGroup
	for i := range startResults {
		starts.Add(1)
		go func(i int) {
			defer starts.Done()
			startResults[i], startErrors[i] = h.s.RecordExternalRemovalEffectStart(context.Background(), reservation.OperationID, approvalEvidence.BindingSHA256, strings.Repeat("d", 64), time.Now().Add(30*time.Second))
		}(i)
	}
	starts.Wait()
	startWinner := -1
	for i, startErr := range startErrors {
		if startErr == nil {
			if startWinner != -1 {
				t.Fatal("two effect starts committed")
			}
			startWinner = i
		}
	}
	if startWinner == -1 {
		t.Fatalf("no effect start committed: %v", startErrors)
	}
	start, err := h.s.ReadExternalRemovalEffectStart(h.ctx(), reservation.OperationID)
	if err != nil || start != startResults[startWinner] {
		t.Fatalf("start read: %+v %v", start, err)
	}
	if _, err = h.s.RecordExternalRemovalEffectStart(h.ctx(), reservation.OperationID, start.BindingSHA256, start.PreflightSHA256, time.Now().Add(30*time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("start replay accepted: %v", err)
	}
	startKey := h.s.lifecycleEffectStartKey(reservation.OperationID)
	startRows, err := h.s.kv.Get(h.ctx(), startKey)
	if err != nil || len(startRows.Kvs) != 1 {
		t.Fatalf("start proof: %v", err)
	}
	var startProof lifecycleEffectStartProof
	if err = json.Unmarshal(startRows.Kvs[0].Value, &startProof); err != nil {
		t.Fatal(err)
	}
	startProof.Material.BindingSHA256 = strings.Repeat("e", 64)
	badStart, _ := json.Marshal(startProof)
	if _, err = h.s.kv.Put(h.ctx(), startKey, string(badStart)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalEffectStart(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged start read")
	}
	if _, err = h.s.kv.Put(h.ctx(), startKey, string(startRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	evidence := ExternalRemovalTerminalEvidence{BindingSHA256: start.BindingSHA256,
		PostLineage: winningOperation.Plan.State.Lineage, PostSerial: winningOperation.Plan.State.Serial + 1,
		PostVersion: 4, PostBackendVersionID: "v2", PostStateSHA256: strings.Repeat("e", 64),
		FirstProviderZeroSHA256: strings.Repeat("f", 64), SecondProviderZeroSHA256: strings.Repeat("1", 64), TerminalEvidenceSHA256: strings.Repeat("2", 64)}
	badEvidence := evidence
	badEvidence.PostSerial++
	if _, err = h.s.RecordExternalRemovalTerminal(h.ctx(), reservation.OperationID, badEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("wrong serial accepted: %v", err)
	}
	badEvidence = evidence
	badEvidence.SecondProviderZeroSHA256 = badEvidence.FirstProviderZeroSHA256
	if _, err = h.s.RecordExternalRemovalTerminal(h.ctx(), reservation.OperationID, badEvidence); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("duplicate evidence accepted: %v", err)
	}
	var terminals [2]ExternalRemovalTerminalReceipt
	var terminalErrors [2]error
	var terminalWriters sync.WaitGroup
	for i := range terminals {
		terminalWriters.Add(1)
		go func(i int) {
			defer terminalWriters.Done()
			terminals[i], terminalErrors[i] = h.s.RecordExternalRemovalTerminal(context.Background(), reservation.OperationID, evidence)
		}(i)
	}
	terminalWriters.Wait()
	terminalWinner := -1
	for i, terminalErr := range terminalErrors {
		if terminalErr == nil {
			if terminalWinner != -1 {
				t.Fatal("two terminal receipts committed")
			}
			terminalWinner = i
		}
	}
	if terminalWinner == -1 {
		t.Fatalf("no terminal receipt: %v", terminalErrors)
	}
	terminal, err := h.s.ReadExternalRemovalTerminal(h.ctx(), reservation.OperationID)
	if err != nil || terminal != terminals[terminalWinner] || terminal.ProtectedDestroyPerformed {
		t.Fatalf("terminal receipt: %+v %v", terminal, err)
	}
	backendEvidence := ExternalRemovalBackendEvidence{BindingSHA256: evidence.BindingSHA256,
		TerminalEvidenceSHA256: evidence.TerminalEvidenceSHA256, WriterGeneration: 1,
		WriterHolder: admissionEvidence.WriterHolder, JournalCompletedAt: time.Now().UTC().Truncate(time.Microsecond), BackendFenceHeld: true}
	badBackend := backendEvidence
	badBackend.BackendFenceHeld = false
	if _, err = h.s.RecordExternalRemovalBackend(h.ctx(), reservation.OperationID, badBackend); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("unheld backend accepted: %v", err)
	}
	badBackend = backendEvidence
	badBackend.TerminalEvidenceSHA256 = strings.Repeat("9", 64)
	if _, err = h.s.RecordExternalRemovalBackend(h.ctx(), reservation.OperationID, badBackend); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("mismatched terminal accepted: %v", err)
	}
	badBackend = backendEvidence
	badBackend.WriterHolder = uuid.NewString()
	if _, err = h.s.RecordExternalRemovalBackend(h.ctx(), reservation.OperationID, badBackend); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("mismatched writer holder accepted: %v", err)
	}
	badBackend = backendEvidence
	badBackend.WriterGeneration++
	if _, err = h.s.RecordExternalRemovalBackend(h.ctx(), reservation.OperationID, badBackend); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("mismatched writer generation accepted: %v", err)
	}
	badBackend = backendEvidence
	badBackend.JournalCompletedAt = admissionEvidence.JournalAdmittedAt.Add(-time.Second)
	if _, err = h.s.RecordExternalRemovalBackend(h.ctx(), reservation.OperationID, badBackend); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("completion before admission accepted: %v", err)
	}
	var backendResults [2]ExternalRemovalBackendObservation
	var backendErrors [2]error
	var backendWriters sync.WaitGroup
	for i := range backendResults {
		backendWriters.Add(1)
		go func(i int) {
			defer backendWriters.Done()
			backendResults[i], backendErrors[i] = h.s.RecordExternalRemovalBackend(context.Background(), reservation.OperationID, backendEvidence)
		}(i)
	}
	backendWriters.Wait()
	backendWinner := -1
	for i, backendErr := range backendErrors {
		if backendErr == nil {
			if backendWinner != -1 {
				t.Fatal("two backend observations committed")
			}
			backendWinner = i
		}
	}
	if backendWinner == -1 {
		t.Fatalf("no backend observation: %v", backendErrors)
	}
	backend, err := h.s.ReadExternalRemovalBackend(h.ctx(), reservation.OperationID)
	if err != nil || backend != backendResults[backendWinner] || backend.ReleasesFence || backend.AuthorizesApply {
		t.Fatalf("backend observation: %+v %v", backend, err)
	}
	candidateID := uuid.NewString()
	var markerRequests [2]ExternalRemovalMarkerRequest
	var markerReplayed [2]bool
	var markerErrors [2]error
	var markerWriters sync.WaitGroup
	for i := range markerRequests {
		markerWriters.Add(1)
		go func(i int) {
			defer markerWriters.Done()
			markerRequests[i], markerReplayed[i], markerErrors[i] = h.s.RequestExternalRemovalMarkerPlan(context.Background(), reservation.OperationID, candidateID, "operator")
		}(i)
	}
	markerWriters.Wait()
	if markerErrors[0] != nil || markerErrors[1] != nil || markerReplayed[0] == markerReplayed[1] || markerRequests[0] != markerRequests[1] {
		t.Fatalf("marker request concurrency: %+v %+v %v", markerRequests, markerReplayed, markerErrors)
	}
	marker := markerRequests[0]
	if marker.OperationID != reservation.OperationID || marker.CandidateID != candidateID || marker.TargetID != reservation.TargetID ||
		marker.PostStateSHA256 != evidence.PostStateSHA256 || marker.PostBackendVersionID != evidence.PostBackendVersionID ||
		marker.TerminalEvidenceSHA256 != evidence.TerminalEvidenceSHA256 || marker.AuthorizesApply || marker.ReleasesFence {
		t.Fatalf("marker request binding differs: %+v", marker)
	}
	if _, _, err = h.s.RequestExternalRemovalMarkerPlan(h.ctx(), reservation.OperationID, candidateID, "other-operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("marker replay accepted another actor: %v", err)
	}
	markerKey := h.s.externalRemovalMarkerRequestKey(candidateID)
	markerRows, err := h.s.kv.Get(h.ctx(), markerKey)
	if err != nil || len(markerRows.Kvs) != 1 {
		t.Fatalf("marker proof: %v", err)
	}
	var markerProof externalRemovalMarkerRequestProof
	if err = json.Unmarshal(markerRows.Kvs[0].Value, &markerProof); err != nil {
		t.Fatal(err)
	}
	markerProof.Material.PostStateSHA256 = strings.Repeat("9", 64)
	forgedMarker, _ := json.Marshal(markerProof)
	if _, err = h.s.kv.Put(h.ctx(), markerKey, string(forgedMarker)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalMarkerRequest(h.ctx(), reservation.OperationID, candidateID); err == nil {
		t.Fatal("forged marker request accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), markerKey, string(markerRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	markerEvidence := ExternalRemovalMarkerReviewEvidence{PlanSHA256: strings.Repeat("1", 64), PlanJSONSHA256: strings.Repeat("2", 64),
		MarkerIDSHA256: strings.Repeat("3", 64),
		Outputs:        []ExternalRemovalMarkerOutput{{Name: "endpoint", Sensitive: false}, {Name: "secret", Sensitive: true}}}
	if _, _, err = h.s.RecordExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, uuid.NewString(), "verifier", markerEvidence); !errors.Is(err, ErrNotFound) {
		t.Fatalf("review without a candidate accepted: %v", err)
	}
	invalidEvidence := markerEvidence
	invalidEvidence.Outputs = []ExternalRemovalMarkerOutput{{Name: "secret"}, {Name: "endpoint"}}
	if _, _, err = h.s.RecordExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, "verifier", invalidEvidence); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("unsorted marker review accepted: %v", err)
	}
	var reviews [2]ExternalRemovalMarkerReview
	var reviewReplayed [2]bool
	var reviewErrors [2]error
	var reviewWriters sync.WaitGroup
	for i := range reviews {
		reviewWriters.Add(1)
		go func(i int) {
			defer reviewWriters.Done()
			reviews[i], reviewReplayed[i], reviewErrors[i] = h.s.RecordExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, "verifier", markerEvidence)
		}(i)
	}
	reviewWriters.Wait()
	if reviewErrors[0] != nil || reviewErrors[1] != nil || reviewReplayed[0] == reviewReplayed[1] || !reflect.DeepEqual(reviews[0], reviews[1]) {
		t.Fatalf("concurrent marker review: %+v %+v %v %v", reviews, reviewReplayed, reviewErrors[0], reviewErrors[1])
	}
	markerReview := reviews[0]
	if markerReview.TargetID != marker.TargetID || markerReview.PostStateSHA256 != marker.PostStateSHA256 || markerReview.Account != reservation.Account || markerReview.FenceGeneration != reservation.FenceGeneration || markerReview.AuthorizesApply || markerReview.ReleasesFence {
		t.Fatalf("marker review binding differs: %+v", markerReview)
	}
	changedEvidence := markerEvidence
	changedEvidence.PlanSHA256 = strings.Repeat("5", 64)
	if _, _, err = h.s.RecordExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, "verifier", changedEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("changed marker plan reused review: %v", err)
	}
	if _, _, err = h.s.RecordExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, "other-verifier", markerEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("another reporter reused marker review: %v", err)
	}
	reviewKey := h.s.externalRemovalMarkerReviewKey(candidateID)
	reviewRows, err := h.s.kv.Get(h.ctx(), reviewKey)
	if err != nil || len(reviewRows.Kvs) != 1 {
		t.Fatalf("marker review proof: %v", err)
	}
	var reviewProof externalRemovalMarkerReviewProof
	if err = json.Unmarshal(reviewRows.Kvs[0].Value, &reviewProof); err != nil {
		t.Fatal(err)
	}
	reviewProof.Material.Evidence.PlanSHA256 = strings.Repeat("5", 64)
	forgedReview, _ := json.Marshal(reviewProof)
	if _, err = h.s.kv.Put(h.ctx(), reviewKey, string(forgedReview)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID); err == nil {
		t.Fatal("forged marker review accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), reviewKey, string(reviewRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestExternalRemovalMarkerChallenge(h.ctx(), reservation.OperationID, uuid.NewString(), "operator"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("challenge without review accepted: %v", err)
	}
	var challenges [2]ExternalRemovalMarkerChallenge
	var challengeReplayed [2]bool
	var challengeErrors [2]error
	var challengeWriters sync.WaitGroup
	for i := range challenges {
		challengeWriters.Add(1)
		go func(i int) {
			defer challengeWriters.Done()
			challenges[i], challengeReplayed[i], challengeErrors[i] = h.s.RequestExternalRemovalMarkerChallenge(h.ctx(), reservation.OperationID, candidateID, "operator")
		}(i)
	}
	challengeWriters.Wait()
	if challengeErrors[0] != nil || challengeErrors[1] != nil || challengeReplayed[0] == challengeReplayed[1] || !reflect.DeepEqual(challenges[0], challenges[1]) {
		t.Fatalf("concurrent marker challenge: %+v %+v %v %v", challenges, challengeReplayed, challengeErrors[0], challengeErrors[1])
	}
	challenge := challenges[0]
	if !reflect.DeepEqual(challenge.Binding.Review, markerReview) || !challenge.RequiresFreshStateVerification || !challenge.RequiresFreshContainmentVerification || challenge.Approved || challenge.AuthorizesApply || challenge.ReleasesFence {
		t.Fatalf("marker challenge binding differs: %+v", challenge)
	}
	if _, _, err = h.s.RequestExternalRemovalMarkerChallenge(h.ctx(), reservation.OperationID, candidateID, "another-operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("different actor reused challenge: %v", err)
	}
	challengeKey := h.s.externalRemovalMarkerChallengeKey(candidateID)
	challengeRows, err := h.s.kv.Get(h.ctx(), challengeKey)
	if err != nil || len(challengeRows.Kvs) != 1 {
		t.Fatalf("marker challenge proof: %v", err)
	}
	var challengeProof externalRemovalMarkerChallengeProof
	if err = json.Unmarshal(challengeRows.Kvs[0].Value, &challengeProof); err != nil {
		t.Fatal(err)
	}
	challengeProof.Material.Binding.Review.Evidence.PlanSHA256 = strings.Repeat("9", 64)
	forgedChallenge, _ := json.Marshal(challengeProof)
	if _, err = h.s.kv.Put(h.ctx(), challengeKey, string(forgedChallenge)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalMarkerChallenge(h.ctx(), reservation.OperationID, candidateID); err == nil {
		t.Fatal("forged marker challenge accepted")
	}
	if err = json.Unmarshal(challengeRows.Kvs[0].Value, &challengeProof); err != nil {
		t.Fatal(err)
	}
	challengeProof.Material.BindingSHA256 = strings.Repeat("9", 64)
	resignedMaterial, _ := json.Marshal(challengeProof.Material)
	challengeProof.Signature, err = h.s.signer.Sign(h.ctx(), resignedMaterial)
	if err != nil {
		t.Fatal(err)
	}
	inconsistentChallenge, _ := json.Marshal(challengeProof)
	if _, err = h.s.kv.Put(h.ctx(), challengeKey, string(inconsistentChallenge)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalMarkerChallenge(h.ctx(), reservation.OperationID, candidateID); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("inconsistent signed challenge accepted: %v", err)
	}
	if _, err = h.s.kv.Put(h.ctx(), challengeKey, string(challengeRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	{
		var selections [2]ExternalRemovalMarkerReviewSelection
		var selectionReplayed [2]bool
		var selectionErrors [2]error
		var selectionWriters sync.WaitGroup
		for i := range selections {
			selectionWriters.Add(1)
			go func(i int) {
				defer selectionWriters.Done()
				selections[i], selectionReplayed[i], selectionErrors[i] = h.s.SelectExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, 123, 0, "operator")
			}(i)
		}
		selectionWriters.Wait()
		if selectionErrors[0] != nil || selectionErrors[1] != nil || selectionReplayed[0] == selectionReplayed[1] || selections[0] != selections[1] {
			t.Fatalf("concurrent marker selection: %+v %+v %v", selections, selectionReplayed, selectionErrors)
		}
		if selections[0].ChallengeSHA256 != challenge.BindingSHA256 || selections[0].AuthorizesApply || selections[0].ReleasesFence {
			t.Fatalf("selection must bind challenge without authority: %+v", selections[0])
		}
		if _, _, err = h.s.SelectExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, 123, 0, "other"); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("other actor reused selection: %v", err)
		}
		historyKey := h.s.markerReviewHistoryKey(candidateID, 123)
		historyRows, historyErr := h.s.kv.Get(h.ctx(), historyKey)
		if historyErr != nil || len(historyRows.Kvs) != 1 {
			t.Fatalf("selection history: %v", historyErr)
		}
		if _, err = h.s.kv.Delete(h.ctx(), historyKey); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadExternalRemovalMarkerSelection(h.ctx(), reservation.OperationID, candidateID); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("missing history treated as absent selection: %v", err)
		}
		if _, _, err = h.s.SelectExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, 124, 0, "operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("selection overwritten after history disappeared: %v", err)
		}
		if _, err = h.s.kv.Put(h.ctx(), historyKey, string(historyRows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
		selectionKey := h.s.markerReviewSelectionKey(candidateID)
		selectionRows, selectionErr := h.s.kv.Get(h.ctx(), selectionKey)
		if selectionErr != nil || len(selectionRows.Kvs) != 1 {
			t.Fatalf("selection pointer: %v", selectionErr)
		}
		if _, err = h.s.kv.Delete(h.ctx(), selectionKey); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadExternalRemovalMarkerSelection(h.ctx(), reservation.OperationID, candidateID); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("missing pointer with history treated as first selection: %v", err)
		}
		if _, _, err = h.s.SelectExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, 124, 0, "operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("history bypassed after pointer disappeared: %v", err)
		}
		if _, err = h.s.kv.Put(h.ctx(), selectionKey, string(selectionRows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
		if _, _, e := h.s.ListExternalRemovalMarkerReviewSelections(h.ctx(), "not-a-uuid"); !errors.Is(e, operator.ErrInvalid) {
			t.Fatalf("invalid marker cursor accepted: %v", e)
		}
		queued, next, queueErr := h.s.ListExternalRemovalMarkerReviewSelections(h.ctx(), "")
		if queueErr != nil || next != "" || len(queued) != 1 || queued[0] != selections[0] {
			t.Fatalf("marker queue: %+v %q %v", queued, next, queueErr)
		}
		evidence := ExternalRemovalMarkerApprovalEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 123, RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9,
			WorkflowSHA256: markerApprovalWorkflowSHA256, WorkflowCommit: strings.Repeat("a", 40), TranscriptSHA256: strings.Repeat("b", 64),
			SourceCommit: markerReview.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
		wrongEvidence := evidence
		wrongEvidence.SourceCommit = strings.Repeat("c", 40)
		if _, err = h.s.RecordExternalRemovalMarkerApproval(h.ctx(), reservation.OperationID, candidateID, wrongEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("wrong source accepted: %v", err)
		}
		wrongEvidence = evidence
		wrongEvidence.WorkflowSHA256 = strings.Repeat("c", 64)
		if _, err = h.s.RecordExternalRemovalMarkerApproval(h.ctx(), reservation.OperationID, candidateID, wrongEvidence); !errors.Is(err, operator.ErrInvalid) {
			t.Fatalf("wrong workflow accepted: %v", err)
		}
		wrongEvidence = evidence
		wrongEvidence.ObservedAt = time.Now().Add(-3 * time.Minute)
		if _, err = h.s.RecordExternalRemovalMarkerApproval(h.ctx(), reservation.OperationID, candidateID, wrongEvidence); !errors.Is(err, operator.ErrInvalid) {
			t.Fatalf("stale evidence accepted: %v", err)
		}
		observed, err := h.s.RecordExternalRemovalMarkerApproval(h.ctx(), reservation.OperationID, candidateID, evidence)
		if err != nil || observed.AuthorizesApply || observed.ReleasesFence || !observed.RequiresFreshStateVerification || !observed.RequiresFreshContainmentVerification {
			t.Fatalf("marker observation: %+v %v", observed, err)
		}
		if read, readErr := h.s.ReadExternalRemovalMarkerApproval(h.ctx(), reservation.OperationID, candidateID); readErr != nil || read != observed {
			t.Fatalf("marker observation readback: %+v %v", read, readErr)
		}
		queued, next, queueErr = h.s.ListExternalRemovalMarkerReviewSelections(h.ctx(), "")
		if queueErr != nil || next != "" || len(queued) != 0 {
			t.Fatalf("observed review remains queued: %+v %q %v", queued, next, queueErr)
		}
		if _, _, err = h.s.SelectExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, 124, 999, "operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("stale replacement accepted: %v", err)
		}
		if _, _, err = h.s.SelectExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, 124, 123, "operator"); err != nil {
			t.Fatalf("replacement failed: %v", err)
		}
		queued, next, queueErr = h.s.ListExternalRemovalMarkerReviewSelections(h.ctx(), "")
		if queueErr != nil || next != "" || len(queued) != 1 || queued[0].ReviewRunID != 124 {
			t.Fatalf("replacement queue: %+v %q %v", queued, next, queueErr)
		}
		if _, err = h.s.ReadExternalRemovalMarkerApproval(h.ctx(), reservation.OperationID, candidateID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("old observation presented as current: %v", err)
		}
		if read, readErr := h.s.ReadExternalRemovalMarkerApprovalRun(h.ctx(), reservation.OperationID, candidateID, 123); readErr != nil || read != observed {
			t.Fatalf("historical observation missing: %+v %v", read, readErr)
		}
		if _, err = h.s.RecordExternalRemovalMarkerApproval(h.ctx(), reservation.OperationID, candidateID, evidence); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("superseded observation published: %v", err)
		}
		if _, _, err = h.s.SelectExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, 123, 124, "operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("historical run reused: %v", err)
		}
		if _, err = h.s.kv.Put(h.ctx(), h.s.markerEffectStartKey(candidateID), "fixture"); err != nil {
			t.Fatal(err)
		}
		if _, _, err = h.s.SelectExternalRemovalMarkerReview(h.ctx(), reservation.OperationID, candidateID, 125, 124, "operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("selection replaced after effect start: %v", err)
		}
		if _, err = h.s.kv.Delete(h.ctx(), h.s.markerEffectStartKey(candidateID)); err != nil {
			t.Fatal(err)
		}
		observationKey := h.s.markerReviewObservationKey(candidateID, 123)
		observationRows, err := h.s.kv.Get(h.ctx(), observationKey)
		if err != nil || len(observationRows.Kvs) != 1 {
			t.Fatalf("observation proof: %v", err)
		}
		var observationProof externalRemovalMarkerObservationProof
		if err = json.Unmarshal(observationRows.Kvs[0].Value, &observationProof); err != nil {
			t.Fatal(err)
		}
		observationProof.Material.Evidence.ReviewerID++
		forgedObservation, _ := json.Marshal(observationProof)
		if _, err = h.s.kv.Put(h.ctx(), observationKey, string(forgedObservation)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadExternalRemovalMarkerApprovalRun(h.ctx(), reservation.OperationID, candidateID, 123); err == nil {
			t.Fatal("forged marker observation accepted")
		}
		if _, err = h.s.kv.Put(h.ctx(), observationKey, string(observationRows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
	}
	preflightEvidence := ExternalRemovalReleasePreflightEvidence{AttemptID: uuid.NewString(), BindingSHA256: backendEvidence.BindingSHA256,
		TerminalEvidenceSHA256: backendEvidence.TerminalEvidenceSHA256, PreflightSHA256: strings.Repeat("8", 64),
		WriterKeySHA256: requestBinding.SpacesWriterKeySHA256, WriterGeneration: backendEvidence.WriterGeneration,
		WriterHolder: backendEvidence.WriterHolder, ObservedAt: time.Now().UTC().Truncate(time.Microsecond),
		ExecutorIsolated: true, WriterKeyAbsent: true, NativeLockAbsent: true, BackendFenceHeld: true, TargetFenceHeld: true}
	supersededID := uuid.NewString()
	if _, _, err = h.s.RequestExternalRemovalInspection(h.ctx(), reservation.OperationID, supersededID, "", "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ClaimExternalRemovalInspection(h.ctx(), reservation.OperationID, supersededID, "inspector"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestExternalRemovalInspection(h.ctx(), reservation.OperationID, preflightEvidence.AttemptID, supersededID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestExternalRemovalInspection(h.ctx(), reservation.OperationID, uuid.NewString(), supersededID, "operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("stale replacement accepted: %v", err)
	}
	oldEvidence := preflightEvidence
	oldEvidence.AttemptID = supersededID
	oldEvidence.ObservedAt = time.Now().UTC().Truncate(time.Microsecond)
	if _, err = h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", oldEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("superseded inspector published: %v", err)
	}
	if _, err = h.s.ClaimExternalRemovalInspection(h.ctx(), reservation.OperationID, preflightEvidence.AttemptID, "inspector"); err != nil {
		t.Fatal(err)
	}
	preflightEvidence.ObservedAt = time.Now().UTC().Truncate(time.Microsecond)
	stalePreflight := preflightEvidence
	stalePreflight.ObservedAt = time.Now().Add(-3 * time.Minute)
	if _, err = h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", stalePreflight); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("stale preflight: %v", err)
	}
	wrongPreflight := preflightEvidence
	wrongPreflight.WriterHolder = uuid.NewString()
	if _, err = h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", wrongPreflight); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("different holder: %v", err)
	}
	wrongPreflight = preflightEvidence
	wrongPreflight.WriterKeySHA256 = strings.Repeat("7", 64)
	if _, err = h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", wrongPreflight); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("different writer key: %v", err)
	}
	wrongPreflight = preflightEvidence
	wrongPreflight.NativeLockAbsent = false
	if _, err = h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", wrongPreflight); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("native lock not cleared: %v", err)
	}
	recordedPreflight, err := h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", preflightEvidence)
	if err != nil || recordedPreflight.AuthorizesApply || recordedPreflight.AuthorizesRelease || recordedPreflight.CredentialsRevoked {
		t.Fatalf("preflight: %+v %v", recordedPreflight, err)
	}
	readPreflight, err := h.s.ReadExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID)
	if err != nil || readPreflight != recordedPreflight {
		t.Fatalf("preflight readback: %+v %v", readPreflight, err)
	}
	if _, err = h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", preflightEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("preflight replay: %v", err)
	}
	handoffEvidence := ExternalRemovalHandoffEvidence{InspectionAttemptID: preflightEvidence.AttemptID, HandoffAttemptID: uuid.NewString(),
		HandoffIntentSHA256: strings.Repeat("9", 64), BindingSHA256: backendEvidence.BindingSHA256,
		TerminalEvidenceSHA256: backendEvidence.TerminalEvidenceSHA256, PostStateSHA256: terminal.Evidence.PostStateSHA256,
		PostBackendVersionID: terminal.Evidence.PostBackendVersionID, WriterGeneration: backendEvidence.WriterGeneration,
		WriterHolder: backendEvidence.WriterHolder, ObservedAt: time.Now().UTC().Truncate(time.Microsecond), BackendFenceHeld: true}
	if _, err = h.s.RecordExternalRemovalHandoffObservation(h.ctx(), reservation.OperationID, "other-inspector", handoffEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("wrong inspector recorded handoff: %v", err)
	}
	wrongHandoff := handoffEvidence
	wrongHandoff.PostStateSHA256 = strings.Repeat("0", 64)
	if _, err = h.s.RecordExternalRemovalHandoffObservation(h.ctx(), reservation.OperationID, "inspector", wrongHandoff); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("different post-state recorded: %v", err)
	}
	wrongHandoff = handoffEvidence
	wrongHandoff.BackendFenceHeld = false
	if _, err = h.s.RecordExternalRemovalHandoffObservation(h.ctx(), reservation.OperationID, "inspector", wrongHandoff); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("unheld backend accepted: %v", err)
	}
	var handoffResults [2]ExternalRemovalHandoffObservation
	var handoffErrors [2]error
	var handoffWriters sync.WaitGroup
	for i := range handoffResults {
		handoffWriters.Add(1)
		go func(i int) {
			defer handoffWriters.Done()
			handoffResults[i], handoffErrors[i] = h.s.RecordExternalRemovalHandoffObservation(context.Background(), reservation.OperationID, "inspector", handoffEvidence)
		}(i)
	}
	handoffWriters.Wait()
	handoffWinner := -1
	for i, e := range handoffErrors {
		if e == nil {
			if handoffWinner != -1 {
				t.Fatal("two handoff observations committed")
			}
			handoffWinner = i
		}
	}
	if handoffWinner < 0 {
		t.Fatalf("no handoff observation committed: %v", handoffErrors)
	}
	handoff, err := h.s.ReadExternalRemovalHandoffObservation(h.ctx(), reservation.OperationID)
	if err != nil || handoff != handoffResults[handoffWinner] || handoff.AuthorizesRelease || handoff.AuthorizesApply {
		t.Fatalf("handoff readback: %+v %v", handoff, err)
	}
	handoffKey := h.s.externalRemovalHandoffObservationKey(reservation.OperationID)
	handoffRows, err := h.s.kv.Get(h.ctx(), handoffKey)
	if err != nil || len(handoffRows.Kvs) != 1 {
		t.Fatalf("handoff proof missing: %v", err)
	}
	var handoffProof externalRemovalHandoffObservationProof
	if err = json.Unmarshal(handoffRows.Kvs[0].Value, &handoffProof); err != nil {
		t.Fatal(err)
	}
	handoffProof.Material.Evidence.WriterGeneration++
	handoffForged, _ := json.Marshal(handoffProof)
	if _, err = h.s.kv.Put(h.ctx(), handoffKey, string(handoffForged)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalHandoffObservation(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged handoff observation accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), handoffKey, string(handoffRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	nextPreflight := preflightEvidence
	nextPreflight.AttemptID = uuid.NewString()
	if _, _, err = h.s.RequestExternalRemovalInspection(h.ctx(), reservation.OperationID, nextPreflight.AttemptID, preflightEvidence.AttemptID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ClaimExternalRemovalInspection(h.ctx(), reservation.OperationID, nextPreflight.AttemptID, "inspector"); err != nil {
		t.Fatal(err)
	}
	nextPreflight.ObservedAt = time.Now().UTC().Truncate(time.Microsecond)
	if _, err = h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", nextPreflight); err != nil {
		t.Fatalf("new observation: %v", err)
	}
	historical, err := h.s.ReadExternalRemovalReleasePreflightAttempt(h.ctx(), reservation.OperationID, preflightEvidence.AttemptID)
	if err != nil || historical != recordedPreflight {
		t.Fatalf("old attempt readback: %+v %v", historical, err)
	}
	failedID := uuid.NewString()
	if _, _, err = h.s.RequestExternalRemovalInspection(h.ctx(), reservation.OperationID, failedID, nextPreflight.AttemptID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ClaimExternalRemovalInspection(h.ctx(), reservation.OperationID, failedID, "inspector"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordExternalRemovalInspectionFailure(h.ctx(), reservation.OperationID, failedID, "other-inspector", "inspection_failed"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("wrong inspector diagnostic: %v", err)
	}
	failed, err := h.s.RecordExternalRemovalInspectionFailure(h.ctx(), reservation.OperationID, failedID, "inspector", "inspection_failed")
	if err != nil || failed.Status != "inspection_failed" || failed.Failure == nil || failed.AuthorizesRelease {
		t.Fatalf("failure observation: %+v %v", failed, err)
	}
	delayed := nextPreflight
	delayed.AttemptID = failedID
	delayed.ObservedAt = time.Now().UTC().Truncate(time.Microsecond)
	if _, err = h.s.RecordExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID, "inspector", delayed); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("delayed publication after failure: %v", err)
	}
	history, err := h.s.kv.Get(h.ctx(), h.s.externalRemovalReleasePreflightAttemptKey(reservation.OperationID, preflightEvidence.AttemptID))
	if err != nil || len(history.Kvs) != 1 {
		t.Fatalf("previous observation missing: %v", err)
	}
	currentKey := h.s.externalRemovalReleasePreflightKey(reservation.OperationID)
	currentRows, err := h.s.kv.Get(h.ctx(), currentKey)
	if err != nil {
		t.Fatal(err)
	}
	var preflightProof externalRemovalReleasePreflightProof
	if err = json.Unmarshal(currentRows.Kvs[0].Value, &preflightProof); err != nil {
		t.Fatal(err)
	}
	preflightProof.Material.Evidence.WriterGeneration++
	forgedPreflight, _ := json.Marshal(preflightProof)
	if _, err = h.s.kv.Put(h.ctx(), currentKey, string(forgedPreflight)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalReleasePreflight(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged preflight accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), currentKey, string(currentRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	backendKey := h.s.externalRemovalBackendKey(reservation.OperationID)
	backendRows, err := h.s.kv.Get(h.ctx(), backendKey)
	if err != nil {
		t.Fatal(err)
	}
	var backendProof externalRemovalBackendProof
	if err = json.Unmarshal(backendRows.Kvs[0].Value, &backendProof); err != nil {
		t.Fatal(err)
	}
	backendProof.Material.Evidence.WriterGeneration++
	badBackendRaw, _ := json.Marshal(backendProof)
	if _, err = h.s.kv.Put(h.ctx(), backendKey, string(badBackendRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalBackend(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged backend receipt accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), backendKey, string(backendRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	stillHeld, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID)
	if err != nil || !stillHeld.Held || stillHeld.HolderKind != lifecycleReservationKind {
		t.Fatalf("terminal released fence: %+v %v", stillHeld, err)
	}
	terminalKey := h.s.externalRemovalTerminalKey(reservation.OperationID)
	terminalRows, err := h.s.kv.Get(h.ctx(), terminalKey)
	if err != nil {
		t.Fatal(err)
	}
	var terminalProof externalRemovalTerminalProof
	if err = json.Unmarshal(terminalRows.Kvs[0].Value, &terminalProof); err != nil {
		t.Fatal(err)
	}
	terminalProof.Material.Evidence.PostStateSHA256 = strings.Repeat("3", 64)
	badTerminal, _ := json.Marshal(terminalProof)
	if _, err = h.s.kv.Put(h.ctx(), terminalKey, string(badTerminal)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalTerminal(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged terminal receipt accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), terminalKey, string(terminalRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	rows, err := h.s.kv.Get(h.ctx(), h.s.lifecycleReservationKey(reservation.OperationID))
	if err != nil {
		t.Fatal(err)
	}
	var proof lifecycleReservationProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.Account = "forged"
	raw, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleReservationKey(reservation.OperationID), string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleReservation(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged reservation read")
	}
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleReservationKey(reservation.OperationID), string(rows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.AdvanceFleetAuthorityEpoch(h.ctx(), reservation.AuthorityEpoch, "local qualification"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleReservation(h.ctx(), reservation.OperationID); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("superseded reservation remained usable: %v", err)
	}
	held, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID)
	if err != nil || !held.Held || held.HolderKind != lifecycleReservationKind {
		t.Fatalf("epoch change released reservation: %+v %v", held, err)
	}
}

func TestExternalRemovalReservationRequiresSignedReview(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:no-review"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	req := LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "no-review", Action: operator.ReconcileExternal, SourceCommit: strings.Repeat("a", 40)}
	op, _, err := signedLifecycle(h, h.ctx(), req)
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("b", 64)
	plan := operator.Plan{Digest: hash, Account: "account", SourceCommit: req.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 1, BackendVersion: "v1", SnapshotSHA256: hash}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash}
	if _, err = h.s.RecordFleetLifecyclePlan(h.ctx(), op.ID, 1, plan); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReserveExternalRemovalFence(h.ctx(), op.ID); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("reservation without review: %v", err)
	}
	fence, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID)
	if err != nil || fence.Held {
		t.Fatalf("fence changed: %+v %v", fence, err)
	}
}
