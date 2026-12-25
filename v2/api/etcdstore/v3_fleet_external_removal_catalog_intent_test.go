package etcdstore

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"norn/v2/api/fleet/operator"
)

func catalogIntentFixture(t *testing.T, id string) ExternalRemovalCatalogIntent {
	t.Helper()
	hash := strings.Repeat("a", 64)
	raw := `{"schemaVersion":"norn.external-removal-handoff-install-intent/v2","operationId":"` + id + `","installAttemptId":"` + uuid.NewString() + `","backend":"norn-work-fleet-state/staging/nyc3/terraform.tfstate","baseCatalogSHA256":"` + hash + `","journalCatalogSHA256":"` + hash + `","sourceSHA256":"` + hash + `","extendedCatalogSHA256":"` + hash + `","writerGeneration":0,"journalData":[["external_removal_admission",0,"` + hash + `"],["external_removal_preflight",0,"` + hash + `"],["external_removal_started",0,"` + hash + `"],["external_removal_completion",0,"` + hash + `"]],"database":{"name":"staging","oid":1,"systemIdentifier":"123","owner":"installer"},"active":false,"authorizesApply":false,"authorizesRelease":false}`
	var intent ExternalRemovalCatalogIntent
	if err := json.Unmarshal([]byte(raw), &intent); err != nil {
		t.Fatal(err)
	}
	return intent
}

func TestExternalRemovalCatalogIntentValidation(t *testing.T) {
	id := uuid.NewString()
	intent := catalogIntentFixture(t, id)
	if !validateCatalogIntent(id, intent) {
		t.Fatal("valid fixture rejected")
	}
	raw, _ := json.Marshal(intent)
	for _, broken := range []string{
		strings.Replace(string(raw), `"active":false`, `"active":false,"active":true`, 1),
		strings.Replace(string(raw), `"authorizesRelease":false`, `"unknown":false`, 1),
		strings.Replace(string(raw), `"oid":1`, `"oid":1,"oid":2`, 1),
	} {
		var decoded ExternalRemovalCatalogIntent
		if json.Unmarshal([]byte(broken), &decoded) == nil {
			t.Fatalf("accepted malformed input %s", broken)
		}
	}
	stale := intent
	stale.SchemaVersion = "norn.external-removal-handoff-install-intent/v1"
	if validateCatalogIntent(id, stale) {
		t.Fatal("old intent accepted without v2 semantics")
	}
	stale = intent
	stale.InstallAttemptID = ""
	if validateCatalogIntent(id, stale) {
		t.Fatal("missing installation attempt accepted")
	}
	stale.InstallAttemptID = strings.ToUpper(uuid.NewString())
	if validateCatalogIntent(id, stale) {
		t.Fatal("noncanonical installation attempt accepted")
	}
	intent.AuthorizesRelease = true
	if validateCatalogIntent(id, intent) {
		t.Fatal("release authorization accepted")
	}
}

func TestExternalRemovalCatalogIntentSignedImmutableReadback(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	id := uuid.NewString()
	intent := catalogIntentFixture(t, id)
	record, err := h.s.RecordExternalRemovalCatalogIntent(h.ctx(), id, "inspector", intent)
	if err != nil {
		t.Fatal(err)
	}
	if record.AuthorizesApply || record.AuthorizesRelease {
		t.Fatal("record authorizes effect")
	}
	read, err := h.s.ReadExternalRemovalCatalogIntent(h.ctx(), id)
	if err != nil || read.ReportedBy != "inspector" {
		t.Fatalf("readback: %+v %v", read, err)
	}
	if _, err = h.s.RecordExternalRemovalCatalogIntent(h.ctx(), id, "inspector", intent); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err = h.s.ReadExternalRemovalCatalogIntent(h.ctx(), uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	intent.Active = true
	if _, err = h.s.RecordExternalRemovalCatalogIntent(h.ctx(), uuid.NewString(), "inspector", intent); !errors.Is(err, operator.ErrInvalid) {
		t.Fatalf("invalid: %v", err)
	}
	key := h.s.externalRemovalCatalogIntentKey(id)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil {
		t.Fatal(err)
	}
	var proof externalRemovalCatalogIntentProof
	if err = json.Unmarshal(rows.Kvs[0].Value, &proof); err != nil {
		t.Fatal(err)
	}
	proof.Material.ReportedBy = "different-inspector"
	raw, _ := json.Marshal(proof)
	if _, err = h.s.kv.Put(h.ctx(), key, string(raw)); err != nil {
		t.Fatal(err)
	}
	if _, err = h.s.ReadExternalRemovalCatalogIntent(h.ctx(), id); err == nil {
		t.Fatal("tampered signature accepted")
	}
}
