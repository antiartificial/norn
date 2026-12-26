package etcdstore

// A marker review is a historical verifier assertion, not approval, a plan
// download, proof of current containment, or an execution or release grant.
import (
	"context"
	"encoding/json"
	"reflect"
	"regexp"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalMarkerOutput struct {
	Name      string `json:"name"`
	Sensitive bool   `json:"sensitive"`
}

type ExternalRemovalMarkerReviewEvidence struct {
	PlanSHA256     string                        `json:"planSha256"`
	PlanJSONSHA256 string                        `json:"planJsonSha256"`
	MarkerIDSHA256 string                        `json:"markerIdSha256"`
	Outputs        []ExternalRemovalMarkerOutput `json:"outputs"`
}

type ExternalRemovalMarkerReview struct {
	SchemaVersion          string                              `json:"schemaVersion"`
	OperationID            string                              `json:"operationId"`
	CandidateID            string                              `json:"candidateId"`
	TargetID               string                              `json:"targetId"`
	Account                string                              `json:"account"`
	StateBackend           string                              `json:"stateBackend"`
	SourceCommit           string                              `json:"sourceCommit"`
	TerminalEvidenceSHA256 string                              `json:"terminalEvidenceSha256"`
	PostStateSHA256        string                              `json:"postStateSha256"`
	PostBackendVersionID   string                              `json:"postBackendVersionId"`
	PostLineage            string                              `json:"postLineage"`
	PostSerial             uint64                              `json:"postSerial"`
	FenceGeneration        int64                               `json:"fenceGeneration"`
	AuthorityEpoch         int64                               `json:"authorityEpoch"`
	Evidence               ExternalRemovalMarkerReviewEvidence `json:"evidence"`
	ReportedBy             string                              `json:"reportedBy"`
	RecordedAt             time.Time                           `json:"recordedAt"`
	AuthorizesApply        bool                                `json:"authorizesApply"`
	ReleasesFence          bool                                `json:"releasesFence"`
}

type externalRemovalMarkerReviewProof struct {
	Material  ExternalRemovalMarkerReview `json:"material"`
	Signature store.AcceptanceSignature   `json:"signature"`
}

var markerOutputName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,127}$`)

func validMarkerReviewEvidence(e ExternalRemovalMarkerReviewEvidence) bool {
	if !lifecycleSHA.MatchString(e.PlanSHA256) || !lifecycleSHA.MatchString(e.PlanJSONSHA256) ||
		!lifecycleSHA.MatchString(e.MarkerIDSHA256) || e.Outputs == nil || len(e.Outputs) > 256 {
		return false
	}
	for i, output := range e.Outputs {
		if !markerOutputName.MatchString(output.Name) || (i > 0 && e.Outputs[i-1].Name >= output.Name) {
			return false
		}
	}
	return true
}

func (s *V3OperationStore) externalRemovalMarkerReviewKey(candidateID string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-marker-reviews/" + candidateID
}

// ReadExternalRemovalMarkerReview verifies a signed historical assertion. It
// deliberately makes no claim about current fence ownership or backend state.
func (s *V3OperationStore) ReadExternalRemovalMarkerReview(ctx context.Context, operationID, candidateID string) (ExternalRemovalMarkerReview, error) {
	var zero ExternalRemovalMarkerReview
	if s == nil || !canonicalMarkerID(operationID) || !canonicalMarkerID(candidateID) || operationID == candidateID {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalMarkerReviewKey(candidateID))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof externalRemovalMarkerReviewProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil ||
		proof.Material.SchemaVersion != "norn.external-removal-marker-review/v1" || proof.Material.OperationID != operationID ||
		proof.Material.CandidateID != candidateID || !lifecycleTargetID.MatchString(proof.Material.TargetID) ||
		proof.Material.Account == "" || proof.Material.StateBackend == "" || !markerSourceCommit.MatchString(proof.Material.SourceCommit) ||
		!lifecycleSHA.MatchString(proof.Material.TerminalEvidenceSHA256) || !lifecycleSHA.MatchString(proof.Material.PostStateSHA256) ||
		proof.Material.PostBackendVersionID == "" || proof.Material.PostBackendVersionID == "null" || len(proof.Material.PostBackendVersionID) > 1024 ||
		!canonicalMarkerID(proof.Material.PostLineage) || proof.Material.PostSerial > 9007199254740991 ||
		proof.Material.FenceGeneration < 1 || proof.Material.AuthorityEpoch < 1 || !validMarkerReviewEvidence(proof.Material.Evidence) ||
		!validLifecycleDispatcher(proof.Material.ReportedBy) || proof.Material.RecordedAt.IsZero() || proof.Material.AuthorizesApply || proof.Material.ReleasesFence {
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

// RecordExternalRemovalMarkerReview records a verifier assertion only while
// the signed predecessor, candidate and reservation remain unchanged.
func (s *V3OperationStore) RecordExternalRemovalMarkerReview(ctx context.Context, operationID, candidateID, reporter string, evidence ExternalRemovalMarkerReviewEvidence) (ExternalRemovalMarkerReview, bool, error) {
	var zero ExternalRemovalMarkerReview
	if s == nil || !canonicalMarkerID(operationID) || !canonicalMarkerID(candidateID) || operationID == candidateID ||
		!validLifecycleDispatcher(reporter) || !validMarkerReviewEvidence(evidence) {
		return zero, false, operator.ErrInvalid
	}
	if prior, err := s.ReadExternalRemovalMarkerReview(ctx, operationID, candidateID); err == nil {
		if prior.ReportedBy != reporter || !reflect.DeepEqual(prior.Evidence, evidence) {
			return zero, false, ErrLifecycleReservationConflict
		}
		return prior, true, nil
	} else if err != ErrNotFound {
		return zero, false, err
	}
	request, err := s.ReadExternalRemovalMarkerRequest(ctx, operationID, candidateID)
	if err != nil {
		return zero, false, err
	}
	reservation, err := s.ReadLifecycleReservation(ctx, operationID)
	if err != nil {
		return zero, false, err
	}
	keys := []string{s.externalRemovalMarkerRequestKey(candidateID), s.lifecycleIntentKey(operationID), s.lifecyclePlanProofKey(operationID),
		s.lifecycleReservationKey(operationID), s.lifecycleEffectStartKey(operationID), s.externalRemovalTerminalKey(operationID),
		s.externalRemovalBackendKey(operationID), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(reservation.TargetID)}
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
	checkedRequest, err := s.ReadExternalRemovalMarkerRequest(ctx, operationID, candidateID)
	if err != nil || !reflect.DeepEqual(checkedRequest, request) {
		return zero, false, ErrLifecycleReservationConflict
	}
	checkedReservation, err := s.ReadLifecycleReservation(ctx, operationID)
	if err != nil || checkedReservation != reservation {
		return zero, false, ErrLifecycleReservationConflict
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
	if op.Action != operator.ReconcileExternal || op.Phase != operator.Planned || op.Plan == nil || target == nil || target.Provider != "digitalocean" ||
		target.ProviderAccount != reservation.Account || target.StateBackend != reservation.StateBackend ||
		op.TargetID != reservation.TargetID || target.TargetID != reservation.TargetID || request.TargetID != op.TargetID || request.SourceCommit != op.SourceCommit ||
		terminal.TargetID != op.TargetID || terminal.FenceGeneration != reservation.FenceGeneration || terminal.AuthorityEpoch != reservation.AuthorityEpoch || terminal.PlanDigest != op.Plan.Digest || terminal.ProtectedDestroyPerformed ||
		terminal.Evidence.TerminalEvidenceSHA256 != request.TerminalEvidenceSHA256 || terminal.Evidence.PostStateSHA256 != request.PostStateSHA256 ||
		terminal.Evidence.PostBackendVersionID != request.PostBackendVersionID || terminal.Evidence.PostLineage != request.PostLineage || terminal.Evidence.PostSerial != request.PostSerial ||
		backend.TargetID != op.TargetID || backend.FenceGeneration != reservation.FenceGeneration || backend.AuthorityEpoch != reservation.AuthorityEpoch || backend.PlanDigest != op.Plan.Digest ||
		backend.AuthorizesApply || backend.ReleasesFence || !backend.Evidence.BackendFenceHeld || backend.Evidence.BindingSHA256 != terminal.Evidence.BindingSHA256 ||
		backend.Evidence.TerminalEvidenceSHA256 != request.TerminalEvidenceSHA256 {
		return zero, false, ErrLifecycleReservationConflict
	}
	record := ExternalRemovalMarkerReview{SchemaVersion: "norn.external-removal-marker-review/v1", OperationID: operationID, CandidateID: candidateID,
		TargetID: request.TargetID, Account: reservation.Account, StateBackend: reservation.StateBackend, SourceCommit: request.SourceCommit,
		TerminalEvidenceSHA256: request.TerminalEvidenceSHA256, PostStateSHA256: request.PostStateSHA256, PostBackendVersionID: request.PostBackendVersionID,
		PostLineage: request.PostLineage, PostSerial: request.PostSerial, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch,
		Evidence: evidence, ReportedBy: reporter, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(record)
	if err != nil {
		return zero, false, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(externalRemovalMarkerReviewProof{Material: record, Signature: signature})
	if err != nil {
		return zero, false, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalMarkerReviewKey(candidateID)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalMarkerReviewKey(candidateID), string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		if prior, readErr := s.ReadExternalRemovalMarkerReview(ctx, operationID, candidateID); readErr == nil && prior.ReportedBy == reporter && reflect.DeepEqual(prior.Evidence, evidence) {
			return prior, true, nil
		}
		return zero, false, ErrLifecycleReservationConflict
	}
	return record, false, nil
}
