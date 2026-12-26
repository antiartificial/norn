package etcdstore

// Marker cleanup requests are inert, signed candidate identities. They do not
// create a lifecycle action, approve a plan, dispatch an effect, or release a
// fence. A future verifier must independently establish current state and a
// separate protected approval before any cleanup execution can be considered.
import (
	"context"
	"encoding/json"
	"regexp"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalMarkerRequest struct {
	SchemaVersion          string    `json:"schemaVersion"`
	OperationID            string    `json:"operationId"`
	CandidateID            string    `json:"candidateId"`
	TargetID               string    `json:"targetId"`
	SourceCommit           string    `json:"sourceCommit"`
	TerminalEvidenceSHA256 string    `json:"terminalEvidenceSha256"`
	PostStateSHA256        string    `json:"postStateSha256"`
	PostBackendVersionID   string    `json:"postBackendVersionId"`
	PostLineage            string    `json:"postLineage"`
	PostSerial             uint64    `json:"postSerial"`
	RequestedBy            string    `json:"requestedBy"`
	RequestedAt            time.Time `json:"requestedAt"`
	AuthorizesApply        bool      `json:"authorizesApply"`
	ReleasesFence          bool      `json:"releasesFence"`
}

type externalRemovalMarkerRequestProof struct {
	Material  ExternalRemovalMarkerRequest `json:"material"`
	Signature store.AcceptanceSignature    `json:"signature"`
}

var markerSourceCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func canonicalMarkerID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

func (s *V3OperationStore) externalRemovalMarkerRequestKey(candidateID string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-marker-requests/" + candidateID
}

// ReadExternalRemovalMarkerRequest returns historical signed intent. It does
// not assert that the historical backend version or either fence is current.
func (s *V3OperationStore) ReadExternalRemovalMarkerRequest(ctx context.Context, operationID, candidateID string) (ExternalRemovalMarkerRequest, error) {
	var zero ExternalRemovalMarkerRequest
	if s == nil || !canonicalMarkerID(operationID) || !canonicalMarkerID(candidateID) || candidateID == operationID {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalMarkerRequestKey(candidateID))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof externalRemovalMarkerRequestProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil ||
		proof.Material.SchemaVersion != "norn.external-removal-marker-request/v1" || proof.Material.OperationID != operationID ||
		proof.Material.CandidateID != candidateID || !lifecycleTargetID.MatchString(proof.Material.TargetID) ||
		!validLifecycleDispatcher(proof.Material.RequestedBy) || proof.Material.RequestedAt.IsZero() ||
		!markerSourceCommit.MatchString(proof.Material.SourceCommit) || !lifecycleSHA.MatchString(proof.Material.TerminalEvidenceSHA256) ||
		!lifecycleSHA.MatchString(proof.Material.PostStateSHA256) || !canonicalMarkerID(proof.Material.PostLineage) ||
		proof.Material.PostBackendVersionID == "" || proof.Material.PostBackendVersionID == "null" || len(proof.Material.PostBackendVersionID) > 1024 ||
		proof.Material.PostSerial > 9007199254740991 ||
		proof.Material.AuthorizesApply || proof.Material.ReleasesFence {
		return zero, ErrLifecycleReservationConflict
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

// RequestExternalRemovalMarkerPlan records an operator's inert candidate ID
// against the signed predecessor terminal. Exact replay is read-only.
func (s *V3OperationStore) RequestExternalRemovalMarkerPlan(ctx context.Context, operationID, candidateID, actor string) (ExternalRemovalMarkerRequest, bool, error) {
	var zero ExternalRemovalMarkerRequest
	if s == nil || !canonicalMarkerID(operationID) || !canonicalMarkerID(candidateID) || candidateID == operationID || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	if prior, err := s.ReadExternalRemovalMarkerRequest(ctx, operationID, candidateID); err == nil {
		if prior.RequestedBy != actor {
			return zero, false, ErrLifecycleReservationConflict
		}
		return prior, true, nil
	} else if err != ErrNotFound {
		return zero, false, err
	}
	reservation, err := s.ReadLifecycleReservation(ctx, operationID)
	if err != nil {
		return zero, false, err
	}
	keys := []string{s.lifecycleIntentKey(operationID), s.lifecyclePlanProofKey(operationID), s.lifecycleReservationKey(operationID),
		s.lifecycleEffectStartKey(operationID), s.externalRemovalTerminalKey(operationID), s.externalRemovalBackendKey(operationID),
		s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, false, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, false, ErrLifecycleReservationConflict
	}
	for _, row := range snapshot.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, false, ErrLifecycleReservationConflict
		}
	}
	op, err := s.GetFleetLifecycleIntent(ctx, operationID)
	if err != nil {
		return zero, false, err
	}
	terminal, err := s.ReadExternalRemovalTerminal(ctx, operationID)
	if err != nil {
		return zero, false, err
	}
	backend, err := s.ReadExternalRemovalBackend(ctx, operationID)
	if err != nil {
		return zero, false, err
	}
	target, err := s.GetFleetTarget(ctx, reservation.TargetID)
	if err != nil {
		return zero, false, err
	}
	checked, err := s.ReadLifecycleReservation(ctx, operationID)
	if err != nil || checked != reservation || op.Action != operator.ReconcileExternal || op.Phase != operator.Planned ||
		op.Plan == nil || target == nil || target.TargetID != op.TargetID || op.TargetID != reservation.TargetID || terminal.OperationID != operationID || terminal.TargetID != op.TargetID ||
		terminal.ProtectedDestroyPerformed || terminal.FenceGeneration != reservation.FenceGeneration || terminal.AuthorityEpoch != reservation.AuthorityEpoch ||
		terminal.PlanDigest != op.Plan.Digest || terminal.Evidence.PostBackendVersionID == "null" || !canonicalMarkerID(terminal.Evidence.PostLineage) ||
		backend.OperationID != operationID || backend.TargetID != op.TargetID || backend.ReleasesFence || backend.AuthorizesApply ||
		backend.FenceGeneration != reservation.FenceGeneration || backend.AuthorityEpoch != reservation.AuthorityEpoch || backend.PlanDigest != op.Plan.Digest ||
		!backend.Evidence.BackendFenceHeld || backend.Evidence.BindingSHA256 != terminal.Evidence.BindingSHA256 ||
		backend.Evidence.TerminalEvidenceSHA256 != terminal.Evidence.TerminalEvidenceSHA256 {
		return zero, false, ErrLifecycleReservationConflict
	}
	record := ExternalRemovalMarkerRequest{SchemaVersion: "norn.external-removal-marker-request/v1", OperationID: operationID,
		CandidateID: candidateID, TargetID: op.TargetID, SourceCommit: op.SourceCommit,
		TerminalEvidenceSHA256: terminal.Evidence.TerminalEvidenceSHA256, PostStateSHA256: terminal.Evidence.PostStateSHA256,
		PostBackendVersionID: terminal.Evidence.PostBackendVersionID, PostLineage: terminal.Evidence.PostLineage,
		PostSerial: terminal.Evidence.PostSerial, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(record)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(externalRemovalMarkerRequestProof{Material: record, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalMarkerRequestKey(candidateID)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalMarkerRequestKey(candidateID), string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		if prior, readErr := s.ReadExternalRemovalMarkerRequest(ctx, operationID, candidateID); readErr == nil && prior.RequestedBy == actor {
			return prior, true, nil
		}
		return zero, false, ErrLifecycleReservationConflict
	}
	return record, false, nil
}
