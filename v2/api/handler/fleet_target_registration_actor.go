package handler

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"norn/v2/api/model"
	"norn/v2/api/store"
)

const targetRegistrationActorHeader = "X-Norn-Target-Registration-Actor"

func targetRegistrationActorDigest(actor store.OperationActor) string {
	sum := sha256.Sum256([]byte("norn.fleet-target-registration-actor/v1\x00" + actor.Issuer + "\x00" + actor.Subject))
	return hex.EncodeToString(sum[:])
}

// RegistrationActor uses the same backend-specific actor as registration itself.
func (s *FleetTargetRoutes) RegistrationActor(w http.ResponseWriter, r *http.Request) {
	principal, ok := requireTargetScope(w, r, ScopePlatformOperate, true)
	if !ok {
		return
	}
	if s == nil || s.backend == nil || s.backend.OperationStore() == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "operation_acceptance_unavailable", "durable signed operation acceptance is unavailable")
		return
	}
	actor, _, ok := s.backend.Actor(w, r, principal)
	if !ok {
		return
	}
	preventSensitiveResponseCaching(w)
	writeJSON(w, map[string]interface{}{"schemaVersion": "norn.fleet-target-registration-actor/v1", "actorSha256": targetRegistrationActorDigest(actor), "authorizesApply": false})
}

func targetRegistrationActorMatches(r *http.Request, actor store.OperationActor) bool {
	values := r.Header.Values(targetRegistrationActorHeader)
	if len(values) == 0 {
		return true
	}
	return len(values) == 1 && strings.TrimSpace(values[0]) == values[0] && values[0] == targetRegistrationActorDigest(actor)
}

func writeTargetAcceptance(w http.ResponseWriter, status int, operation model.Operation, actorBinding string) {
	if actorBinding == "" {
		writeJSONStatus(w, status, operation)
		return
	}
	raw, err := json.Marshal(operation)
	var projected map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &projected) != nil || projected == nil {
		http.Error(w, "registration accepted but its response could not be encoded", http.StatusServiceUnavailable)
		return
	}
	binding, err := json.Marshal(actorBinding)
	if err != nil {
		http.Error(w, "registration accepted but its response could not be encoded", http.StatusServiceUnavailable)
		return
	}
	projected["targetActorSha256"] = binding
	writeJSONStatus(w, status, projected)
}
