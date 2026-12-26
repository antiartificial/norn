package etcdstore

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

// LifecycleWorkloadEvidence is supplied only by the dedicated application
// verifier. No URL, application data or credential is retained here.
type LifecycleWorkloadEvidence struct {
	OperationID            string    `json:"operationId"`
	TargetID               string    `json:"targetId"`
	PlanDigest             string    `json:"planDigest"`
	PostStateSHA256        string    `json:"postStateSha256"`
	TerminalEvidenceSHA256 string    `json:"terminalEvidenceSha256"`
	ContractSHA256         string    `json:"contractSha256"`
	ObservationSHA256      string    `json:"observationSha256"`
	NonceSHA256            string    `json:"nonceSha256"`
	ResponseSHA256         string    `json:"responseSha256"`
	ObservedAt             time.Time `json:"observedAt"`
}

// The observation is historical and cannot advance the operation or release a fence.
type LifecycleWorkloadObservation struct {
	LifecycleWorkloadEvidence
	SchemaVersion               string    `json:"schemaVersion"`
	RecordedAt                  time.Time `json:"recordedAt"`
	ApplicationRequestVerified  bool      `json:"applicationRequestVerified"`
	CurrentReadinessEstablished bool      `json:"currentReadinessEstablished"`
	AuthorizesApply             bool      `json:"authorizesApply"`
	ReleasesFence               bool      `json:"releasesFence"`
}

const workloadObservationSchema = "norn.fleet-lifecycle-workload-observation/v1"

type lifecycleWorkloadMaterial struct {
	Authority      string                       `json:"authority"`
	TerminalSHA256 string                       `json:"terminalSha256"`
	Observation    LifecycleWorkloadObservation `json:"observation"`
}
type lifecycleWorkloadProof struct {
	Material  lifecycleWorkloadMaterial `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) lifecycleWorkloadKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/workload-observations/" + id
}

func (s *V3OperationStore) lifecycleWorkloadNonceKey(digest string) string {
	return s.prefix + "/v3/fleet-lifecycle/workload-nonces/" + digest
}

func (o LifecycleWorkloadObservation) MatchesTerminal(t ReviewedLifecycleTerminalReceipt) bool {
	if o.SchemaVersion != workloadObservationSchema || !o.ApplicationRequestVerified || o.CurrentReadinessEstablished || o.AuthorizesApply || o.ReleasesFence ||
		t.WorkloadReadiness != "not_checked" || t.AuthorizesApply || t.ReleasesFence || t.RecordedAt.IsZero() ||
		o.ObservedAt.Before(t.RecordedAt) || o.ObservedAt.After(o.RecordedAt) || o.RecordedAt.Sub(o.ObservedAt) > 2*time.Minute ||
		o.OperationID != t.OperationID || o.TargetID != t.TargetID || o.PlanDigest != t.PlanDigest || o.PostStateSHA256 != t.Evidence.PostStateSHA256 || o.TerminalEvidenceSHA256 != t.Evidence.TerminalEvidenceSHA256 {
		return false
	}
	for _, v := range []string{o.PlanDigest, o.PostStateSHA256, o.TerminalEvidenceSHA256, o.ContractSHA256, o.ObservationSHA256, o.NonceSHA256, o.ResponseSHA256} {
		if !lifecycleSHA.MatchString(v) {
			return false
		}
	}
	return lifecycleTargetID.MatchString(o.TargetID) && uuid.Validate(o.OperationID) == nil
}
func terminalFingerprint(t ReviewedLifecycleTerminalReceipt) (string, error) {
	b, err := json.Marshal(t)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:]), nil
}

func (s *V3OperationStore) RecordLifecycleWorkloadObservation(ctx context.Context, id string, e LifecycleWorkloadEvidence) (LifecycleWorkloadObservation, error) {
	var zero LifecycleWorkloadObservation
	parsed, err := uuid.Parse(id)
	if s == nil || err != nil || parsed.String() != id || id != e.OperationID || !lifecycleTargetID.MatchString(e.TargetID) || !lifecycleSHA.MatchString(e.NonceSHA256) {
		return zero, operator.ErrInvalid
	}
	expected, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	keys := append(s.reviewedLifecycleTerminalKeys(id, expected), s.reviewedLifecycleTerminalKey(id))
	var reads []clientv3.Op
	for _, key := range keys {
		reads = append(reads, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(reads...).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	var guards []clientv3.Cmp
	for i, row := range snapshot.Responses {
		r := row.GetResponseRange()
		if r == nil || len(r.Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
		guards = append(guards, clientv3.Compare(clientv3.ModRevision(keys[i]), "=", r.Kvs[0].ModRevision))
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if (op.Action != operator.Install && op.Action != operator.Change) || op.Phase != operator.Planned || op.Plan == nil || op.Plan.Digest != e.PlanDigest || op.TargetID != e.TargetID {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil {
		return zero, err
	}
	t, err := s.ReadReviewedLifecycleTerminal(ctx, id)
	if err != nil {
		return zero, err
	}
	if reservation != expected || reservation.AuthorityEpoch != t.AuthorityEpoch || reservation.FenceGeneration != t.FenceGeneration || reservation.TargetID != t.TargetID || reservation.PlanDigest != t.PlanDigest {
		return zero, ErrLifecycleReservationConflict
	}
	if err := s.validateWorkloadExecution(ctx, t); err != nil {
		return zero, err
	}
	e.ObservedAt = e.ObservedAt.UTC()
	o := LifecycleWorkloadObservation{LifecycleWorkloadEvidence: e, SchemaVersion: workloadObservationSchema, RecordedAt: time.Now().UTC(), ApplicationRequestVerified: true}
	if !o.MatchesTerminal(t) {
		return zero, operator.ErrInvalid
	}
	fingerprint, err := terminalFingerprint(t)
	if err != nil {
		return zero, err
	}
	m := lifecycleWorkloadMaterial{Authority: s.authority, TerminalSHA256: fingerprint, Observation: o}
	raw, err := json.Marshal(m)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(lifecycleWorkloadProof{Material: m, Signature: sig})
	if err != nil {
		return zero, err
	}
	key := s.lifecycleWorkloadKey(id)
	nonce := s.lifecycleWorkloadNonceKey(e.NonceSHA256)
	guards = append(guards, clientv3.Compare(clientv3.CreateRevision(key), "=", 0), clientv3.Compare(clientv3.CreateRevision(nonce), "=", 0))
	result, err := s.kv.Txn(ctx).If(guards...).Then(clientv3.OpPut(key, string(proof)), clientv3.OpPut(nonce, id)).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return o, nil
}

func (s *V3OperationStore) ReadLifecycleWorkloadObservation(ctx context.Context, id string) (LifecycleWorkloadObservation, error) {
	var zero LifecycleWorkloadObservation
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	key := s.lifecycleWorkloadKey(id)
	rows, err := s.kv.Get(ctx, key)
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var p lifecycleWorkloadProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &p) != nil || p.Material.Authority != s.authority || p.Material.Observation.OperationID != id {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(p.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, p.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	t, err := s.ReadReviewedLifecycleTerminal(ctx, id)
	if err != nil {
		return zero, ErrLifecycleReservationConflict
	}
	fp, err := terminalFingerprint(t)
	if err != nil || fp != p.Material.TerminalSHA256 || !p.Material.Observation.MatchesTerminal(t) {
		return zero, ErrLifecycleReservationConflict
	}
	if err := s.validateWorkloadExecution(ctx, t); err != nil {
		return zero, err
	}
	// Publication creates the signed proof and its nonce claim in one transaction.
	// Recheck both after verification, including same-value writes during readback.
	nonce := s.lifecycleWorkloadNonceKey(p.Material.Observation.NonceSHA256)
	created := rows.Kvs[0].CreateRevision
	pair, err := s.kv.Txn(ctx).If(
		clientv3.Compare(clientv3.CreateRevision(key), "=", created),
		clientv3.Compare(clientv3.ModRevision(key), "=", created),
		clientv3.Compare(clientv3.CreateRevision(nonce), "=", created),
		clientv3.Compare(clientv3.ModRevision(nonce), "=", created),
		clientv3.Compare(clientv3.Value(nonce), "=", id),
	).Commit()
	if err != nil {
		return zero, err
	}
	if !pair.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return p.Material.Observation, nil
}

// Match the signed records used by operation readback to establish scope_verified.
// A historical observation does not require a currently unexpired admission.
func (s *V3OperationStore) validateWorkloadExecution(ctx context.Context, t ReviewedLifecycleTerminalReceipt) error {
	a, err := s.ReadReviewedLifecycleAdmission(ctx, t.OperationID)
	if err != nil || a.TargetID != t.TargetID || a.PlanDigest != t.PlanDigest || a.FenceGeneration != t.FenceGeneration ||
		a.AuthorityEpoch != t.AuthorityEpoch || a.BindingSHA256 != t.Evidence.BindingSHA256 ||
		a.WriterGeneration != t.Evidence.WriterGeneration || a.WriterHolder != t.Evidence.WriterHolder {
		return ErrLifecycleReservationConflict
	}
	start, err := s.ReadReviewedLifecycleEffectStart(ctx, t.OperationID)
	if err != nil || start.TargetID != t.TargetID || start.PlanDigest != t.PlanDigest || start.FenceGeneration != t.FenceGeneration ||
		start.AuthorityEpoch != t.AuthorityEpoch || start.BindingSHA256 != t.Evidence.BindingSHA256 ||
		t.Evidence.JournalCompletedAt.Before(start.RecordedAt.Add(-5*time.Second)) {
		return ErrLifecycleReservationConflict
	}
	return nil
}
