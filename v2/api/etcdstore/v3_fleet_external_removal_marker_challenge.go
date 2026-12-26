package etcdstore

// A marker challenge fixes exactly what a reviewer is asked to inspect. It
// is historical evidence and never constitutes approval or an effect grant.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalMarkerApprovalBinding struct {
	SchemaVersion string                      `json:"schemaVersion"`
	OperationID   string                      `json:"operationId"`
	CandidateID   string                      `json:"candidateId"`
	Review        ExternalRemovalMarkerReview `json:"review"`
}

type ExternalRemovalMarkerChallenge struct {
	SchemaVersion                        string                               `json:"schemaVersion"`
	Binding                              ExternalRemovalMarkerApprovalBinding `json:"binding"`
	BindingJSON                          string                               `json:"bindingJson"`
	BindingSHA256                        string                               `json:"bindingSha256"`
	RequestedBy                          string                               `json:"requestedBy"`
	RequestedAt                          time.Time                            `json:"requestedAt"`
	RequiresFreshStateVerification       bool                                 `json:"requiresFreshStateVerification"`
	RequiresFreshContainmentVerification bool                                 `json:"requiresFreshContainmentVerification"`
	Approved                             bool                                 `json:"approved"`
	AuthorizesApply                      bool                                 `json:"authorizesApply"`
	ReleasesFence                        bool                                 `json:"releasesFence"`
}

type externalRemovalMarkerChallengeProof struct {
	Material  ExternalRemovalMarkerChallenge `json:"material"`
	Signature store.AcceptanceSignature      `json:"signature"`
}

func (s *V3OperationStore) externalRemovalMarkerChallengeKey(candidate string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-marker-challenges/" + candidate
}

func (s *V3OperationStore) ReadExternalRemovalMarkerChallenge(ctx context.Context, operation, candidate string) (ExternalRemovalMarkerChallenge, error) {
	var zero ExternalRemovalMarkerChallenge
	if s == nil || !canonicalMarkerID(operation) || !canonicalMarkerID(candidate) || operation == candidate {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalMarkerChallengeKey(candidate))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof externalRemovalMarkerChallengeProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-marker-challenge/v1" ||
		proof.Material.Binding.SchemaVersion != "norn.external-removal-marker-approval-binding/v1" || proof.Material.Binding.OperationID != operation || proof.Material.Binding.CandidateID != candidate ||
		!validLifecycleDispatcher(proof.Material.RequestedBy) || proof.Material.RequestedAt.IsZero() || !proof.Material.RequiresFreshStateVerification ||
		!proof.Material.RequiresFreshContainmentVerification || proof.Material.Approved || proof.Material.AuthorizesApply || proof.Material.ReleasesFence {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	binding, err := json.Marshal(proof.Material.Binding)
	if err != nil {
		return zero, err
	}
	sum := sha256.Sum256(binding)
	if string(binding) != proof.Material.BindingJSON || hex.EncodeToString(sum[:]) != proof.Material.BindingSHA256 {
		return zero, ErrLifecycleReservationConflict
	}
	review, err := s.ReadExternalRemovalMarkerReview(ctx, operation, candidate)
	if err != nil {
		return zero, err
	}
	if !reflect.DeepEqual(review, proof.Material.Binding.Review) {
		return zero, ErrLifecycleReservationConflict
	}
	return proof.Material, nil
}

func (s *V3OperationStore) RequestExternalRemovalMarkerChallenge(ctx context.Context, operation, candidate, actor string) (ExternalRemovalMarkerChallenge, bool, error) {
	var zero ExternalRemovalMarkerChallenge
	if s == nil || !canonicalMarkerID(operation) || !canonicalMarkerID(candidate) || operation == candidate || !validLifecycleDispatcher(actor) {
		return zero, false, operator.ErrInvalid
	}
	if prior, err := s.ReadExternalRemovalMarkerChallenge(ctx, operation, candidate); err == nil {
		if prior.RequestedBy != actor {
			return zero, false, ErrLifecycleReservationConflict
		}
		return prior, true, nil
	} else if err != ErrNotFound {
		return zero, false, err
	}
	review, err := s.ReadExternalRemovalMarkerReview(ctx, operation, candidate)
	if err != nil {
		return zero, false, err
	}
	reservation, err := s.ReadLifecycleReservation(ctx, operation)
	if err != nil {
		return zero, false, err
	}
	keys := []string{s.externalRemovalMarkerReviewKey(candidate), s.externalRemovalMarkerRequestKey(candidate), s.lifecycleIntentKey(operation), s.lifecyclePlanProofKey(operation),
		s.lifecycleReservationKey(operation), s.lifecycleEffectStartKey(operation), s.externalRemovalTerminalKey(operation), s.externalRemovalBackendKey(operation),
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
	currentReview, err := s.ReadExternalRemovalMarkerReview(ctx, operation, candidate)
	if err != nil || !reflect.DeepEqual(currentReview, review) {
		return zero, false, ErrLifecycleReservationConflict
	}
	request, err := s.ReadExternalRemovalMarkerRequest(ctx, operation, candidate)
	if err != nil {
		return zero, false, err
	}
	currentReservation, err := s.ReadLifecycleReservation(ctx, operation)
	if err != nil || currentReservation != reservation {
		return zero, false, ErrLifecycleReservationConflict
	}
	op, err := s.GetFleetLifecycleIntent(ctx, operation)
	if err != nil {
		return zero, false, err
	}
	terminal, err := s.ReadExternalRemovalTerminal(ctx, operation)
	if err != nil {
		return zero, false, err
	}
	backend, err := s.ReadExternalRemovalBackend(ctx, operation)
	if err != nil {
		return zero, false, err
	}
	target, err := s.GetFleetTarget(ctx, reservation.TargetID)
	if err != nil {
		return zero, false, err
	}
	if op.Action != operator.ReconcileExternal || op.Phase != operator.Planned || op.Plan == nil || target == nil || target.Provider != "digitalocean" ||
		target.TargetID != reservation.TargetID || target.ProviderAccount != reservation.Account || target.StateBackend != reservation.StateBackend ||
		op.TargetID != reservation.TargetID || op.SourceCommit != request.SourceCommit || request.TargetID != op.TargetID ||
		review.TargetID != request.TargetID || review.SourceCommit != request.SourceCommit || review.Account != reservation.Account || review.StateBackend != reservation.StateBackend ||
		review.FenceGeneration != reservation.FenceGeneration || review.AuthorityEpoch != reservation.AuthorityEpoch ||
		review.TerminalEvidenceSHA256 != request.TerminalEvidenceSHA256 || review.PostStateSHA256 != request.PostStateSHA256 || review.PostBackendVersionID != request.PostBackendVersionID ||
		review.PostLineage != request.PostLineage || review.PostSerial != request.PostSerial || terminal.TargetID != op.TargetID || terminal.PlanDigest != op.Plan.Digest ||
		terminal.FenceGeneration != reservation.FenceGeneration || terminal.AuthorityEpoch != reservation.AuthorityEpoch || terminal.ProtectedDestroyPerformed ||
		terminal.Evidence.TerminalEvidenceSHA256 != request.TerminalEvidenceSHA256 || terminal.Evidence.PostStateSHA256 != request.PostStateSHA256 ||
		terminal.Evidence.PostBackendVersionID != request.PostBackendVersionID || terminal.Evidence.PostLineage != request.PostLineage || terminal.Evidence.PostSerial != request.PostSerial ||
		backend.TargetID != op.TargetID || backend.PlanDigest != op.Plan.Digest || backend.FenceGeneration != reservation.FenceGeneration || backend.AuthorityEpoch != reservation.AuthorityEpoch ||
		backend.AuthorizesApply || backend.ReleasesFence || !backend.Evidence.BackendFenceHeld || backend.Evidence.BindingSHA256 != terminal.Evidence.BindingSHA256 ||
		backend.Evidence.TerminalEvidenceSHA256 != request.TerminalEvidenceSHA256 {
		return zero, false, ErrLifecycleReservationConflict
	}
	binding := ExternalRemovalMarkerApprovalBinding{SchemaVersion: "norn.external-removal-marker-approval-binding/v1", OperationID: operation, CandidateID: candidate, Review: review}
	bindingRaw, err := json.Marshal(binding)
	if err != nil {
		return zero, false, err
	}
	sum := sha256.Sum256(bindingRaw)
	challenge := ExternalRemovalMarkerChallenge{SchemaVersion: "norn.external-removal-marker-challenge/v1", Binding: binding, BindingJSON: string(bindingRaw),
		BindingSHA256: hex.EncodeToString(sum[:]), RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond), RequiresFreshStateVerification: true, RequiresFreshContainmentVerification: true}
	raw, err := json.Marshal(challenge)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(externalRemovalMarkerChallengeProof{Material: challenge, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalMarkerChallengeKey(candidate)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalMarkerChallengeKey(candidate), string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		if prior, readErr := s.ReadExternalRemovalMarkerChallenge(ctx, operation, candidate); readErr == nil && prior.RequestedBy == actor {
			return prior, true, nil
		}
		return zero, false, ErrLifecycleReservationConflict
	}
	return challenge, false, nil
}
