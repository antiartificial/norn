package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"norn/v2/api/handler"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchevidence"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/internal/launchrun"
)

func TestGuidedRecoveryAcrossRevisions(t *testing.T) {
	cfg, path, base, next := launchRepo(t, true)
	if base == next || next == "" {
		t.Fatal("need two revisions")
	}
	call := launchCaller(t, path)
	prepare := func(sha string) launchapproval.Receipt {
		t.Helper()
		dir := filepath.Join(cfg.EvidenceDir, "combined", "local")
		if e := os.MkdirAll(dir, 0700); e != nil {
			t.Fatal(e)
		}
		b, _ := json.Marshal(launchevidence.OperatorEvidence{Version: launchevidence.EvidenceVersion, App: "combined", Environment: "local", Revision: sha, ObservedAt: time.Now().UTC(), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{}})
		if e := os.WriteFile(filepath.Join(dir, sha+".json"), b, 0600); e != nil {
			t.Fatal(e)
		}
		var rev launchreview.Review
		const url = "/api/v1/launch/reviews"
		call("operator", url, "", map[string]any{"intent": map[string]string{"name": "combined", "source": launchURL, "environment": "local"}, "ref": sha, "mappings": map[string]string{}}, &rev)
		if len(rev.Scenario.Plan.Intent.Workloads) != 2 || rev.Scenario.Readiness.Status != "ready" {
			t.Fatalf("mixed: %+v", rev.Scenario.Readiness)
		}
		var rec launchapproval.Receipt
		for _, action := range []string{"request", "approve", "submit"} {
			actor := "operator"
			if action == "approve" {
				actor = "different"
			}
			call(actor, url+"/"+rev.ID+"/actions", action+"-"+sha, map[string]string{"action": action, "digest": rev.Digest}, &rec)
		}
		return rec
	}
	first, second := prepare(base), prepare(next)
	run := func(rec launchapproval.Receipt, mode, key string) launchrun.Result {
		t.Helper()
		url := "/api/v1/launch/reviews/" + rec.ReviewID + "/rehearsals"
		input := map[string]string{"operationId": rec.OperationID, "mode": mode}
		var result, latest launchrun.Result
		call("operator", url, key, input, &result)
		call("operator", url, "", nil, &latest)
		if result.UpdatedAt != latest.UpdatedAt || result.OperationID != rec.OperationID {
			t.Fatal("lost checkpoint")
		}
		return result
	}
	path2 := "/api/v1/launch/reviews/" + second.ReviewID + "/rehearsals"
	call("operator", path2, "", nil, nil)
	historyURL := "/api/v1/launch/reviews/" + second.ReviewID + "/history"
	var timeline struct {
		Results []launchrun.Result `json:"results"`
	}
	call("operator", historyURL, "", nil, &timeline)
	if timeline.Results == nil || len(timeline.Results) != 0 {
		t.Fatal("expected empty timeline")
	}
	call("unconfigured", historyURL, "", nil, nil)
	call("different", path2, "cross", map[string]string{"operationId": second.OperationID, "mode": "healthy"}, nil)
	call("operator", path2, "mismatch", map[string]string{"operationId": first.OperationID, "mode": "healthy"}, nil)
	diagnosticURL := "/api/v1/launch/reviews/" + second.ReviewID + "/diagnostics"
	call("operator", diagnosticURL, "", nil, nil)
	without := run(first, "failed-route", "without-baseline")
	if without.Status != "blocked" || without.ActiveRevision != "" {
		t.Fatalf("failure without baseline: %+v", without)
	}
	ok := run(first, "healthy", "first")
	if ok.Status != "verified" || ok.ActiveRevision != base || len(ok.Observations) != 2 {
		t.Fatalf("baseline %+v", ok)
	}
	if run(first, "healthy", "first").UpdatedAt != ok.UpdatedAt {
		t.Fatal("duplicate")
	}
	call("operator", "/api/v1/launch/reviews/"+first.ReviewID+"/rehearsals", "first", map[string]string{"operationId": first.OperationID, "mode": "interrupted"}, nil)
	stop := run(second, "interrupted", "stop")
	if stop.ActiveRevision != base || stop.Status != "interrupted" {
		t.Fatal(stop)
	}
	for _, mode := range []string{"failed-canary", "failed-route", "stale"} {
		bad := run(second, mode, mode)
		var report map[string]any
		call("operator", diagnosticURL, "", nil, &report)
		if report["simulation"] != true || report["status"] != "rolled-back" || report["activeRevision"] != base || report["revision"] != next || report["next"] == "" {
			t.Fatalf("unsafe diagnostic: %v", report)
		}
		call("different", diagnosticURL, "", nil, nil)
		if bad.Status != "rolled-back" || bad.Revision != next || bad.ActiveRevision != base || bad.Verification.Status == "verified" {
			t.Fatalf("%s: %+v", mode, bad)
		}
	}
	if got := run(second, "healthy", "recover"); got.ActiveRevision != next || got.Status != "verified" {
		t.Fatalf("recovery %+v", got)
	}
	call("different", historyURL, "", nil, &timeline)
	if len(timeline.Results) != 5 || timeline.Results[0].Status != "verified" || timeline.Results[4].Status != "interrupted" {
		t.Fatalf("unexpected history: %+v", timeline)
	}
	for _, r := range timeline.Results {
		if r.OperationID != second.OperationID || r.ReviewID != second.ReviewID {
			t.Fatal("mixed history")
		}
	}
	var history struct {
		Reviews []launchSummary `json:"reviews"`
	}
	call("operator", "/api/v1/launch/reviews", "", nil, &history)
	if len(history.Reviews) != 2 || history.Reviews[0].RehearsalStatus != "verified" || history.Reviews[0].ActiveRevision != next || history.Reviews[0].ObservedAt == "" {
		t.Fatal(history)
	}
}

func launchCaller(t *testing.T, path string) func(string, string, string, any, any) {
	return func(who, url, key string, body, out any) {
		t.Helper()
		method := "POST"
		if body == nil {
			method = "GET"
		}
		data, e := json.Marshal(body)
		if e != nil {
			t.Fatal(e)
		}
		r := httptest.NewRequest(method, url, bytes.NewReader(data))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", key)
		role := []string{handler.ScopeAPIRead, handler.ScopeAPIWrite}
		if who == "different" {
			role = []string{handler.ScopeAdmin}
		}
		r = handler.WithAccessPrincipal(r, &handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: who, TokenID: who, Scopes: role})
		w := httptest.NewRecorder()
		launchRouter(t, path).ServeHTTP(w, r)
		if out == nil {
			if w.Code < 400 || w.Code >= 500 {
				t.Fatalf("expected rejection at %s, got %d", url, w.Code)
			}
			return
		}
		if w.Code != 200 {
			t.Fatalf("%s %s: %d %.200s", url, key, w.Code, w.Body)
		}
		if e := json.Unmarshal(w.Body.Bytes(), out); e != nil {
			t.Fatal(e)
		}
	}
}
