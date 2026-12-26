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
)

func newLifecycleApprovalDenialFixture(t *testing.T, key string) (*etcdExecutorHarness, operator.Operation, LifecycleApprovalChallenge) {
	t.Helper()
	h := newEtcdExecutorHarness(t)
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://fixture/state"}, []string{"cluster:" + key}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	op, _, err := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: key, Action: operator.Change, SourceCommit: strings.Repeat("a", 40)})
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("b", 64)
	plan := operator.Plan{Digest: hash, Account: "account", SourceCommit: op.SourceCommit, State: operator.StateVersion{Lineage: uuid.NewString(), Serial: 3, BackendVersion: "v1", SnapshotSHA256: hash}, ResourceReviewSHA256: hash, DatabaseScopeSHA256: hash, SourceManifestSHA256: hash}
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
	review := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: hash, Action: operator.Change, PlanRunID: 123, VerificationAttemptID: claim.Claim.AttemptID, Outcome: "no_changes", Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
	if _, err = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); err != nil {
		t.Fatal(err)
	}
	challenge, _, err := h.s.RequestLifecycleApprovalChallenge(h.ctx(), op.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 456, 0, "operator"); err != nil {
		t.Fatal(err)
	}
	return h, op, challenge
}

func lifecycleApprovalDenialFixtureEvidence(op operator.Operation, challenge LifecycleApprovalChallenge) LifecycleApprovalDenialEvidence {
	return LifecycleApprovalDenialEvidence{Decision: "deny", ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 456, RequestRunID: 455,
		RepositoryID: lifecycleApprovalDenialRepositoryID, EnvironmentID: lifecycleApprovalDenialEnvironmentID, ReviewerID: lifecycleApprovalDenialReviewerID,
		WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("d", 64), SourceCommit: op.SourceCommit,
		ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
}

func TestLifecycleApprovalDenialIsSeparateTerminalAndNonAuthorizing(t *testing.T) {
	h, op, challenge := newLifecycleApprovalDenialFixture(t, "denial-terminal")
	evidence := lifecycleApprovalDenialFixtureEvidence(op, challenge)
	denial, err := h.s.RecordLifecycleApprovalDenial(h.ctx(), op.ID, evidence)
	if err != nil || denial.SchemaVersion != "norn.fleet-lifecycle-approval-denial/v1" || denial.Evidence.Decision != "deny" || denial.AuthorizesApply || denial.ReleasesFence {
		t.Fatalf("denial: %+v %v", denial, err)
	}
	if read, readErr := h.s.ReadLifecycleApprovalDenial(h.ctx(), op.ID); readErr != nil || read != denial {
		t.Fatalf("read denial: %+v %v", read, readErr)
	}
	if _, err = h.s.RecordLifecycleApprovalDenial(h.ctx(), op.ID, evidence); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("duplicate denial accepted: %v", err)
	}
	if _, err = h.s.RecordLifecycleApprovalReview(h.ctx(), op.ID, LifecycleApprovalReviewEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 456, RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9, WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("e", 64), SourceCommit: op.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("denial decoded as approval: %v", err)
	}
	if _, _, err = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, 457, 456, "operator"); !errors.Is(err, ErrLifecycleIntentConflict) {
		t.Fatalf("denied review replaced: %v", err)
	}
	if _, _, err = h.s.RequestLifecycleExecution(h.ctx(), op.ID, "operator"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("denial enabled execution: %v", err)
	}
	if _, err = h.s.ReserveReviewedLifecycleFence(h.ctx(), op.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("denial enabled reservation: %v", err)
	}
	queued, _, err := h.s.ListLifecycleApprovalReviewSelections(h.ctx(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range queued {
		if item.OperationID == op.ID {
			t.Fatal("denied selection remained queued")
		}
	}

	raw, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil || len(fields) != 11 {
		t.Fatalf("denial evidence schema: %s %v", raw, err)
	}
	for _, name := range []string{"decision", "challengeSha256", "reviewRunId", "requestRunId", "repositoryId", "environmentId", "reviewerId", "workflowSha256", "transcriptSha256", "sourceCommit", "observedAt"} {
		if _, ok := fields[name]; !ok {
			t.Fatalf("missing denial evidence field %q in %s", name, raw)
		}
	}
	observationRaw, err := json.Marshal(denial)
	if err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err = json.Unmarshal(observationRaw, &fields); err != nil || len(fields) != 7 {
		t.Fatalf("denial observation schema: %s %v", observationRaw, err)
	}
	for _, name := range []string{"schemaVersion", "operationId", "targetId", "evidence", "recordedAt", "authorizesApply", "releasesFence"} {
		if _, ok := fields[name]; !ok {
			t.Fatalf("missing denial observation field %q in %s", name, observationRaw)
		}
	}
}

func TestLifecycleApprovalDenialPinsIdentityAndLosesNoRace(t *testing.T) {
	t.Run("identity", func(t *testing.T) {
		h, op, challenge := newLifecycleApprovalDenialFixture(t, "denial-identity")
		valid := lifecycleApprovalDenialFixtureEvidence(op, challenge)
		cases := []LifecycleApprovalDenialEvidence{valid, valid, valid, valid, valid, valid}
		cases[0].Decision = "approve"
		cases[1].RepositoryID++
		cases[2].EnvironmentID++
		cases[3].ReviewerID++
		cases[4].WorkflowSHA256 = strings.Repeat("f", 64)
		cases[5].RequestRunID = 0
		cases = append(cases, valid)
		cases[6].RequestRunID = valid.ReviewRunID
		for i, invalid := range cases {
			if _, err := h.s.RecordLifecycleApprovalDenial(h.ctx(), op.ID, invalid); !errors.Is(err, operator.ErrInvalid) {
				t.Fatalf("invalid identity case %d accepted: %v", i, err)
			}
		}
	})

	t.Run("approval", func(t *testing.T) {
		h, op, challenge := newLifecycleApprovalDenialFixture(t, "denial-approval-race")
		approval := LifecycleApprovalReviewEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 456, RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9, WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("e", 64), SourceCommit: op.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
		denial := lifecycleApprovalDenialFixtureEvidence(op, challenge)
		var approvalErr, denialErr error
		var writers sync.WaitGroup
		writers.Add(2)
		go func() {
			defer writers.Done()
			_, approvalErr = h.s.RecordLifecycleApprovalReview(context.Background(), op.ID, approval)
		}()
		go func() {
			defer writers.Done()
			_, denialErr = h.s.RecordLifecycleApprovalDenial(context.Background(), op.ID, denial)
		}()
		writers.Wait()
		if (approvalErr == nil) == (denialErr == nil) || (approvalErr != nil && !errors.Is(approvalErr, ErrLifecycleIntentConflict)) || (denialErr != nil && !errors.Is(denialErr, ErrLifecycleIntentConflict)) {
			t.Fatalf("approval/denial race: approval=%v denial=%v", approvalErr, denialErr)
		}
	})

	t.Run("prior-approval", func(t *testing.T) {
		h, op, challenge := newLifecycleApprovalDenialFixture(t, "denial-prior-approval")
		approval := LifecycleApprovalReviewEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: 456, RepositoryID: 7, EnvironmentID: 10, ReviewerID: 9, WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256, TranscriptSHA256: strings.Repeat("e", 64), SourceCommit: op.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
		if _, err := h.s.RecordLifecycleApprovalReview(h.ctx(), op.ID, approval); err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.RecordLifecycleApprovalDenial(h.ctx(), op.ID, lifecycleApprovalDenialFixtureEvidence(op, challenge)); !errors.Is(err, ErrLifecycleIntentConflict) {
			t.Fatalf("denial accepted after approval: %v", err)
		}
	})

	t.Run("replacement", func(t *testing.T) {
		h, op, challenge := newLifecycleApprovalDenialFixture(t, "denial-replacement-race")
		denial := lifecycleApprovalDenialFixtureEvidence(op, challenge)
		var replacementErr, denialErr error
		var writers sync.WaitGroup
		writers.Add(2)
		go func() {
			defer writers.Done()
			_, _, replacementErr = h.s.SelectLifecycleApprovalReview(context.Background(), op.ID, 457, 456, "operator")
		}()
		go func() {
			defer writers.Done()
			_, denialErr = h.s.RecordLifecycleApprovalDenial(context.Background(), op.ID, denial)
		}()
		writers.Wait()
		if (replacementErr == nil) == (denialErr == nil) || (replacementErr != nil && !errors.Is(replacementErr, ErrLifecycleIntentConflict)) || (denialErr != nil && !errors.Is(denialErr, ErrLifecycleIntentConflict)) {
			t.Fatalf("replacement/denial race: replacement=%v denial=%v", replacementErr, denialErr)
		}
	})

	t.Run("reservation-or-authorization", func(t *testing.T) {
		for _, keyName := range []string{"reservation", "authorization"} {
			t.Run(keyName, func(t *testing.T) {
				h, op, challenge := newLifecycleApprovalDenialFixture(t, "denial-"+keyName)
				key := h.s.reviewedLifecycleReservationKey(op.ID)
				if keyName == "authorization" {
					key = h.s.reviewedLifecycleAdmissionKey(op.ID)
				}
				if _, err := h.s.kv.Txn(h.ctx()).If(clientv3.Compare(clientv3.CreateRevision(key), "=", 0)).Then(clientv3.OpPut(key, "fixture")).Commit(); err != nil {
					t.Fatal(err)
				}
				if _, err := h.s.RecordLifecycleApprovalDenial(h.ctx(), op.ID, lifecycleApprovalDenialFixtureEvidence(op, challenge)); !errors.Is(err, ErrLifecycleIntentConflict) {
					t.Fatalf("denial accepted after %s: %v", keyName, err)
				}
			})
		}
	})
}
