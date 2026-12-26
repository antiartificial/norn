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
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

func TestExternalRemovalStageRequestAndClaimSurviveRetriesWithoutRedispatch(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:stage"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "stage", Action: operator.ReconcileExternal, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestExternalRemovalStage(h.ctx(), op.ID, "reserve", "operator"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("reserve before plan: %v", err)
	}
	queued, replay, err := h.s.RequestExternalRemovalStage(h.ctx(), op.ID, "plan", "operator")
	if err != nil || replay || queued.Status != "queued" || queued.AuthorizesApply {
		t.Fatalf("request: %+v %t %v", queued, replay, err)
	}
	again, replay, err := h.s.RequestExternalRemovalStage(h.ctx(), op.ID, "plan", "operator")
	if err != nil || !replay || again.Request != queued.Request {
		t.Fatalf("replay: %+v %t %v", again, replay, err)
	}
	page, cursor, err := h.s.ListExternalRemovalStages(h.ctx(), "")
	if err != nil || cursor != "" || len(page) != 1 || page[0].Request != queued.Request {
		t.Fatalf("list: %+v %q %v", page, cursor, err)
	}
	var wg sync.WaitGroup
	results := make([]ExternalRemovalStageView, 2)
	errs := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = h.s.ClaimExternalRemovalStage(context.Background(), op.ID, "plan", "verifier")
		}(i)
	}
	wg.Wait()
	wins := 0
	for i := range errs {
		if errs[i] == nil {
			wins++
			if results[i].Status != "dispatch_unconfirmed" || results[i].Claim == nil {
				t.Fatal("claim did not preserve uncertainty")
			}
		}
	}
	if wins != 1 {
		t.Fatalf("claims: %v", errs)
	}
	read, err := h.s.ReadExternalRemovalStage(h.ctx(), op.ID, "plan")
	if err != nil || read.Status != "dispatch_unconfirmed" {
		t.Fatalf("restart read: %+v %v", read, err)
	}
	if _, err = h.s.ClaimExternalRemovalStage(h.ctx(), op.ID, "plan", "replacement"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("claim replay: %v", err)
	}
	if _, err = h.s.RecordExternalRemovalStageObservation(h.ctx(), op.ID, "plan", "other", "broker_auth_rejected"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("different verifier reported stage: %v", err)
	}
	if _, err = h.s.RecordExternalRemovalStageObservation(h.ctx(), op.ID, "plan", "verifier", "arbitrary-secret"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("unbounded diagnostic accepted: %v", err)
	}
	reported, err := h.s.RecordExternalRemovalStageObservation(h.ctx(), op.ID, "plan", "verifier", "broker_auth_rejected")
	if err != nil || reported.Status != "dispatch_unconfirmed" || reported.Observation == nil || reported.Observation.Code != "broker_auth_rejected" || reported.AuthorizesApply {
		t.Fatalf("stage diagnostic: %+v %v", reported, err)
	}
	if _, err = h.s.RecordExternalRemovalStageObservation(h.ctx(), op.ID, "plan", "verifier", "broker_auth_rejected"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("diagnostic replay: %v", err)
	}
	read, err = h.s.ReadExternalRemovalStage(h.ctx(), op.ID, "plan")
	if err != nil || read.Observation == nil || read.Observation.Code != "broker_auth_rejected" || read.Status != "dispatch_unconfirmed" {
		t.Fatalf("diagnostic read: %+v %v", read, err)
	}
	page, _, err = h.s.ListExternalRemovalStages(h.ctx(), "")
	if err != nil || len(page) != 0 {
		t.Fatalf("claimed stage remained queued: %+v %v", page, err)
	}
}

func TestExternalRemovalAdmissionWaitIsHistoricalAndNeverClaims(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	id := uuid.NewString()
	request := ExternalRemovalStageRequest{SchemaVersion: "norn.external-removal-stage-request/v1", OperationID: id, TargetID: "target", Stage: "admit", RequestedBy: "operator", RequestedAt: time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)}
	raw, _ := json.Marshal(request)
	sig, err := h.s.signer.Sign(h.ctx(), raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(externalRemovalStageProof{Material: request, Signature: sig})
	if _, err = h.s.kv.Put(h.ctx(), h.s.externalRemovalStageKey(id, "admit"), string(encoded)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordExternalRemovalStageWait(h.ctx(), id, "admit", "verifier", "arbitrary"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("invalid wait accepted: %v", err)
	}
	first, err := h.s.RecordExternalRemovalStageWait(h.ctx(), id, "admit", "verifier", "implementation_unavailable")
	if err != nil || first.Status != "queued" || first.Claim != nil || first.WaitObservation == nil || first.WaitObservation.AuthorizesApply {
		t.Fatalf("wait: %+v %v", first, err)
	}
	again, err := h.s.RecordExternalRemovalStageWait(h.ctx(), id, "admit", "verifier", "implementation_unavailable")
	if err != nil || !again.WaitObservation.RecordedAt.Equal(first.WaitObservation.RecordedAt) {
		t.Fatalf("repeated wait changed: %+v %v", again, err)
	}
	changed, err := h.s.RecordExternalRemovalStageWait(h.ctx(), id, "admit", "verifier", "implementation_unconfirmed")
	if err != nil || changed.WaitObservation.Code != "implementation_unconfirmed" {
		t.Fatalf("changed wait: %+v %v", changed, err)
	}
	read, err := h.s.ReadExternalRemovalStage(h.ctx(), id, "admit")
	if err != nil || read.WaitObservation == nil || read.WaitObservation.Code != "implementation_unconfirmed" || read.Status != "queued" {
		t.Fatalf("read wait: %+v %v", read, err)
	}
	waitKey := h.s.externalRemovalStageWaitKey(id, "admit")
	stored, err := h.s.kv.Get(h.ctx(), waitKey)
	if err != nil || len(stored.Kvs) != 1 {
		t.Fatalf("wait proof: %v", err)
	}
	var waitProof externalRemovalStageWaitProof
	if err = json.Unmarshal(stored.Kvs[0].Value, &waitProof); err != nil {
		t.Fatal(err)
	}
	waitProof.Material.Code = "implementation_unavailable"
	tampered, _ := json.Marshal(waitProof)
	if _, err = h.s.kv.Put(h.ctx(), waitKey, string(tampered)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalStage(h.ctx(), id, "admit"); err == nil {
		t.Fatal("tampered wait was accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), waitKey, string(stored.Kvs[0].Value)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.kv.Put(h.ctx(), h.s.externalRemovalStageClaimKey(id, "admit"), "claim exists"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordExternalRemovalStageWait(h.ctx(), id, "admit", "verifier", "implementation_unavailable"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("wait after claim: %v", err)
	}
}

func TestExternalRemovalRefreshInputsRemainDurableAndNonAuthorizing(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:refresh-inputs"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "refresh-inputs", Action: operator.ReconcileExternal, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	queued, replay, err := h.s.RequestExternalRemovalStage(h.ctx(), op.ID, "refresh-inputs", "operator")
	if err != nil || replay || queued.Status != "queued" || queued.AuthorizesApply {
		t.Fatalf("request: %+v %v", queued, err)
	}
	wait, err := h.s.RecordExternalRemovalStageWait(h.ctx(), op.ID, "refresh-inputs", "verifier", "implementation_unavailable")
	if err != nil || wait.Claim != nil || wait.WaitObservation == nil {
		t.Fatalf("wait: %+v %v", wait, err)
	}
	claim, err := h.s.ClaimExternalRemovalStage(h.ctx(), op.ID, "refresh-inputs", "verifier")
	if err != nil || claim.Status != "dispatch_unconfirmed" {
		t.Fatalf("claim: %+v %v", claim, err)
	}
	if _, err = h.s.ClaimExternalRemovalStage(h.ctx(), op.ID, "refresh-inputs", "verifier"); err == nil {
		t.Fatal("claim replayed")
	}
	if _, err = h.s.RecordExternalRemovalStageObservation(h.ctx(), op.ID, "refresh-inputs", "other", "refresh_inputs_reported"); err == nil {
		t.Fatal("other verifier reported claim")
	}
	if _, err = h.s.RecordExternalRemovalStageObservation(h.ctx(), op.ID, "refresh-inputs", "verifier", "refresh_inputs_reported"); err != nil {
		t.Fatal(err)
	}
	read, err := h.s.ReadExternalRemovalStage(h.ctx(), op.ID, "refresh-inputs")
	if err != nil || read.Status != "evidence_recorded" || read.Observation == nil || read.Observation.Code != "refresh_inputs_reported" || read.AuthorizesApply {
		t.Fatalf("readback: %+v %v", read, err)
	}
	if _, err = h.s.RecordExternalRemovalStageObservation(h.ctx(), op.ID, "refresh-inputs", "verifier", "refresh_inputs_reported"); err == nil {
		t.Fatal("report replayed")
	}
}

func TestExternalRemovalPlanWaitIsSignedAndCannotClaim(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	id := uuid.NewString()
	request := ExternalRemovalStageRequest{SchemaVersion: "norn.external-removal-stage-request/v1", OperationID: id, TargetID: "target", Stage: "plan", RequestedBy: "operator", RequestedAt: time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)}
	raw, _ := json.Marshal(request)
	sig, err := h.s.signer.Sign(h.ctx(), raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(externalRemovalStageProof{Material: request, Signature: sig})
	if _, err = h.s.kv.Put(h.ctx(), h.s.externalRemovalStageKey(id, "plan"), string(encoded)); err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"implementation_unavailable", "broker_auth_rejected", "broker_credential_unavailable", "implementation_unconfirmed"} {
		view, err := h.s.RecordExternalRemovalStageWait(h.ctx(), id, "plan", "verifier", code)
		if err != nil || view.Status != "queued" || view.Claim != nil || view.WaitObservation == nil || view.WaitObservation.Code != code || view.WaitObservation.AuthorizesApply {
			t.Fatalf("plan wait %s: %+v %v", code, view, err)
		}
		read, err := h.s.ReadExternalRemovalStage(h.ctx(), id, "plan")
		if err != nil || read.WaitObservation == nil || read.WaitObservation.Code != code {
			t.Fatalf("plan wait read: %+v %v", read, err)
		}
	}
	if _, err = h.s.RecordExternalRemovalStageWait(h.ctx(), id, "plan", "verifier", "other"); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("invalid code: %v", err)
	}
	if validStageWaitCode("admit", "broker_auth_rejected") {
		t.Fatal("plan-only diagnostic accepted for admission")
	}
}

func TestExternalRemovalPlanProgressIsBoundAndNonAuthorizing(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	id := uuid.NewString()
	request := ExternalRemovalStageRequest{SchemaVersion: "norn.external-removal-stage-request/v1", OperationID: id, TargetID: "target", Stage: "plan", RequestedBy: "operator", RequestedAt: time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Microsecond)}
	raw, _ := json.Marshal(request)
	sig, err := h.s.signer.Sign(h.ctx(), raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(externalRemovalStageProof{Material: request, Signature: sig})
	if _, err = h.s.kv.Put(h.ctx(), h.s.externalRemovalStageKey(id, "plan"), string(encoded)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordExternalRemovalStageProgress(h.ctx(), id, "plan", "verifier"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("unclaimed progress: %v", err)
	}
	claim := ExternalRemovalStageClaim{SchemaVersion: "norn.external-removal-stage-claim/v1", OperationID: id, Stage: "plan", ClaimedBy: "verifier", ClaimedAt: time.Now().UTC().Add(-4 * time.Minute).Truncate(time.Microsecond)}
	raw, _ = json.Marshal(claim)
	sig, err = h.s.signer.Sign(h.ctx(), raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ = json.Marshal(externalRemovalStageClaimProof{Material: claim, Signature: sig})
	if _, err = h.s.kv.Put(h.ctx(), h.s.externalRemovalStageClaimKey(id, "plan"), string(encoded)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.RecordExternalRemovalStageProgress(h.ctx(), id, "plan", "other"); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("wrong claimant: %v", err)
	}
	view, err := h.s.RecordExternalRemovalStageProgress(h.ctx(), id, "plan", "verifier")
	if err != nil || view.Progress == nil || !view.ProgressRecent || view.Progress.AuthorizesApply || view.Status != "dispatch_unconfirmed" {
		t.Fatalf("progress: %+v %v", view, err)
	}
	read, err := h.s.ReadExternalRemovalStage(h.ctx(), id, "plan")
	if err != nil || read.Progress == nil || read.Progress.ReportedBy != "verifier" || read.Status != "dispatch_unconfirmed" {
		t.Fatalf("read: %+v %v", read, err)
	}
	rows, err := h.s.kv.Get(h.ctx(), h.s.externalRemovalStageProgressKey(id, "plan"))
	if err != nil || len(rows.Kvs) != 1 {
		t.Fatal(err)
	}
	var proof externalRemovalStageProgressProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.RecordedAt = proof.Material.RecordedAt.Add(time.Second)
	bad, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), h.s.externalRemovalStageProgressKey(id, "plan"), string(bad)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalStage(h.ctx(), id, "plan"); err == nil {
		t.Fatal("tampered heartbeat accepted")
	}
	proof.Material.RecordedAt = time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	raw, _ = json.Marshal(proof.Material)
	proof.Signature, err = h.s.signer.Sign(h.ctx(), raw)
	if err != nil {
		t.Fatal(err)
	}
	old, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), h.s.externalRemovalStageProgressKey(id, "plan"), string(old)); err != nil {
		t.Fatal(err)
	}
	stale, err := h.s.ReadExternalRemovalStage(h.ctx(), id, "plan")
	if err != nil || stale.Progress == nil || stale.ProgressRecent {
		t.Fatalf("stale heartbeat: %+v %v", stale, err)
	}
}
