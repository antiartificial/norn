package etcdstore

// A terminal observation records independently verified post-state evidence.
// It is not a fence release, a provider capability, or proof of final cleanup.
// The internal write must be called only by a separately authenticated
// terminal verifier that collected the underlying state and provider facts.

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalTerminalEvidence struct {
	BindingSHA256            string                             `json:"bindingSha256"`
	PostLineage              string                             `json:"postLineage"`
	PostSerial               uint64                             `json:"postSerial"`
	PostVersion              int                                `json:"postVersion"`
	PostBackendVersionID     string                             `json:"postBackendVersionId"`
	PostStateSHA256          string                             `json:"postStateSha256"`
	FirstProviderZeroSHA256  string                             `json:"firstProviderZeroSha256"`
	SecondProviderZeroSHA256 string                             `json:"secondProviderZeroSha256"`
	TerminalEvidenceSHA256   string                             `json:"terminalEvidenceSha256"`
	ContractDisclosure       *ExternalRemovalContractDisclosure `json:"contractDisclosure,omitempty"`
}
type ExternalRemovalTerminalReceipt struct {
	SchemaVersion             string                          `json:"schemaVersion"`
	OperationID               string                          `json:"operationId"`
	TargetID                  string                          `json:"targetId"`
	FenceGeneration           int64                           `json:"fenceGeneration"`
	AuthorityEpoch            int64                           `json:"authorityEpoch"`
	PlanDigest                string                          `json:"planDigest"`
	StartPreflightSHA256      string                          `json:"startPreflightSha256"`
	Evidence                  ExternalRemovalTerminalEvidence `json:"evidence"`
	RecordedAt                time.Time                       `json:"recordedAt"`
	ProtectedDestroyPerformed bool                            `json:"protectedDestroyPerformed"`
}
type externalRemovalTerminalProof struct {
	Material  ExternalRemovalTerminalReceipt `json:"material"`
	Signature store.AcceptanceSignature      `json:"signature"`
}

func (s *V3OperationStore) externalRemovalTerminalKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-terminal/" + id
}

// RecordExternalRemovalTerminal captures the verifier's exact observation,
// while atomically pinning start, plan, target, fence and epoch. Only one can
// be committed; a lost reply may be resolved by readback, never by applying.
func (s *V3OperationStore) RecordExternalRemovalTerminal(ctx context.Context, id string, e ExternalRemovalTerminalEvidence) (ExternalRemovalTerminalReceipt, error) {
	var zero ExternalRemovalTerminalReceipt
	if s == nil || uuid.Validate(id) != nil || uuid.Validate(e.PostLineage) != nil || e.PostVersion < 1 ||
		e.PostBackendVersionID == "" || len(e.PostBackendVersionID) > 1024 ||
		!lifecycleSHA.MatchString(e.BindingSHA256) || !lifecycleSHA.MatchString(e.PostStateSHA256) ||
		!lifecycleSHA.MatchString(e.FirstProviderZeroSHA256) || !lifecycleSHA.MatchString(e.SecondProviderZeroSHA256) ||
		!lifecycleSHA.MatchString(e.TerminalEvidenceSHA256) || e.FirstProviderZeroSHA256 == e.SecondProviderZeroSHA256 {
		return zero, operator.ErrInvalid
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id), s.lifecycleEffectStartKey(id)}
	if e.ContractDisclosure != nil {
		keys = append(keys, s.externalRemovalApprovalRequestKey(id), s.externalRemovalApprovalKey(id))
	}
	readOps := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		readOps = append(readOps, clientv3.OpGet(key))
	}
	first, err := s.kv.Txn(ctx).Then(readOps...).Commit()
	if err != nil {
		return zero, err
	}
	if len(first.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for _, row := range first.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	operation, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	reservation, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	start, err := s.ReadExternalRemovalEffectStart(ctx, id)
	if err != nil {
		return zero, err
	}
	if e.ContractDisclosure != nil {
		request, requestErr := s.ReadExternalRemovalApprovalRequest(ctx, id)
		approval, approvalErr := s.ReadExternalRemovalApproval(ctx, id)
		if requestErr != nil || approvalErr != nil || request.ApprovalBindingSHA256 != approval.Evidence.ApprovalBindingSHA256 {
			return zero, ErrLifecycleReservationConflict
		}
		bound, bindingErr := request.Binding.canonicalDigest(approval.Evidence.OwnerApprovalSHA256)
		if bindingErr != nil || bound != start.BindingSHA256 || approval.Evidence.BindingSHA256 != bound ||
			validateExternalRemovalContractDisclosure(*e.ContractDisclosure, e, request.Binding.PlanJSONSHA256) != nil {
			return zero, ErrLifecycleReservationConflict
		}
	}
	if operation.Plan == nil || operation.Action != operator.ReconcileExternal || operation.Phase != operator.Planned ||
		operation.Plan.State.Serial == math.MaxUint64 || e.PostSerial != operation.Plan.State.Serial+1 ||
		e.PostLineage != operation.Plan.State.Lineage || e.PostStateSHA256 == operation.Plan.State.SnapshotSHA256 ||
		e.PostBackendVersionID == operation.Plan.State.BackendVersion || e.BindingSHA256 != start.BindingSHA256 ||
		start.TargetID != reservation.TargetID || start.PlanDigest != reservation.PlanDigest ||
		start.FenceGeneration != reservation.FenceGeneration || start.AuthorityEpoch != reservation.AuthorityEpoch {
		return zero, ErrLifecycleReservationConflict
	}
	extraKeys := []string{s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID)}
	readOps = readOps[:0]
	for _, key := range extraKeys {
		readOps = append(readOps, clientv3.OpGet(key))
	}
	second, err := s.kv.Txn(ctx).Then(readOps...).Commit()
	if err != nil {
		return zero, err
	}
	if len(second.Responses) != len(extraKeys) {
		return zero, ErrLifecycleReservationConflict
	}
	for _, row := range second.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	checked, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || checked != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if now.Before(start.RecordedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	receipt := ExternalRemovalTerminalReceipt{SchemaVersion: "norn.external-removal-terminal-receipt/v1", OperationID: id,
		TargetID: reservation.TargetID, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch,
		PlanDigest: reservation.PlanDigest, StartPreflightSHA256: start.PreflightSHA256, Evidence: e, RecordedAt: now,
		ProtectedDestroyPerformed: false}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	signed, err := json.Marshal(externalRemovalTerminalProof{Material: receipt, Signature: signature})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+len(extraKeys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", first.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	for i, key := range extraKeys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", second.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalTerminalKey(id)), "=", 0))
	committed, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalTerminalKey(id), string(signed))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !committed.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return receipt, nil
}

// ReadExternalRemovalTerminal returns signed historical evidence, including
// after an epoch change; it never implies that either fence was released.
func (s *V3OperationStore) ReadExternalRemovalTerminal(ctx context.Context, id string) (ExternalRemovalTerminalReceipt, error) {
	var zero ExternalRemovalTerminalReceipt
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalTerminalKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof externalRemovalTerminalProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-terminal-receipt/v1" ||
		proof.Material.OperationID != id || proof.Material.ProtectedDestroyPerformed || proof.Material.RecordedAt.IsZero() {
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
