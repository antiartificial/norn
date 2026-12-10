package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"norn/v2/api/config"
	"norn/v2/api/fleet"
	"norn/v2/api/handler"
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
