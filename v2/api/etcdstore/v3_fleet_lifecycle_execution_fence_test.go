package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

func TestReviewedLifecycleFenceBindsReviewAndExcludesOtherWriters(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:reviewed-fence"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	makeReviewed := func(key string, targetIDs ...string) operator.Operation {
		targetID := target.TargetID
		if len(targetIDs) != 0 {
			targetID = targetIDs[0]
		}
		action := operator.Change
		if key == "overlay" {
			action = operator.Teardown
		}
		op, _, e := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: targetID, Actor: "operator", IdempotencyKey: key, Action: action, SourceCommit: strings.Repeat("a", 40)})
		if e != nil {
			t.Fatal(e)
		}
		hash := strings.Repeat("b", 64)
		plan := operator.Plan{Digest: hash, Account: "account", SourceCommit: op.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 3, BackendVersion: "v1", SnapshotSHA256: hash}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash, SourceManifestSHA256: hash}
		if key == "legacy" {
			plan.SourceManifestSHA256 = ""
		}
		if key == "overlay" {
			plan.TeardownOverlaySHA256 = strings.Repeat("e", 64)
		}
		if _, _, e = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 123, "operator"); e != nil {
			t.Fatal(e)
		}
		if _, _, e = h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "operator"); e != nil {
			t.Fatal(e)
		}
		claim, e := h.s.ClaimLifecyclePlanVerification(h.ctx(), op.ID, "verifier")
		if e != nil {
			t.Fatal(e)
		}
		review := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: hash, Action: action, PlanRunID: 123, VerificationAttemptID: claim.Claim.AttemptID, Outcome: "no_changes", Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
		if _, e = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); e != nil {
			t.Fatal(e)
		}
		challenge, _, e := h.s.RequestLifecycleApprovalChallenge(h.ctx(), op.ID, "operator")
		if e != nil {
			t.Fatal(e)
		}
		if _, _, e = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 456, 0, "operator"); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.ReserveReviewedLifecycleFence(h.ctx(), op.ID); !errors.Is(e, ErrNotFound) {
			t.Fatalf("unobserved review reserved: %v", e)
		}
		if _, _, e = h.s.RequestLifecycleExecution(h.ctx(), op.ID, "operator"); !errors.Is(e, ErrNotFound) {
			t.Fatalf("unobserved review requested execution: %v", e)
		}
		evidence := LifecycleApprovalReviewEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 456, RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9, WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("d", 64), SourceCommit: op.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
		if _, e = h.s.RecordLifecycleApprovalReview(h.ctx(), op.ID, evidence); e != nil {
			t.Fatal(e)
		}
		return op
	}
	a, b, c := makeReviewed("first"), makeReviewed("second"), makeReviewed("superseded")
	legacy := makeReviewed("legacy")
	overlay := makeReviewed("overlay")
	withdrawn := makeReviewed("withdrawn")
	racing := makeReviewed("claim-withdraw-race")
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), withdrawn.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordLifecycleExecutionPreflight(h.ctx(), withdrawn.ID, "controller", "state_unconfirmed"); err != nil {
		t.Fatal(err)
	}
	withdrawal, replay, err := h.s.WithdrawLifecycleExecution(h.ctx(), withdrawn.ID, "operator")
	if err != nil || replay || withdrawal.Status != "withdrawn" || withdrawal.Withdrawal == nil || withdrawal.Claim != nil || withdrawal.Withdrawal.AuthorizesApply {
		t.Fatalf("withdrawal: %+v %v %v", withdrawal, replay, err)
	}
	if again, replay, e := h.s.WithdrawLifecycleExecution(h.ctx(), withdrawn.ID, "operator"); e != nil || !replay || *again.Withdrawal != *withdrawal.Withdrawal {
		t.Fatalf("withdrawal replay: %+v %v %v", again, replay, e)
	}
	if again, replay, e := h.s.RequestLifecycleExecution(h.ctx(), withdrawn.ID, "operator"); e != nil || !replay || again.Status != "withdrawn" {
		t.Fatalf("request replay requeued withdrawal: %+v %v %v", again, replay, e)
	}
	if _, e := h.s.ClaimLifecycleExecution(h.ctx(), withdrawn.ID, "controller"); !errors.Is(e, ErrLifecycleIntentConflict) {
		t.Fatalf("withdrawn request claimed: %v", e)
	}
	legacyTxn, e := h.s.kv.Txn(h.ctx()).If(clientv3.Compare(clientv3.CreateRevision(h.s.lifecycleExecutionClaimKey(withdrawn.ID)), "=", 0)).Then(clientv3.OpPut(h.s.prefix+"/fixture-legacy-claim", "would-claim")).Commit()
	if e != nil || legacyTxn.Succeeded {
		t.Fatalf("legacy absent-claim compare passed after withdrawal: %v", e)
	}
	if queue, _, e := h.s.ListLifecycleExecutionRequests(h.ctx(), ""); e != nil {
		t.Fatal(e)
	} else {
		for _, item := range queue {
			if item.Request.OperationID == withdrawn.ID {
				t.Fatal("withdrawn request remained in execution queue")
			}
		}
	}
	{
		key := h.s.lifecycleExecutionWithdrawalKey(withdrawn.ID)
		stored, err := h.s.kv.Get(h.ctx(), key)
		if err != nil || len(stored.Kvs) != 1 {
			t.Fatalf("withdrawal proof: %v", err)
		}
		var forged lifecycleExecutionWithdrawalProof
		if err = json.Unmarshal(stored.Kvs[0].Value, &forged); err != nil {
			t.Fatal(err)
		}
		forged.Material.WithdrawnBy = "another-operator"
		bad, err := json.Marshal(forged)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(bad)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleExecutionClaimKey(withdrawn.ID), string(bad)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadLifecycleExecutionRequest(h.ctx(), withdrawn.ID); err == nil {
			t.Fatal("tampered withdrawal accepted")
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(stored.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleExecutionClaimKey(withdrawn.ID), string(stored.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.kv.Delete(h.ctx(), h.s.lifecycleExecutionClaimKey(withdrawn.ID)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadLifecycleExecutionRequest(h.ctx(), withdrawn.ID); err == nil {
			t.Fatal("withdrawal without legacy tombstone accepted")
		}
		if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleExecutionClaimKey(withdrawn.ID), string(stored.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
	}
	if _, e := h.s.RecordLifecycleExecutionPreflight(h.ctx(), withdrawn.ID, "controller", "broker_unavailable"); !errors.Is(e, ErrLifecycleIntentConflict) {
		t.Fatalf("withdrawn request received a new preflight: %v", e)
	}
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), racing.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	var claimErr, withdrawalErr error
	var race sync.WaitGroup
	race.Add(2)
	go func() {
		defer race.Done()
		_, claimErr = h.s.ClaimLifecycleExecution(context.Background(), racing.ID, "controller")
	}()
	go func() {
		defer race.Done()
		_, _, withdrawalErr = h.s.WithdrawLifecycleExecution(context.Background(), racing.ID, "operator")
	}()
	race.Wait()
	if (claimErr == nil) == (withdrawalErr == nil) {
		t.Fatalf("claim and withdrawal must have exactly one winner: claim=%v withdrawal=%v", claimErr, withdrawalErr)
	}
	if claimErr == nil {
		if _, _, e := h.s.WithdrawLifecycleExecution(h.ctx(), racing.ID, "operator"); !errors.Is(e, ErrLifecycleIntentConflict) {
			t.Fatalf("claimed request withdrawn: %v", e)
		}
	} else {
		if _, e := h.s.ClaimLifecycleExecution(h.ctx(), racing.ID, "controller"); !errors.Is(e, ErrLifecycleIntentConflict) {
			t.Fatalf("withdrawn request claimed after race: %v", e)
		}
	}
	// A claimed request may be retired only before reservation, and the old
	// signed claim remains available for readback and tamper detection.
	retired := makeReviewed("retire-claim")
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), retired.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	retireClaim, err := h.s.ClaimLifecycleExecution(h.ctx(), retired.ID, "controller")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RetireLifecycleExecutionClaim(h.ctx(), retired.ID, uuid.NewString(), "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("wrong claim retired: %v", err)
	}
	retireView, replay, err := h.s.RetireLifecycleExecutionClaim(h.ctx(), retired.ID, retireClaim.Claim.AttemptID, "operator")
	if err != nil || replay || retireView.Status != "withdrawn" || retireView.RetiredClaim == nil || *retireView.RetiredClaim != *retireClaim.Claim || retireView.Claim != nil {
		t.Fatalf("retire: %+v %v %v", retireView, replay, err)
	}
	if reopened, again, e := h.s.RetireLifecycleExecutionClaim(h.ctx(), retired.ID, retireClaim.Claim.AttemptID, "operator"); e != nil || !again || reopened.RetiredClaim == nil {
		t.Fatalf("reopen: %+v %v %v", reopened, again, e)
	}
	if _, e := h.s.ReserveReviewedLifecycleFence(h.ctx(), retired.ID); !errors.Is(e, ErrLifecycleReservationConflict) {
		t.Fatalf("retired claim acquired reservation: %v", e)
	}
	archived, err := h.s.kv.Get(h.ctx(), h.s.lifecycleRetiredExecutionClaimKey(retired.ID))
	if err != nil || len(archived.Kvs) != 1 {
		t.Fatalf("archive: %v", err)
	}
	var corrupt lifecycleExecutionClaimProof
	if err = json.Unmarshal(archived.Kvs[0].Value, &corrupt); err != nil {
		t.Fatal(err)
	}
	corrupt.Material.ClaimedBy = "different-controller"
	badClaim, _ := json.Marshal(corrupt)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleRetiredExecutionClaimKey(retired.ID), string(badClaim)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleExecutionRequest(h.ctx(), retired.ID); err == nil {
		t.Fatal("tampered claim archive accepted")
	}
	if _, err = h.s.kv.Delete(h.ctx(), h.s.lifecycleRetiredExecutionClaimKey(retired.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleExecutionRequest(h.ctx(), retired.ID); err == nil {
		t.Fatal("missing signed claim archive accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleRetiredExecutionClaimKey(retired.ID), string(archived.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	// Retire and reservation race on the same claim and target fence. Exactly
	// one wins; the loser never changes either authority record.
	raceTarget, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/race"}, []string{"cluster:retire-race"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	raceOp := makeReviewed("retire-reserve-race", raceTarget.TargetID)
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), raceOp.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	raceClaim, err := h.s.ClaimLifecycleExecution(h.ctx(), raceOp.ID, "controller")
	if err != nil {
		t.Fatal(err)
	}
	var retireErr, reserveErr error
	var retireRace sync.WaitGroup
	retireRace.Add(2)
	go func() {
		defer retireRace.Done()
		_, _, retireErr = h.s.RetireLifecycleExecutionClaim(context.Background(), raceOp.ID, raceClaim.Claim.AttemptID, "operator")
	}()
	go func() {
		defer retireRace.Done()
		_, reserveErr = h.s.ReserveReviewedLifecycleFence(context.Background(), raceOp.ID)
	}()
	retireRace.Wait()
	if (retireErr == nil) == (reserveErr == nil) {
		t.Fatalf("retirement and reservation must have one winner: retire=%v reserve=%v", retireErr, reserveErr)
	}
	if retireErr == nil {
		if _, e := h.s.ReserveReviewedLifecycleFence(h.ctx(), raceOp.ID); !errors.Is(e, ErrLifecycleReservationConflict) {
			t.Fatalf("retired race reserved: %v", e)
		}
	} else {
		if _, _, e := h.s.RetireLifecycleExecutionClaim(h.ctx(), raceOp.ID, raceClaim.Claim.AttemptID, "operator"); e == nil {
			t.Fatal("held reservation retired")
		}
	}
	reservedTarget, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/reserved"}, []string{"cluster:reserved"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	reservedOp := makeReviewed("reservation-before-retirement", reservedTarget.TargetID)
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), reservedOp.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	reservedClaim, err := h.s.ClaimLifecycleExecution(h.ctx(), reservedOp.ID, "controller")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReserveReviewedLifecycleFence(h.ctx(), reservedOp.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RetireLifecycleExecutionClaim(h.ctx(), reservedOp.ID, reservedClaim.Claim.AttemptID, "operator"); err == nil {
		t.Fatal("a reservation that won first was retired")
	}
	if view, err := h.s.ReadLifecycleExecutionRequest(h.ctx(), reservedOp.ID); err != nil || view.Status != "dispatch_unconfirmed" || view.Claim == nil || view.Withdrawal != nil {
		t.Fatalf("reservation-first claim changed: %+v %v", view, err)
	}
	if _, err = h.s.ReserveReviewedLifecycleFence(h.ctx(), overlay.ID); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("unqualified overlay reserved a target: %v", err)
	}
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), overlay.ID, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("unqualified overlay requested execution: %v", err)
	}
	if _, err = h.s.ReadLifecycleApprovalChallenge(h.ctx(), legacy.ID); err != nil {
		t.Fatalf("legacy challenge unreadable: %v", err)
	}
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), legacy.ID, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("legacy review requested a new effect: %v", err)
	}
	type executionDelivery struct {
		view   LifecycleExecutionRequestView
		replay bool
		err    error
	}
	deliveries := make([]executionDelivery, 8)
	startDeliveries := make(chan struct{})
	var deliveryWait sync.WaitGroup
	for i := range deliveries {
		deliveryWait.Add(1)
		go func(i int) {
			defer deliveryWait.Done()
			<-startDeliveries
			deliveries[i].view, deliveries[i].replay, deliveries[i].err = h.s.RequestLifecycleExecution(context.Background(), a.ID, "operator")
		}(i)
	}
	close(startDeliveries)
	deliveryWait.Wait()
	request := deliveries[0].view
	created := 0
	for _, delivery := range deliveries {
		if delivery.err != nil || delivery.view.Request != request.Request || delivery.view.Status != "queued" || delivery.view.AuthorizesApply || !delivery.view.ReviewCurrent {
			t.Fatalf("execution delivery: %+v %v %v", delivery.view, delivery.replay, delivery.err)
		}
		if !delivery.replay {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created %d execution requests, want one", created)
	}
	if _, replay, err = h.s.RequestLifecycleExecution(h.ctx(), a.ID, "operator"); err != nil || !replay {
		t.Fatalf("request replay: %v %v", replay, err)
	}
	if _, err = h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "controller", "arbitrary-secret"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("unbounded preflight accepted: %v", err)
	}
	first, err := h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "controller", "state_unconfirmed")
	if err != nil || first.Code != "state_unconfirmed" || first.AuthorizesApply || first.ChallengeSHA256 != request.Request.ChallengeSHA256 {
		t.Fatalf("preflight observation: %+v %v", first, err)
	}
	again, err := h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "controller", "state_unconfirmed")
	if err != nil || again != first {
		t.Fatalf("duplicate diagnostic changed: %+v %v", again, err)
	}
	for _, code := range []string{"containment_unavailable", "containment_unconfirmed", "load_balancer_vpc_unknown", "load_balancer_vpc_protected"} {
		v, e := h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "controller", code)
		if e != nil || v.Code != lifecyclePreflightDetailBase(code) || v.AuthorizesApply {
			t.Fatalf("containment diagnostic: %+v %v", v, e)
		}
		if read, e := h.s.ReadLifecycleExecutionPreflight(h.ctx(), a.ID); e != nil || read != v {
			t.Fatalf("containment diagnostic readback: %+v %v", read, e)
		}
		detail, e := h.s.ReadLifecycleExecutionPreflightDetail(h.ctx(), a.ID, v)
		if e != nil || detail.Code != code || detail.AuthorizesApply {
			t.Fatalf("containment detail: %+v %v", detail, e)
		}
		key := h.s.lifecycleExecutionPreflightDetailKey(a.ID)
		rows, e := h.s.kv.Get(h.ctx(), key)
		if e != nil || len(rows.Kvs) != 1 {
			t.Fatalf("detail proof unavailable: %v", e)
		}
		original := string(rows.Kvs[0].Value)
		primaryRows, e := h.s.kv.Get(h.ctx(), h.s.lifecycleExecutionPreflightKey(a.ID))
		if e != nil || len(primaryRows.Kvs) != 1 {
			t.Fatalf("primary proof unavailable: %v", e)
		}
		var tampered lifecycleExecutionPreflightDetailProof
		if e = json.Unmarshal([]byte(original), &tampered); e != nil {
			t.Fatal(e)
		}
		tampered.Material.ReportedBy = "other-controller"
		forged, e := json.Marshal(tampered)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.kv.Put(h.ctx(), key, string(forged)); e != nil {
			t.Fatal(e)
		}
		var signatureErr *store.AcceptanceSignatureError
		if _, e = h.s.ReadLifecycleExecutionPreflightDetail(h.ctx(), a.ID, v); !errors.As(e, &signatureErr) {
			t.Fatalf("tampered containment detail accepted: %v", e)
		}
		if _, e = h.s.kv.Txn(h.ctx()).Then(
			clientv3.OpPut(h.s.lifecycleExecutionPreflightKey(a.ID), string(primaryRows.Kvs[0].Value)),
			clientv3.OpPut(key, original),
		).Commit(); e != nil {
			t.Fatal(e)
		}
		if replay, e := h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "controller", code); e != nil || replay != v {
			t.Fatalf("containment diagnostic replay: %+v %v", replay, e)
		}
	}
	var diagnosticRace sync.WaitGroup
	races := make(chan error, 2)
	startDiagnostics := make(chan struct{})
	for _, code := range []string{"containment_unavailable", "containment_unconfirmed"} {
		code := code
		diagnosticRace.Add(1)
		go func() {
			defer diagnosticRace.Done()
			<-startDiagnostics
			_, e := h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "racing-controller", code)
			races <- e
		}()
	}
	close(startDiagnostics)
	diagnosticRace.Wait()
	close(races)
	succeeded := 0
	for e := range races {
		if e == nil {
			succeeded++
		} else if !errors.Is(e, ErrLifecycleIntentConflict) {
			t.Fatalf("diagnostic race: %v", e)
		}
	}
	if succeeded == 0 {
		t.Fatal("no concurrent diagnostic committed")
	}
	racingPrimary, err := h.s.ReadLifecycleExecutionPreflight(h.ctx(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	racingDetail, err := h.s.ReadLifecycleExecutionPreflightDetail(h.ctx(), a.ID, racingPrimary)
	if err != nil || lifecyclePreflightDetailBase(racingDetail.Code) != "isolation_unconfirmed" {
		t.Fatalf("mixed concurrent diagnostic: %+v %v", racingDetail, err)
	}
	// An older authority can replace the primary without knowing the extension.
	// The old primary remains valid and the stale extension must not be shown.
	prior, err := h.s.ReadLifecycleExecutionPreflight(h.ctx(), a.ID)
	if err != nil {
		t.Fatal(err)
	}
	oldRows, err := h.s.kv.Get(h.ctx(), h.s.lifecycleExecutionPreflightKey(a.ID))
	if err != nil || len(oldRows.Kvs) != 1 {
		t.Fatalf("primary proof unavailable: %v", err)
	}
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleExecutionPreflightKey(a.ID), string(oldRows.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleExecutionPreflightDetail(h.ctx(), a.ID, prior); !errors.Is(err, ErrNotFound) {
		t.Fatalf("detail survived byte-identical legacy write: %v", err)
	}
	prior, err = h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "controller", "containment_unconfirmed")
	if err != nil {
		t.Fatal(err)
	}
	legacyPreflight := prior
	legacyPreflight.RecordedAt = legacyPreflight.RecordedAt.Add(time.Second)
	legacyRaw, err := json.Marshal(legacyPreflight)
	if err != nil {
		t.Fatal(err)
	}
	legacySig, err := h.s.signer.Sign(h.ctx(), legacyRaw)
	if err != nil {
		t.Fatal(err)
	}
	legacyProof, err := json.Marshal(lifecycleExecutionPreflightProof{Material: legacyPreflight, Signature: legacySig})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleExecutionPreflightKey(a.ID), string(legacyProof)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecycleExecutionPreflightDetail(h.ctx(), a.ID, legacyPreflight); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale containment detail accepted: %v", err)
	}
	if got, err := h.s.ReadLifecycleExecutionPreflight(h.ctx(), a.ID); err != nil || got != legacyPreflight {
		t.Fatalf("legacy primary unreadable: %+v %v", got, err)
	}
	latest, err := h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "controller", "executor_not_ready")
	if err != nil || latest.Code != "executor_not_ready" {
		t.Fatalf("updated diagnostic: %+v %v", latest, err)
	}
	observed, err := h.s.ReadLifecycleExecutionPreflight(h.ctx(), a.ID)
	if err != nil || observed != latest {
		t.Fatalf("read diagnostic: %+v %v", observed, err)
	}
	{
		key := h.s.lifecycleExecutionPreflightKey(a.ID)
		rows, err := h.s.kv.Get(h.ctx(), key)
		if err != nil || len(rows.Kvs) != 1 {
			t.Fatalf("preflight proof: %v", err)
		}
		var proof lifecycleExecutionPreflightProof
		if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
			t.Fatal(err)
		}
		proof.Material.Code = "source_unconfirmed"
		forged, err := json.Marshal(proof)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(forged)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadLifecycleExecutionPreflight(h.ctx(), a.ID); err == nil {
			t.Fatal("accepted tampered preflight")
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(rows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = h.s.ReserveReviewedLifecycleFence(h.ctx(), a.ID); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("unclaimed request reserved: %v", err)
	}
	claim, err := h.s.ClaimLifecycleExecution(h.ctx(), a.ID, "controller")
	if err != nil || claim.Claim == nil || claim.Status != "dispatch_unconfirmed" || claim.AuthorizesApply {
		t.Fatalf("execution claim: %+v %v", claim, err)
	}
	if _, err = h.s.RecordLifecycleExecutionPreflight(h.ctx(), a.ID, "controller", "state_unconfirmed"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("post-claim preflight accepted: %v", err)
	}
	if _, err = h.s.ClaimLifecycleExecution(h.ctx(), a.ID, "replacement"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("claim replay: %v", err)
	}
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), c.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordLifecycleExecutionPreflight(h.ctx(), c.ID, "controller", "source_unconfirmed"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), c.ID, 457, 456, "operator"); err != nil {
		t.Fatal(err)
	}
	stale, err := h.s.ReadLifecycleExecutionRequest(h.ctx(), c.ID)
	if err != nil || stale.Status != "review_superseded" || stale.ReviewCurrent {
		t.Fatalf("superseded request: %+v %v", stale, err)
	}
	if _, err = h.s.RecordLifecycleExecutionPreflight(h.ctx(), c.ID, "controller", "broker_unavailable"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("superseded preflight accepted: %v", err)
	}
	if historical, err := h.s.ReadLifecycleExecutionPreflight(h.ctx(), c.ID); err != nil || historical.Code != "source_unconfirmed" {
		t.Fatalf("superseded historical preflight: %+v %v", historical, err)
	}
	if _, err = h.s.ClaimLifecycleExecution(h.ctx(), c.ID, "controller"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("superseded claim accepted: %v", err)
	}
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), b.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ClaimLifecycleExecution(h.ctx(), b.ID, "controller"); err != nil {
		t.Fatal(err)
	}
	ids := []string{a.ID, b.ID}
	var results [2]ReviewedLifecycleReservation
	var errs [2]error
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = h.s.ReserveReviewedLifecycleFence(context.Background(), ids[i])
		}(i)
	}
	wg.Wait()
	winner := -1
	for i, e := range errs {
		if e == nil {
			if winner >= 0 {
				t.Fatal("both writers acquired one target")
			}
			winner = i
		}
	}
	if winner < 0 {
		t.Fatalf("no fence acquired: %v", errs)
	}
	reservation := results[winner]
	if _, _, err = h.s.lifecycleExecutionReviewSnapshot(h.ctx(), reservation.OperationID, reservation.ReviewRunID, reservation.TargetID); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("new request or claim admitted after reservation: %v", err)
	}
	read, err := h.s.ReadReviewedLifecycleReservation(h.ctx(), reservation.OperationID)
	if err != nil || read != reservation || read.AuthorizesApply {
		t.Fatalf("reservation read: %+v %v", read, err)
	}
	if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), reservation.OperationID, 457, 456, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("review replacement after fence: %v", err)
	}
	fence, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID)
	if err != nil {
		t.Fatal(err)
	}
	if fence.HolderKind != reviewedLifecycleFenceKind || !fence.Held {
		t.Fatalf("bad fence: %+v", fence)
	}
	if _, err = lifecycle.DecideRelease(fence, lifecycle.HolderFacts{}, lifecycle.ReleaseModeAbandon, nil, time.Now()); !errors.Is(err, lifecycle.ErrFleetTargetLifecycleRecoveryRequired) {
		t.Fatalf("generic release: %v", err)
	}
	op, err := h.s.GetFleetLifecycleIntent(h.ctx(), reservation.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	binding := ReviewedLifecycleExecutionBinding{SchemaVersion: "norn.lifecycle-admission/v1", OperationID: op.ID, TargetID: op.TargetID,
		Account: "account", Backend: "fixture/state", Action: op.Action, SourceCommit: op.SourceCommit, PlanDigest: op.Plan.Digest,
		ChallengeSHA256: reservation.ChallengeSHA256, ReviewRunID: reservation.ReviewRunID, FenceGeneration: reservation.FenceGeneration,
		AuthorityEpoch: reservation.AuthorityEpoch, HostID: "runner", InvocationID: "123/1", WriterKeySHA256: strings.Repeat("e", 64), State: op.Plan.State}
	wrong := binding
	wrong.State.Serial++
	if _, err = h.s.RecordReviewedLifecycleEffectStart(h.ctx(), op.ID, wrong, strings.Repeat("f", 64), time.Now().Add(30*time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("changed state admitted: %v", err)
	}
	if _, err = h.s.RecordReviewedLifecycleEffectStart(h.ctx(), op.ID, binding, strings.Repeat("f", 64), time.Now().Add(-time.Second)); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("expired start admitted: %v", err)
	}
	if _, err = h.s.RecordReviewedLifecycleEffectStart(h.ctx(), op.ID, binding, strings.Repeat("f", 64), time.Now().Add(30*time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("start without backend admission: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	evidence := ReviewedLifecycleAdmissionEvidence{Binding: binding, WriterGeneration: 3, WriterHolder: uuid.NewString(), JournalAdmittedAt: now.Add(-time.Second), JournalExpiresAt: now.Add(time.Minute), ObservedAt: now, BackendFenceHeld: true}
	badEvidence := evidence
	badEvidence.Binding.State.Serial++
	if _, err = h.s.RecordReviewedLifecycleAdmission(h.ctx(), op.ID, badEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("admission with changed binding: %v", err)
	}
	admission, err := h.s.RecordReviewedLifecycleAdmission(h.ctx(), op.ID, evidence)
	if err != nil || admission.AuthorizesApply || !admission.BackendFenceHeld {
		t.Fatalf("admission: %+v %v", admission, err)
	}
	if read, e := h.s.ReadReviewedLifecycleAdmission(h.ctx(), op.ID); e != nil || read != admission {
		t.Fatalf("admission readback: %+v %v", read, e)
	}
	{
		attempt := uuid.NewString()
		inspection, replayed, e := h.s.RequestReviewedLifecycleInterruptionInspection(h.ctx(), op.ID, attempt, "", "operator")
		if e != nil || replayed || inspection.Status != "queued" || inspection.AuthorizesRelease {
			t.Fatalf("inspection request: %+v %v", inspection, e)
		}
		if _, replayed, e = h.s.RequestReviewedLifecycleInterruptionInspection(h.ctx(), op.ID, attempt, "", "operator"); e != nil || !replayed {
			t.Fatalf("inspection replay: %v", e)
		}
		if _, e = h.s.ClaimReviewedLifecycleInterruptionInspection(h.ctx(), op.ID, attempt, "inspector"); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.ClaimReviewedLifecycleInterruptionInspection(h.ctx(), op.ID, attempt, "other"); !errors.Is(e, ErrLifecycleReservationConflict) {
			t.Fatalf("duplicate claim: %v", e)
		}
		no, yes := false, true
		observation := ReviewedLifecycleInterruptionEvidence{AttemptID: attempt, BindingSHA256: admission.BindingSHA256, WriterGeneration: admission.WriterGeneration, WriterHolder: admission.WriterHolder,
			AuthorityStartObserved: &no, JournalStartObserved: &no, AuthorityTerminalObserved: &no, JournalCompletionObserved: &no, ObservationsConsistent: &yes,
			StateRelation: "matches_reviewed_state", ObservedStateSHA256: op.Plan.State.SnapshotSHA256, ObservedBackendVersionID: op.Plan.State.BackendVersion,
			NextAction: "inspect_unconfirmed_start", ObservedAt: time.Now().UTC().Truncate(time.Microsecond), TargetFenceHeld: &yes, BackendFenceHeld: &yes}
		bad := observation
		bad.StateRelation = "different_state"
		if _, e = h.s.RecordReviewedLifecycleInterruptionObservation(h.ctx(), op.ID, "inspector", bad); !errors.Is(e, ErrLifecycleReservationConflict) {
			t.Fatalf("false relation accepted: %v", e)
		}
		receipt, e := h.s.RecordReviewedLifecycleInterruptionObservation(h.ctx(), op.ID, "inspector", observation)
		if e != nil || receipt.ReleasesFence || receipt.AuthorizesRetry || receipt.AuthorizesApply || receipt.WorkloadReadiness != "not_checked" {
			t.Fatalf("inspection receipt: %+v %v", receipt, e)
		}
		if got, e := h.s.ReadReviewedLifecycleInterruptionInspection(h.ctx(), op.ID); e != nil || got.Status != "observed" {
			t.Fatalf("inspection readback: %+v %v", got, e)
		}
		if _, e = h.s.RecordReviewedLifecycleInterruptionObservation(h.ctx(), op.ID, "inspector", observation); !errors.Is(e, ErrLifecycleReservationConflict) {
			t.Fatalf("receipt replay accepted: %v", e)
		}
		key := h.s.reviewedLifecycleInterruptionObservationAttemptKey(op.ID, attempt)
		stored, e := h.s.kv.Get(h.ctx(), key)
		if e != nil || len(stored.Kvs) != 1 {
			t.Fatalf("receipt proof: %v", e)
		}
		var proof reviewedLifecycleInterruptionObservationProof
		if e = json.Unmarshal(stored.Kvs[0].Value, &proof); e != nil {
			t.Fatal(e)
		}
		proof.Material.Evidence.NextAction = "review_held_fence_recovery"
		forged, _ := json.Marshal(proof)
		if _, e = h.s.kv.Put(h.ctx(), key, string(forged)); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.ReadReviewedLifecycleInterruptionObservationAttempt(h.ctx(), op.ID, attempt); e == nil {
			t.Fatal("forged receipt accepted")
		}
		if _, e = h.s.kv.Put(h.ctx(), key, string(stored.Kvs[0].Value)); e != nil {
			t.Fatal(e)
		}
		replacement := uuid.NewString()
		if _, _, e = h.s.RequestReviewedLifecycleInterruptionInspection(h.ctx(), op.ID, replacement, attempt, "operator"); e != nil {
			t.Fatalf("replacement: %v", e)
		}
		if _, e = h.s.ReadReviewedLifecycleInterruptionObservationAttempt(h.ctx(), op.ID, attempt); e != nil {
			t.Fatalf("historical observation: %v", e)
		}
		if _, e = h.s.RecordReviewedLifecycleInterruptionObservation(h.ctx(), op.ID, "inspector", observation); !errors.Is(e, ErrLifecycleReservationConflict) {
			t.Fatalf("superseded publication: %v", e)
		}
	}
	admissionKey := h.s.reviewedLifecycleAdmissionKey(op.ID)
	admissionRows, e := h.s.kv.Get(h.ctx(), admissionKey)
	if e != nil {
		t.Fatal(e)
	}
	var admissionProof reviewedLifecycleAdmissionProof
	if e = json.Unmarshal(admissionRows.Kvs[0].Value, &admissionProof); e != nil {
		t.Fatal(e)
	}
	admissionProof.Material.WriterGeneration++
	forgedAdmission, _ := json.Marshal(admissionProof)
	if _, e = h.s.kv.Put(h.ctx(), admissionKey, string(forgedAdmission)); e != nil {
		t.Fatal(e)
	}
	if _, e = h.s.ReadReviewedLifecycleAdmission(h.ctx(), op.ID); e == nil {
		t.Fatal("forged admission accepted")
	}
	if _, e = h.s.kv.Put(h.ctx(), admissionKey, string(admissionRows.Kvs[0].Value)); e != nil {
		t.Fatal(e)
	}
	if _, err = h.s.RecordReviewedLifecycleAdmission(h.ctx(), op.ID, evidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("duplicate admission observation: %v", err)
	}
	if _, err = h.s.RecordLifecycleExecutionDispatch(h.ctx(), op.ID, "other-controller"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("wrong claimant accepted: %v", err)
	}
	dispatch, err := h.s.RecordLifecycleExecutionDispatch(h.ctx(), op.ID, "controller")
	if err != nil || dispatch.DeliveryConfirmed || dispatch.AuthorizesApply || dispatch.BindingSHA256 != admission.BindingSHA256 {
		t.Fatalf("dispatch marker: %+v %v", dispatch, err)
	}
	if _, err = h.s.RecordLifecycleExecutionDispatch(h.ctx(), op.ID, "controller"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("dispatch replay accepted: %v", err)
	}
	if got, err := h.s.ReadLifecycleExecutionDispatch(h.ctx(), op.ID); err != nil || got != dispatch {
		t.Fatalf("dispatch readback: %+v %v", got, err)
	}
	if _, err = h.s.RecordLifecycleExecutionReturned(h.ctx(), op.ID, "controller"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("return without signed start accepted: %v", err)
	}
	{
		key := h.s.lifecycleExecutionDispatchKey(op.ID)
		rows, err := h.s.kv.Get(h.ctx(), key)
		if err != nil || len(rows.Kvs) != 1 {
			t.Fatalf("dispatch proof: %v", err)
		}
		var proof lifecycleExecutionDispatchProof
		if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
			t.Fatal(err)
		}
		proof.Material.BindingSHA256 = strings.Repeat("a", 64)
		forged, _ := json.Marshal(proof)
		if _, err = h.s.kv.Put(h.ctx(), key, string(forged)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadLifecycleExecutionDispatch(h.ctx(), op.ID); err == nil {
			t.Fatal("forged dispatch accepted")
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(rows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
	}
	var starts [2]ReviewedLifecycleEffectStart
	var startErrors [2]error
	for i := range starts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			starts[i], startErrors[i] = h.s.RecordReviewedLifecycleEffectStart(context.Background(), op.ID, binding, strings.Repeat("f", 64), time.Now().Add(30*time.Second))
		}(i)
	}
	wg.Wait()
	startWinner := -1
	for i, e := range startErrors {
		if e == nil {
			if startWinner >= 0 {
				t.Fatal("two effect starts accepted")
			}
			startWinner = i
		}
	}
	if startWinner < 0 {
		t.Fatalf("no effect start accepted: %v", startErrors)
	}
	start, err := h.s.ReadReviewedLifecycleEffectStart(h.ctx(), op.ID)
	if err != nil || start != starts[startWinner] {
		t.Fatalf("start readback: %+v %v", start, err)
	}
	if _, err = h.s.RecordLifecycleExecutionReturned(h.ctx(), op.ID, "other-controller"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("wrong return reporter accepted: %v", err)
	}
	returned, err := h.s.RecordLifecycleExecutionReturned(h.ctx(), op.ID, "controller")
	if err != nil || returned.ScopeVerified || returned.WorkloadReadiness != "not_checked" || returned.ReleasesFence || returned.AuthorizesApply {
		t.Fatalf("return report: %+v %v", returned, err)
	}
	if _, err = h.s.RecordLifecycleExecutionReturned(h.ctx(), op.ID, "controller"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("return replay accepted: %v", err)
	}
	if got, err := h.s.ReadLifecycleExecutionReturned(h.ctx(), op.ID); err != nil || got != returned {
		t.Fatalf("return readback: %+v %v", got, err)
	}
	if items, next, err := h.s.ListLifecycleTerminalCandidates(h.ctx(), ""); err != nil || next != "" || len(items) != 1 || items[0] != returned {
		t.Fatalf("terminal candidate queue: %+v %q %v", items, next, err)
	}
	diagnostic, err := h.s.RecordLifecycleTerminalDiagnostic(h.ctx(), op.ID, "terminal-verifier")
	if err != nil || diagnostic.Code != "verification_unconfirmed" || diagnostic.ReleasesFence || diagnostic.AuthorizesApply {
		t.Fatalf("terminal diagnostic: %+v %v", diagnostic, err)
	}
	if again, err := h.s.RecordLifecycleTerminalDiagnostic(h.ctx(), op.ID, "terminal-verifier"); err != nil || again != diagnostic {
		t.Fatalf("diagnostic duplicate: %+v %v", again, err)
	}
	if got, err := h.s.ReadLifecycleTerminalDiagnostic(h.ctx(), op.ID); err != nil || got != diagnostic {
		t.Fatalf("diagnostic readback: %+v %v", got, err)
	}
	{
		key := h.s.lifecycleTerminalDiagnosticKey(op.ID)
		rows, err := h.s.kv.Get(h.ctx(), key)
		if err != nil || len(rows.Kvs) != 1 {
			t.Fatalf("diagnostic proof: %v", err)
		}
		var proof lifecycleTerminalDiagnosticProof
		if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
			t.Fatal(err)
		}
		proof.Material.BindingSHA256 = strings.Repeat("a", 64)
		forged, _ := json.Marshal(proof)
		if _, err = h.s.kv.Put(h.ctx(), key, string(forged)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadLifecycleTerminalDiagnostic(h.ctx(), op.ID); err == nil {
			t.Fatal("forged diagnostic accepted")
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(rows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := h.s.ListLifecycleTerminalCandidates(h.ctx(), "invalid"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("invalid queue cursor accepted: %v", err)
	}
	{
		key := h.s.lifecycleExecutionReturnedKey(op.ID)
		rows, err := h.s.kv.Get(h.ctx(), key)
		if err != nil || len(rows.Kvs) != 1 {
			t.Fatalf("return proof: %v", err)
		}
		var proof lifecycleExecutionReturnedProof
		if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
			t.Fatal(err)
		}
		proof.Material.ScopeVerified = true
		forged, _ := json.Marshal(proof)
		if _, err = h.s.kv.Put(h.ctx(), key, string(forged)); err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.ReadLifecycleExecutionReturned(h.ctx(), op.ID); err == nil {
			t.Fatal("forged return accepted")
		}
		if _, err = h.s.kv.Put(h.ctx(), key, string(rows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = h.s.RecordReviewedLifecycleEffectStart(h.ctx(), op.ID, binding, strings.Repeat("f", 64), time.Now().Add(30*time.Second)); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("effect start replay accepted: %v", err)
	}
	terminalNow := time.Now().UTC().Truncate(time.Microsecond)
	terminalEvidence := ReviewedLifecycleTerminalEvidence{BindingSHA256: start.BindingSHA256, WriterGeneration: admission.WriterGeneration, WriterHolder: admission.WriterHolder,
		PostLineage: op.Plan.State.Lineage, PostSerial: op.Plan.State.Serial + 1, PostBackendVersionID: "v2", PostStateSHA256: strings.Repeat("1", 64),
		ProviderScopeSHA256: strings.Repeat("2", 64), FirstProviderSHA256: strings.Repeat("3", 64), SecondProviderSHA256: strings.Repeat("4", 64),
		TerminalEvidenceSHA256: strings.Repeat("5", 64), JournalCompletedAt: terminalNow, ObservedAt: terminalNow}
	wrongTerminal := terminalEvidence
	wrongTerminal.WriterHolder = uuid.NewString()
	if _, err = h.s.RecordReviewedLifecycleTerminal(h.ctx(), op.ID, wrongTerminal); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("wrong terminal writer accepted: %v", err)
	}
	wrongTerminal = terminalEvidence
	wrongTerminal.PostSerial = op.Plan.State.Serial
	if _, err = h.s.RecordReviewedLifecycleTerminal(h.ctx(), op.ID, wrongTerminal); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("inconsistent no-op state accepted: %v", err)
	}
	terminal, err := h.s.RecordReviewedLifecycleTerminal(h.ctx(), op.ID, terminalEvidence)
	if err != nil || terminal.WorkloadReadiness != "not_checked" || terminal.ReleasesFence || terminal.AuthorizesApply {
		t.Fatalf("terminal: %+v %v", terminal, err)
	}
	if reopened, e := h.s.ReadReviewedLifecycleTerminal(h.ctx(), op.ID); e != nil || reopened != terminal {
		t.Fatalf("terminal readback: %+v %v", reopened, e)
	}
	t.Run("separate authenticated workload observation", func(t *testing.T) {
		verifyWorkloadEvidence(t, h, terminal, ids[1-winner])
	})
	// Verified scope is evidence about this action. A second approved operation
	// on the same environment still needs independently authorized release.
	held, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID)
	if err != nil || !held.Held || held.HolderPlanID != op.ID || held.Generation != fence.Generation {
		t.Fatalf("terminal observation changed target ownership: %+v %v", held, err)
	}
	if _, e := h.s.ReserveReviewedLifecycleFence(h.ctx(), ids[1-winner]); !errors.Is(e, ErrLifecycleReservationConflict) {
		t.Fatalf("second writer after terminal observation: %v", e)
	}
	if _, e := lifecycle.DecideRelease(held, lifecycle.HolderFacts{}, lifecycle.ReleaseModeAbandon, nil, time.Now()); !errors.Is(e, lifecycle.ErrFleetTargetLifecycleRecoveryRequired) {
		t.Fatalf("generic release after scoped observation: %v", e)
	}
	if items, _, err := h.s.ListLifecycleTerminalCandidates(h.ctx(), ""); err != nil || len(items) != 0 {
		t.Fatalf("verified terminal remains queued: %+v %v", items, err)
	}
	if _, err = h.s.RecordLifecycleTerminalDiagnostic(h.ctx(), op.ID, "terminal-verifier"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("diagnostic after terminal accepted: %v", err)
	}
	terminalKey := h.s.reviewedLifecycleTerminalKey(op.ID)
	terminalRows, e := h.s.kv.Get(h.ctx(), terminalKey)
	if e != nil {
		t.Fatal(e)
	}
	var terminalProof reviewedLifecycleTerminalProof
	if e = json.Unmarshal(terminalRows.Kvs[0].Value, &terminalProof); e != nil {
		t.Fatal(e)
	}
	terminalProof.Material.Evidence.PostSerial++
	forgedTerminal, _ := json.Marshal(terminalProof)
	if _, e = h.s.kv.Put(h.ctx(), terminalKey, string(forgedTerminal)); e != nil {
		t.Fatal(e)
	}
	if _, e = h.s.ReadReviewedLifecycleTerminal(h.ctx(), op.ID); e == nil {
		t.Fatal("forged terminal accepted")
	}
	if _, e = h.s.kv.Put(h.ctx(), terminalKey, string(terminalRows.Kvs[0].Value)); e != nil {
		t.Fatal(e)
	}
	if _, err = h.s.RecordReviewedLifecycleTerminal(h.ctx(), op.ID, terminalEvidence); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("terminal replay accepted: %v", err)
	}
	key := h.s.reviewedLifecycleReservationKey(reservation.OperationID)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil {
		t.Fatal(err)
	}
	var proof reviewedLifecycleReservationProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.ReviewRunID++
	forged, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), key, string(forged)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadReviewedLifecycleReservation(h.ctx(), reservation.OperationID); err == nil {
		t.Fatal("forged reservation accepted")
	}
}

func TestReviewedLifecycleBindingCanonicalDigest(t *testing.T) {
	binding := ReviewedLifecycleExecutionBinding{SchemaVersion: "norn.lifecycle-admission/v1", OperationID: "00000000-0000-4000-8000-000000000001", TargetID: "tgt_" + strings.Repeat("1", 64), Account: "account", Backend: "fixture/state", Action: operator.Change, SourceCommit: strings.Repeat("a", 40), PlanDigest: strings.Repeat("b", 64), ChallengeSHA256: strings.Repeat("c", 64), ReviewRunID: 123, FenceGeneration: 2, AuthorityEpoch: 3, HostID: "runner", InvocationID: "123/1", WriterKeySHA256: strings.Repeat("d", 64), State: operator.StateVersion{Lineage: "00000000-0000-4000-8000-000000000002", Serial: 9, BackendVersion: "v1", SnapshotSHA256: strings.Repeat("e", 64)}}
	got, err := binding.Digest()
	if err != nil || got != "62ac45dc0ee9e9afafccfe52c7cf928cfa7a3abde0fb11b88dcd188fafece5ef" {
		t.Fatalf("canonical binding digest: %s %v", got, err)
	}
	binding.HostID = "runner&other"
	if _, err = binding.Digest(); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("ambiguous escaping accepted: %v", err)
	}
}

func TestReadinessPreflightCodesAreBounded(t *testing.T) {
	for _, check := range []struct {
		name  string
		valid func(string) bool
	}{
		{"lifecycle", validLifecycleExecutionPreflightCode},
		{"external removal", validExternalRemovalExecutionPreflightCode},
	} {
		if !check.valid("executor_not_ready") || !check.valid("executor_unavailable") || check.valid("raw-sensitive-error") {
			t.Fatalf("%s readiness code validation differs", check.name)
		}
	}
}
