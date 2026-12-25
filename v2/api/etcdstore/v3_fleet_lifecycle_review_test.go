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

func TestSignedLifecycleReviewsRemainBoundToActionAndPlan(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:shared-review"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []operator.Action{operator.Install, operator.Change, operator.Refresh, operator.Teardown} {
		t.Run(string(action), func(t *testing.T) {
			op, _, createErr := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: string(action), Action: action, SourceCommit: strings.Repeat("a", 40)})
			if createErr != nil {
				t.Fatal(createErr)
			}
			hash := strings.Repeat("b", 64)
			plan := operator.Plan{Digest: hash, Account: "account", SourceCommit: op.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 3, BackendVersion: "v1", SnapshotSHA256: hash}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash}
			if action == operator.Refresh {
				plan.SourceManifestSHA256 = strings.Repeat("c", 64)
			}
			if action == operator.Install {
				plan.State = operator.StateVersion{Absent: true}
			}
			review := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: hash, Action: action, PlanRunID: 123, VerificationAttemptID: uuid.NewString(), Outcome: "no_changes", Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
			if action == operator.Install {
				review.Outcome = "unknown"
				review.Outputs = []operator.LifecycleReviewOutput{{Name: "endpoint", BeforeJSON: "null", AfterUnknown: true}}
			}
			if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("unselected plan accepted: %v", err)
			}
			selection, replay, err := h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 123, "operator")
			if err != nil || replay || selection.PlanRunID != 123 {
				t.Fatalf("selection: %+v %v", selection, err)
			}
			if _, replay, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 123, "operator"); err != nil || !replay {
				t.Fatalf("replay: %v %v", replay, err)
			}
			if _, _, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 124, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("different selection: %v", err)
			}
			if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("unclaimed plan accepted: %v", err)
			}
			if _, _, err = h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "operator"); err != nil {
				t.Fatal(err)
			}
			claimed, claimErr := h.s.ClaimLifecyclePlanVerification(h.ctx(), op.ID, "verifier")
			if claimErr != nil {
				t.Fatal(claimErr)
			}
			review.VerificationAttemptID = claimed.Claim.AttemptID
			if _, _, err = h.s.RetryLifecyclePlanVerification(h.ctx(), op.ID, review.VerificationAttemptID, "operator"); err != nil {
				t.Fatal(err)
			}
			if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("fenced review accepted while retry queued: %v", err)
			}
			replacement, claimErr := h.s.ClaimLifecyclePlanVerification(h.ctx(), op.ID, "verifier")
			if claimErr != nil {
				t.Fatal(claimErr)
			}
			if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("stale review accepted after replacement: %v", err)
			}
			review.VerificationAttemptID = replacement.Claim.AttemptID
			wrongRun := review
			wrongRun.PlanRunID = 124
			if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, wrongRun); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("wrong run accepted: %v", err)
			}
			wrong := review
			wrong.ReviewSHA256 = strings.Repeat("c", 64)
			if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, wrong); !errors.Is(err, operator.ErrInvalid) {
				t.Fatalf("wrong review accepted: %v", err)
			}
			published, publishErr := h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review)
			if publishErr != nil || published.Phase != operator.Planned {
				t.Fatalf("plan: %+v %v", published, publishErr)
			}
			read, readErr := h.s.ReadLifecyclePlanReview(h.ctx(), op.ID)
			if readErr != nil || read.Outcome != review.Outcome || read.Action != action {
				t.Fatalf("review: %+v %v", read, readErr)
			}
			if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("plan replay accepted: %v", err)
			}
			var challenges [2]LifecycleApprovalChallenge
			var replays [2]bool
			var challengeErrors [2]error
			var writers sync.WaitGroup
			for i := range challenges {
				writers.Add(1)
				go func(i int) {
					defer writers.Done()
					challenges[i], replays[i], challengeErrors[i] = h.s.RequestLifecycleApprovalChallenge(context.Background(), op.ID, "operator")
				}(i)
			}
			writers.Wait()
			if challengeErrors[0] != nil || challengeErrors[1] != nil || replays[0] == replays[1] || challenges[0] != challenges[1] {
				t.Fatalf("concurrent approval challenge: %+v %+v %v", challenges, replays, challengeErrors)
			}
			challenge := challenges[0]
			if challenge.Approved || challenge.AuthorizesApply || !challenge.RequiresFreshStateVerification || challenge.Binding.Action != action || challenge.Binding.Plan != plan || challenge.Binding.Target.StateBackend != "s3://fixture/state" {
				t.Fatalf("approval challenge: %+v", challenge)
			}
			if reopened, replay, e := h.s.RequestLifecycleApprovalChallenge(h.ctx(), op.ID, "operator"); e != nil || !replay || reopened != challenge {
				t.Fatalf("challenge replay: %+v %v", reopened, e)
			}
			selected, replay, err := h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 456, 0, "operator")
			if err != nil || replay || selected.ChallengeSHA256 != challenge.BindingSHA256 {
				t.Fatalf("select approval review: %+v %v", selected, err)
			}
			if _, replay, err = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 456, 0, "operator"); err != nil || !replay {
				t.Fatalf("review selection replay: %v", err)
			}
			if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 456, 0, "other-operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("different actor replayed selection: %v", err)
			}
			historyKey := h.s.lifecycleApprovalReviewHistoryKey(op.ID, 456)
			historyRows, e := h.s.kv.Get(h.ctx(), historyKey)
			if e != nil || len(historyRows.Kvs) != 1 {
				t.Fatalf("history read: %v", e)
			}
			if _, e = h.s.kv.Delete(h.ctx(), historyKey); e != nil {
				t.Fatal(e)
			}
			if _, e = h.s.ReadLifecycleApprovalReviewSelection(h.ctx(), op.ID); !errors.Is(e, ErrLifecycleIntentConflict) {
				t.Fatalf("missing history treated as absent: %v", e)
			}
			if _, _, e = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 457, 0, "operator"); !errors.Is(e, ErrLifecycleIntentConflict) {
				t.Fatalf("missing history bypassed: %v", e)
			}
			if _, e = h.s.kv.Put(h.ctx(), historyKey, string(historyRows.Kvs[0].Value)); e != nil {
				t.Fatal(e)
			}
			pointerKey := h.s.lifecycleApprovalReviewSelectionKey(op.ID)
			pointerRows, e := h.s.kv.Get(h.ctx(), pointerKey)
			if e != nil || len(pointerRows.Kvs) != 1 {
				t.Fatalf("pointer read: %v", e)
			}
			if _, e = h.s.kv.Delete(h.ctx(), pointerKey); e != nil {
				t.Fatal(e)
			}
			if _, e = h.s.ReadLifecycleApprovalReviewSelection(h.ctx(), op.ID); !errors.Is(e, ErrLifecycleIntentConflict) {
				t.Fatalf("orphaned history treated as absent: %v", e)
			}
			if _, _, e = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 457, 0, "operator"); !errors.Is(e, ErrLifecycleIntentConflict) {
				t.Fatalf("orphaned history bypassed: %v", e)
			}
			if _, e = h.s.kv.Put(h.ctx(), pointerKey, string(pointerRows.Kvs[0].Value)); e != nil {
				t.Fatal(e)
			}
			if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 457, 0, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("unbound replacement: %v", err)
			}
			if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 457, 456, "operator"); err != nil {
				t.Fatal(err)
			}
			if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 458, 456, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("stale replacement: %v", err)
			}
			evidence := LifecycleApprovalReviewEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 456, RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9, WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("d", 64), SourceCommit: op.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
			if _, err = h.s.RecordLifecycleApprovalReview(h.ctx(), op.ID, evidence); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("superseded review accepted: %v", err)
			}
			evidence.ReviewRunID = 457
			invalid := evidence
			invalid.WorkflowSHA256 = strings.Repeat("f", 64)
			if _, err = h.s.RecordLifecycleApprovalReview(h.ctx(), op.ID, invalid); !errors.Is(err, operator.ErrInvalid) {
				t.Fatalf("wrong workflow accepted: %v", err)
			}
			observed, err := h.s.RecordLifecycleApprovalReview(h.ctx(), op.ID, evidence)
			if err != nil || observed.AuthorizesApply || !observed.RequiresFreshStateVerification {
				t.Fatalf("review observation: %+v %v", observed, err)
			}
			if read, err := h.s.ReadLifecycleApprovalReview(h.ctx(), op.ID); err != nil || read != observed {
				t.Fatalf("review readback: %+v %v", read, err)
			}
			if _, err = h.s.RecordLifecycleApprovalReview(h.ctx(), op.ID, evidence); !errors.Is(err, ErrLifecycleIntentConflict) {
				t.Fatalf("duplicate review accepted: %v", err)
			}
			reviewKey := h.s.lifecycleApprovalReviewObservationKey(op.ID, 457)
			reviewRows, err := h.s.kv.Get(h.ctx(), reviewKey)
			if err != nil {
				t.Fatal(err)
			}
			var reviewProof lifecycleApprovalReviewObservationProof
			if err = json.Unmarshal(reviewRows.Kvs[0].Value, &reviewProof); err != nil {
				t.Fatal(err)
			}
			reviewProof.Material.Evidence.ReviewerID++
			forgedReview, _ := json.Marshal(reviewProof)
			if _, err = h.s.kv.Put(h.ctx(), reviewKey, string(forgedReview)); err != nil {
				t.Fatal(err)
			}
			if _, err = h.s.ReadLifecycleApprovalReview(h.ctx(), op.ID); err == nil {
				t.Fatal("forged approval review accepted")
			}
			if _, err = h.s.kv.Put(h.ctx(), reviewKey, string(reviewRows.Kvs[0].Value)); err != nil {
				t.Fatal(err)
			}
			if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 458, 457, "operator"); err != nil {
				t.Fatal(err)
			}
			if _, err = h.s.ReadLifecycleApprovalReview(h.ctx(), op.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("old observation shown for replacement: %v", err)
			}
			if historical, err := h.s.ReadLifecycleApprovalReviewRun(h.ctx(), op.ID, 457); err != nil || historical != observed {
				t.Fatalf("historical review readback: %+v %v", historical, err)
			}
			challengeKey := h.s.lifecycleApprovalChallengeKey(op.ID)
			challengeRows, e := h.s.kv.Get(h.ctx(), challengeKey)
			if e != nil || len(challengeRows.Kvs) != 1 {
				t.Fatal(e)
			}
			var challengeProof lifecycleApprovalChallengeProof
			if e = json.Unmarshal(challengeRows.Kvs[0].Value, &challengeProof); e != nil {
				t.Fatal(e)
			}
			challengeProof.Material.Binding.Plan.State.Serial++
			forgedChallenge, _ := json.Marshal(challengeProof)
			if _, e = h.s.kv.Put(h.ctx(), challengeKey, string(forgedChallenge)); e != nil {
				t.Fatal(e)
			}
			if _, e = h.s.ReadLifecycleApprovalChallenge(h.ctx(), op.ID); e == nil {
				t.Fatal("forged approval challenge accepted")
			}
			if _, e = h.s.kv.Put(h.ctx(), challengeKey, string(challengeRows.Kvs[0].Value)); e != nil {
				t.Fatal(e)
			}
			selectionKey := h.s.lifecyclePlanSelectionKey(op.ID)
			selectionRows, selectionErr := h.s.kv.Get(h.ctx(), selectionKey)
			if selectionErr != nil || len(selectionRows.Kvs) != 1 {
				t.Fatalf("selection read: %v", selectionErr)
			}
			var selectionProof lifecyclePlanSelectionProof
			if err = json.Unmarshal(selectionRows.Kvs[0].Value, &selectionProof); err != nil {
				t.Fatal(err)
			}
			selectionProof.Material.PlanRunID++
			forged, _ := json.Marshal(selectionProof)
			if _, err = h.s.kv.Put(h.ctx(), selectionKey, string(forged)); err != nil {
				t.Fatal(err)
			}
			if _, err = h.s.GetFleetLifecycleIntent(h.ctx(), op.ID); err == nil {
				t.Fatal("plan accepted after selection tampering")
			}
			if _, err = h.s.kv.Put(h.ctx(), selectionKey, string(selectionRows.Kvs[0].Value)); err != nil {
				t.Fatal(err)
			}
			key := h.s.lifecyclePlanProofKey(op.ID)
			rows, getErr := h.s.kv.Get(h.ctx(), key)
			if getErr != nil {
				t.Fatal(getErr)
			}
			var proof lifecyclePlanProof
			if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
				t.Fatal(err)
			}
			proof.Material.LifecycleReview.Outcome = "changes"
			bad, _ := json.Marshal(proof)
			if _, err = h.s.kv.Put(h.ctx(), key, string(bad)); err != nil {
				t.Fatal(err)
			}
			if _, err = h.s.ReadLifecyclePlanReview(h.ctx(), op.ID); err == nil {
				t.Fatal("forged review accepted")
			}
		})
	}
}

func TestLifecycleApprovalChallengeRejectsUnknownResourceActions(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:unknown-review"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "unknown", Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, 123, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	claim, err := h.s.ClaimLifecyclePlanVerification(h.ctx(), op.ID, "verifier")
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("b", 64)
	plan := operator.Plan{Digest: hash, Account: "account", SourceCommit: op.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 1, BackendVersion: "v1", SnapshotSHA256: hash}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash}
	review := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: hash, Action: operator.Change, PlanRunID: 123, VerificationAttemptID: claim.Claim.AttemptID, Outcome: "unknown", Resources: []operator.LifecycleResourceChange{{Address: "example.item", Type: "example", Change: "unknown"}}, Outputs: []operator.LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
	if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestLifecycleApprovalChallenge(h.ctx(), op.ID, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("unknown resource action accepted: %v", err)
	}
}
