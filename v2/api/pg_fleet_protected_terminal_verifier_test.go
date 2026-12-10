package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"norn/v2/api/config"
	"norn/v2/api/fleet"
	"norn/v2/api/handler"
	"norn/v2/api/internal/pgtest"
	"norn/v2/api/model"
	"norn/v2/api/store"
)

type pgTerminalDBFake struct {
	attempt *model.FleetRunnerAttempt
	plan    *model.Operation
	id      string
}

func (f *pgTerminalDBFake) ReadFleetRunnerAttempt(context.Context, string) (*model.FleetRunnerAttempt, error) {
	return f.attempt, nil
}
func (f *pgTerminalDBFake) GetOperation(context.Context, string) (*model.Operation, error) {
	return f.plan, nil
}
func (f *pgTerminalDBFake) ReadFleetTerminalPredecessorID(context.Context, string, string) (string, error) {
	return f.id, nil
}

type pgTerminalAcceptanceFake struct{ accepted store.AcceptedOperation }

func (f pgTerminalAcceptanceFake) VerifyAcceptedOperation(context.Context, string) (store.AcceptedOperation, error) {
	return f.accepted, nil
}

func TestPGProtectedTerminalReceiptMatchesSignedCheckpointAndReviewedPlan(t *testing.T) {
	fixture := protectedTerminalFixture().receipt
	intent := fixture.ProtectedApplyTerminalIntent
	planBytes, err := json.Marshal(fleet.CapacityPlan{ProtectedApplyPrestate: &intent.ApprovedPrestate, ProtectedApplyTransitionRule: &intent.ApprovedTransitionRule})
	if err != nil {
		t.Fatal(err)
	}
	var planPayload map[string]interface{}
	if err := json.Unmarshal(planBytes, &planPayload); err != nil {
		t.Fatal(err)
	}
	finishedAt := fixture.Attempt.FinishedAt
	attempt := &model.FleetRunnerAttempt{ID: fixture.Attempt.ID, PlanID: fixture.Attempt.PlanID, RunnerAttemptID: fixture.Attempt.RunnerAttemptID,
		Status: model.FleetRunnerAttemptSucceeded, CurrentPhase: "complete", CommitSHA: fixture.Attempt.CommitSHA,
		PlanSHA256: fixture.Attempt.PlanSHA256, WorkflowURL: fixture.Attempt.WorkflowURL, FinishedAt: finishedAt}
	fixture.Reconciliation.Operation.Status = model.OperationSucceeded
	db := &pgTerminalDBFake{attempt: attempt, plan: &model.Operation{ID: attempt.PlanID, Kind: "fleet.capacity-plan", Payload: planPayload}, id: fixture.Reconciliation.Operation.ID}
	state := pgProtectedTerminalReceiptStore{db: db, acceptance: pgTerminalAcceptanceFake{fixture.Reconciliation}}
	receipt, err := state.GetFleetRunnerTerminalReceipt(context.Background(), attempt.PlanID, attempt.ID)
	if err != nil || !protectedTerminalFormMatches(receipt, mustReconciliation(t, fixture.Reconciliation.Operation)) {
		t.Fatalf("valid signed checkpoint rejected: %v", err)
	}
	// A successful attempt alone cannot authorize a different reviewed rule.
	db.plan.Payload["protectedApplyTransitionRule"] = nil
	if _, err := state.GetFleetRunnerTerminalReceipt(context.Background(), attempt.PlanID, attempt.ID); err == nil {
		t.Fatal("unreviewed plan admitted")
	}
}

func TestPGProtectedTerminalReceiptBuildsWholeFleetProof(t *testing.T) {
	fixture := protectedTerminalFixture().receipt
	a := fixture.Attempt
	counts := map[string]int{
		"digitalocean_database_cluster": 1, "digitalocean_droplet": 7,
		"digitalocean_firewall": 0, "digitalocean_loadbalancer": 0,
		"digitalocean_project": 0, "digitalocean_vpc": 0, "digitalocean_vpc_peering": 0,
	}
	ids := map[string][]string{}
	for kind := range counts {
		ids[kind] = []string{}
	}
	ids["digitalocean_database_cluster"] = []string{"db-1"}
	ids["digitalocean_droplet"] = []string{"100", "101", "102", "103", "104", "105", "106"}
	pre := &fleet.ProtectedFleetApplyPrestate{
		ProviderAccountUUID: "work-account",
		Spaces: fleet.ProtectedApplyStateSpaces{Bucket: "norn-work-fleet-state", Key: "staging/nyc3/terraform.tfstate",
			Lineage: "11111111-1111-4111-8111-111111111111", Serial: 24,
			VersionID: "before", RawSHA256: strings.Repeat("c", 64)},
		ProviderInventorySHA256: strings.Repeat("d", 64), TopologyApprovalSHA256: strings.Repeat("e", 64),
	}
	spaces := pre.Spaces
	spaces.Serial, spaces.VersionID, spaces.RawSHA256 = 27, "after", strings.Repeat("f", 64)
	post := &fleet.ObservedProtectedFleetApplyPoststate{ProviderAccountUUID: pre.ProviderAccountUUID,
		Spaces: spaces, ProviderInventorySHA256: strings.Repeat("0", 64), ResourceIDs: ids}
	rule := &fleet.ProtectedFleetApplyRule{StateChange: "write", ExpectedCounts: counts}
	intent, err := fleet.BuildProtectedFleetApplyTerminalIntent(pre, rule, post, a.PlanID, a.ID, a.CommitSHA, a.PlanSHA256)
	if err != nil {
		t.Fatal(err)
	}
	planBytes, err := json.Marshal(fleet.CapacityPlan{ProtectedFleetApplyPrestate: pre, ProtectedFleetApplyRule: rule})
	if err != nil {
		t.Fatal(err)
	}
	var planPayload map[string]interface{}
	if err := json.Unmarshal(planBytes, &planPayload); err != nil {
		t.Fatal(err)
	}
	delete(fixture.Reconciliation.Operation.Payload, "observedProtectedApplyPoststate")
	delete(fixture.Reconciliation.Operation.Payload, "protectedApplyTerminalDigest")
	fixture.Reconciliation.Operation.Payload["observedProtectedFleetApplyPoststate"] = post
	fixture.Reconciliation.Operation.Payload["protectedFleetApplyTerminalDigest"] = intent.CanonicalDigest
	fixture.Reconciliation.Operation.Status = model.OperationSucceeded
	attempt := &model.FleetRunnerAttempt{ID: a.ID, PlanID: a.PlanID, RunnerAttemptID: a.RunnerAttemptID,
		Status: model.FleetRunnerAttemptSucceeded, CurrentPhase: "complete", CommitSHA: a.CommitSHA,
		PlanSHA256: a.PlanSHA256, WorkflowURL: a.WorkflowURL, FinishedAt: a.FinishedAt}
	db := &pgTerminalDBFake{attempt: attempt, plan: &model.Operation{ID: a.PlanID, Kind: "fleet.capacity-plan", Payload: planPayload}, id: fixture.Reconciliation.Operation.ID}
	state := pgProtectedTerminalReceiptStore{db: db, acceptance: pgTerminalAcceptanceFake{fixture.Reconciliation}}
	receipt, err := state.GetFleetRunnerTerminalReceipt(context.Background(), a.PlanID, a.ID)
	if err != nil || receipt.ProtectedFleetApplyTerminalIntent == nil || receipt.ProtectedFleetApplyTerminalIntent.CanonicalDigest != intent.CanonicalDigest ||
		receipt.ProtectedApplyTerminalIntent != nil || !protectedTerminalFormMatches(receipt, mustReconciliation(t, fixture.Reconciliation.Operation)) {
		t.Fatalf("whole-fleet signed checkpoint rejected: %v", err)
	}
	fixture.Reconciliation.Operation.Payload["protectedFleetApplyTerminalDigest"] = "sha256:" + strings.Repeat("9", 64)
	state.acceptance = pgTerminalAcceptanceFake{fixture.Reconciliation}
	if _, err := state.GetFleetRunnerTerminalReceipt(context.Background(), a.PlanID, a.ID); err == nil {
		t.Fatal("wrong whole-fleet digest accepted")
	}
}

func mustReconciliation(t *testing.T, op model.Operation) fleet.ReconciliationRequest {
	t.Helper()
	request, err := store.FleetReconciliationRequestFromOperation(op)
	if err != nil {
		t.Fatal(err)
	}
	return request
}

func TestProtectedTerminalVerifierDedicatedScopeOwnsRead(t *testing.T) {
	path := "/api/v1/fleet/verifier/plans/plan/attempts/attempt/terminal-receipt"
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodGet, path, nil)); got != "" {
		t.Fatalf("dedicated verifier route globally requires %q", got)
	}
	if got := controlScopeForRequest(httptest.NewRequest(http.MethodPost, path, nil)); got != handler.ScopeAPIWrite {
		t.Fatalf("other method scope=%q", got)
	}
}

func TestPGProtectedTerminalVerifierRouteIsExplicitlyEnabled(t *testing.T) {
	path := protectedTerminalPath(protectedTerminalFixture())
	for _, tc := range []struct {
		name string
		cfg  *config.Config
		want int
	}{
		{"disabled", &config.Config{}, http.StatusNotFound},
		{"wrong repository", &config.Config{FleetProtectedTerminalVerifierReadEnabled: true, FleetGitHubRepository: "other/fleet"}, http.StatusNotFound},
		{"enabled", &config.Config{FleetProtectedTerminalVerifierReadEnabled: true, FleetGitHubRepository: protectedTerminalVerifierRepository}, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router := chi.NewRouter()
			h := handler.New(nil, nil, nil, nil, tc.cfg, nil, nil, nil, nil, nil, nil)
			registerPGFleetProtectedTerminalVerifierRoute(router, tc.cfg, h, nil)
			request := handler.WithAccessPrincipal(httptest.NewRequest(http.MethodGet, path, nil), ptrPrincipal(protectedTerminalPrincipal()))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, request)
			if rec.Code != tc.want {
				t.Fatalf("route status=%d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
}

func TestPGProtectedTerminalCapabilityTracksRouteEnablement(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{"disabled", config.Config{FleetAuthorityOnly: true}, false},
		{"wrong repository", config.Config{FleetAuthorityOnly: true, FleetProtectedTerminalVerifierReadEnabled: true, FleetGitHubRepository: "other/fleet"}, false},
		{"enabled", config.Config{FleetAuthorityOnly: true, FleetProtectedTerminalVerifierReadEnabled: true, FleetGitHubRepository: protectedTerminalVerifierRepository}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeControlCapabilitiesForConfig(&tc.cfg, rec, httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil))
			var result struct {
				Features  []string          `json:"features"`
				Endpoints map[string]string `json:"endpoints"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			feature := false
			for _, name := range result.Features {
				feature = feature || name == "fleet-protected-terminal-verifier-read-v1"
			}
			endpoint := result.Endpoints["fleetProtectedTerminalVerifierRead"] != ""
			if feature != tc.want || endpoint != tc.want {
				t.Fatalf("feature=%t endpoint=%t, want=%t", feature, endpoint, tc.want)
			}
		})
	}
}

func TestPGProtectedTerminalDatabaseReadsDoNotAdvanceLease(t *testing.T) {
	server := pgtest.Start(t)
	server.CreateDatabase(t, "norn_terminal_verifier")
	db, err := store.Connect(server.URL("norn_terminal_verifier"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	planID, attemptID, checkpointID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	plan := &model.Operation{ID: planID, Kind: "fleet.capacity-plan", Ref: "staging", Status: model.OperationSucceeded,
		Payload: map[string]interface{}{"action": "scale"}, StartedAt: now, UpdatedAt: now, FinishedAt: &now}
	if err := db.InsertCompletedOperation(ctx, plan); err != nil {
		t.Fatal(err)
	}
	stale := now.Add(-time.Hour)
	attempt := &model.FleetRunnerAttempt{ID: attemptID, PlanID: planID, RunnerAttemptID: "github-actions:antiartificial/norn-fleet:7:1",
		Status: model.FleetRunnerAttemptRunning, CurrentPhase: "postchange_verified", CommitSHA: strings.Repeat("a", 40),
		PlanSHA256: strings.Repeat("b", 64), HeartbeatTimeoutSeconds: 30, Revision: 1,
		StartedAt: stale, PhaseStartedAt: stale, HeartbeatAt: stale, UpdatedAt: stale}
	if err := db.CreateFleetRunnerAttempt(ctx, attempt); err != nil {
		t.Fatal(err)
	}
	read, err := db.ReadFleetRunnerAttempt(ctx, attemptID)
	if err != nil || read.Status != model.FleetRunnerAttemptRunning || read.Revision != 1 {
		t.Fatalf("verifier read changed lease: %+v, %v", read, err)
	}
	checkpoint := &model.Operation{ID: checkpointID, Kind: "fleet.reconciliation", Ref: planID,
		Status: model.OperationSucceeded, Payload: map[string]interface{}{
			"attemptId": attemptID, "phase": "postchange_verified"},
		StartedAt: now, UpdatedAt: now, FinishedAt: &now}
	if err := db.InsertCompletedOperation(ctx, checkpoint); err != nil {
		t.Fatal(err)
	}
	id, err := db.ReadFleetTerminalPredecessorID(ctx, planID, attemptID)
	if err != nil || id != checkpointID {
		t.Fatalf("exact terminal checkpoint id=%q, error=%v", id, err)
	}
	if _, err := db.ReadFleetTerminalPredecessorID(ctx, planID, uuid.NewString()); err == nil {
		t.Fatal("unrelated attempt selected terminal checkpoint")
	}
}
