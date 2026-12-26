package etcdstore

// Approval requests are signed historical review material. They are neither
// an approval nor a grant to apply; the independent verifier must recheck all
// external facts before obtaining backend admission.
import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

type ExternalRemovalReviewBinding struct {
	SchemaVersion          string `json:"schemaVersion"`
	OperationID            string `json:"operationId"`
	AccountID              string `json:"accountId"`
	Backend                string `json:"backend"`
	StateBackendURI        string `json:"stateBackendURI"`
	SourceCommit           string `json:"sourceCommit"`
	InvocationID           string `json:"invocationId"`
	HostID                 string `json:"hostId"`
	TargetID               string `json:"targetId"`
	TargetFenceGeneration  int64  `json:"targetFenceGeneration"`
	AuthorityEpoch         int64  `json:"authorityEpoch"`
	StateLineage           string `json:"stateLineage"`
	StateSerial            uint64 `json:"stateSerial"`
	StateVersion           int64  `json:"stateVersion"`
	BackendVersionID       string `json:"backendVersionId"`
	StateSHA256            string `json:"stateSHA256"`
	PlanBinarySHA256       string `json:"planBinarySHA256"`
	PlanJSONSHA256         string `json:"planJSONSHA256"`
	ReviewSHA256           string `json:"reviewSHA256"`
	SourceOverlaySHA256    string `json:"sourceOverlaySHA256"`
	ProviderScopeSHA256    string `json:"providerScopeSHA256"`
	ProviderEvidenceSHA256 string `json:"providerEvidenceSHA256"`
	SpacesWriterKeySHA256  string `json:"spacesWriterKeySHA256,omitempty"`
	SourceManifestSHA256   string `json:"sourceManifestSHA256,omitempty"`
}

func (b *ExternalRemovalReviewBinding) UnmarshalJSON(raw []byte) error {
	// Reject duplicate or omitted keys, including a missing zero-valued serial.
	want := map[string]bool{}
	for _, key := range []string{"schemaVersion", "operationId", "accountId", "backend", "stateBackendURI", "sourceCommit", "invocationId", "hostId", "targetId", "targetFenceGeneration", "authorityEpoch", "stateLineage", "stateSerial", "stateVersion", "backendVersionId", "stateSHA256", "planBinarySHA256", "planJSONSHA256", "reviewSHA256", "sourceOverlaySHA256", "providerScopeSHA256", "providerEvidenceSHA256"} {
		want[key] = true
	}
	optionalSeen := map[string]bool{}
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return operator.ErrInvalid
	}
	for decoder.More() {
		keyToken, e := decoder.Token()
		if e != nil {
			return operator.ErrInvalid
		}
		key, ok := keyToken.(string)
		if !ok {
			return operator.ErrInvalid
		}
		if (key == "spacesWriterKeySHA256" || key == "sourceManifestSHA256") && !optionalSeen[key] {
			optionalSeen[key] = true
		} else if want[key] {
			delete(want, key)
		} else {
			return operator.ErrInvalid
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil || string(value) == "null" {
			return operator.ErrInvalid
		}
	}
	if _, err = decoder.Token(); err != nil || len(want) != 0 {
		return operator.ErrInvalid
	}
	type binding ExternalRemovalReviewBinding
	var decoded binding
	if err = json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	*b = ExternalRemovalReviewBinding(decoded)
	return nil
}

type ExternalRemovalApprovalRequest struct {
	SchemaVersion             string                       `json:"schemaVersion"`
	OperationID               string                       `json:"operationId"`
	Binding                   ExternalRemovalReviewBinding `json:"binding"`
	ApprovalBindingSHA256     string                       `json:"approvalBindingSHA256"`
	RecordedAt                time.Time                    `json:"recordedAt"`
	AuthorizesApply           bool                         `json:"authorizesApply"`
	RequiresFreshVerification bool                         `json:"requiresFreshVerification"`
}
type externalRemovalApprovalRequestProof struct {
	Material  ExternalRemovalApprovalRequest `json:"material"`
	Signature store.AcceptanceSignature      `json:"signature"`
}

func safeReviewIdentity(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit {
		return false
	}
	for _, c := range value {
		if c < 33 || c > 126 || strings.ContainsRune("<>&\"\\", c) {
			return false
		}
	}
	return true
}

// Python's verifier hashes sorted compact JSON with ASCII strings. Restricting
// identities above makes Go's sorted map encoding byte-for-byte identical.
func (b ExternalRemovalReviewBinding) canonicalDigest(ownerApprovalSHA string) (string, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	var fields map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if err = decoder.Decode(&fields); err != nil {
		return "", err
	}
	if ownerApprovalSHA != "" {
		fields["approvalSHA256"] = ownerApprovalSHA
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(raw)
	return hex.EncodeToString(h[:]), nil
}

func (b ExternalRemovalReviewBinding) valid() bool {
	const maxExact = 9007199254740991
	operation, operationErr := uuid.Parse(b.OperationID)
	lineage, lineageErr := uuid.Parse(b.StateLineage)
	if b.SchemaVersion != "norn.external-removal-admission/v1" || operationErr != nil || operation.String() != b.OperationID ||
		lineageErr != nil || lineage.String() != b.StateLineage || !safeReviewIdentity(b.AccountID, 256) ||
		!safeReviewIdentity(b.BackendVersionID, 1024) || !safeReviewIdentity(b.InvocationID, 256) ||
		!safeReviewIdentity(b.HostID, 256) || !safeReviewIdentity(b.Backend, 2048) ||
		b.StateBackendURI != "s3://"+b.Backend || !safeReviewIdentity(b.TargetID, 256) ||
		len(b.SourceCommit) != 40 || strings.Trim(b.SourceCommit, "0123456789abcdef") != "" ||
		b.TargetFenceGeneration < 1 || b.TargetFenceGeneration > maxExact || b.AuthorityEpoch < 1 || b.AuthorityEpoch > maxExact ||
		b.StateVersion < 1 || b.StateVersion > 2147483647 || b.StateSerial > maxExact {
		return false
	}
	for _, h := range []string{b.StateSHA256, b.PlanBinarySHA256, b.PlanJSONSHA256, b.ReviewSHA256, b.SourceOverlaySHA256, b.ProviderScopeSHA256, b.ProviderEvidenceSHA256} {
		if !lifecycleSHA.MatchString(h) {
			return false
		}
	}
	if b.SpacesWriterKeySHA256 != "" && !lifecycleSHA.MatchString(b.SpacesWriterKeySHA256) {
		return false
	}
	if b.SourceManifestSHA256 != "" && !lifecycleSHA.MatchString(b.SourceManifestSHA256) {
		return false
	}
	return true
}

func (s *V3OperationStore) externalRemovalApprovalRequestKey(id string) string {
	return s.prefix + "/v3/fleet-lifecycle/external-removal-approval-request/" + id
}

func (s *V3OperationStore) RecordExternalRemovalApprovalRequest(ctx context.Context, id string, b ExternalRemovalReviewBinding) (ExternalRemovalApprovalRequest, error) {
	var zero ExternalRemovalApprovalRequest
	if s == nil || !b.valid() || !lifecycleSHA.MatchString(b.SpacesWriterKeySHA256) || !lifecycleSHA.MatchString(b.SourceManifestSHA256) || id != b.OperationID {
		return zero, operator.ErrInvalid
	}
	keys := []string{s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecycleReservationKey(id),
		s.fleetTargetFenceKey(b.TargetID), s.fleetAuthorityEpochKey(), s.fleetTargetKey(b.TargetID)}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	rows, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(rows.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for _, row := range rows.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	op, err := s.GetFleetLifecycleIntent(ctx, id)
	if err != nil {
		return zero, err
	}
	if op.Action != operator.ReconcileExternal || op.Phase != operator.Planned || op.Plan == nil || op.TargetID != b.TargetID ||
		op.SourceCommit != b.SourceCommit || op.Plan.Account != b.AccountID || op.Plan.Digest != b.PlanBinarySHA256 ||
		op.Plan.ResourceReviewSHA256 != b.ReviewSHA256 || op.Plan.State.Lineage != b.StateLineage ||
		op.Plan.State.Serial != b.StateSerial || op.Plan.State.BackendVersion != b.BackendVersionID ||
		op.Plan.State.SnapshotSHA256 != b.StateSHA256 {
		return zero, ErrLifecycleReservationConflict
	}
	if _, err = s.ReadFleetLifecyclePlanReview(ctx, id); err != nil {
		return zero, ErrLifecycleReservationConflict
	}
	r, err := s.ReadLifecycleReservation(ctx, id)
	if err != nil || r.TargetID != b.TargetID || r.StateBackend != b.StateBackendURI || r.Account != b.AccountID ||
		r.FenceGeneration != b.TargetFenceGeneration || r.AuthorityEpoch != b.AuthorityEpoch {
		return zero, ErrLifecycleReservationConflict
	}
	digest, err := b.canonicalDigest("")
	if err != nil {
		return zero, err
	}
	observation := ExternalRemovalApprovalRequest{SchemaVersion: "norn.external-removal-approval-request/v1", OperationID: id,
		Binding: b, ApprovalBindingSHA256: digest, RecordedAt: time.Now().UTC().Truncate(time.Microsecond),
		AuthorizesApply: false, RequiresFreshVerification: true}
	raw, err := json.Marshal(observation)
	if err != nil {
		return zero, err
	}
	sig, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	signed, err := json.Marshal(externalRemovalApprovalRequestProof{Material: observation, Signature: sig})
	if err != nil {
		return zero, err
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", rows.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}
	compares = append(compares, clientv3.Compare(clientv3.CreateRevision(s.externalRemovalApprovalRequestKey(id)), "=", 0))
	result, err := s.kv.Txn(ctx).If(compares...).Then(clientv3.OpPut(s.externalRemovalApprovalRequestKey(id), string(signed))).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		return zero, ErrLifecycleReservationConflict
	}
	return observation, nil
}

func (s *V3OperationStore) ReadExternalRemovalApprovalRequest(ctx context.Context, id string) (ExternalRemovalApprovalRequest, error) {
	var zero ExternalRemovalApprovalRequest
	if s == nil || uuid.Validate(id) != nil {
		return zero, operator.ErrInvalid
	}
	rows, err := s.kv.Get(ctx, s.externalRemovalApprovalRequestKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) != 1 {
		return zero, ErrNotFound
	}
	var proof externalRemovalApprovalRequestProof
	if json.Unmarshal(rows.Kvs[0].Value, &proof) != nil || proof.Material.SchemaVersion != "norn.external-removal-approval-request/v1" ||
		proof.Material.OperationID != id || proof.Material.Binding.OperationID != id || !proof.Material.Binding.valid() ||
		proof.Material.RecordedAt.IsZero() || proof.Material.AuthorizesApply || !proof.Material.RequiresFreshVerification {
		return zero, ErrLifecycleReservationConflict
	}
	digest, err := proof.Material.Binding.canonicalDigest("")
	if err != nil || digest != proof.Material.ApprovalBindingSHA256 {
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
