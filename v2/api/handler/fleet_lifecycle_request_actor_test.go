package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestLifecycleRequestActorPreconditionSurvivesDeviceRotationAndRejectsOtherActors(t *testing.T) {
	device := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "token-before", DeviceID: "device-one", Scopes: []string{ScopePlatformOperate}}
	identity := func(p AccessPrincipal) string {
		r := WithAccessPrincipal(httptest.NewRequest(http.MethodGet, "/request-actor", nil), &p)
		w := httptest.NewRecorder()
		FleetLifecycleRequestActor()(w, r)
		var body struct {
			SchemaVersion   string `json:"schemaVersion"`
			ActorSHA256     string `json:"actorSha256"`
			AuthorizesApply *bool  `json:"authorizesApply"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.SchemaVersion != "norn.fleet-lifecycle-request-actor/v1" || len(body.ActorSHA256) != 64 || body.AuthorizesApply == nil || *body.AuthorizesApply || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("actor response: %d %s", w.Code, w.Body.String())
		}
		return body.ActorSHA256
	}
	binding := identity(device)
	rotated := device
	rotated.TokenID = "token-after"
	if identity(rotated) != binding {
		t.Fatal("device rotation changed retry binding")
	}
	other := device
	other.DeviceID = "device-two"
	if identity(other) == binding {
		t.Fatal("different device shared retry binding")
	}
	deviceLess := device
	deviceLess.DeviceID = ""
	deviceLessRotated := deviceLess
	deviceLessRotated.TokenID = "other-token"
	if identity(deviceLess) == identity(deviceLessRotated) {
		t.Fatal("unrelated device-less tokens shared a retry binding")
	}
	writer := &lifecycleWriterFake{}
	post := func(p AccessPrincipal, headers ...string) int {
		r := WithAccessPrincipal(httptest.NewRequest(http.MethodPost, "/requests", strings.NewReader(`{"targetId":"target","action":"refresh","sourceCommit":"commit"}`)), &p)
		r.Header.Set("Idempotency-Key", "key-1")
		for _, h := range headers {
			r.Header.Add(lifecycleRequestActorHeader, h)
		}
		w := httptest.NewRecorder()
		FleetLifecycleRequest(writer)(w, r)
		return w.Code
	}
	if got := post(other, binding); got != http.StatusConflict || writer.calls != 0 {
		t.Fatalf("changed actor: %d calls=%d", got, writer.calls)
	}
	if got := post(rotated, binding, binding); got != http.StatusConflict || writer.calls != 0 {
		t.Fatalf("ambiguous header: %d calls=%d", got, writer.calls)
	}
	if got := post(rotated, binding); got != http.StatusCreated || writer.calls != 1 {
		t.Fatalf("same device: %d calls=%d", got, writer.calls)
	}
	if got := post(other); got != http.StatusCreated || writer.calls != 2 {
		t.Fatalf("legacy client: %d calls=%d", got, writer.calls)
	}
}

func TestLifecycleRequestActorRequiresManagedOperator(t *testing.T) {
	for _, p := range []AccessPrincipal{
		{Source: AccessPrincipalSourceManagedToken, TokenID: "reader", Scopes: []string{ScopeAPIRead}},
		{Source: AccessPrincipalSourceManagedToken, TokenID: "runner", Scopes: []string{ScopePlatformOperate}, CI: &CIIdentity{}},
		{Source: AccessPrincipalSourceManagedToken, Scopes: []string{ScopePlatformOperate}},
	} {
		r := WithAccessPrincipal(httptest.NewRequest(http.MethodGet, "/request-actor", nil), &p)
		w := httptest.NewRecorder()
		FleetLifecycleRequestActor()(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
		}
	}
}
