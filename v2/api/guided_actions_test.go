package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"norn/v2/api/model"
	"norn/v2/api/pipeline"
	"norn/v2/api/saga"
	"norn/v2/api/store"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"norn/v2/api/handler"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchevidence"
	"norn/v2/api/internal/launchpreflight"
	"norn/v2/api/internal/launchreview"
)

func TestGuidedApproval(t *testing.T) {
	cfg, path, sha := launchFixture(t)
	dir := filepath.Join(cfg.EvidenceDir, "go-http", "local")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	setEvidence := func(when time.Time) {
		b, _ := json.Marshal(launchevidence.OperatorEvidence{Version: launchevidence.EvidenceVersion, App: "go-http", Environment: "local", Revision: sha, ObservedAt: when.UTC(), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{}})
		if e := os.WriteFile(filepath.Join(dir, sha+".json"), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	setEvidence(time.Now())
	call := func(token, scope, route, key, body string, success bool) []byte {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, route, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Idempotency-Key", key)
		r = handler.WithAccessPrincipal(r, &handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: "display", TokenID: token, Scopes: []string{scope}})
		w := httptest.NewRecorder()
		// Construct a new router on each call to exercise disk recovery.
		launchRouter(t, path).ServeHTTP(w, r)
		if (success && w.Code != 200) || (!success && (w.Code < 400 || w.Code >= 500)) {
			t.Fatalf("%s %s returned %d: %.200s", route, key, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	const url = "/api/v1/launch/reviews"
	const admin = handler.ScopeAdmin
	const write = handler.ScopeAPIWrite
	var rev launchreview.Review
	b := call("operator", write, url, "", `{"intent":{"name":"go-http","environment":"local","source":"example/norn-demo","workloads":[]},"ref":"main","mappings":{}}`, true)
	if e := json.Unmarshal(b, &rev); e != nil {
		t.Fatal(e)
	}
	item := url + "/" + rev.ID
	history := func(token, scope string) []launchSummary {
		t.Helper()
		var result struct {
			Reviews []launchSummary `json:"reviews"`
		}
		data := call(token, scope, url, "", "", true)
		if err := json.Unmarshal(data, &result); err != nil || result.Reviews == nil || strings.Contains(string(data), "specYaml") {
			t.Fatalf("unexpected history: %.300s", data)
		}
		return result.Reviews
	}
	if rows := history("operator", handler.ScopeAPIRead); len(rows) != 1 || rows[0].ReviewID != rev.ID || rows[0].Status != "draft" {
		t.Fatal(rows)
	}
	if rows := history("different", admin); len(rows) != 0 {
		t.Fatal("admin listing crossed owners")
	}

	call("different", admin, item, "", "", false)
	act := func(token, scope, action, key, digest string, ok bool) launchapproval.Receipt {
		t.Helper()
		b := call(token, scope, item+"/actions", key, `{"action":"`+action+`","digest":"`+digest+`"}`, ok)
		var receipt launchapproval.Receipt
		if ok {
			if e := json.Unmarshal(b, &receipt); e != nil {
				t.Fatal(e)
			}
		}
		return receipt
	}
	act("operator", write, "request", "bad-digest", "wrong", false)
	act("operator", write, "request", "", rev.Digest, false)
	if act("operator", write, "request", "request-01", rev.Digest, true).Status != "pending" {
		t.Fatal("not pending")
	}
	call("different", admin, item, "", "", true)
	act("alternate", admin, "approve", "self-approval", rev.Digest, false)
	act("different", write, "approve", "denied-approval", rev.Digest, false)
	act("operator", write, "submit", "too-early", rev.Digest, false)
	if act("different", admin, "approve", "decision-01", rev.Digest, true).Status != "approved" {
		t.Fatal("not approved")
	}
	setEvidence(time.Now().Add(-time.Hour))
	act("operator", write, "submit", "expired-01", rev.Digest, false)
	setEvidence(time.Now())
	rec := act("operator", write, "submit", "submit-01", rev.Digest, true)
	if rec.Status != "rehearsed" || rec.OperationID == "" {
		t.Fatalf("invalid receipt %+v", rec)
	}
	if again := act("operator", write, "submit", "submit-01", rev.Digest, true); again.OperationID != rec.OperationID {
		t.Fatal("duplicate operation")
	}
	call("operator", handler.ScopeAPIRead, item+"/status", "", "", true)
	act("operator", write, "cancel", "too-late", rev.Digest, false)
	if rows := history("operator", handler.ScopeAPIRead); len(rows) != 1 || rows[0].OperationID != rec.OperationID || rows[0].Status != "rehearsed" {
		t.Fatal(rows)
	}
	if rows := history("different", admin); len(rows) != 0 {
		t.Fatal("admin listing exposed approved review")
	}
	assertPreflightBoundary(t, rev, filepath.Join(cfg.StateDir, "preflight"), rec.OperationID)
	stored, e := launchpreflight.Load(filepath.Join(cfg.StateDir, "preflight"), rec.OperationID)
	if e != nil || stored.Digest != rev.Digest || stored.Scenario.Plan.Intent.Revision != sha {
		t.Fatalf("operation lost pinned review %v", e)
	}
	other := call("operator", write, url, "", `{"intent":{"name":"go-http","environment":"local","source":"example/norn-demo","workloads":[]},"ref":"main","mappings":{}}`, true)
	if err := json.Unmarshal(other, &rev); err != nil {
		t.Fatal(err)
	}
	item = url + "/" + rev.ID
	act("operator", write, "request", "request-02", rev.Digest, true)
	act("different", admin, "cancel", "not-owner", rev.Digest, false)
	for i := 0; i < 2; i++ {
		if act("operator", write, "cancel", "cancel-02", rev.Digest, true).Status != "cancelled" {
			t.Fatal("cancel failed")
		}
	}
	act("different", admin, "approve", "stale-decision", rev.Digest, false)
	act("operator", write, "submit", "stale-submit", rev.Digest, false)
	if rows := history("operator", handler.ScopeAPIRead); len(rows) != 2 || rows[0].Status != "cancelled" {
		t.Fatal(rows)
	}
}

// probeAcceptance captures the existing pipeline boundary in memory. No real
// operation store or deployment worker is connected.
type probeAcceptance struct {
	store.OperationStore
	got store.OperationAcceptance
}

func (p *probeAcceptance) Accept(_ context.Context, a store.OperationAcceptance) (store.AcceptedOperation, error) {
	p.got = a
	return store.AcceptedOperation{Operation: a.Operation, Replayed: true}, nil
}
func assertPreflightBoundary(t *testing.T, review launchreview.Review, dir, op string) {
	t.Helper()
	var record struct {
		Preflight pipeline.EnqueueRequest `json:"preflight"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "operations", op+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &record); err != nil {
		t.Fatal(err)
	}
	spec, err := model.ParseInfraSpecDocument([]byte(review.Scenario.Plan.SpecYAML))
	if err != nil {
		t.Fatal(err)
	}
	capture := &probeAcceptance{}
	p := pipeline.Pipeline{AppsDir: t.TempDir(), DB: &store.DB{}, SagaStore: saga.DiscardStore{}, OperationStore: capture}
	sha := review.Scenario.Plan.Intent.Revision
	if _, e := p.Preflight(t.Context(), spec, sha, record.Preflight); e != nil {
		t.Fatal(e)
	}
	a := capture.got
	if a.Operation.Kind != "app.preflight" || a.Operation.Ref != sha || a.Semantics["reviewDigest"] != review.Digest || a.Fingerprint.Digest == "" || a.Deployment != nil {
		t.Fatal("preflight did not bind a review-only operation")
	}
}
