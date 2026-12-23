package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"norn/v2/api/fleet"
	"norn/v2/api/fleet/fleettest"
	"norn/v2/api/internal/integrationtest"
)

// Exercise the registered PostgreSQL HTTP routes with the same protected
// no-op shape as a configuration-only staging continuation.
func TestFleetProtectedPostchangePostgresHTTP(t *testing.T) {
	db := integrationtest.PG(t)
	h := newPGLifecycleHarness(t, db)
	plan := h.SeedPlan("reconcile")
	stored, err := db.GetOperation(context.Background(), plan.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(stored.Payload)
	var typed fleet.CapacityPlan
	if err := json.Unmarshal(data, &typed); err != nil {
		t.Fatal(err)
	}
	spaces := fleet.ProtectedApplyStateSpaces{Bucket: "bucket", Key: "state", Lineage: "lineage", Serial: 32, VersionID: "v1", RawSHA256: strings.Repeat("c", 64)}
	typed.ProtectedApplyPrestate = &fleet.ProtectedApplyPrestate{ProviderAccountUUID: "account", ProviderTargetID: "target", ProviderTargetState: "present", Spaces: spaces}
	typed.ProtectedApplyTransitionRule = &fleet.ProtectedApplyTransitionRule{ProviderTargetState: "present", StateChange: "no-op"}
	h.signCapacityPlan(&typed)
	data, _ = json.Marshal(typed)
	if _, err := db.Pool.Exec(context.Background(), `UPDATE operations SET payload=$2::jsonb WHERE id=$1`, plan.ID, string(data)); err != nil {
		t.Fatal(err)
	}
	dispatch := h.SeedDispatch(plan)
	run := fleettest.RunRef{RunID: dispatch.RunID, RunAttempt: dispatch.RunAttempt, Intent: "apply", SHA: dispatch.ApprovedHeadSHA}
	started := h.Start(plan, run)
	if started.HTTPStatus != http.StatusCreated || started.Attempt == nil {
		t.Fatalf("start: %+v", started)
	}
	attempt := started.Attempt
	for _, phase := range []string{"infrastructure_applied", "inventory_generated", "nodes_configured", "nodes_enrolled", "readiness_verified"} {
		if attempt.CurrentPhase != phase {
			t.Fatalf("phase = %q, want %q", attempt.CurrentPhase, phase)
		}
		if got := h.Checkpoint(attempt, phase, "succeeded"); got.HTTPStatus != http.StatusCreated {
			t.Fatalf("checkpoint %s: %+v", phase, got)
		}
		got := h.Advance(attempt, phase, attempt.Revision)
		if got.HTTPStatus != http.StatusOK || got.Attempt == nil {
			t.Fatalf("advance %s: %+v", phase, got)
		}
		attempt = got.Attempt
	}
	if attempt.CurrentPhase != "postchange_verified" {
		t.Fatalf("after readiness = %q", attempt.CurrentPhase)
	}
	post := &fleet.ObservedProtectedApplyPoststate{ProviderAccountUUID: "account", ProviderTargetID: "target", ProviderTargetState: "present", Spaces: spaces}
	intent, err := fleet.BuildProtectedApplyTerminalIntent(typed.ProtectedApplyPrestate, typed.ProtectedApplyTransitionRule, post, plan.ID, attempt.ID, attempt.CommitSHA, attempt.PlanSHA256)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := fleet.ReconciliationRequest{SchemaVersion: fleet.ReconciliationSchemaVersion, AttemptID: attempt.ID, Phase: "postchange_verified", Status: "succeeded", CommitSHA: attempt.CommitSHA, PlanSHA256: attempt.PlanSHA256, StateSerial: 32, EvidenceDigest: "sha256:" + strings.Repeat("d", 64), ObservedProtectedApplyPoststate: post, ProtectedApplyTerminalDigest: intent.CanonicalDigest}
	body, _ := json.Marshal(checkpoint)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/fleet/plans/"+plan.ID+"/reconciliations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "postchange:"+attempt.ID)
	req = WithAccessPrincipal(req, h.principal(h.ownerCI(attempt.ID)))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("postchange checkpoint: %d %s", rec.Code, rec.Body.String())
	}
	got := h.Advance(attempt, "postchange_verified", attempt.Revision)
	if got.HTTPStatus != http.StatusOK || got.Attempt == nil || got.Attempt.CurrentPhase != "complete" {
		t.Fatalf("postchange advance: %+v", got)
	}
	attempt = got.Attempt
	if got := h.Checkpoint(attempt, "complete", "succeeded"); got.HTTPStatus != http.StatusCreated {
		t.Fatalf("complete checkpoint: %+v", got)
	}
	got = h.Advance(attempt, "complete", attempt.Revision)
	if got.HTTPStatus != http.StatusOK || got.Attempt == nil || got.Attempt.Status != "succeeded" {
		t.Fatalf("terminal advance: %+v", got)
	}
}
