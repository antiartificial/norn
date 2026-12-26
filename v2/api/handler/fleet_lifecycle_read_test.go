package handler

import (
	"context"
	"encoding/json"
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
	"norn/v2/api/store"
)

func TestLifecycleContainmentDiagnosticProjectionPreservesLegacyCode(t *testing.T) {
	for _, code := range []string{"containment_unavailable", "containment_unconfirmed"} {
		original := etcdstore.LifecycleExecutionPreflightObservation{Code: code}
		projected := projectLifecycleExecutionPreflight(original)
		if original.Code != code || projected.Code != "isolation_unconfirmed" || projected.Detail != code {
			t.Fatalf("unexpected projection: original=%+v projected=%+v", original, projected)
		}
		raw, err := json.Marshal(projected)
		if err != nil {
			t.Fatal(err)
		}
		var oldClient struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(raw, &oldClient); err != nil || oldClient.Code != "isolation_unconfirmed" {
			t.Fatalf("legacy client could not decode %s: %+v %v", raw, oldClient, err)
		}
	}
	unchanged := projectLifecycleExecutionPreflight(etcdstore.LifecycleExecutionPreflightObservation{Code: "state_unconfirmed"})
	if unchanged.Code != "state_unconfirmed" || unchanged.Detail != "" {
		t.Fatalf("ordinary diagnostic changed: %+v", unchanged)
	}
}

type lifecycleReservationReaderFake struct {
	reservation etcdstore.LifecycleReservation
	err         error
	calls       int
}

func (f *lifecycleReservationReaderFake) ReadLifecycleReservation(_ context.Context, _ string) (etcdstore.LifecycleReservation, error) {
	f.calls++
	return f.reservation, f.err
}

func TestFleetLifecycleReservationReadIsAuthenticatedAndNonAuthorizing(t *testing.T) {
	id := uuid.NewString()
	f := &lifecycleReservationReaderFake{reservation: etcdstore.LifecycleReservation{SchemaVersion: "norn.fleet-lifecycle-reservation/v1", OperationID: id}}
	router := chi.NewRouter()
	router.Get("/operations/{operationID}/reservation", FleetLifecycleReservationRead(f))
	call := func(principal *AccessPrincipal, value string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/operations/"+value+"/reservation", nil)
		if principal != nil {
			r = WithAccessPrincipal(r, principal)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call(nil, id); w.Code < 400 || f.calls != 0 {
		t.Fatalf("unauthenticated: %d", w.Code)
	}
	reader := &AccessPrincipal{Scopes: []string{ScopeAPIRead}}
	if w := call(reader, "invalid"); w.Code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("invalid: %d", w.Code)
	}
	if w := call(reader, id); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), id) || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("read: %d %s", w.Code, w.Body.String())
	}
	f.err = etcdstore.ErrLifecycleReservationConflict
	if w := call(reader, id); w.Code != http.StatusConflict {
		t.Fatalf("superseded: %d", w.Code)
	}
	f.err = errors.New("signature failure")
	if w := call(reader, id); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("verification failure: %d", w.Code)
	}
}

type lifecycleFake struct {
	op          operator.Operation
	err         error
	calls       int
	marker      *etcdstore.LifecycleEffectStart
	markerErr   error
	terminal    *etcdstore.ExternalRemovalTerminalReceipt
	terminalErr error
	backend     *etcdstore.ExternalRemovalBackendObservation
	backendErr  error
}

func (f *lifecycleFake) GetFleetLifecycleIntent(_ context.Context, _ string) (operator.Operation, error) {
	f.calls++
	return f.op, f.err
}
func (f *lifecycleFake) ReadExternalRemovalEffectStart(_ context.Context, _ string) (etcdstore.LifecycleEffectStart, error) {
	if f.markerErr != nil {
		return etcdstore.LifecycleEffectStart{}, f.markerErr
	}
	if f.marker == nil {
		return etcdstore.LifecycleEffectStart{}, etcdstore.ErrNotFound
	}
	return *f.marker, nil
}
func (f *lifecycleFake) ReadExternalRemovalTerminal(context.Context, string) (etcdstore.ExternalRemovalTerminalReceipt, error) {
	if f.terminalErr != nil {
		return etcdstore.ExternalRemovalTerminalReceipt{}, f.terminalErr
	}
	if f.terminal == nil {
		return etcdstore.ExternalRemovalTerminalReceipt{}, etcdstore.ErrNotFound
	}
	return *f.terminal, nil
}

func (f *lifecycleFake) ReadExternalRemovalBackend(context.Context, string) (etcdstore.ExternalRemovalBackendObservation, error) {
	if f.backendErr != nil {
		return etcdstore.ExternalRemovalBackendObservation{}, f.backendErr
	}
	if f.backend == nil {
		return etcdstore.ExternalRemovalBackendObservation{}, etcdstore.ErrNotFound
	}
	return *f.backend, nil
}

func (f *lifecycleFake) ReadLifecycleReservation(context.Context, string) (etcdstore.LifecycleReservation, error) {
	return etcdstore.LifecycleReservation{}, etcdstore.ErrNotFound
}

func (f *lifecycleFake) ReadFleetLifecyclePlanReview(context.Context, string) (operator.PlanReview, error) {
	if f.marker == nil || f.op.Plan == nil {
		return operator.PlanReview{}, etcdstore.ErrNotFound
	}
	return operator.PlanReview{SchemaVersion: "norn.external-removal-plan-review/v1", ReviewSHA256: f.op.Plan.ResourceReviewSHA256,
		Resources: []operator.ReviewResource{{Address: "digitalocean_droplet.example", Type: "digitalocean_droplet", ID: "1", Change: "state_forget_external_absence"}}, Outputs: []operator.ReviewOutput{}, DatabaseAddresses: []string{}}, nil
}
func (f *lifecycleFake) ReadExternalRemovalApproval(context.Context, string) (etcdstore.ExternalRemovalApprovalObservation, error) {
	if f.marker == nil || f.op.Plan == nil {
		return etcdstore.ExternalRemovalApprovalObservation{}, etcdstore.ErrNotFound
	}
	return etcdstore.ExternalRemovalApprovalObservation{OperationID: f.op.ID, TargetID: f.op.TargetID, FenceGeneration: f.marker.FenceGeneration, AuthorityEpoch: f.marker.AuthorityEpoch,
		RecordedAt: f.marker.RecordedAt.Add(-time.Second), Evidence: etcdstore.ExternalRemovalApprovalEvidence{Plan: *f.op.Plan, BindingSHA256: f.marker.BindingSHA256,
			PreflightSHA256: f.marker.PreflightSHA256, ExpiresAt: f.marker.ExpiresAt, GitHubRunID: 123}}, nil
}

type lifecycleLaunchReaderFake struct {
	*lifecycleFake
	launch etcdstore.LifecyclePlanLaunchView
	err    error
}

func (f *lifecycleLaunchReaderFake) ReadLifecyclePlanLaunch(context.Context, string) (etcdstore.LifecyclePlanLaunchView, error) {
	return f.launch, f.err
}

func TestFleetLifecycleReadShowsUnconfirmedPlanLaunch(t *testing.T) {
	id := uuid.NewString()
	op := operator.Operation{ID: id, TargetID: "target", Action: operator.Refresh, SourceCommit: strings.Repeat("a", 40), Phase: operator.Requested}
	f := &lifecycleLaunchReaderFake{lifecycleFake: &lifecycleFake{op: op}, launch: etcdstore.LifecyclePlanLaunchView{
		Request: etcdstore.LifecyclePlanLaunchRequest{OperationID: id, TargetID: op.TargetID, Action: op.Action, SourceCommit: op.SourceCommit},
		Claim:   &etcdstore.LifecyclePlanLaunchClaim{OperationID: id, AttemptID: uuid.NewString()}, Status: "dispatch_unconfirmed"}}
	view, err := lifecycleView(context.Background(), f, op)
	if err != nil || view.PlanLaunch == nil || view.PlanLaunch.Status != "dispatch_unconfirmed" || view.PlanLaunch.AuthorizesApply {
		t.Fatalf("launch view: %+v %v", view.PlanLaunch, err)
	}
	f.launch.Request.TargetID = "wrong"
	if _, err = lifecycleView(context.Background(), f, op); err == nil {
		t.Fatal("mismatched launch accepted")
	}
	f.err = errors.New("signature unavailable")
	if _, err = lifecycleView(context.Background(), f, op); err == nil {
		t.Fatal("unverified launch accepted")
	}
}

func TestFleetLifecycleReadReportsRecordedStartAsUncertain(t *testing.T) {
	id := uuid.NewString()
	f := &lifecycleFake{op: operator.Operation{ID: id, TargetID: "target", Action: operator.ReconcileExternal,
		Phase: operator.Planned, Plan: &operator.Plan{Digest: strings.Repeat("a", 64)}},
		marker: &etcdstore.LifecycleEffectStart{OperationID: id, TargetID: "target", PlanDigest: strings.Repeat("a", 64),
			FenceGeneration: 2, AuthorityEpoch: 1, RecordedAt: time.Now().UTC(), ExpiresAt: time.Now().UTC().Add(30 * time.Second), PreflightSHA256: strings.Repeat("b", 64)}}
	router := chi.NewRouter()
	router.Get("/operations/{operationID}", FleetLifecycleRead(f))
	call := func() *httptest.ResponseRecorder {
		r := WithAccessPrincipal(httptest.NewRequest(http.MethodGet, "/operations/"+id, nil), &AccessPrincipal{Scopes: []string{ScopeAPIRead}})
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	if w := call(); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"outcome_unknown"`) || !strings.Contains(w.Body.String(), `"phase":"planned"`) || !strings.Contains(w.Body.String(), `"code":"effect_outcome_unconfirmed"`) {
		t.Fatalf("start view: %d %s", w.Code, w.Body.String())
	}
	f.marker.PlanDigest = strings.Repeat("c", 64)
	if w := call(); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("mismatched marker: %d", w.Code)
	}
	f.markerErr = errors.New("corrupt signature")
	if w := call(); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("unverified marker: %d", w.Code)
	}
}
func TestFleetLifecycleReadRequiresReadScopeAndReturnsPersistedState(t *testing.T) {
	id := uuid.NewString()
	f := &lifecycleFake{op: operator.Operation{ID: id, Phase: operator.Requested}}
	router := chi.NewRouter()
	router.Get("/operations/{operationID}", FleetLifecycleRead(f))
	request := func(principal *AccessPrincipal, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if principal != nil {
			req = WithAccessPrincipal(req, principal)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		return res
	}
	if r := request(nil, "/operations/"+id); r.Code < 400 || f.calls != 0 {
		t.Fatalf("unauthenticated: %d", r.Code)
	}
	principal := &AccessPrincipal{Subject: "reader", Scopes: []string{ScopeAPIRead}}
	if r := request(principal, "/operations/not-a-uuid"); r.Code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("invalid: %d", r.Code)
	}
	if r := request(principal, "/operations/"+id); r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"phase":"requested"`) || !strings.Contains(r.Body.String(), `"code":"intent_recorded"`) {
		t.Fatalf("read: %d %s", r.Code, r.Body.String())
	}
	f.err = etcdstore.ErrNotFound
	if r := request(principal, "/operations/"+id); r.Code != http.StatusNotFound {
		t.Fatalf("missing: %d", r.Code)
	}
}

type lifecycleWriterFake struct {
	calls   int
	request etcdstore.LifecycleIntentRequest
	actor   store.OperationActor
}

func (f *lifecycleWriterFake) ReadExternalRemovalEffectStart(context.Context, string) (etcdstore.LifecycleEffectStart, error) {
	return etcdstore.LifecycleEffectStart{}, etcdstore.ErrNotFound
}
func (f *lifecycleWriterFake) ReadExternalRemovalTerminal(context.Context, string) (etcdstore.ExternalRemovalTerminalReceipt, error) {
	return etcdstore.ExternalRemovalTerminalReceipt{}, etcdstore.ErrNotFound
}

func (f *lifecycleWriterFake) ReadExternalRemovalBackend(context.Context, string) (etcdstore.ExternalRemovalBackendObservation, error) {
	return etcdstore.ExternalRemovalBackendObservation{}, etcdstore.ErrNotFound
}

func (f *lifecycleWriterFake) ReadFleetLifecyclePlanReview(context.Context, string) (operator.PlanReview, error) {
	return operator.PlanReview{}, etcdstore.ErrNotFound
}

func (f *lifecycleWriterFake) ReadExternalRemovalApproval(context.Context, string) (etcdstore.ExternalRemovalApprovalObservation, error) {
	return etcdstore.ExternalRemovalApprovalObservation{}, etcdstore.ErrNotFound
}

func (f *lifecycleWriterFake) ReadLifecycleReservation(context.Context, string) (etcdstore.LifecycleReservation, error) {
	return etcdstore.LifecycleReservation{}, etcdstore.ErrNotFound
}

func (f *lifecycleWriterFake) CreateSignedFleetLifecycleIntent(_ context.Context, r etcdstore.LifecycleIntentRequest, a store.OperationActor, _ store.AcceptanceAuditContext) (operator.Operation, bool, error) {
	f.calls++
	f.request = r
	f.actor = a
	return operator.Operation{ID: uuid.NewString(), Phase: operator.Requested}, false, nil
}
func TestFleetLifecycleRequestRequiresManagedOperatorAndRecordsOnlyIntent(t *testing.T) {
	f := &lifecycleWriterFake{}
	h := FleetLifecycleRequest(f)
	body := `{"targetId":"target","action":"refresh","sourceCommit":"commit"}`
	call := func(p *AccessPrincipal, text string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/requests", strings.NewReader(text))
		r.Header.Set("Idempotency-Key", "key-1")
		if p != nil {
			r = WithAccessPrincipal(r, p)
		}
		w := httptest.NewRecorder()
		h(w, r)
		return w
	}
	reader := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}}
	if w := call(reader, body); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("reader: %d", w.Code)
	}
	ci := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "runner", Scopes: []string{ScopePlatformOperate}, CI: &CIIdentity{}}
	if w := call(ci, body); w.Code != http.StatusForbidden || f.calls != 0 {
		t.Fatalf("CI: %d", w.Code)
	}
	human := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "operator-1", Scopes: []string{ScopePlatformOperate}}
	if w := call(human, `{"targetId":"target","action":"refresh","sourceCommit":"commit","actor":"forged"}`); w.Code != http.StatusBadRequest || f.calls != 0 {
		t.Fatalf("forged actor: %d", w.Code)
	}
	if w := call(human, body); w.Code != http.StatusCreated || !strings.Contains(w.Body.String(), `"phase":"requested"`) || w.Header().Get("Location") == "" {
		t.Fatalf("created: %d %s", w.Code, w.Body.String())
	}
	if f.actor.Subject != "operator-1" || f.request.Actor != "operator-1" || f.request.IdempotencyKey != "key-1" {
		t.Fatalf("identity: %+v %+v", f.actor, f.request)
	}
	device := &AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "before-rotation", DeviceID: "device-1", Scopes: []string{ScopePlatformOperate}}
	if w := call(device, body); w.Code != http.StatusCreated {
		t.Fatalf("device: %d", w.Code)
	}
	before := f.actor
	device.TokenID = "after-rotation"
	if w := call(device, body); w.Code != http.StatusCreated || f.actor != before {
		t.Fatalf("rotation changed actor: %+v -> %+v", before, f.actor)
	}
	device.DeviceID = "device-2"
	if w := call(device, body); w.Code != http.StatusCreated || f.actor == before {
		t.Fatalf("different device reused actor: %+v", f.actor)
	}
}

func TestExternalRemovalReadProjectionRejectsMixedHandoffEvidence(t *testing.T) {
	now := time.Now().UTC()
	admission := etcdstore.ExternalRemovalAdmissionObservation{OperationID: "operation", TargetID: "target", PlanDigest: "plan", RecordedAt: now, Evidence: etcdstore.ExternalRemovalAdmissionEvidence{BindingSHA256: "binding", WriterGeneration: 7, WriterHolder: "holder"}}
	request := etcdstore.ExternalRemovalExecutionRequest{OperationID: "operation", TargetID: "target", PlanDigest: "plan", BindingSHA256: "binding", WriterGeneration: 7, WriterHolder: "holder", RequestedAt: now}
	dispatch := etcdstore.ExternalRemovalExecutionDispatch{OperationID: "operation", TargetID: "target", PlanDigest: "plan", BindingSHA256: "binding", WriterGeneration: 7, WriterHolder: "holder", RecordedAt: now}
	if !externalRemovalRequestMatchesAdmission(request, admission) || !externalRemovalDispatchMatchesRequest(dispatch, request) {
		t.Fatal("matching handoff rejected")
	}
	requestMutations := map[string]func(*etcdstore.ExternalRemovalExecutionRequest){
		"operation": func(v *etcdstore.ExternalRemovalExecutionRequest) { v.OperationID = "other" }, "target": func(v *etcdstore.ExternalRemovalExecutionRequest) { v.TargetID = "other" },
		"plan": func(v *etcdstore.ExternalRemovalExecutionRequest) { v.PlanDigest = "other" }, "binding": func(v *etcdstore.ExternalRemovalExecutionRequest) { v.BindingSHA256 = "other" },
		"generation": func(v *etcdstore.ExternalRemovalExecutionRequest) { v.WriterGeneration++ }, "holder": func(v *etcdstore.ExternalRemovalExecutionRequest) { v.WriterHolder = "other" },
		"time": func(v *etcdstore.ExternalRemovalExecutionRequest) { v.RequestedAt = now.Add(-time.Second) }, "authorization": func(v *etcdstore.ExternalRemovalExecutionRequest) { v.AuthorizesApply = true },
	}
	for name, mutate := range requestMutations {
		t.Run("request_"+name, func(t *testing.T) {
			v := request
			mutate(&v)
			if externalRemovalRequestMatchesAdmission(v, admission) {
				t.Fatal("mixed admission accepted")
			}
		})
	}
	dispatchMutations := map[string]func(*etcdstore.ExternalRemovalExecutionDispatch){
		"operation": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.OperationID = "other" }, "target": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.TargetID = "other" },
		"plan": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.PlanDigest = "other" }, "binding": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.BindingSHA256 = "other" },
		"generation": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.WriterGeneration++ }, "holder": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.WriterHolder = "other" },
		"time": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.RecordedAt = now.Add(-time.Second) }, "delivery": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.DeliveryConfirmed = true }, "authorization": func(v *etcdstore.ExternalRemovalExecutionDispatch) { v.AuthorizesApply = true },
	}
	for name, mutate := range dispatchMutations {
		t.Run("dispatch_"+name, func(t *testing.T) {
			v := dispatch
			mutate(&v)
			if externalRemovalDispatchMatchesRequest(v, request) {
				t.Fatal("mixed request accepted")
			}
		})
	}
}
