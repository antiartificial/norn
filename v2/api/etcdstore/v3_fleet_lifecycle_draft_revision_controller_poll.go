package etcdstore

// The latest signed controller report is historical evidence of one poll
// sweep. It is not an executor health check, a lease, or an apply capability.
import (
	"context"
	"encoding/json"
	"errors"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type LifecycleDraftRevisionControllerPoll struct {
	SchemaVersion   string    `json:"schemaVersion"`
	Status          string    `json:"status"`
	ReportedBy      string    `json:"reportedBy"`
	RecordedAt      time.Time `json:"recordedAt"`
	AuthorizesPlan  bool      `json:"authorizesPlan"`
	AuthorizesApply bool      `json:"authorizesApply"`
	ReleasesFence   bool      `json:"releasesFence"`
}

type lifecycleDraftRevisionControllerPollProof struct {
	Material  LifecycleDraftRevisionControllerPoll `json:"material"`
	Signature store.AcceptanceSignature            `json:"signature"`
}

func (s *V3OperationStore) lifecycleDraftRevisionControllerPollKey() string {
	return s.prefix + "/v3/fleet-lifecycle/draft-revision-controller-poll/latest"
}

func validLifecycleDraftRevisionControllerPoll(v LifecycleDraftRevisionControllerPoll) bool {
	return v.SchemaVersion == "norn.fleet-lifecycle-draft-revision-controller-poll/v1" &&
		(v.Status == "poll_completed" || v.Status == "poll_incomplete" || v.Status == "poll_failed") && validLifecycleDispatcher(v.ReportedBy) &&
		!v.RecordedAt.IsZero() && !v.AuthorizesPlan && !v.AuthorizesApply && !v.ReleasesFence
}

func (s *V3OperationStore) ReadLifecycleDraftRevisionControllerPoll(ctx context.Context) (LifecycleDraftRevisionControllerPoll, error) {
	var zero LifecycleDraftRevisionControllerPoll
	if s == nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleDraftRevisionControllerPollKey())
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var proof lifecycleDraftRevisionControllerPollProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || !validLifecycleDraftRevisionControllerPoll(proof.Material) {
		return zero, ErrLifecycleIntentConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err := s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	return proof.Material, nil
}

func (s *V3OperationStore) RecordLifecycleDraftRevisionControllerPoll(ctx context.Context, actor, status string) (LifecycleDraftRevisionControllerPoll, error) {
	var zero LifecycleDraftRevisionControllerPoll
	if s == nil || !validLifecycleDispatcher(actor) || (status != "poll_completed" && status != "poll_incomplete" && status != "poll_failed") {
		return zero, operator.ErrInvalid
	}
	key := s.lifecycleDraftRevisionControllerPollKey()
	rows, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) > 1 {
		return zero, ErrLifecycleIntentConflict
	}
	var revision int64
	if len(rows.Kvs) == 1 {
		revision = rows.Kvs[0].ModRevision
		if _, err = s.ReadLifecycleDraftRevisionControllerPoll(ctx); err != nil && !errors.Is(err, ErrNotFound) {
			return zero, err
		}
	}
	value := LifecycleDraftRevisionControllerPoll{SchemaVersion: "norn.fleet-lifecycle-draft-revision-controller-poll/v1", Status: status,
		ReportedBy: actor, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(value)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleDraftRevisionControllerPollProof{Material: value, Signature: signature})
	if err != nil {
		return zero, err
	}
	tx, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(key), "=", revision)).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !tx.Succeeded {
		return zero, ErrLifecycleIntentConflict
	}
	return value, nil
}
