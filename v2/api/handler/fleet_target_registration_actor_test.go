package handler

import (
	"net/http/httptest"
	"testing"
)

func TestTargetRegistrationBindingUsesExactEtcdAcceptanceActor(t *testing.T) {
	backend := &etcdFleetTargetBackend{}
	principal := AccessPrincipal{Source: AccessPrincipalSourceManagedToken, TokenID: "token-one", DeviceID: "same-device", Scopes: []string{ScopePlatformOperate}}
	r := httptest.NewRequest("POST", "/api/v1/fleet/targets", nil)
	actor, _, ok := backend.Actor(httptest.NewRecorder(), r, principal)
	if !ok {
		t.Fatal("managed actor rejected")
	}
	first := targetRegistrationActorDigest(actor)
	principal.TokenID = "token-two"
	actor, _, ok = backend.Actor(httptest.NewRecorder(), r, principal)
	if !ok || targetRegistrationActorDigest(actor) == first {
		t.Fatal("token-specific registration identities were collapsed")
	}
	principal.CI = &CIIdentity{}
	if _, _, ok := backend.Actor(httptest.NewRecorder(), r, principal); ok {
		t.Fatal("CI actor accepted")
	}
}
