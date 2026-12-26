package etcdstore

// A lifecycle reservation holds the existing target fence. This is internal
// plumbing, not an effect grant. Its dedicated verifier route is default-off;
// release remains unavailable until independent recovery evidence exists.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

const lifecycleReservationKind = "external-removal-lifecycle-v1"

var ErrLifecycleReservationConflict = errors.New("lifecycle reservation conflicts with current authority, target or fence")

type LifecycleReservation struct {
	SchemaVersion   string `json:"schemaVersion"`
	OperationID     string `json:"operationId"`
	TargetID        string `json:"targetId"`
	Account         string `json:"account"`
	StateBackend    string `json:"stateBackend"`
	PlanDigest      string `json:"planDigest"`
	SourceCommit    string `json:"sourceCommit"`
	NonceSHA256     string `json:"nonceSha256"`
	FenceGeneration int64  `json:"fenceGeneration"`
	AuthorityEpoch  int64  `json:"authorityEpoch"`
}
type lifecycleReservationProof struct {
	Material  LifecycleReservation      `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) lifecycleReservationKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/reservations/" + id
}

// ReserveExternalRemovalFence requires an already signed immutable lifecycle
// plan. It holds the target fence indefinitely, including after a caller crash
// or epoch change. It never grants permission to execute the saved plan.
func (s *V3OperationStore) ReserveExternalRemovalFence(ctx context.Context, id string) (LifecycleReservation, error) {
	var zero LifecycleReservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	opKey, proofKey, reservationKey := s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id)
	opRows, err := s.kv.Get(ctx, opKey)
	if err != nil {
		return zero, err
	}
	planRows, err := s.kv.Get(ctx, proofKey)
	if err != nil {
		return zero, err
	}
	if len(opRows.Kvs) != 1 || len(planRows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if op.Phase != operator.Planned || op.Action != operator.ReconcileExternal || op.Plan == nil {
		return zero, ErrLifecycleReservationConflict
	}
	if _, err = s.ReadFleetLifecyclePlanReview(ctx, id); err != nil {
		return zero, ErrLifecycleReservationConflict
	}
	targetKey := s.fleetTargetKey(op.TargetID)
	targetRows, err := s.kv.Get(ctx, targetKey)
	if err != nil {
		return zero, err
	}
	if len(targetRows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	target, err := s.GetFleetTarget(ctx, op.TargetID)
	if err != nil {
		return zero, err
	}
	if target == nil || target.Provider != "digitalocean" || target.ProviderAccount != op.Plan.Account || target.StateBackend == "" {
		return zero, ErrLifecycleReservationConflict
	}
	fence, fenceRev, err := s.GetFleetTargetFence(ctx, op.TargetID)
	if err != nil {
		return zero, err
	}
	epoch, epochRev, err := s.fleetAuthorityEpochWithRevision(ctx)
	if err != nil {
		return zero, err
	}
	if fence.Held || fence.HolderKind != "" || fence.HolderPlanID != "" || fence.HolderNonceSHA256 != "" || epoch <= 0 || fence.Generation < 0 || fence.Generation == math.MaxInt64 || fence.Revision < 0 || fence.Revision == math.MaxInt64 {
		return zero, ErrLifecycleReservationConflict
	}
	nonce := make([]byte, 32)
	if _, err = rand.Read(nonce); err != nil {
		return zero, err
	}
	material := LifecycleReservation{SchemaVersion: "norn.fleet-lifecycle-reservation/v1", OperationID: id, TargetID: op.TargetID, Account: target.ProviderAccount, StateBackend: target.StateBackend, PlanDigest: op.Plan.Digest, SourceCommit: op.SourceCommit, NonceSHA256: hex.EncodeToString(nonce), FenceGeneration: fence.Generation + 1, AuthorityEpoch: epoch}
	raw, err := json.Marshal(material)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleReservationProof{Material: material, Signature: signature})
	if err != nil {
		return zero, err
	}
	fence, err = lifecycle.DecideAcquire(fence, id, material.NonceSHA256, op.CreatedAt, epoch)
	if err != nil {
		return zero, err
	}
	fence.HolderKind = lifecycleReservationKind
	fenceRaw, err := json.Marshal(fleetTargetFenceRecord(fence))
	if err != nil {
		return zero, err
	}
	committed, err := s.kv.Txn(ctx).If(
		clientv3.Compare(clientv3.ModRevision(opKey), "=", opRows.Kvs[0].ModRevision),
		clientv3.Compare(clientv3.ModRevision(proofKey), "=", planRows.Kvs[0].ModRevision),
		clientv3.Compare(clientv3.ModRevision(targetKey), "=", targetRows.Kvs[0].ModRevision),
		clientv3.Compare(clientv3.ModRevision(s.fleetTargetFenceKey(op.TargetID)), "=", fenceRev),
		clientv3.Compare(clientv3.ModRevision(s.fleetAuthorityEpochKey()), "=", epochRev),
		clientv3.Compare(clientv3.CreateRevision(reservationKey), "=", 0),
	).Then(clientv3.OpPut(s.fleetTargetFenceKey(op.TargetID), string(fenceRaw)), clientv3.OpPut(reservationKey, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !committed.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return material, nil
}

// ReadLifecycleReservation verifies the signed reservation and current fence.
// A read is not atomic with a later write and does not authorize an effect.
func (s *V3OperationStore) ReadLifecycleReservation(ctx context.Context, id string) (LifecycleReservation, error) {
	var zero LifecycleReservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.lifecycleReservationKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof lifecycleReservationProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.fleet-lifecycle-reservation/v1" || proof.Material.OperationID != id {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	m := proof.Material
	if op.Phase != operator.Planned || op.Action != operator.ReconcileExternal || op.Plan == nil || op.TargetID != m.TargetID || op.Plan.Account != m.Account || op.Plan.Digest != m.PlanDigest || op.SourceCommit != m.SourceCommit {
		return zero, ErrLifecycleReservationConflict
	}
	target, err := s.GetFleetTarget(ctx, m.TargetID)
	if err != nil {
		return zero, err
	}
	fence, _, err := s.GetFleetTargetFence(ctx, m.TargetID)
	if err != nil {
		return zero, err
	}
	epoch, err := s.FleetAuthorityEpoch(ctx)
	if err != nil {
		return zero, err
	}
	if target == nil || target.Provider != "digitalocean" || target.ProviderAccount != m.Account || target.StateBackend != m.StateBackend || !fence.Held || fence.HolderKind != lifecycleReservationKind || fence.HolderPlanID != id || fence.HolderNonceSHA256 != m.NonceSHA256 || fence.Generation != m.FenceGeneration || fence.AuthorityEpoch != m.AuthorityEpoch || epoch != m.AuthorityEpoch {
		return zero, ErrLifecycleReservationConflict
	}
	return m, nil
}
