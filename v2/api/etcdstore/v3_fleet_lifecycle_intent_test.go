package etcdstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/model"
	"norn/v2/api/store"
)

func TestLifecycleIntentIsDurableIdempotentAndTargetBound(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("lifecycle-intent")
	request := LifecycleIntentRequest{TargetID: target, Actor: "issuer:operator", IdempotencyKey: "request-1", Action: operator.ReconcileExternal, SourceCommit: strings.Repeat("a", 40)}
	var wg sync.WaitGroup
	ids := make([]string, 2)
	errs := make([]error, 2)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var op operator.Operation
			op, _, errs[i] = signedLifecycle(h, context.Background(), request)
			ids[i] = op.ID
		}(i)
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("concurrent results %v %v", ids, errs)
	}
	got, err := h.s.GetFleetLifecycleIntent(h.ctx(), ids[0])
	if err != nil || got.Phase != operator.Requested || got.Revision != 1 || got.CreatedAt.IsZero() {
		t.Fatalf("readback %+v %v", got, err)
	}
	changed := request
	changed.Action = operator.Teardown
	if _, _, err = signedLifecycle(h, h.ctx(), changed); err == nil {
		t.Fatalf("changed replay: %v", err)
	}
	unknown := request
	unknown.TargetID = "tgt_" + strings.Repeat("f", 64)
	unknown.IdempotencyKey = "new"
	if _, _, err = signedLifecycle(h, h.ctx(), unknown); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("unknown target: %v", err)
	}
}

func TestLifecyclePlanCASRejectsStaleOrCompetingWriters(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("lifecycle-plan")
	req := LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "plan", Action: operator.Refresh, SourceCommit: strings.Repeat("a", 40)}
	op, _, err := signedLifecycle(h, h.ctx(), req)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("b", 64)
	plan := operator.Plan{Digest: digest, Account: "exec-lifecycle-plan", SourceCommit: req.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 1, BackendVersion: "v1", SnapshotSHA256: digest}, ResourceReviewSHA256: digest, DatabaseScopeSHA256: digest}
	wrong := plan
	wrong.Account = "another-account"
	if _, err = h.s.RecordFleetLifecyclePlan(h.ctx(), op.ID, 1, wrong); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("wrong target account accepted: %v", err)
	}
	var wg sync.WaitGroup
	results := make([]error, 2)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, results[i] = h.s.RecordFleetLifecyclePlan(context.Background(), op.ID, 1, plan)
		}(i)
	}
	wg.Wait()
	successes := 0
	for _, e := range results {
		if e == nil {
			successes++
		} else if !errors.Is(e, ErrLifecycleIntentConflict) {
			t.Fatalf("unexpected error %v", e)
		}
	}
	if successes != 1 {
		t.Fatalf("expected one plan writer: %v", results)
	}
	got, err := h.s.GetFleetLifecycleIntent(h.ctx(), op.ID)
	if err != nil || got.Phase != operator.Planned || got.Revision != 2 || got.Plan == nil || *got.Plan != plan {
		t.Fatalf("readback %+v %v", got, err)
	}
}

func TestSignedLifecycleIntentPersistsAcceptanceAndReplays(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("signed-lifecycle")
	request := LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "signed-key", Action: operator.Refresh, SourceCommit: strings.Repeat("a", 40)}
	actor := store.OperationActor{Issuer: "norn://managed-token", Subject: "operator"}
	audit := store.AcceptanceAuditContext{Source: "test"}
	original, replayed, err := h.s.CreateSignedFleetLifecycleIntent(h.ctx(), request, actor, audit)
	if err != nil || replayed {
		t.Fatalf("create %+v %v %v", original, replayed, err)
	}
	replay, replayed, err := h.s.CreateSignedFleetLifecycleIntent(h.ctx(), request, actor, audit)
	if err != nil || !replayed || replay.ID != original.ID {
		t.Fatalf("replay %+v %v %v", replay, replayed, err)
	}
	ledger, err := h.s.GetOperation(h.ctx(), original.ID)
	if err != nil || ledger.Kind != "fleet.lifecycle.intent" || ledger.Status != model.OperationSucceeded {
		t.Fatalf("ledger %+v %v", ledger, err)
	}
	changed := request
	changed.Action = operator.Teardown
	if _, _, err = h.s.CreateSignedFleetLifecycleIntent(h.ctx(), changed, actor, audit); err == nil {
		t.Fatal("changed action replayed")
	}
}

func signedLifecycle(h *etcdExecutorHarness, ctx context.Context, request LifecycleIntentRequest) (operator.Operation, bool, error) {
	return h.s.CreateSignedFleetLifecycleIntent(ctx, request, store.OperationActor{Issuer: "norn://managed-token", Subject: request.Actor}, store.AcceptanceAuditContext{Source: "test"})
}

func TestLifecycleReadRejectsTamperedIntentAndPlan(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target := h.RegisterTarget("lifecycle-integrity")
	req := LifecycleIntentRequest{TargetID: target, Actor: "operator", IdempotencyKey: "one", Action: operator.Refresh, SourceCommit: strings.Repeat("a", 40)}
	op, _, err := signedLifecycle(h, h.ctx(), req)
	if err != nil {
		t.Fatal(err)
	}
	tampered := op
	tampered.Action = operator.Teardown
	raw, _ := json.Marshal(tampered)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleIntentKey(op.ID), string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.GetFleetLifecycleIntent(h.ctx(), op.ID); err == nil {
		t.Fatal("tampered signed action accepted")
	}
	req.IdempotencyKey = "two"
	op, _, err = signedLifecycle(h, h.ctx(), req)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("b", 64)
	plan := operator.Plan{Digest: digest, Account: "exec-lifecycle-integrity", SourceCommit: req.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 1, BackendVersion: "v1", SnapshotSHA256: digest}, ResourceReviewSHA256: digest, DatabaseScopeSHA256: digest}
	planned, err := h.s.RecordFleetLifecyclePlan(h.ctx(), op.ID, 1, plan)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(op)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleIntentKey(op.ID), string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.GetFleetLifecycleIntent(h.ctx(), op.ID); err == nil {
		t.Fatal("rolled-back lifecycle record accepted")
	}
	planned.Plan.Account = "other-account"
	raw, _ = json.Marshal(planned)
	if _, err = h.s.kv.Put(h.ctx(), h.s.lifecycleIntentKey(op.ID), string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.GetFleetLifecycleIntent(h.ctx(), op.ID); err == nil {
		t.Fatal("tampered plan accepted")
	}
}

func TestLifecyclePlanReviewIsSignedAndCannotBeChanged(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:review"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	req := LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "review", Action: operator.ReconcileExternal, SourceCommit: strings.Repeat("a", 40)}
	op, _, err := signedLifecycle(h, h.ctx(), req)
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("b", 64)
	plan := operator.Plan{Digest: hash, Account: "account", SourceCommit: req.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 1, BackendVersion: "v1", SnapshotSHA256: hash}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash}
	review := operator.PlanReview{SchemaVersion: "norn.external-removal-plan-review/v1", ReviewSHA256: hash,
		Resources: []operator.ReviewResource{{Address: "digitalocean_droplet.example", Type: "digitalocean_droplet", ID: "123", Change: "state_forget_external_absence"}},
		Outputs:   []operator.ReviewOutput{{Name: "secret", Sensitive: true}}, DatabaseAddresses: []string{}}
	if _, err = h.s.RecordVerifiedExternalRemovalPlan(h.ctx(), op.ID, 1, plan, review); err != nil {
		t.Fatal(err)
	}
	got, err := h.s.ReadFleetLifecyclePlanReview(h.ctx(), op.ID)
	if err != nil || got.Resources[0].ID != "123" {
		t.Fatalf("review: %+v %v", got, err)
	}
	key := h.s.lifecyclePlanProofKey(op.ID)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil || len(rows.Kvs) != 1 {
		t.Fatalf("proof: %v", err)
	}
	var proof lifecyclePlanProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.Review.Resources[0].ID = "456"
	raw, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), key, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadFleetLifecyclePlanReview(h.ctx(), op.ID); err == nil {
		t.Fatal("tampered review accepted")
	}
	if _, err = h.s.GetFleetLifecycleIntent(h.ctx(), op.ID); err == nil {
		t.Fatal("tampered plan proof accepted")
	}
}
