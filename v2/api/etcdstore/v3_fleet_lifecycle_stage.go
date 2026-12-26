package etcdstore

// An operator stage request is inert and durable. A dedicated verifier may
// claim it once; a claim is deliberately an unknown outcome until the stage's
// separately signed evidence is observed. A crash never causes blind replay.
import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalStageRequest struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	TargetID        string    `json:"targetId"`
	Stage           string    `json:"stage"`
	RequestedBy     string    `json:"requestedBy"`
	RequestedAt     time.Time `json:"requestedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type ExternalRemovalStageClaim struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	Stage           string    `json:"stage"`
	ClaimedBy       string    `json:"claimedBy"`
	ClaimedAt       time.Time `json:"claimedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type ExternalRemovalStageObservation struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	Stage           string    `json:"stage"`
	Code            string    `json:"code"`
	ReportedBy      string    `json:"reportedBy"`
	RecordedAt      time.Time `json:"recordedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}

// ExternalRemovalStageWait is a historical, non-authorizing observation made
// before a claim. It does not prove the current availability of a verifier.
type ExternalRemovalStageWait struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	Stage           string    `json:"stage"`
	Code            string    `json:"code"`
	ReportedBy      string    `json:"reportedBy"`
	RecordedAt      time.Time `json:"recordedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}

// ExternalRemovalStageProgress is a signed controller heartbeat. It does not
// assert that the broker accepted work or that an OpenTofu process is alive.
type ExternalRemovalStageProgress struct {
	SchemaVersion   string    `json:"schemaVersion"`
	OperationID     string    `json:"operationId"`
	Stage           string    `json:"stage"`
	ReportedBy      string    `json:"reportedBy"`
	RecordedAt      time.Time `json:"recordedAt"`
	AuthorizesApply bool      `json:"authorizesApply"`
}
type ExternalRemovalStageView struct {
	Request         ExternalRemovalStageRequest      `json:"request"`
	Claim           *ExternalRemovalStageClaim       `json:"claim,omitempty"`
	Observation     *ExternalRemovalStageObservation `json:"observation,omitempty"`
	WaitObservation *ExternalRemovalStageWait        `json:"waitObservation,omitempty"`
	Progress        *ExternalRemovalStageProgress    `json:"progress,omitempty"`
	ProgressRecent  bool                             `json:"progressRecent"`
	Status          string                           `json:"status"`
	AuthorizesApply bool                             `json:"authorizesApply"`
}
type externalRemovalStageProof struct {
	Material  ExternalRemovalStageRequest `json:"material"`
	Signature store.AcceptanceSignature   `json:"signature"`
}
type externalRemovalStageClaimProof struct {
	Material  ExternalRemovalStageClaim `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}
type externalRemovalStageObservationProof struct {
	Material  ExternalRemovalStageObservation `json:"material"`
	Signature store.AcceptanceSignature       `json:"signature"`
}
type externalRemovalStageWaitProof struct {
	Material  ExternalRemovalStageWait  `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

type externalRemovalStageProgressProof struct {
	Material  ExternalRemovalStageProgress `json:"material"`
	Signature store.AcceptanceSignature    `json:"signature"`
}

func validStageWaitCode(stage, code string) bool {
	if code == "implementation_unavailable" || code == "implementation_unconfirmed" {
		return true
	}
	return stage == "plan" && (code == "broker_auth_rejected" || code == "broker_credential_unavailable")
}

func validStageObservationCode(code string) bool {
	switch code {
	case "broker_auth_rejected", "broker_credential_unavailable", "broker_transport_unconfirmed", "broker_response_unconfirmed", "refresh_inputs_reported":
		return true
	}
	return false
}

func validExternalRemovalStage(stage string) bool {
	switch stage {
	case "plan", "reserve", "approval-request", "admit", "refresh-inputs":
		return true
	}
	return false
}
func (s *V3OperationStore) externalRemovalStageKey(id, stage string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-stages/" + id + "/" + stage
}
func (s *V3OperationStore) externalRemovalStageClaimKey(id, stage string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-stage-claims/" + id + "/" + stage
}
func (s *V3OperationStore) externalRemovalStageObservationKey(id, stage string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-stage-observations/" + id + "/" + stage
}
func (s *V3OperationStore) externalRemovalStageProgressKey(id, stage string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-stage-progress/" + id + "/" + stage
}
func (s *V3OperationStore) externalRemovalStageWaitKey(id, stage string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-stage-waits/" + id + "/" + stage
}

func (s *V3OperationStore) ReadExternalRemovalStage(ctx context.Context, id, stage string) (ExternalRemovalStageView, error) {
	var zero ExternalRemovalStageView
	if s == nil || uuid.Validate(id) != nil || !validExternalRemovalStage(stage) {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalStageKey(id, stage))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof externalRemovalStageProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-stage-request/v1" ||
		proof.Material.OperationID != id || proof.Material.Stage != stage || proof.Material.TargetID == "" || proof.Material.RequestedBy == "" ||
		proof.Material.RequestedAt.IsZero() || proof.Material.AuthorizesApply {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	view := ExternalRemovalStageView{Request: proof.Material, Status: "queued", AuthorizesApply: false}
	waits, err := s.kv.Get(ctx, s.externalRemovalStageWaitKey(id, stage))
	if err != nil {
		return zero, err
	}
	if len(waits.Kvs) > 1 {
		return zero, ErrLifecycleReservationConflict
	}
	if len(waits.Kvs) == 1 {
		var wait externalRemovalStageWaitProof
		if json.Unmarshal(waits.Kvs[0].Value, &wait) != nil || (stage != "admit" && stage != "refresh-inputs" && stage != "plan") ||
			wait.Material.SchemaVersion != "norn.external-removal-stage-wait/v1" || wait.Material.OperationID != id ||
			wait.Material.Stage != stage || !validStageWaitCode(stage, wait.Material.Code) || wait.Material.ReportedBy == "" ||
			wait.Material.RecordedAt.Before(proof.Material.RequestedAt) || wait.Material.AuthorizesApply {
			return zero, ErrLifecycleReservationConflict
		}
		raw, err = json.Marshal(wait.Material)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, wait.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		view.WaitObservation = &wait.Material
	}
	claims, err := s.kv.Get(ctx, s.externalRemovalStageClaimKey(id, stage))
	if err != nil {
		return zero, err
	}
	if len(claims.Kvs) > 1 {
		return zero, ErrLifecycleReservationConflict
	}
	if len(claims.Kvs) == 1 {
		var claim externalRemovalStageClaimProof
		if json.Unmarshal(claims.Kvs[0].Value, &claim) != nil || claim.Material.SchemaVersion != "norn.external-removal-stage-claim/v1" ||
			claim.Material.OperationID != id || claim.Material.Stage != stage || claim.Material.ClaimedBy == "" || claim.Material.ClaimedAt.Before(proof.Material.RequestedAt) || claim.Material.AuthorizesApply {
			return zero, ErrLifecycleReservationConflict
		}
		raw, err = json.Marshal(claim.Material)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, claim.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		view.Claim = &claim.Material
		view.Status = "dispatch_unconfirmed"
	}
	progressRows, err := s.kv.Get(ctx, s.externalRemovalStageProgressKey(id, stage))
	if err != nil {
		return zero, err
	}
	if len(progressRows.Kvs) > 1 {
		return zero, ErrLifecycleReservationConflict
	}
	if len(progressRows.Kvs) == 1 {
		var progress externalRemovalStageProgressProof
		if json.Unmarshal(progressRows.Kvs[0].Value, &progress) != nil || view.Claim == nil || stage != "plan" ||
			progress.Material.SchemaVersion != "norn.external-removal-stage-progress/v1" || progress.Material.OperationID != id ||
			progress.Material.Stage != stage || progress.Material.ReportedBy != view.Claim.ClaimedBy ||
			progress.Material.RecordedAt.Before(view.Claim.ClaimedAt) || progress.Material.AuthorizesApply {
			return zero, ErrLifecycleReservationConflict
		}
		raw, err = json.Marshal(progress.Material)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, progress.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		view.Progress = &progress.Material
		now := time.Now().UTC()
		view.ProgressRecent = !progress.Material.RecordedAt.After(now) && now.Sub(progress.Material.RecordedAt) <= 45*time.Second
	}
	observations, err := s.kv.Get(ctx, s.externalRemovalStageObservationKey(id, stage))
	if err != nil {
		return zero, err
	}
	if len(observations.Kvs) > 1 {
		return zero, ErrLifecycleReservationConflict
	}
	if len(observations.Kvs) == 1 {
		var observation externalRemovalStageObservationProof
		if json.Unmarshal(observations.Kvs[0].Value, &observation) != nil || view.Claim == nil ||
			observation.Material.SchemaVersion != "norn.external-removal-stage-observation/v1" || observation.Material.OperationID != id ||
			observation.Material.Stage != stage || !validStageObservationCode(observation.Material.Code) || (observation.Material.Code == "refresh_inputs_reported" && stage != "refresh-inputs") ||
			observation.Material.ReportedBy != view.Claim.ClaimedBy || observation.Material.RecordedAt.Before(view.Claim.ClaimedAt) || observation.Material.AuthorizesApply {
			return zero, ErrLifecycleReservationConflict
		}
		raw, err = json.Marshal(observation.Material)
		if err != nil {
			return zero, err
		}
		if err = s.signer.Verify(ctx, observation.Signature, raw); err != nil {
			return zero, &store.AcceptanceSignatureError{Err: err}
		}
		view.Observation = &observation.Material
	}
	// Only signed stage evidence can resolve a claim. Absence, unavailable
	// evidence, and a held claim are never interpreted as a failed dispatch.
	{
		observed := false
		switch stage {
		case "refresh-inputs":
			observed = view.Observation != nil && view.Observation.Code == "refresh_inputs_reported"
			err = nil
		case "plan":
			_, err = s.ReadFleetLifecyclePlanReview(ctx, id)
			observed = err == nil
		case "reserve":
			_, err = s.ReadLifecycleReservation(ctx, id)
			observed = err == nil
		case "approval-request":
			_, err = s.ReadExternalRemovalApprovalRequest(ctx, id)
			observed = err == nil
		case "admit":
			_, err = s.ReadExternalRemovalAdmission(ctx, id)
			observed = err == nil
		}
		if observed {
			view.Status = "evidence_recorded"
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			view.Status = "evidence_unconfirmed"
		}
	}
	return view, nil
}

// RecordExternalRemovalStageWait stores at most one latest bounded historical
// observation, without claiming work or asserting that a retry is safe.
func (s *V3OperationStore) RecordExternalRemovalStageWait(ctx context.Context, id, stage, verifier, code string) (ExternalRemovalStageView, error) {
	var zero ExternalRemovalStageView
	if s == nil || uuid.Validate(id) != nil || (stage != "admit" && stage != "refresh-inputs" && stage != "plan") || !validStageWaitCode(stage, code) || verifier == "" || strings.TrimSpace(verifier) != verifier || len(verifier) > 256 {
		return zero, operator.ErrInvalid
	}
	requestKey, claimKey, waitKey := s.externalRemovalStageKey(id, stage), s.externalRemovalStageClaimKey(id, stage), s.externalRemovalStageWaitKey(id, stage)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(claimKey), clientv3.OpGet(waitKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 3 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 0 || len(rows.Responses[2].GetResponseRange().Kvs) > 1 {
		return zero, ErrLifecycleReservationConflict
	}
	view, err := s.ReadExternalRemovalStage(ctx, id, stage)
	if err != nil {
		return zero, err
	}
	if view.Status != "queued" || view.Claim != nil {
		return zero, ErrLifecycleReservationConflict
	}
	if view.WaitObservation != nil && view.WaitObservation.Code == code {
		return view, nil
	}
	material := ExternalRemovalStageWait{SchemaVersion: "norn.external-removal-stage-wait/v1", OperationID: id, Stage: stage,
		Code: code, ReportedBy: verifier, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if material.RecordedAt.Before(view.Request.RequestedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(material)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	encoded, err := json.Marshal(externalRemovalStageWaitProof{Material: material, Signature: signature})
	if err != nil {
		return zero, err
	}
	compareWait := clientv3.Compare(clientv3.CreateRevision(waitKey), "=", 0)
	if len(rows.Responses[2].GetResponseRange().Kvs) == 1 {
		compareWait = clientv3.Compare(clientv3.ModRevision(waitKey), "=", rows.Responses[2].GetResponseRange().Kvs[0].ModRevision)
	}
	txn, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision),
		clientv3.Compare(clientv3.CreateRevision(claimKey), "=", 0), compareWait).Then(clientv3.OpPut(waitKey, string(encoded))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	view.WaitObservation = &material
	return view, nil
}

// RecordExternalRemovalStageProgress only records that the claiming controller
// is monitoring a broker request. It cannot authorize, retry, or prove effects.
func (s *V3OperationStore) RecordExternalRemovalStageProgress(ctx context.Context, id, stage, verifier string) (ExternalRemovalStageView, error) {
	var zero ExternalRemovalStageView
	if s == nil || uuid.Validate(id) != nil || stage != "plan" || verifier == "" || strings.TrimSpace(verifier) != verifier || len(verifier) > 256 {
		return zero, operator.ErrInvalid
	}
	requestKey, claimKey := s.externalRemovalStageKey(id, stage), s.externalRemovalStageClaimKey(id, stage)
	observationKey, progressKey := s.externalRemovalStageObservationKey(id, stage), s.externalRemovalStageProgressKey(id, stage)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(claimKey), clientv3.OpGet(observationKey), clientv3.OpGet(progressKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 4 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 1 || len(rows.Responses[2].GetResponseRange().Kvs) != 0 || len(rows.Responses[3].GetResponseRange().Kvs) > 1 {
		return zero, ErrLifecycleReservationConflict
	}
	view, err := s.ReadExternalRemovalStage(ctx, id, stage)
	if err != nil || view.Claim == nil || view.Claim.ClaimedBy != verifier || view.Observation != nil || view.Status != "dispatch_unconfirmed" {
		return zero, ErrLifecycleReservationConflict
	}
	material := ExternalRemovalStageProgress{SchemaVersion: "norn.external-removal-stage-progress/v1", OperationID: id, Stage: stage, ReportedBy: verifier, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if material.RecordedAt.Before(view.Claim.ClaimedAt) || (view.Progress != nil && material.RecordedAt.Before(view.Progress.RecordedAt)) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(material)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	encoded, err := json.Marshal(externalRemovalStageProgressProof{Material: material, Signature: signature})
	if err != nil {
		return zero, err
	}
	compareProgress := clientv3.Compare(clientv3.CreateRevision(progressKey), "=", 0)
	if len(rows.Responses[3].GetResponseRange().Kvs) == 1 {
		compareProgress = clientv3.Compare(clientv3.ModRevision(progressKey), "=", rows.Responses[3].GetResponseRange().Kvs[0].ModRevision)
	}
	txn, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.ModRevision(claimKey), "=", rows.Responses[1].GetResponseRange().Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(observationKey), "=", 0), compareProgress).Then(clientv3.OpPut(progressKey, string(encoded))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	view.Progress = &material
	view.ProgressRecent = true
	return view, nil
}

// RecordExternalRemovalStageObservation preserves a bounded diagnostic only.
// It cannot mark a stage safe to retry or assert that no effect occurred.
func (s *V3OperationStore) RecordExternalRemovalStageObservation(ctx context.Context, id, stage, verifier, code string) (ExternalRemovalStageView, error) {
	var zero ExternalRemovalStageView
	if s == nil || uuid.Validate(id) != nil || !validExternalRemovalStage(stage) || !validStageObservationCode(code) || (code == "refresh_inputs_reported" && stage != "refresh-inputs") || verifier == "" || strings.TrimSpace(verifier) != verifier || len(verifier) > 256 {
		return zero, operator.ErrInvalid
	}
	requestKey, claimKey := s.externalRemovalStageKey(id, stage), s.externalRemovalStageClaimKey(id, stage)
	rows, err := s.kv.Txn(ctx).Then(clientv3.OpGet(requestKey), clientv3.OpGet(claimKey)).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != 2 || len(rows.Responses[0].GetResponseRange().Kvs) != 1 || len(rows.Responses[1].GetResponseRange().Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	view, err := s.ReadExternalRemovalStage(ctx, id, stage)
	if err != nil || view.Claim == nil || view.Claim.ClaimedBy != verifier || view.Observation != nil {
		return zero, ErrLifecycleReservationConflict
	}
	material := ExternalRemovalStageObservation{SchemaVersion: "norn.external-removal-stage-observation/v1", OperationID: id, Stage: stage,
		Code: code, ReportedBy: verifier, RecordedAt: time.Now().UTC().Truncate(time.Microsecond)}
	if material.RecordedAt.Before(view.Claim.ClaimedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(material)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalStageObservationProof{Material: material, Signature: signature})
	if err != nil {
		return zero, err
	}
	key := s.externalRemovalStageObservationKey(id, stage)
	txn, err := s.kv.Txn(ctx).If(clientv3.Compare(clientv3.ModRevision(requestKey), "=", rows.Responses[0].GetResponseRange().Kvs[0].ModRevision),
		clientv3.Compare(clientv3.ModRevision(claimKey), "=", rows.Responses[1].GetResponseRange().Kvs[0].ModRevision),
		clientv3.Compare(clientv3.CreateRevision(key), "=", 0)).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	view.Observation = &material
	return view, nil
}

// stageReady verifies only prerequisites that the Norn authority can observe.
// The verifier still independently checks provider, state and approvals.
func (s *V3OperationStore) stageReady(ctx context.Context, id, stage string) (operator.Operation, error) {
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return op, err
	}
	if op.Action != operator.ReconcileExternal {
		return op, ErrLifecycleReservationConflict
	}
	switch stage {
	case "plan", "refresh-inputs":
		if op.Phase != operator.Requested || op.Plan != nil {
			return op, ErrLifecycleReservationConflict
		}
	case "reserve":
		if op.Phase != operator.Planned || op.Plan == nil {
			return op, ErrLifecycleReservationConflict
		}
		if _, err = s.ReadFleetLifecyclePlanReview(ctx, id); err != nil {
			return op, ErrLifecycleReservationConflict
		}
		if _, err = s.ReadLifecycleReservation(ctx, id); !errors.Is(err, ErrNotFound) {
			return op, ErrLifecycleReservationConflict
		}
	case "approval-request":
		if _, err = s.ReadLifecycleReservation(ctx, id); err != nil {
			return op, ErrLifecycleReservationConflict
		}
		if _, err = s.ReadExternalRemovalApprovalRequest(ctx, id); !errors.Is(err, ErrNotFound) {
			return op, ErrLifecycleReservationConflict
		}
	case "admit":
		if _, err = s.ReadLifecycleReservation(ctx, id); err != nil {
			return op, ErrLifecycleReservationConflict
		}
		request, err := s.ReadExternalRemovalApprovalRequest(ctx, id)
		if err != nil || !lifecycleSHA.MatchString(request.Binding.SpacesWriterKeySHA256) || !lifecycleSHA.MatchString(request.Binding.SourceManifestSHA256) {
			return op, ErrLifecycleReservationConflict
		}
		if _, err = s.ReadExternalRemovalAdmission(ctx, id); !errors.Is(err, ErrNotFound) {
			return op, ErrLifecycleReservationConflict
		}
	default:
		return op, operator.ErrInvalid
	}
	return op, nil
}

// stageSnapshot ties all authority inputs used by stageReady to a subsequent
// CAS, including absence of not-yet-created records.
func (s *V3OperationStore) stageSnapshot(ctx context.Context, id, stage string) (operator.Operation, []clientv3.Cmp, error) {
	var zero operator.Operation
	op, err := s.stageReady(ctx, id, stage)
	if err != nil {
		return zero, nil, err
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id),
		s.externalRemovalApprovalRequestKey(id), s.externalRemovalAdmissionKey(id), s.fleetTargetKey(op.TargetID),
		s.fleetTargetFenceKey(op.TargetID), s.fleetAuthorityEpochKey()}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, nil, err
	}
	if len(rows.Responses) != len(keys) {
		return zero, nil, ErrLifecycleReservationConflict
	}
	checked, err := s.stageReady(ctx, id, stage)
	if err != nil || checked.ID != op.ID || checked.TargetID != op.TargetID ||
		checked.Action != op.Action || checked.Phase != op.Phase || checked.Revision != op.Revision || checked.SourceCommit != op.SourceCommit {
		return zero, nil, ErrLifecycleReservationConflict
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+2)
	for i, key := range keys {
		row := rows.Responses[i].GetResponseRange().Kvs
		if len(row) == 0 {
			compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
		} else if len(row) == 1 {
			compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", row[0].ModRevision))
		} else {
			return zero, nil, ErrLifecycleReservationConflict
		}
	}
	return checked, compares, nil
}

func (s *V3OperationStore) RequestExternalRemovalStage(ctx context.Context, id, stage, actor string) (ExternalRemovalStageView, bool, error) {
	var zero ExternalRemovalStageView
	if s == nil || uuid.Validate(id) != nil || !validExternalRemovalStage(stage) || strings.TrimSpace(actor) != actor || actor == "" || len(actor) > 256 {
		return zero, false, operator.ErrInvalid
	}
	existing, err := s.ReadExternalRemovalStage(ctx, id, stage)
	if err == nil {
		return existing, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return zero, false, err
	}
	op, compares, err := s.stageSnapshot(ctx, id, stage)
	if err != nil {
		return zero, false, err
	}
	material := ExternalRemovalStageRequest{SchemaVersion: "norn.external-removal-stage-request/v1", OperationID: id, TargetID: op.TargetID,
		Stage: stage, RequestedBy: actor, RequestedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(material)
	if err != nil {
		return zero, false, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, false, err
	}
	proof, err := json.Marshal(externalRemovalStageProof{Material: material, Signature: sig})
	if err != nil {
		return zero, false, err
	}
	key := s.externalRemovalStageKey(id, stage)
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(key, string(proof))).Commit()
	if err != nil {
		return zero, false, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		existing, readErr := s.ReadExternalRemovalStage(ctx, id, stage)
		if readErr == nil {
			return existing, true, nil
		}
		return zero, false, ErrLifecycleReservationConflict
	}
	return ExternalRemovalStageView{Request: material, Status: "queued"}, false, nil
}

func (s *V3OperationStore) ClaimExternalRemovalStage(ctx context.Context, id, stage, verifier string) (ExternalRemovalStageView, error) {
	var zero ExternalRemovalStageView
	if s == nil || uuid.Validate(id) != nil || !validExternalRemovalStage(stage) || strings.TrimSpace(verifier) != verifier || verifier == "" || len(verifier) > 256 {
		return zero, operator.ErrInvalid
	}
	view, err := s.ReadExternalRemovalStage(ctx, id, stage)
	if err != nil {
		return zero, err
	}
	if view.Status != "queued" || view.Claim != nil {
		return zero, ErrLifecycleReservationConflict
	}
	_, compares, err := s.stageSnapshot(ctx, id, stage)
	if err != nil {
		return zero, err
	}
	key := s.externalRemovalStageKey(id, stage)
	rows, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrLifecycleReservationConflict
	}
	checked, err := s.ReadExternalRemovalStage(ctx, id, stage)
	if err != nil || checked.Status != "queued" || checked.Request != view.Request {
		return zero, ErrLifecycleReservationConflict
	}
	material := ExternalRemovalStageClaim{SchemaVersion: "norn.external-removal-stage-claim/v1", OperationID: id, Stage: stage, ClaimedBy: verifier, ClaimedAt: time.Now().UTC().Truncate(time.Microsecond)}
	raw, err := json.Marshal(material)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(externalRemovalStageClaimProof{Material: material, Signature: sig})
	if err != nil {
		return zero, err
	}
	claimKey := s.externalRemovalStageClaimKey(id, stage)
	compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Kvs[0].ModRevision), clientv3.Compare(clientv3.CreateRevision(claimKey), "=", 0))
	txn, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(claimKey, string(proof))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !txn.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	view.Claim = &material
	view.Status = "dispatch_unconfirmed"
	return view, nil
}

// ListExternalRemovalStages returns a bounded page of queued, signed requests.
// A cursor is an exact prior operation/stage selector, never an etcd key.
func (s *V3OperationStore) ListExternalRemovalStages(ctx context.Context, cursor string) ([]ExternalRemovalStageView, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/external-removal-stages/"
	start := prefix
	if cursor != "" {
		parts := strings.Split(cursor, "/")
		if len(parts) != 2 || uuid.Validate(parts[0]) != nil || !validExternalRemovalStage(parts[1]) {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(128))
	if err != nil {
		return nil, "", err
	}
	result := make([]ExternalRemovalStageView, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		selector := strings.TrimPrefix(string(row.Key), prefix)
		parts := strings.Split(selector, "/")
		if len(parts) != 2 || uuid.Validate(parts[0]) != nil || !validExternalRemovalStage(parts[1]) {
			return nil, "", ErrLifecycleReservationConflict
		}
		last = selector
		view, readErr := s.ReadExternalRemovalStage(ctx, parts[0], parts[1])
		if readErr != nil {
			return nil, "", readErr
		}
		if view.Status == "queued" {
			result = append(result, view)
		}
	}
	if !rows.More {
		last = ""
	}
	return result, last, nil
}
