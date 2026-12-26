package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"norn/v2/api/config"
	"norn/v2/api/internal/launchapproval"
	cp "norn/v2/api/internal/launchcheckpoint"
	"norn/v2/api/internal/launchevidence"
	"norn/v2/api/internal/launchexec"
	"norn/v2/api/internal/launchreview"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestLocalExecutorIsolation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NORN_LOCAL_EXECUTOR_DIR", root)
	local := config.Config{Profile: "development", Environment: "development", BindAddr: "127.0.0.1"}
	if localExecutorRoot(&local) != root {
		t.Fatal("expected loopback development")
	}
	for _, change := range []func(*config.Config){
		func(c *config.Config) { c.FleetAuthorityOnly = true },
		func(c *config.Config) { c.AppCatalogReadOnly = true },
		func(c *config.Config) { c.Environment = "staging" },
		func(c *config.Config) { c.BindAddr = "0.0.0.0" },
		func(c *config.Config) { c.Profile = "production" },
	} {
		c := local
		change(&c)
		if localExecutorRoot(&c) != "" {
			t.Fatal("enabled outside disposable development")
		}
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := newLocalExecutor(link); err == nil {
		t.Fatal("accepted symlink")
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := newLocalExecutor(root); err == nil {
		t.Fatal("accepted shared directory")
	}
}

func TestDeploymentTimelineScope(t *testing.T) {
	now := time.Now().UTC()
	events := []launchexec.Event{
		{PendingRevision: "other", ResultingRevision: "a", Stage: "rolled-back"},
		{PendingRevision: "a", ResultingRevision: "other", Stage: "rolled-back", Operation: "attempt", ReasonCode: "interrupted_attempt", Timestamp: now},
	}
	for i := 0; i < 40; i++ {
		events = append(events, launchexec.Event{PendingRevision: "a", Stage: "starting", Timestamp: now})
	}
	got := deploymentTimeline(events, "a")
	if len(got) != 32 || got[0].OperationID != "attempt" || got[0].Reason != "interrupted_attempt" || got[0].ObservedAt != now.Format(time.RFC3339Nano) {
		t.Fatalf("invalid revision history %+v", got)
	}
}

func TestResolvedAttemptRequiresMatchingOperationAndTerminalCheckpoint(t *testing.T) {
	g := localGrant{Revision: "new", Artifact: "digest", Baseline: "previous"}
	done := cp.State{AttemptID: "accepted", AttemptRevision: g.Revision, Stage: "verified", Active: cp.Target{Revision: g.Revision, Digest: g.Artifact, OperationID: "accepted"}}
	if !resolvedAttempt(done, g, "accepted") {
		t.Fatal("verified attempt not recognized")
	}
	for _, mutate := range []func(*cp.State){
		func(s *cp.State) { s.AttemptID = "superseded" },
		func(s *cp.State) { s.AttemptRevision = "different" },
		func(s *cp.State) { s.Active.Digest = "different" },
		func(s *cp.State) { s.Stage = "attention" },
		func(s *cp.State) { s.Pending = done.Active },
		func(s *cp.State) { s.Retiring = done.Active },
	} {
		stale := done
		mutate(&stale)
		if resolvedAttempt(stale, g, "accepted") {
			t.Fatalf("unsafe dispatch acknowledgement: %+v", stale)
		}
	}
	done.Stage = "rolled-back"
	if resolvedAttempt(done, g, "accepted") {
		t.Fatal("accepted wrong baseline")
	}
	done.Active = cp.Target{Revision: g.Baseline}
	if !resolvedAttempt(done, g, "accepted") {
		t.Fatal("valid rollback not recognized")
	}
}

func TestLocalExecutorDiagnosticsHoldDeployWithoutMutation(t *testing.T) {
	x, review, receipt, grant, setState, setHealth, actions := localExecutorDiagnosticsFixture(t)
	now := time.Now().UTC()

	for name, health := range map[string]guestHealth{
		"unknown repair": {Health: "healthy", CheckedAt: now.Format(time.RFC3339Nano), Repair: "unknown", Revision: grant.Baseline},
		"paused repair":  {Health: "healthy", CheckedAt: now.Format(time.RFC3339Nano), Repair: "paused", Revision: grant.Baseline},
		"stale health":   {Health: "healthy", CheckedAt: now.Add(-time.Minute).Format(time.RFC3339Nano), Repair: "enabled", Revision: grant.Baseline},
		"unknown health": {Health: "unknown", CheckedAt: now.Format(time.RFC3339Nano), Repair: "enabled", Revision: grant.Baseline},
	} {
		t.Run(name, func(t *testing.T) {
			setState(cp.State{Active: cp.Target{Revision: grant.Baseline}})
			setHealth(health)
			*actions = nil

			_, err := x.execute(t.Context(), grant.Requester, review, receipt, "deploy", "deploy-"+name, grant.Artifact)
			if !errors.Is(err, errDeploymentConflict) {
				t.Fatalf("deploy with held diagnostics returned %v", err)
			}
			if !slices.Equal(*actions, []string{"status"}) {
				t.Fatalf("held deploy sent executor actions %v", *actions)
			}
			if _, err := os.Stat(filepath.Join(x.root, "queue")); !os.IsNotExist(err) {
				t.Fatalf("held deploy created queue state: %v", err)
			}

			*actions = nil
			result, err := x.execute(t.Context(), grant.Requester, review, receipt, "status", "", "")
			if err != nil {
				t.Fatalf("safe status read: %v", err)
			}
			if result.CanDeploy || result.Diagnostics == nil || result.Diagnostics.allowsDeploy() {
				t.Fatalf("held diagnostics allowed deploy: %+v", result)
			}
			if !slices.Equal(*actions, []string{"status"}) {
				t.Fatalf("status read sent executor actions %v", *actions)
			}
		})
	}
}

func TestLocalExecutorRecoveryRemainsExplicitWithStaleDiagnostics(t *testing.T) {
	x, review, receipt, grant, setState, setHealth, actions := localExecutorDiagnosticsFixture(t)
	operation := "candidate-operation"
	setState(cp.State{
		Active:  cp.Target{Revision: grant.Baseline},
		Pending: cp.Target{OperationID: operation, Revision: grant.Revision, Digest: grant.Artifact},
		Stage:   "attention",
	})
	setHealth(guestHealth{Health: "healthy", CheckedAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano), Repair: "enabled", Revision: grant.Baseline})

	result, err := x.execute(t.Context(), grant.Requester, review, receipt, "recover", "recover-stale-health", grant.Artifact)
	if err != nil {
		t.Fatalf("explicit recovery with stale diagnostics: %v", err)
	}
	if result.Status != "rolled-back" || result.ActiveRevision != grant.Baseline {
		t.Fatalf("unexpected recovery result: %+v", result)
	}
	if !slices.Equal(*actions, []string{"status", "status", "recover"}) {
		t.Fatalf("recovery sent unexpected executor actions %v", *actions)
	}
}

func localExecutorDiagnosticsFixture(t *testing.T) (*localExecutor, launchreview.Review, launchapproval.Receipt, localGrant, func(cp.State), func(guestHealth), *[]string) {
	t.Helper()
	cfg, configPath, baseline, revision := launchRepo(t, true)
	evidenceDir := filepath.Join(cfg.EvidenceDir, "orders", "local")
	if err := os.MkdirAll(evidenceDir, 0700); err != nil {
		t.Fatal(err)
	}
	evidence, err := json.Marshal(launchevidence.OperatorEvidence{Version: launchevidence.EvidenceVersion, App: "orders", Environment: "local", Revision: revision, ObservedAt: time.Now().UTC(), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(evidenceDir, revision+".json"), evidence, 0600); err != nil {
		t.Fatal(err)
	}
	call := launchCaller(t, configPath)
	var review launchreview.Review
	call("operator", "/api/v1/launch/reviews", "", map[string]any{"intent": map[string]string{"name": "orders", "environment": "local", "source": launchURL}, "ref": revision, "mappings": map[string]string{}}, &review)
	var receipt launchapproval.Receipt
	for _, step := range []struct{ actor, action string }{{"operator", "request"}, {"different", "approve"}, {"operator", "submit"}} {
		call(step.actor, "/api/v1/launch/reviews/"+review.ID+"/actions", step.action+"-executor-health", map[string]string{"action": step.action, "digest": review.Digest}, &receipt)
	}

	root := t.TempDir()
	grant := localGrant{ReviewID: review.ID, Digest: review.Digest, Revision: revision, Artifact: deploymentArtifact, Target: guestTarget, Requester: "author", Baseline: baseline, ExpiresAt: time.Now().Add(time.Minute)}
	grantJSON, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, review.ID+".json"), grantJSON, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "requester"), []byte(grant.Requester), 0600); err != nil {
		t.Fatal(err)
	}

	state := cp.State{Active: cp.Target{Revision: baseline}}
	health := guestHealth{}
	actions := []string{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/run":
			var command guestCommand
			if err := json.NewDecoder(r.Body).Decode(&command); err != nil {
				t.Errorf("decode executor command: %v", err)
				http.Error(w, "invalid", http.StatusBadRequest)
				return
			}
			actions = append(actions, command.Action)
			if command.Action == "recover" {
				state = cp.State{AttemptID: command.OperationID, AttemptRevision: grant.Revision, Active: cp.Target{Revision: grant.Baseline}, Stage: "rolled-back"}
			}
			_ = json.NewEncoder(w).Encode(state)
		case "/diagnostics":
			_ = json.NewEncoder(w).Encode(health)
		case "/inventory":
			_ = json.NewEncoder(w).Encode(map[string]any{"FreeBytes": uint64(1 << 30), "FreeMemoryBytes": uint64(1 << 30), "ObservedAt": time.Now().UTC()})
		case "/events":
			_ = json.NewEncoder(w).Encode([]launchexec.Event{})
		default:
			http.NotFound(w, r)
		}
	})
	x := &localExecutor{root: root, client: &http.Client{Transport: executorRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Result(), nil
	})}}
	return x, review, receipt, grant, func(next cp.State) { state = next }, func(next guestHealth) { health = next }, &actions
}

type executorRoundTripFunc func(*http.Request) (*http.Response, error)

func (f executorRoundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}
