package etcdstore

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

type lifecycleQueueFixture struct {
	operation operator.Operation
	challenge LifecycleApprovalChallenge
}

func newLifecycleQueueFixture(t *testing.T, h *etcdExecutorHarness, key string, identity lifecycle.TargetIdentity, qualification bool) lifecycleQueueFixture {
	t.Helper()
	f := newLifecycleChallengeFixture(t, h, key, identity, qualification)
	ctx := h.ctx()
	if _, _, err := h.s.SelectLifecycleApprovalReview(ctx, f.operation.ID, 456, 0, "operator"); err != nil {
		t.Fatal(err)
	}
	return f
}

func newLifecycleChallengeFixture(t *testing.T, h *etcdExecutorHarness, key string, identity lifecycle.TargetIdentity, qualification bool) lifecycleQueueFixture {
	t.Helper()
	ctx := h.ctx()
	target, err := h.s.RegisterFleetTarget(ctx, identity, []string{"cluster:queue-" + key}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	action := operator.Change
	sourceCommit := strings.Repeat("a", 40)
	if qualification {
		action = operator.Install
		sourceCommit = containedLifecycleSourceCommit
	}
	op, _, err := signedLifecycle(h, ctx, LifecycleIntentRequest{
		TargetID:       target.TargetID,
		Actor:          "operator",
		IdempotencyKey: "queue-" + key,
		Action:         action,
		SourceCommit:   sourceCommit,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.SelectLifecyclePlanRun(ctx, op.ID, 123, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, _, err = h.s.RequestLifecyclePlanVerification(ctx, op.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	claim, err := h.s.ClaimLifecyclePlanVerification(ctx, op.ID, "verifier")
	if err != nil {
		t.Fatal(err)
	}

	hash := strings.Repeat("b", 64)
	plan := operator.Plan{
		Digest:               hash,
		Account:              identity.ProviderAccount,
		SourceCommit:         sourceCommit,
		State:                operator.StateVersion{Lineage: uuid.NewString(), Serial: 3, BackendVersion: "v1", SnapshotSHA256: hash},
		ResourceReviewSHA256: hash,
		DatabaseScopeSHA256:  hash,
		SourceManifestSHA256: hash,
	}
	review := operator.LifecyclePlanReview{
		SchemaVersion:         "norn.fleet-lifecycle-plan-review/v1",
		ReviewSHA256:          hash,
		Action:                action,
		PlanRunID:             123,
		VerificationAttemptID: claim.Claim.AttemptID,
		Outcome:               "no_changes",
		Resources:             []operator.LifecycleResourceChange{},
		Outputs:               []operator.LifecycleReviewOutput{},
		DatabaseAddresses:     []string{},
	}
	if qualification {
		hash = containedReviewHash(123, claim.Claim.AttemptID)
		plan.Digest = strings.Repeat("c", 64)
		plan.State = operator.StateVersion{Absent: true}
		plan.ResourceReviewSHA256 = hash
		plan.DatabaseScopeSHA256 = containedEmptyDatabaseScope
		plan.SourceManifestSHA256 = containedSourceManifest
		review.ReviewSHA256 = hash
		review.Outcome = "changes"
		review.Outputs = []operator.LifecycleReviewOutput{{Name: "proof", BeforeJSON: "null", AfterJSON: `"isolated"`}}
	}
	if _, err = h.s.RecordVerifiedLifecyclePlan(ctx, op.ID, 1, plan, review); err != nil {
		t.Fatal(err)
	}
	challenge, _, err := h.s.RequestLifecycleApprovalChallenge(ctx, op.ID, "operator")
	if err != nil {
		t.Fatal(err)
	}
	return lifecycleQueueFixture{operation: op, challenge: challenge}
}

func collectLifecycleQueuePages(t *testing.T, h *etcdExecutorHarness, contained bool, cursor string) []LifecycleApprovalReviewSelection {
	t.Helper()
	var result []LifecycleApprovalReviewSelection
	for page := 0; page < 10; page++ {
		items, next, err := h.s.lifecycleReviewSelectionPage(h.ctx(), cursor, contained, 1)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, items...)
		if next == "" {
			return result
		}
		if next == cursor {
			t.Fatalf("queue cursor did not advance: %q", cursor)
		}
		cursor = next
	}
	t.Fatal("queue traversal exceeded bounded page count")
	return nil
}

func lifecycleQueueIDs(items []LifecycleApprovalReviewSelection) []string {
	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.OperationID)
	}
	sort.Strings(ids)
	return ids
}

func requireLifecycleQueueIDs(t *testing.T, items []LifecycleApprovalReviewSelection, want ...string) {
	t.Helper()
	got := lifecycleQueueIDs(items)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("queue operation IDs: got %v want %v", got, want)
	}
}

func TestLifecycleQueuePagesTraverseMixedLanes(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	providerIdentity := func(key string) lifecycle.TargetIdentity {
		return lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account-" + key, StateBackend: "s3://fixture/" + key + "/state"}
	}
	containedIdentity := func() lifecycle.TargetIdentity {
		return lifecycle.TargetIdentity{Provider: containedLifecycleProvider, ProviderAccount: containedLifecycleAccount, StateBackend: "contained://qualification/" + uuid.NewString()}
	}
	providerA := newLifecycleQueueFixture(t, h, "provider-a", providerIdentity("a"), false)
	containedA := newLifecycleQueueFixture(t, h, "contained-a", containedIdentity(), true)
	providerB := newLifecycleQueueFixture(t, h, "provider-b", providerIdentity("b"), false)
	containedB := newLifecycleQueueFixture(t, h, "contained-b", containedIdentity(), true)

	requireLifecycleQueueIDs(t, collectLifecycleQueuePages(t, h, false, ""), providerA.operation.ID, providerB.operation.ID)
	requireLifecycleQueueIDs(t, collectLifecycleQueuePages(t, h, true, ""), containedA.operation.ID, containedB.operation.ID)

	all := []lifecycleQueueFixture{providerA, containedA, providerB, containedB}
	sort.Slice(all, func(i, j int) bool { return all[i].operation.ID < all[j].operation.ID })
	// Whichever lane sorts first, the opposite lane must get an empty
	// first page with a usable cursor leading to the remaining selections.
	opposite := all[0].challenge.Binding.Target.Provider != containedLifecycleProvider
	first, next, err := h.s.lifecycleReviewSelectionPage(h.ctx(), "", opposite, 1)
	if err != nil || len(first) != 0 || next != all[0].operation.ID {
		t.Fatalf("filtered page: %v %q %v", first, next, err)
	}
	cursor := all[0].operation.ID
	wantProvider := make([]string, 0, 2)
	wantContained := make([]string, 0, 2)
	for _, fixture := range all[1:] {
		if fixture.challenge.Binding.Target.Provider == containedLifecycleProvider {
			wantContained = append(wantContained, fixture.operation.ID)
		} else {
			wantProvider = append(wantProvider, fixture.operation.ID)
		}
	}
	requireLifecycleQueueIDs(t, collectLifecycleQueuePages(t, h, false, cursor), wantProvider...)
	requireLifecycleQueueIDs(t, collectLifecycleQueuePages(t, h, true, cursor), wantContained...)
}

func TestLifecycleQueuePagesExcludeMalformedContainedTarget(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	malformed := newLifecycleQueueFixture(t, h, "malformed-contained", lifecycle.TargetIdentity{
		Provider:        containedLifecycleProvider,
		ProviderAccount: "not-isolated-loopback",
		StateBackend:    "contained://qualification/" + uuid.NewString(),
	}, true)
	if got := collectLifecycleQueuePages(t, h, false, ""); len(got) != 0 {
		t.Fatalf("malformed contained target entered provider queue: %v", lifecycleQueueIDs(got))
	}
	if got := collectLifecycleQueuePages(t, h, true, ""); len(got) != 0 {
		t.Fatalf("malformed contained target entered qualification queue: %v", lifecycleQueueIDs(got))
	}
	if _, err := h.s.ReadLifecycleApprovalReviewSelection(h.ctx(), malformed.operation.ID); err != nil {
		t.Fatalf("fixture selection was not otherwise valid: %v", err)
	}
}

func TestLifecycleQueuePagesOmitObservationOrDenial(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	observed := newLifecycleQueueFixture(t, h, "observed-provider", lifecycle.TargetIdentity{
		Provider: "digitalocean", ProviderAccount: "observed-account", StateBackend: "s3://fixture/observed/state",
	}, false)
	observation := LifecycleApprovalReviewEvidence{
		ChallengeSHA256:  observed.challenge.BindingSHA256,
		ReviewRunID:      456,
		RepositoryID:     7,
		EnvironmentID:    10,
		ReviewerID:       9,
		WorkflowSHA256:   lifecycleApprovalReviewWorkflowSHA256,
		TranscriptSHA256: strings.Repeat("d", 64),
		SourceCommit:     observed.operation.SourceCommit,
		ObservedAt:       time.Now().UTC().Truncate(time.Microsecond),
	}
	if _, err := h.s.RecordLifecycleApprovalReview(h.ctx(), observed.operation.ID, observation); err != nil {
		t.Fatal(err)
	}

	denied := newLifecycleQueueFixture(t, h, "denied-contained", lifecycle.TargetIdentity{
		Provider: containedLifecycleProvider, ProviderAccount: containedLifecycleAccount, StateBackend: "contained://qualification/" + uuid.NewString(),
	}, true)
	denial := LifecycleApprovalDenialEvidence{
		Decision:         "deny",
		ChallengeSHA256:  denied.challenge.BindingSHA256,
		ReviewRunID:      456,
		RequestRunID:     455,
		RepositoryID:     lifecycleApprovalDenialRepositoryID,
		EnvironmentID:    lifecycleApprovalDenialEnvironmentID,
		ReviewerID:       lifecycleApprovalDenialReviewerID,
		WorkflowSHA256:   lifecycleApprovalReviewWorkflowSHA256,
		TranscriptSHA256: strings.Repeat("e", 64),
		SourceCommit:     denied.operation.SourceCommit,
		ObservedAt:       time.Now().UTC().Truncate(time.Microsecond),
	}
	if _, err := h.s.RecordLifecycleApprovalDenial(signedFixtureReview(t, h.ctx(), h.s, denied.operation.ID, denial), denied.operation.ID, denial); err != nil {
		t.Fatal(err)
	}

	if got := collectLifecycleQueuePages(t, h, false, ""); len(got) != 0 {
		t.Fatalf("observed provider selection remained queued: %v", lifecycleQueueIDs(got))
	}
	if got := collectLifecycleQueuePages(t, h, true, ""); len(got) != 0 {
		t.Fatalf("denied contained selection remained queued: %v", lifecycleQueueIDs(got))
	}
}
