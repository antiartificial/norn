package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
)

type lifecycleWorkloadStoreStub struct {
	recorded etcdstore.LifecycleWorkloadEvidence
	result   etcdstore.LifecycleWorkloadObservation
	err      error
	reads    int
	writes   int
}

func (s *lifecycleWorkloadStoreStub) RecordLifecycleWorkloadObservation(_ context.Context, _ string, evidence etcdstore.LifecycleWorkloadEvidence) (etcdstore.LifecycleWorkloadObservation, error) {
	s.writes++
	s.recorded = evidence
	return s.result, s.err
}

func (s *lifecycleWorkloadStoreStub) ReadLifecycleWorkloadObservation(context.Context, string) (etcdstore.LifecycleWorkloadObservation, error) {
	s.reads++
	return s.result, s.err
}

func workloadPrincipal() AccessPrincipal {
	return AccessPrincipal{
		Subject: "fleet-lifecycle-workload-verifier:work-staging", TokenID: "token", Scopes: []string{ScopeFleetLifecycleWorkloadVerify},
		ExpiresAt: time.Now().Add(time.Hour), Source: AccessPrincipalSourceManagedToken,
	}
}

func workloadHandlerRequest(t *testing.T, method, id, body, target, contract string, principal AccessPrincipal, store LifecycleWorkloadObservationStore) *httptest.ResponseRecorder {
	t.Helper()
	router := chi.NewRouter()
	h := FleetLifecycleWorkloadObservation(store, target, contract)
	router.Method(method, "/api/v1/fleet/lifecycle/operations/{operationID}/workload-observation", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, WithAccessPrincipal(r, &principal))
	}))
	request := httptest.NewRequest(method, "/api/v1/fleet/lifecycle/operations/"+id+"/workload-observation", strings.NewReader(body))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func workloadEvidenceJSON(id, target, contract, observedAt string) string {
	digest := strings.Repeat("c", 64)
	return `{"operationId":"` + id + `","targetId":"` + target + `","planDigest":"` + digest + `","postStateSha256":"` + digest + `","terminalEvidenceSha256":"` + digest + `","contractSha256":"` + contract + `","observationSha256":"` + digest + `","nonceSha256":"` + digest + `","responseSha256":"` + digest + `","observedAt":"` + observedAt + `"}`
}

func TestFleetLifecycleWorkloadObservationPostAndReadback(t *testing.T) {
	id := uuid.NewString()
	target := "tgt_" + strings.Repeat("a", 64)
	contract := strings.Repeat("b", 64)
	now := time.Now().UTC().Add(-time.Second).Truncate(time.Microsecond)
	store := &lifecycleWorkloadStoreStub{}
	store.result = etcdstore.LifecycleWorkloadObservation{
		LifecycleWorkloadEvidence: etcdstore.LifecycleWorkloadEvidence{OperationID: id, TargetID: target, ContractSHA256: contract, ObservedAt: now},
		SchemaVersion:             "norn.fleet-lifecycle-workload-observation/v1", RecordedAt: now.Add(time.Second), ApplicationRequestVerified: true,
	}
	recorder := workloadHandlerRequest(t, http.MethodPost, id, workloadEvidenceJSON(id, target, contract, now.Format(time.RFC3339Nano)), target, contract, workloadPrincipal(), store)
	if recorder.Code != http.StatusCreated || store.writes != 1 {
		t.Fatalf("post status=%d writes=%d body=%s", recorder.Code, store.writes, recorder.Body.String())
	}
	if store.recorded.OperationID != id || store.recorded.TargetID != target || store.recorded.ContractSHA256 != contract || !store.recorded.ObservedAt.Equal(now) {
		t.Fatalf("recorded=%+v", store.recorded)
	}
	if !strings.Contains(recorder.Body.String(), `"applicationRequestVerified":true`) || !strings.Contains(recorder.Body.String(), `"currentReadinessEstablished":false`) || !strings.Contains(recorder.Body.String(), `"authorizesApply":false`) || !strings.Contains(recorder.Body.String(), `"releasesFence":false`) {
		t.Fatalf("historical safety fields missing: %s", recorder.Body.String())
	}
	recorder = workloadHandlerRequest(t, http.MethodGet, id, "", target, contract, workloadPrincipal(), store)
	if recorder.Code != http.StatusOK || store.reads != 1 {
		t.Fatalf("get status=%d reads=%d body=%s", recorder.Code, store.reads, recorder.Body.String())
	}
}

func TestFleetLifecycleWorkloadObservationRejectsNonExactBodiesAndPins(t *testing.T) {
	id := uuid.NewString()
	target := "tgt_" + strings.Repeat("a", 64)
	contract := strings.Repeat("b", 64)
	now := time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano)
	valid := workloadEvidenceJSON(id, target, contract, now)
	for _, tc := range []struct {
		name, body string
	}{
		{"missing", strings.Replace(valid, `,"responseSha256":"`+strings.Repeat("c", 64)+`"`, "", 1)},
		{"unknown", strings.Replace(valid, `"observedAt"`, `"extra":false,"observedAt"`, 1)},
		{"alias", strings.Replace(valid, `"operationId"`, `"OperationId"`, 1)},
		{"duplicate", strings.Replace(valid, `"targetId"`, `"targetId":"`+target+`","targetId"`, 1)},
		{"nested", strings.Replace(valid, `"observationSha256":"`+strings.Repeat("c", 64)+`"`, `"observationSha256":{"sha":"`+strings.Repeat("c", 64)+`"}`, 1)},
		{"client boolean", strings.TrimSuffix(valid, "}") + `,"authorizesApply":false}`},
		{"future", workloadEvidenceJSON(id, target, contract, time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano))},
		{"stale", workloadEvidenceJSON(id, target, contract, time.Now().UTC().Add(-3*time.Minute).Format(time.RFC3339Nano))},
		{"sub-nanosecond", workloadEvidenceJSON(id, target, contract, time.Now().UTC().Add(-time.Second).Format("2006-01-02T15:04:05")+".0000000001Z")},
		{"offset time", workloadEvidenceJSON(id, target, contract, time.Now().UTC().Add(-time.Second).Format("2006-01-02T15:04:05+00:00"))},
		{"request mismatch", workloadEvidenceJSON(uuid.NewString(), target, contract, now)},
		{"target mismatch", workloadEvidenceJSON(id, "tgt_"+strings.Repeat("d", 64), contract, now)},
		{"contract mismatch", workloadEvidenceJSON(id, target, strings.Repeat("d", 64), now)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &lifecycleWorkloadStoreStub{}
			recorder := workloadHandlerRequest(t, http.MethodPost, id, tc.body, target, contract, workloadPrincipal(), store)
			if recorder.Code != http.StatusBadRequest || store.writes != 0 {
				t.Fatalf("status=%d writes=%d body=%s", recorder.Code, store.writes, recorder.Body.String())
			}
		})
	}
}

func TestFleetLifecycleWorkloadObservationRequiresDedicatedManagedIdentity(t *testing.T) {
	id := uuid.NewString()
	target := "tgt_" + strings.Repeat("a", 64)
	contract := strings.Repeat("b", 64)
	body := workloadEvidenceJSON(id, target, contract, time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano))
	base := workloadPrincipal()
	for _, tc := range []struct {
		name   string
		mutate func(*AccessPrincipal)
	}{
		{"legacy", func(p *AccessPrincipal) { p.Legacy = true }},
		{"extra scope", func(p *AccessPrincipal) { p.Scopes = append(p.Scopes, ScopeAPIRead) }},
		{"ci", func(p *AccessPrincipal) { p.CI = &CIIdentity{} }},
		{"device", func(p *AccessPrincipal) { p.DeviceID = "device" }},
		{"wrong subject", func(p *AccessPrincipal) { p.Subject = "fleet-lifecycle-terminal-verifier:work-staging" }},
		{"wrong source", func(p *AccessPrincipal) { p.Source = AccessPrincipalSourceSharedAPI }},
		{"expired", func(p *AccessPrincipal) { p.ExpiresAt = time.Now().Add(-time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			principal := base
			principal.Scopes = append([]string(nil), base.Scopes...)
			tc.mutate(&principal)
			store := &lifecycleWorkloadStoreStub{}
			recorder := workloadHandlerRequest(t, http.MethodPost, id, body, target, contract, principal, store)
			if recorder.Code != http.StatusForbidden || store.writes != 0 {
				t.Fatalf("status=%d writes=%d body=%s", recorder.Code, store.writes, recorder.Body.String())
			}
		})
	}
}

func TestFleetLifecycleWorkloadObservationReplayAndLostResponseAreFailClosed(t *testing.T) {
	id := uuid.NewString()
	target := "tgt_" + strings.Repeat("a", 64)
	contract := strings.Repeat("b", 64)
	body := workloadEvidenceJSON(id, target, contract, time.Now().UTC().Add(-time.Second).Format(time.RFC3339Nano))
	store := &lifecycleWorkloadStoreStub{err: etcdstore.ErrLifecycleReservationConflict}
	recorder := workloadHandlerRequest(t, http.MethodPost, id, body, target, contract, workloadPrincipal(), store)
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "replay") {
		t.Fatalf("replay status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	store.err = errors.New("indeterminate")
	recorder = workloadHandlerRequest(t, http.MethodPost, id, body, target, contract, workloadPrincipal(), store)
	if recorder.Code != http.StatusServiceUnavailable || !strings.Contains(recorder.Body.String(), "without retrying") {
		t.Fatalf("indeterminate status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	store.err = etcdstore.ErrNotFound
	recorder = workloadHandlerRequest(t, http.MethodGet, id, "", target, contract, workloadPrincipal(), store)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("readback status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestFleetLifecycleWorkloadProjection(t *testing.T) {
	hash := strings.Repeat("a", 64)
	now := time.Now().UTC()
	terminal := etcdstore.ReviewedLifecycleTerminalReceipt{OperationID: uuid.NewString(), TargetID: "tgt_" + hash, PlanDigest: hash, RecordedAt: now, WorkloadReadiness: "not_checked",
		Evidence: etcdstore.ReviewedLifecycleTerminalEvidence{PostStateSHA256: hash, TerminalEvidenceSHA256: hash}}
	valid := etcdstore.LifecycleWorkloadObservation{SchemaVersion: "norn.fleet-lifecycle-workload-observation/v1", RecordedAt: now, ApplicationRequestVerified: true,
		LifecycleWorkloadEvidence: etcdstore.LifecycleWorkloadEvidence{OperationID: terminal.OperationID, TargetID: terminal.TargetID, PlanDigest: hash, PostStateSHA256: hash,
			TerminalEvidenceSHA256: hash, ContractSHA256: hash, ObservationSHA256: hash, NonceSHA256: hash, ResponseSHA256: hash, ObservedAt: now}}
	stub := &lifecycleWorkloadStoreStub{result: valid}
	project := func(action operator.Action) (*etcdstore.LifecycleWorkloadObservation, error) {
		return projectWorkloadObservation(t.Context(), stub, action, terminal)
	}
	if got, err := project(operator.Install); err != nil || got == nil || *got != valid {
		t.Fatalf("valid observation: %v", err)
	}
	if got, err := project(operator.Refresh); got != nil || !errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
		t.Fatal("included evidence on refresh")
	}
	stub.result.PostStateSHA256 = strings.Repeat("b", 64)
	if got, err := project(operator.Change); got != nil || !errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
		t.Fatal("included mismatched state")
	}
	stub.err = etcdstore.ErrNotFound
	if got, err := project(operator.Install); got != nil || err != nil {
		t.Fatal("missing observation must be omitted")
	}
	stub.err = errors.New("unavailable")
	if got, err := project(operator.Install); got != nil || !errors.Is(err, stub.err) {
		t.Fatal("read failure was hidden")
	}
}
