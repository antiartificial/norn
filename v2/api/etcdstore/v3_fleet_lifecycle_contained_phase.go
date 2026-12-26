package etcdstore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/internal/containedinspector"
	"norn/v2/api/store"
)

const (
	containedObservedSchema  = "norn.contained-lifecycle-start-observation/v1"
	containedAdmissionSchema = "norn.contained-lifecycle-admission/v1"
	containedStartSchema     = "norn.contained-lifecycle-start/v1"
)

// Separate from provider admission. An inspector attests the empty, held,
// dedicated gateway. A starter must independently recheck the same facts.
type ContainedAttempt struct {
	Binding           ContainedLifecycleBinding `json:"binding"`
	InvocationID      string                    `json:"invocationId"`
	ExecutorID        string                    `json:"executorId"`
	GatewayGeneration int64                     `json:"gatewayGeneration"`
	GatewayHolder     string                    `json:"gatewayHolder"`
	PreflightSHA256   string                    `json:"preflightSha256"`
	GatewaySHA256     string                    `json:"gatewaySha256"`
	ExpiresAt         time.Time                 `json:"expiresAt"`
}

// preflightDigest commits the gateway grant to one invocation and the
// independently pinned release assets. A digest does not prove installation.
func (a ContainedAttempt) preflightDigest() (string, error) {
	binding, err := a.Binding.Digest()
	if err != nil || !canonicalContainedID(a.InvocationID) || !canonicalContainedID(a.ExecutorID) ||
		!canonicalContainedID(a.GatewayHolder) || a.GatewayGeneration < 1 || uint64(a.GatewayGeneration) > containedLifecycleMaxExactInteger ||
		a.GatewaySHA256 != "350a80ec0e7f94a8c3825bce3a2c7076b839b531e4724e57eb2847373182bfae" ||
		a.ExpiresAt.Location() != time.UTC || a.ExpiresAt.Nanosecond()%1000 != 0 ||
		a.ExpiresAt.UnixMicro() <= 0 || uint64(a.ExpiresAt.UnixMicro()) > containedLifecycleMaxExactInteger {
		return "", operator.ErrInvalid
	}
	return digestContainedMaterial(map[string]any{
		"schemaVersion": "norn.contained-preflight/v1", "bindingSha256": binding,
		"invocationId": a.InvocationID, "executorId": a.ExecutorID, "gatewayGeneration": a.GatewayGeneration,
		"gatewayHolder": a.GatewayHolder, "gatewaySha256": a.GatewaySHA256, "expiresUnixMicros": a.ExpiresAt.UnixMicro(),
		"tofuSha256":            "fafb902ec14cbb042859012f21845d7f53a9966afca719cd6d875d2b93798f05",
		"witnessManifestSha256": "7ace7de4aa88baf7d27c80c12336350830cf739a26706fdd3aac3fcc0fe04d32",
	})
}

// grantDigest binds the initial, empty gateway revision to Fleet's
// Grant.reviewed. A matching digest alone cannot attest a gateway read.
func (a ContainedAttempt) grantDigest() (string, error) {
	preflight, err := a.preflightDigest()
	if err != nil || preflight != a.PreflightSHA256 {
		return "", operator.ErrInvalid
	}
	return digestContainedMaterial(map[string]any{
		"binding": a.Binding.material(), "generation": a.GatewayGeneration, "holder": a.GatewayHolder,
		"path": "lifecycle", "preflight": a.PreflightSHA256, "revision": 0,
	})
}

// Installed by the local coordinator, never deserialized from request data.
// A nil reader or missing independent pin keeps the private writer disabled.
type containedInspection struct {
	executorID      string
	preflightSHA256 string
	read            func(context.Context, containedinspector.Grant, bool) (containedinspector.Snapshot, error)
}

func localContainedInspection(conn *pgx.Conn, executorID, preflightSHA256 string) containedInspection {
	return containedInspection{executorID, preflightSHA256, func(ctx context.Context, g containedinspector.Grant, started bool) (containedinspector.Snapshot, error) {
		return containedinspector.Read(ctx, conn, g, started)
	}}
}

func (a ContainedAttempt) inspectorGrant(digest string) containedinspector.Grant {
	return containedinspector.Grant{TargetID: a.Binding.TargetID, OperationID: a.Binding.OperationID, Generation: a.GatewayGeneration, Holder: a.GatewayHolder, SHA256: digest}
}

type ContainedPhase struct {
	Gateway         containedinspector.Snapshot `json:"gateway"`
	GrantSHA256     string                      `json:"grantSha256"`
	SchemaVersion   string                      `json:"schemaVersion"`
	Attempt         ContainedAttempt            `json:"attempt"`
	BindingSHA256   string                      `json:"bindingSha256"`
	RecordedAt      time.Time                   `json:"recordedAt"`
	AuthorizesApply bool                        `json:"authorizesApply"`
	ReleasesFence   bool                        `json:"releasesFence"`
}
type containedPhaseProof struct {
	Material  ContainedPhase            `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) containedPhaseKey(id, schema string) string {
	return s.prefix + "/v3/fleet-lifecycle/qualification/" + schema + "/" + id
}

func canonicalContainedID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.Version() == 4 && parsed.Variant() == uuid.RFC4122 && parsed.String() == id
}
func (m ContainedPhase) valid(id, schema string) bool {
	return m.validAttempt(id, schema) && m.Gateway.Valid(m.Attempt.inspectorGrant(m.GrantSHA256), schema == containedObservedSchema, m.RecordedAt) &&
		!m.Gateway.ExpiresAt.Before(m.Attempt.ExpiresAt)
}

func (m ContainedPhase) validAttempt(id, schema string) bool {
	a := m.Attempt
	digest, err := a.Binding.Digest()
	grant, grantErr := a.grantDigest()
	return grantErr == nil && grant == m.GrantSHA256 && err == nil && (schema == containedAdmissionSchema || schema == containedStartSchema || schema == containedObservedSchema) && m.SchemaVersion == schema &&
		a.Binding.OperationID == id && digest == m.BindingSHA256 && canonicalContainedID(a.InvocationID) &&
		canonicalContainedID(a.ExecutorID) && canonicalContainedID(a.GatewayHolder) && a.GatewayGeneration > 0 &&
		lifecycleSHA.MatchString(a.PreflightSHA256) && a.GatewaySHA256 == "350a80ec0e7f94a8c3825bce3a2c7076b839b531e4724e57eb2847373182bfae" &&
		!m.RecordedAt.IsZero() && a.ExpiresAt.After(m.RecordedAt) && !a.ExpiresAt.After(m.RecordedAt.Add(time.Minute)) &&
		!m.AuthorizesApply && !m.ReleasesFence
}

// Historical readback never reopens an expired opportunity.
func (s *V3OperationStore) readContainedPhase(ctx context.Context, id, schema string) (ContainedPhase, error) {
	var zero ContainedPhase
	if s == nil || !canonicalContainedID(id) || (schema != containedAdmissionSchema && schema != containedStartSchema && schema != containedObservedSchema) {
		return zero, operator.ErrInvalid
	}
	row, err := s.kv.Get(ctx, s.containedPhaseKey(id, schema))
	if err != nil {
		return zero, err
	}
	if len(row.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof containedPhaseProof
	if len(row.Kvs) != 1 || json.Unmarshal(row.Kvs[0].Value, &proof) != nil || !proof.Material.valid(id, schema) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(proof.Material)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	b := proof.Material.Attempt.Binding
	archived, err := s.ReadLifecycleApprovalReviewRun(ctx, id, b.ReviewRunID)
	if err != nil || archived.ContainedAttestation == "" || archived.TargetID != b.TargetID ||
		archived.Evidence.ChallengeSHA256 != b.ChallengeSHA256 || archived.Evidence.SourceCommit != b.SourceCommit ||
		archived.RecordedAt.After(proof.Material.Gateway.AdmittedAt) {
		return zero, ErrLifecycleReservationConflict
	}
	return proof.Material, nil
}

// No public route until the isolated verifier and executor are installed.
func (s *V3OperationStore) recordContainedPhase(ctx context.Context, id, schema string, a ContainedAttempt, inspection containedInspection) (ContainedPhase, error) {
	var zero ContainedPhase
	now := time.Now().UTC().Truncate(time.Microsecond)
	a.ExpiresAt = a.ExpiresAt.UTC()
	b := a.Binding
	digest, err := b.Digest()
	grant, grantErr := a.grantDigest()
	if grantErr != nil {
		return zero, grantErr
	}
	m := ContainedPhase{GrantSHA256: grant, SchemaVersion: schema, Attempt: a, BindingSHA256: digest, RecordedAt: now}
	if err != nil || s == nil || !canonicalContainedID(id) || !m.validAttempt(id, schema) || inspection.read == nil ||
		inspection.executorID != a.ExecutorID || inspection.preflightSHA256 != a.PreflightSHA256 {
		return zero, operator.ErrInvalid
	}
	present := []string{s.reviewedLifecycleReservationKey(id), s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id),
		s.lifecyclePlanVerificationKey(id), s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id),
		s.lifecycleApprovalReviewSelectionKey(id), s.lifecycleApprovalReviewHistoryKey(id, b.ReviewRunID),
		s.lifecycleApprovalReviewObservationKey(id, b.ReviewRunID), s.fleetTargetKey(b.TargetID), s.fleetTargetFenceKey(b.TargetID), s.fleetAuthorityEpochKey()}
	absent := []string{s.lifecycleApprovalDenialKey(id), s.reviewedLifecycleAdmissionKey(id), s.reviewedLifecycleEffectStartKey(id),
		s.lifecycleExecutionRequestKey(id), s.lifecycleExecutionClaimKey(id), s.lifecycleExecutionDispatchKey(id), s.lifecycleExecutionReturnedKey(id),
		s.lifecycleExecutionWithdrawalKey(id), s.lifecycleRetiredExecutionClaimKey(id),
		s.lifecycleExecutionPreflightKey(id), s.lifecycleExecutionPreflightDetailKey(id),
		s.reviewedLifecycleTerminalKey(id), s.reviewedLifecycleInterruptionInspectionCurrentKey(id),
		s.containedPhaseKey(id, containedObservedSchema)}
	startKey := s.containedPhaseKey(id, containedStartSchema)
	if schema == containedObservedSchema {
		present = append(present, startKey)
	} else {
		absent = append(absent, startKey)
	}
	admissionKey := s.containedPhaseKey(id, containedAdmissionSchema)
	if schema != containedAdmissionSchema {
		present = append(present, admissionKey)
	} else {
		absent = append(absent, admissionKey)
	}
	ops := make([]clientv3.Op, 0, len(present))
	for _, key := range present {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != len(present) {
		return zero, ErrLifecycleReservationConflict
	}
	var compares []clientv3.Cmp
	for i, key := range present {
		rows := snapshot.Responses[i].GetResponseRange().Kvs
		if len(rows) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows[0].ModRevision))
	}
	for _, key := range absent {
		compares = append(compares, clientv3.Compare(clientv3.CreateRevision(key), "=", 0))
	}
	verified, err := s.readContainedLifecycleBinding(ctx, id)
	if err != nil || verified != b {
		return zero, ErrLifecycleReservationConflict
	}
	review, err := s.ReadLifecycleApprovalReview(ctx, id)
	if err != nil || review.Evidence.ObservedAt.After(now) || a.ExpiresAt.After(review.Evidence.ObservedAt.Add(30*time.Minute)) {
		return zero, ErrLifecycleReservationConflict
	}
	var admission ContainedPhase
	if schema != containedAdmissionSchema {
		admission, err = s.readContainedPhase(ctx, id, containedAdmissionSchema)
		if err != nil || admission.Attempt != a || admission.RecordedAt.After(now) {
			return zero, ErrLifecycleReservationConflict
		}
	}
	var start ContainedPhase
	if schema == containedObservedSchema {
		start, err = s.readContainedPhase(ctx, id, containedStartSchema)
		if err != nil || start.Attempt != a || !start.Gateway.ObservedAt.After(admission.RecordedAt) ||
			start.Gateway.AdmittedAt != admission.Gateway.AdmittedAt || start.Gateway.ExpiresAt != admission.Gateway.ExpiresAt {
			return zero, ErrLifecycleReservationConflict
		}
	}
	m.Gateway, err = inspection.read(ctx, a.inspectorGrant(grant), schema == containedObservedSchema)
	m.RecordedAt = time.Now().UTC().Truncate(time.Microsecond)
	if err != nil || !m.valid(id, schema) || m.Gateway.ObservedAt.Before(now) ||
		m.Gateway.AdmittedAt.Before(review.RecordedAt) ||
		(schema == containedObservedSchema && m.Gateway.StartedAt.Before(start.RecordedAt)) {
		return zero, ErrLifecycleReservationConflict
	}
	if schema != containedAdmissionSchema && (!m.Gateway.ObservedAt.After(admission.RecordedAt) ||
		m.Gateway.AdmittedAt != admission.Gateway.AdmittedAt || m.Gateway.ExpiresAt != admission.Gateway.ExpiresAt) {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	encoded, err := json.Marshal(containedPhaseProof{Material: m, Signature: sig})
	if err != nil {
		return zero, err
	}
	if !time.Now().Before(a.ExpiresAt) || !m.Gateway.Valid(a.inspectorGrant(grant), schema == containedObservedSchema, time.Now()) {
		return zero, ErrLifecycleReservationConflict
	}
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.containedPhaseKey(id, schema), string(encoded))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	// After a successful CAS, a lost or mismatched signed read is an
	// indeterminate handoff. Never authorize a retry from this result.
	observed, err := s.readContainedPhase(ctx, id, schema)
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if observed != m || !time.Now().Before(a.ExpiresAt) {
		return zero, &store.AcceptanceIndeterminateError{Err: ErrLifecycleReservationConflict}
	}
	return observed, nil
}
