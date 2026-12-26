package etcdstore

// Containment detail is a separate signed extension bound to the exact legacy
// diagnostic. Older authorities can still verify and serve the primary proof.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleExecutionPreflightDetail struct {
	SchemaVersion     string    `json:"schemaVersion"`
	OperationID       string    `json:"operationId"`
	Code              string    `json:"code"`
	ObservationSHA256 string    `json:"observationSha256"`
	ReportedBy        string    `json:"reportedBy"`
	RecordedAt        time.Time `json:"recordedAt"`
	AuthorizesApply   bool      `json:"authorizesApply"`
}

type lifecycleExecutionPreflightDetailProof struct {
	Material  LifecycleExecutionPreflightDetail `json:"material"`
	Signature store.AcceptanceSignature         `json:"signature"`
}

func lifecyclePreflightDetailBase(code string) string {
	switch code {
	case "containment_unavailable", "containment_unconfirmed":
		return "isolation_unconfirmed"
	case "load_balancer_vpc_unknown", "load_balancer_vpc_protected":
		return "protected_scope_unconfirmed"
	default:
		return ""
	}
}

func (s *V3OperationStore) lifecycleExecutionPreflightDetailKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/execution-preflight-details/" + id
}

func lifecyclePreflightDigest(v LifecycleExecutionPreflightObservation) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// ReadLifecycleExecutionPreflightDetail verifies an extension against the
// exact signed primary observation. Stale details left by older writers are
// ignored; malformed or tampered details fail closed.
func (s *V3OperationStore) ReadLifecycleExecutionPreflightDetail(ctx context.Context, id string, expected LifecycleExecutionPreflightObservation) (LifecycleExecutionPreflightDetail, error) {
	var zero LifecycleExecutionPreflightDetail
	if s == nil || uuid.Validate(id) != nil || expected.OperationID != id {
		return zero, operator.ErrInvalid
	}
	primaryKey, detailKey := s.lifecycleExecutionPreflightKey(id), s.lifecycleExecutionPreflightDetailKey(id)
	snapshot, err := s.kv.Txn(ctx).Then(clientv3.OpGet(primaryKey), clientv3.OpGet(detailKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != 2 || len(snapshot.Responses[0].GetResponseRange().Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	items := snapshot.Responses[1].GetResponseRange().Kvs
	if len(items) == 0 {
		return zero, ErrNotFound
	}
	if len(items) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleExecutionPreflightDetailProof
	if json.Unmarshal(items[0].Value, &proof) != nil {
		return zero, ErrLifecycleIntentConflict
	}
	detail := proof.Material
	if detail.SchemaVersion != "norn.fleet-lifecycle-execution-preflight-detail/v1" || detail.OperationID != id ||
		lifecyclePreflightDetailBase(detail.Code) == "" || !lifecycleSHA.MatchString(detail.ObservationSHA256) ||
		!validLifecycleDispatcher(detail.ReportedBy) || detail.RecordedAt.IsZero() || detail.AuthorizesApply {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	// Both records must have been committed by the same etcd transaction.
	// This also rejects an old writer's byte-identical primary replacement.
	if items[0].ModRevision != snapshot.Responses[0].GetResponseRange().Kvs[0].ModRevision {
		return zero, ErrNotFound
	}
	current, err := s.ReadLifecycleExecutionPreflight(ctx, id)
	if err != nil {
		return zero, err
	}
	if current != expected {
		return zero, ErrLifecycleIntentConflict
	}
	digest, err := lifecyclePreflightDigest(expected)
	if err != nil {
		return zero, err
	}
	if expected.Code != lifecyclePreflightDetailBase(detail.Code) || detail.ObservationSHA256 != digest || detail.ReportedBy != expected.ReportedBy || !detail.RecordedAt.Equal(expected.RecordedAt) {
		return zero, ErrNotFound
	}
	check, err := s.kv.Txn(ctx).If(
		clientv3.Compare(clientv3.ModRevision(primaryKey), "=", snapshot.Responses[0].GetResponseRange().Kvs[0].ModRevision),
		clientv3.Compare(clientv3.ModRevision(detailKey), "=", items[0].ModRevision),
	).Then(clientv3.OpGet(primaryKey)).Commit()
	if err != nil {
		return zero, err
	}
	if !check.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return detail, nil
}
