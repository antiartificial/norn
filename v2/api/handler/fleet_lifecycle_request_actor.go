package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"norn/v2/api/store"
)

const lifecycleRequestActorHeader = "X-Norn-Lifecycle-Request-Actor"

// lifecycleRequestActor must match the identity used by the acceptance store.
// The digest is an opaque retry precondition, not an authentication credential.
func lifecycleRequestActor(principal AccessPrincipal) (store.OperationActor, bool) {
	if principal.Source != AccessPrincipalSourceManagedToken || principal.TokenID == "" || principal.CI != nil {
		return store.OperationActor{}, false
	}
	actor := store.OperationActor{Issuer: "norn://managed-token", Subject: principal.TokenID}
	if principal.DeviceID != "" {
		actor = store.OperationActor{Issuer: "norn://managed-device", Subject: principal.DeviceID}
	}
	return actor, true
}

func lifecycleRequestActorDigest(actor store.OperationActor) string {
	sum := sha256.Sum256([]byte("norn.fleet-lifecycle-request-actor/v1\x00" + actor.Issuer + "\x00" + actor.Subject))
	return hex.EncodeToString(sum[:])
}

// FleetLifecycleRequestActor returns only the caller's non-authorizing retry binding.
func FleetLifecycleRequestActor() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		actor, ok := lifecycleRequestActor(principal)
		if !ok {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, map[string]interface{}{"schemaVersion": "norn.fleet-lifecycle-request-actor/v1", "actorSha256": lifecycleRequestActorDigest(actor), "authorizesApply": false})
	}
}

func lifecycleRequestActorMatches(r *http.Request, actor store.OperationActor) bool {
	values := r.Header.Values(lifecycleRequestActorHeader)
	if len(values) == 0 {
		return true
	} // Existing clients do not send a precondition.
	return len(values) == 1 && strings.TrimSpace(values[0]) == values[0] && values[0] == lifecycleRequestActorDigest(actor)
}
