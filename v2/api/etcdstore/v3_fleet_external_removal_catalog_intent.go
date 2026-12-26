package etcdstore

// Catalog install intents are inspector reports retained for recovery. They
// establish neither database identity nor permission to install or release.
import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalCatalogDatabase struct {
	Name             string `json:"name"`
	OID              uint32 `json:"oid"`
	SystemIdentifier string `json:"systemIdentifier"`
	Owner            string `json:"owner"`
}

type ExternalRemovalCatalogIntent struct {
	SchemaVersion         string                         `json:"schemaVersion"`
	OperationID           string                         `json:"operationId"`
	InstallAttemptID      string                         `json:"installAttemptId"`
	Backend               string                         `json:"backend"`
	BaseCatalogSHA256     string                         `json:"baseCatalogSHA256"`
	JournalCatalogSHA256  string                         `json:"journalCatalogSHA256"`
	SourceSHA256          string                         `json:"sourceSHA256"`
	ExtendedCatalogSHA256 string                         `json:"extendedCatalogSHA256"`
	WriterGeneration      int64                          `json:"writerGeneration"`
	JournalData           []json.RawMessage              `json:"journalData"`
	Database              ExternalRemovalCatalogDatabase `json:"database"`
	Active                bool                           `json:"active"`
	AuthorizesApply       bool                           `json:"authorizesApply"`
	AuthorizesRelease     bool                           `json:"authorizesRelease"`
}

func (v *ExternalRemovalCatalogIntent) UnmarshalJSON(raw []byte) error {
	if !exactDisclosureObject(raw, "schemaVersion", "operationId", "installAttemptId", "backend", "baseCatalogSHA256", "journalCatalogSHA256", "sourceSHA256", "extendedCatalogSHA256", "writerGeneration", "journalData", "database", "active", "authorizesApply", "authorizesRelease") {
		return operator.ErrInvalid
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || !exactDisclosureObject(fields["database"], "name", "oid", "systemIdentifier", "owner") {
		return operator.ErrInvalid
	}
	type plain ExternalRemovalCatalogIntent
	var p plain
	if json.Unmarshal(raw, &p) != nil {
		return operator.ErrInvalid
	}
	*v = ExternalRemovalCatalogIntent(p)
	return nil
}

var catalogSystemID = regexp.MustCompile(`^[0-9]{1,20}$`)

func validateCatalogIntent(id string, v ExternalRemovalCatalogIntent) bool {
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id || v.OperationID != id {
		return false
	}
	if attempt, err := uuid.Parse(v.InstallAttemptID); err != nil || attempt.String() != v.InstallAttemptID {
		return false
	}
	if v.SchemaVersion != "norn.external-removal-handoff-install-intent/v2" || v.Backend != "norn-work-fleet-state/staging/nyc3/terraform.tfstate" || v.WriterGeneration < 0 || v.Active || v.AuthorizesApply || v.AuthorizesRelease {
		return false
	}
	for _, hash := range []string{v.BaseCatalogSHA256, v.JournalCatalogSHA256, v.SourceSHA256, v.ExtendedCatalogSHA256} {
		if !lifecycleSHA.MatchString(hash) {
			return false
		}
	}
	d := v.Database
	if d.OID == 0 || !catalogSystemID.MatchString(d.SystemIdentifier) || !safeCatalogName(d.Name) || !safeCatalogName(d.Owner) {
		return false
	}
	names := []string{"external_removal_admission", "external_removal_preflight", "external_removal_started", "external_removal_completion"}
	if len(v.JournalData) != len(names) {
		return false
	}
	for i, item := range v.JournalData {
		var parts []json.RawMessage
		var name, hash string
		var count int64
		if json.Unmarshal(item, &parts) != nil || len(parts) != 3 || json.Unmarshal(parts[0], &name) != nil || string(parts[1]) == "null" || json.Unmarshal(parts[1], &count) != nil || json.Unmarshal(parts[2], &hash) != nil || name != names[i] || count < 0 || !lifecycleSHA.MatchString(hash) {
			return false
		}
	}
	return true
}
func safeCatalogName(v string) bool {
	if len(v) == 0 || len(v) > 256 {
		return false
	}
	return strings.IndexFunc(v, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

type ExternalRemovalCatalogIntentRequest struct {
	BindingSHA256 string                       `json:"bindingSha256"`
	Intent        ExternalRemovalCatalogIntent `json:"intent"`
}

func (v *ExternalRemovalCatalogIntentRequest) UnmarshalJSON(raw []byte) error {
	if !exactDisclosureObject(raw, "bindingSha256", "intent") {
		return operator.ErrInvalid
	}
	type plain ExternalRemovalCatalogIntentRequest
	var p plain
	if json.Unmarshal(raw, &p) != nil {
		return operator.ErrInvalid
	}
	*v = ExternalRemovalCatalogIntentRequest(p)
	return nil
}

type ExternalRemovalCatalogIntentRecord struct {
	SchemaVersion     string                       `json:"schemaVersion"`
	OperationID       string                       `json:"operationId"`
	Intent            ExternalRemovalCatalogIntent `json:"intent"`
	ReportedBy        string                       `json:"reportedBy"`
	RecordedAt        time.Time                    `json:"recordedAt"`
	AuthorizesApply   bool                         `json:"authorizesApply"`
	AuthorizesRelease bool                         `json:"authorizesRelease"`
}
type externalRemovalCatalogIntentProof struct {
	Material  ExternalRemovalCatalogIntentRecord `json:"material"`
	Signature store.AcceptanceSignature          `json:"signature"`
}

func (s *V3OperationStore) externalRemovalCatalogIntentKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-catalog-intent/" + id
}
func (s *V3OperationStore) RecordExternalRemovalCatalogIntent(ctx context.Context, id, inspector string, intent ExternalRemovalCatalogIntent) (ExternalRemovalCatalogIntentRecord, error) {
	var zero ExternalRemovalCatalogIntentRecord
	if s == nil || !validLifecycleDispatcher(inspector) || !validateCatalogIntent(id, intent) {
		return zero, operator.ErrInvalid
	}
	record := ExternalRemovalCatalogIntentRecord{SchemaVersion: "norn.external-removal-catalog-intent-record/v1", OperationID: id, Intent: intent, ReportedBy: inspector, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(record)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalCatalogIntentProof{Material: record, Signature: sig})
	if err != nil {
		return zero, err
	}
	key := s.externalRemovalCatalogIntentKey(id)
	result, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.CreateRevision(key), "=", 0)).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return record, nil
}
func (s *V3OperationStore) ReadExternalRemovalCatalogIntent(ctx context.Context, id string) (ExternalRemovalCatalogIntentRecord, error) {
	var zero ExternalRemovalCatalogIntentRecord
	if s == nil {
		return zero, operator.ErrInvalid
	}
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalCatalogIntentKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	var proof externalRemovalCatalogIntentProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-catalog-intent-record/v1" || proof.Material.OperationID != id || !validateCatalogIntent(id, proof.Material.Intent) || !validLifecycleDispatcher(proof.Material.ReportedBy) || proof.Material.RecordedAt.IsZero() || proof.Material.AuthorizesApply || proof.Material.AuthorizesRelease {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return proof.Material, nil
}
