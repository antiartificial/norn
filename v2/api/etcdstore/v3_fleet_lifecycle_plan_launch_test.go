package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"norn/v2/api/fleet/operator"
)

func TestLifecyclePlanLaunchIsDurableAndClaimedAtMostOnce(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("plan-launch")
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "launch", Action: operator.Teardown, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	view, replay, err := h.s.RequestLifecyclePlanLaunch(h.ctx(), op.ID, "operator")
	if err != nil || replay || view.Status != "queued" || view.Request.Action != operator.Teardown || view.AuthorizesApply {
		t.Fatalf("request: %+v %v %v", view, replay, err)
	}
	_, replay, err = h.s.RequestLifecyclePlanLaunch(h.ctx(), op.ID, "operator")
	if err != nil || !replay {
		t.Fatalf("replay: %v %v", replay, err)
	}
	page, next, err := h.s.ListLifecyclePlanLaunches(h.ctx(), "")
	if err != nil || len(page) != 1 || next != "" {
		t.Fatalf("queue: %+v %q %v", page, next, err)
	}
	results := make([]error, 2)
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = h.s.ClaimLifecyclePlanLaunch(context.Background(), op.ID, "controller")
		}(i)
	}
	wg.Wait()
	winners := 0
	for _, e := range results {
		if e == nil {
			winners++
		} else if !errors.Is(e, ErrLifecycleIntentConflict) {
			t.Fatal(e)
		}
	}
	if winners != 1 {
		t.Fatalf("claims: %v", results)
	}
	view, err = h.s.ReadLifecyclePlanLaunch(h.ctx(), op.ID)
	if err != nil || view.Status != "dispatch_unconfirmed" || view.Claim == nil || view.Claim.AttemptID == "" {
		t.Fatalf("readback: %+v %v", view, err)
	}
	page, _, err = h.s.ListLifecyclePlanLaunches(h.ctx(), "")
	if err != nil || len(page) != 0 {
		t.Fatalf("claimed item remained queued: %+v %v", page, err)
	}
	if _, err = h.s.ClaimLifecyclePlanLaunch(h.ctx(), op.ID, "replacement"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("claim replay: %v", err)
	}
	attempt := view.Claim.AttemptID
	if _, _, err = h.s.RecordLifecyclePlanLaunchReport(h.ctx(), op.ID, attempt, 123, "other"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("other launcher reported: %v", err)
	}
	reported, replay, err := h.s.RecordLifecyclePlanLaunchReport(h.ctx(), op.ID, attempt, 123, "controller")
	if err != nil || replay || reported.Status != "dispatch_reported" || reported.Report == nil || reported.Report.RunID != 123 || reported.Report.IndependentlyVerified || reported.Report.AuthorizesApply {
		t.Fatalf("report: %+v %v %v", reported, replay, err)
	}
	if _, replay, err = h.s.RecordLifecyclePlanLaunchReport(h.ctx(), op.ID, attempt, 123, "controller"); err != nil || !replay {
		t.Fatalf("report replay: %v %v", replay, err)
	}
	if _, _, err = h.s.RecordLifecyclePlanLaunchReport(h.ctx(), op.ID, attempt, 124, "controller"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("changed report: %v", err)
	}
	reports, _, err := h.s.ListLifecycleReportedPlanLaunches(h.ctx(), "")
	if err != nil || len(reports) != 1 {
		t.Fatalf("reported queue: %+v %v", reports, err)
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 123, "operator"); err != nil {
		t.Fatal(err)
	}
	reports, _, err = h.s.ListLifecycleReportedPlanLaunches(h.ctx(), "")
	if err != nil || len(reports) != 1 {
		t.Fatalf("partial handoff queue: %+v %v", reports, err)
	}
	if _, _, err = h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "verifier"); err != nil {
		t.Fatal(err)
	}
	reports, _, err = h.s.ListLifecycleReportedPlanLaunches(h.ctx(), "")
	if err != nil || len(reports) != 0 {
		t.Fatalf("completed handoff queue: %+v %v", reports, err)
	}
	view, err = h.s.ReadLifecyclePlanLaunch(h.ctx(), op.ID)
	if err != nil || view.Status != "run_selected" {
		t.Fatalf("selection: %+v %v", view, err)
	}
	reportKey := h.s.lifecyclePlanLaunchReportKey(op.ID)
	reportRows, err := h.s.kv.Get(h.ctx(), reportKey)
	if err != nil {
		t.Fatal(err)
	}
	original := append([]byte(nil), reportRows.Kvs[0].Value...)
	var forgedReport lifecyclePlanLaunchReportProof
	if err = json.Unmarshal(original, &forgedReport); err != nil {
		t.Fatal(err)
	}
	forgedReport.Material.RunID++
	badReport, _ := json.Marshal(forgedReport)
	if _, err = h.s.kv.Put(h.ctx(), reportKey, string(badReport)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecyclePlanLaunch(h.ctx(), op.ID); err == nil {
		t.Fatal("forged report accepted")
	}
	if _, err = h.s.kv.Put(h.ctx(), reportKey, string(original)); err != nil {
		t.Fatal(err)
	}
	key := h.s.lifecyclePlanLaunchClaimKey(op.ID)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil {
		t.Fatal(err)
	}
	var forged lifecyclePlanLaunchClaimProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &forged); err != nil {
		t.Fatal(err)
	}
	forged.Material.ClaimedBy = "other"
	raw, _ := json.Marshal(forged)
	if _, err = h.s.kv.Put(h.ctx(), key, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadLifecyclePlanLaunch(h.ctx(), op.ID); err == nil {
		t.Fatal("forged claim accepted")
	}
}

func TestLifecyclePlanLaunchStopsWhenManualSelectionWins(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("plan-launch-manual")
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "launch-manual", Action: operator.Refresh, SourceCommit: strings.Repeat("b", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestLifecyclePlanLaunch(h.ctx(), op.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 123, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ClaimLifecyclePlanLaunch(h.ctx(), op.ID, "controller"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("claimed after selection: %v", err)
	}
	view, err := h.s.ReadLifecyclePlanLaunch(h.ctx(), op.ID)
	if err != nil || view.Status != "run_selected" || view.Claim != nil {
		t.Fatalf("view: %+v %v", view, err)
	}
}

func TestLifecyclePlanLaunchConcurrentDeliveriesShareOneRequest(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("plan-launch-concurrent")
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "launch-concurrent", Action: operator.Refresh, SourceCommit: strings.Repeat("c", 40)})
	if err != nil {
		t.Fatal(err)
	}
	type result struct {
		view   LifecyclePlanLaunchView
		replay bool
		err    error
	}
	results := make([]result, 8)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i].view, results[i].replay, results[i].err = h.s.RequestLifecyclePlanLaunch(context.Background(), op.ID, "operator")
		}(i)
	}
	close(start)
	wg.Wait()
	created := 0
	for _, result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if !result.replay {
			created++
		}
		if result.view.Status != "queued" || result.view.Request != results[0].view.Request || result.view.Claim != nil || result.view.AuthorizesApply {
			t.Fatalf("delivery returned a different request: %+v", result.view)
		}
	}
	if created != 1 {
		t.Fatalf("created %d requests, want one", created)
	}
	page, _, err := h.s.ListLifecyclePlanLaunches(h.ctx(), "")
	if err != nil || len(page) != 1 || page[0].Request != results[0].view.Request {
		t.Fatalf("unexpected queued requests: %+v %v", page, err)
	}
}
