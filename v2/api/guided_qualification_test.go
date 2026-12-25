package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"norn/v2/api/internal/launchrun"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"norn/v2/api/handler"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchevidence"
	"norn/v2/api/internal/launchreview"
)

func TestGuidedQualificationReconnectRejectsChangedEvidenceAndScopesReplay(t *testing.T) {
	cfg, path, base, candidate := launchRepo(t, true)
	call := launchCaller(t, path)

	writeEvidence := func(revision, capacity string) {
		t.Helper()
		dir := filepath.Join(cfg.EvidenceDir, "combined", "local")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		record := launchevidence.OperatorEvidence{
			Version:       launchevidence.EvidenceVersion,
			App:           "combined",
			Environment:   "local",
			Revision:      revision,
			ObservedAt:    time.Now().UTC(),
			Capacity:      capacity,
			Dependencies:  "pass",
			Admission:     "pass",
			AvailableKeys: []string{},
		}
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, revision+".json"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeEvidence(base, "pass")
	writeEvidence(candidate, "pass")

	createReview := func(revision string) launchreview.Review {
		t.Helper()
		var review launchreview.Review
		call("operator", "/api/v1/launch/reviews", "", map[string]any{
			"intent":   map[string]string{"name": "combined", "source": launchURL, "environment": "local"},
			"ref":      revision,
			"mappings": map[string]string{},
		}, &review)
		if review.Scenario.Readiness.Status != "ready" || review.Scenario.Plan.Intent.Revision != revision {
			t.Fatalf("review was not ready for %s: %+v", revision, review.Scenario)
		}
		return review
	}
	baseReview := createReview(base)
	candidateReview := createReview(candidate)

	actionURL := func(review launchreview.Review) string {
		return "/api/v1/launch/reviews/" + review.ID + "/actions"
	}
	for _, review := range []launchreview.Review{baseReview, candidateReview} {
		var requested launchapproval.Receipt
		call("operator", actionURL(review), "qualification-request", map[string]string{
			"action": "request", "digest": review.Digest,
		}, &requested)
		if requested.Status != "pending" || requested.ReviewID != review.ID {
			t.Fatalf("unexpected request receipt: %+v", requested)
		}
	}

	// The server commits the decision, but the client loses the response. Every
	// later call constructs a fresh router from the persisted configuration.
	abandonLaunchReply(t, path, "different", actionURL(baseReview), "qualification-approve", map[string]string{
		"action": "approve", "digest": baseReview.Digest,
	})
	var baseApproval launchapproval.Receipt
	call("different", actionURL(baseReview), "qualification-approve", map[string]string{
		"action": "approve", "digest": baseReview.Digest,
	}, &baseApproval)
	if baseApproval.Status != "approved" || baseApproval.Decider != "reviewer" {
		t.Fatalf("lost approval reply was not recovered: %+v", baseApproval)
	}

	// The same key is independent for another review, but it cannot be replayed
	// through a non-admin credential, even when that credential maps to the owner.
	var candidateApproval launchapproval.Receipt
	call("different", actionURL(candidateReview), "qualification-approve", map[string]string{
		"action": "approve", "digest": candidateReview.Digest,
	}, &candidateApproval)
	if candidateApproval.Status != "approved" || candidateApproval.ReviewID == baseApproval.ReviewID {
		t.Fatalf("approval namespaces were not independent: base=%+v candidate=%+v", baseApproval, candidateApproval)
	}
	call("alternate", actionURL(baseReview), "qualification-approve", map[string]string{
		"action": "approve", "digest": baseReview.Digest,
	}, nil)
	call("different", actionURL(candidateReview), "admin-submit", map[string]string{
		"action": "submit", "digest": candidateReview.Digest,
	}, nil)
	var adminHistory struct {
		Reviews []launchSummary `json:"reviews"`
	}
	call("different", "/api/v1/launch/reviews", "", nil, &adminHistory)
	if len(adminHistory.Reviews) != 0 {
		t.Fatalf("admin received another operator's review listing: %+v", adminHistory.Reviews)
	}

	// A previously approved review must be revalidated at submit. Capacity
	// changing after approval leaves the approval intact and creates no operation.
	writeEvidence(candidate, "fail")
	call("operator", actionURL(candidateReview), "candidate-submit", map[string]string{
		"action": "submit", "digest": candidateReview.Digest,
	}, nil)
	var candidateStatus launchapproval.Receipt
	call("operator", "/api/v1/launch/reviews/"+candidateReview.ID+"/status", "", nil, &candidateStatus)
	if candidateStatus.Status != "approved" || candidateStatus.OperationID != "" || candidateStatus.UpdatedAt != candidateApproval.UpdatedAt {
		t.Fatalf("failed submit changed approval state: before=%+v after=%+v", candidateApproval, candidateStatus)
	}
	var candidateApprovalReplay launchapproval.Receipt
	call("different", actionURL(candidateReview), "qualification-approve", map[string]string{
		"action": "approve", "digest": candidateReview.Digest,
	}, &candidateApprovalReplay)
	if candidateApprovalReplay != candidateApproval {
		t.Fatalf("approval replay changed after evidence changed: before=%+v after=%+v", candidateApproval, candidateApprovalReplay)
	}

	// Lose the successful submit response, then change its evidence before the
	// client reconnects. The exact retry returns the committed receipt instead of
	// attempting a second, now-stale submit.
	abandonLaunchReply(t, path, "operator", actionURL(baseReview), "qualification-submit", map[string]string{
		"action": "submit", "digest": baseReview.Digest,
	})
	writeEvidence(base, "fail")
	var submitted launchapproval.Receipt
	call("operator", actionURL(baseReview), "qualification-submit", map[string]string{
		"action": "submit", "digest": baseReview.Digest,
	}, &submitted)
	if submitted.Status != "rehearsed" || submitted.OperationID == "" {
		t.Fatalf("lost submit reply was not recovered: %+v", submitted)
	}
	var reconnected launchapproval.Receipt
	call("operator", "/api/v1/launch/reviews/"+baseReview.ID+"/status", "", nil, &reconnected)
	if reconnected != submitted {
		t.Fatalf("fresh router did not recover the committed submit: submit=%+v status=%+v", submitted, reconnected)
	}
	call("operator", actionURL(baseReview), "qualification-submit", map[string]string{
		"action": "cancel", "digest": baseReview.Digest,
	}, nil)
	rehearsalURL := "/api/v1/launch/reviews/" + baseReview.ID + "/rehearsals"
	abandonLaunchReply(t, path, "operator", rehearsalURL, "qualification-run", map[string]string{
		"operationId": submitted.OperationID, "mode": "healthy",
	})
	var recovered, replayed launchrun.Result
	call("operator", rehearsalURL, "qualification-run", map[string]string{
		"operationId": submitted.OperationID, "mode": "healthy",
	}, &recovered)
	call("operator", rehearsalURL, "qualification-run", map[string]string{
		"operationId": submitted.OperationID, "mode": "healthy",
	}, &replayed)
	if recovered.Status != "verified" || recovered.ActiveRevision != base || recovered.UpdatedAt == "" || !reflect.DeepEqual(replayed, recovered) {
		t.Fatalf("rehearsal replay was not stable: recovered=%+v replayed=%+v", recovered, replayed)
	}
	call("operator", rehearsalURL, "qualification-run", map[string]string{
		"operationId": submitted.OperationID, "mode": "interrupted",
	}, nil)
	call("different", rehearsalURL, "admin-run", map[string]string{
		"operationId": submitted.OperationID, "mode": "healthy",
	}, nil)
}

// abandonLaunchReply runs a request with a writer that rejects the response
// body, modeling a client disconnect after the durable mutation.
func abandonLaunchReply(t *testing.T, path, who, url, key string, body any) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", key)
	scopes := []string{handler.ScopeAPIRead, handler.ScopeAPIWrite}
	if who == "different" {
		scopes = []string{handler.ScopeAdmin}
	}
	req = handler.WithAccessPrincipal(req, &handler.AccessPrincipal{
		Source:  handler.AccessPrincipalSourceManagedToken,
		Subject: who,
		TokenID: who,
		Scopes:  scopes,
	})
	w := &launchDisconnectedWriter{header: make(http.Header)}
	launchRouter(t, path).ServeHTTP(w, req)
	if w.status != http.StatusOK {
		t.Fatalf("abandoned request failed with status %d", w.status)
	}
}

type launchDisconnectedWriter struct {
	header http.Header
	status int
}

func (w *launchDisconnectedWriter) Header() http.Header { return w.header }

func (w *launchDisconnectedWriter) WriteHeader(status int) { w.status = status }

func (w *launchDisconnectedWriter) Write([]byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return 0, io.ErrClosedPipe
}
