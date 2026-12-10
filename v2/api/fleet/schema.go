// Package fleet owns Norn's read-only understanding of the norn-fleet
// repository contract. It deliberately contains no cloud-provider clients.
package fleet

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"norn/v2/api/ingress"
)

const ProtectedApplyTerminalIntentSchemaVersion = "norn.fleet-protected-apply-terminal-intent/v1"

const (
	APIVersion = "norn.dev/fleet/v1"
	Kind       = "Cluster"
)

type Document struct {
	APIVersion       string              `yaml:"apiVersion" json:"apiVersion"`
	Kind             string              `yaml:"kind" json:"kind"`
	Metadata         Metadata            `yaml:"metadata,omitempty" json:"metadata,omitempty"`
	Cluster          Cluster             `yaml:"cluster" json:"cluster"`
	NodePools        map[string]NodePool `yaml:"nodePools" json:"nodePools"`
	ManagedDatabases []ManagedDatabase   `yaml:"managedDatabases,omitempty" json:"managedDatabases,omitempty"`
}

type Metadata struct {
	Repository  string `yaml:"repository,omitempty" json:"repository,omitempty"`
	Environment string `yaml:"environment,omitempty" json:"environment,omitempty"`
	WorkflowURL string `yaml:"workflowURL,omitempty" json:"workflowUrl,omitempty"`
}

type Cluster struct {
	Name     string `yaml:"name" json:"name"`
	Provider string `yaml:"provider" json:"provider"`
	Region   string `yaml:"region" json:"region"`
}

type NodePool struct {
	Size        string            `yaml:"size" json:"size"`
	Min         int               `yaml:"min" json:"min"`
	Desired     int               `yaml:"desired" json:"desired"`
	Max         int               `yaml:"max" json:"max"`
	Labels      map[string]string `yaml:"labels,omitempty" json:"labels,omitempty"`
	Replacement Replacement       `yaml:"replacement,omitempty" json:"replacement,omitempty"`
}

// ManagedDatabase is desired-state only. Norn validates and exposes this
// declaration but never receives provider credentials or creates a database.
// The protected Fleet repository maps it to provider resources after its own
// review and qualification gates.
type ManagedDatabase struct {
	Name        string                  `yaml:"name" json:"name"`
	Engine      string                  `yaml:"engine" json:"engine"`
	Size        string                  `yaml:"size" json:"size"`
	Region      string                  `yaml:"region" json:"region"`
	Network     ManagedDatabaseNetwork  `yaml:"network" json:"network"`
	ReadReplica *ManagedDatabaseReplica `yaml:"readReplica,omitempty" json:"readReplica,omitempty"`
}

type ManagedDatabaseNetwork struct {
	Exposure string `yaml:"exposure" json:"exposure"`
	TLS      string `yaml:"tls" json:"tls"`
}

type ManagedDatabaseReplica struct {
	Name   string `yaml:"name" json:"name"`
	Region string `yaml:"region" json:"region"`
}

type Replacement struct {
	Strategy                string `yaml:"strategy,omitempty" json:"strategy,omitempty"`
	RequireCapacityHeadroom bool   `yaml:"requireCapacityHeadroom,omitempty" json:"requireCapacityHeadroom,omitempty"`
	DrainTimeout            string `yaml:"drainTimeout,omitempty" json:"drainTimeout,omitempty"`
	RequireReadiness        bool   `yaml:"requireReadiness,omitempty" json:"requireReadiness,omitempty"`
}

type Finding struct {
	Severity    string `json:"severity"`
	Code        string `json:"code"`
	Field       string `json:"field"`
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
}

type ValidationReport struct {
	SchemaVersion string    `json:"schemaVersion"`
	DocumentKind  string    `json:"documentKind"`
	Name          string    `json:"name,omitempty"`
	Valid         bool      `json:"valid"`
	Findings      []Finding `json:"findings"`
}

type Inventory struct {
	SchemaVersion string              `json:"schemaVersion"`
	Configured    bool                `json:"configured"`
	Source        string              `json:"source,omitempty"`
	Digest        string              `json:"digest,omitempty"`
	Document      *Document           `json:"document,omitempty"`
	Validation    *ValidationReport   `json:"validation,omitempty"`
	NodePools     map[string]NodePool `json:"nodePools"`
}

type PlanRequest struct {
	Desired                      *int                          `json:"desired,omitempty"`
	Size                         string                        `json:"size,omitempty"`
	Strategy                     string                        `json:"strategy,omitempty"`
	Reason                       string                        `json:"reason,omitempty"`
	TemporaryRunnerSSH           *bool                         `json:"temporaryRunnerSSH,omitempty"`
	ProtectedApplyPrestate       *ProtectedApplyPrestate       `json:"protectedApplyPrestate,omitempty"`
	ProtectedApplyTransitionRule *ProtectedApplyTransitionRule `json:"protectedApplyTransitionRule,omitempty"`
	ProtectedFleetApplyPrestate  *ProtectedFleetApplyPrestate  `json:"protectedFleetApplyPrestate,omitempty"`
	ProtectedFleetApplyRule      *ProtectedFleetApplyRule      `json:"protectedFleetApplyRule,omitempty"`
}

// ProtectedApplyPrestate is the reviewed provider and state snapshot before
// apply. The runner supplies poststate only at the final checkpoint.
type ProtectedApplyPrestate struct {
	ProviderAccountUUID string                    `json:"providerAccountUUID"`
	ProviderTargetID    string                    `json:"providerTargetId"`
	ProviderTargetState string                    `json:"providerTargetState"`
	Spaces              ProtectedApplyStateSpaces `json:"spaces"`
}

type ProtectedApplyStateSpaces struct {
	Bucket    string `json:"bucket"`
	Key       string `json:"key"`
	Lineage   string `json:"lineage"`
	Serial    int64  `json:"serial"`
	VersionID string `json:"versionId"`
	RawSHA256 string `json:"rawSHA256"`
}

// ProtectedApplyTransitionRule constrains the final observation without
// allowing the runner to choose a target or silently turn a write into a no-op.
type ProtectedApplyTransitionRule struct {
	ProviderTargetState string `json:"providerTargetState"`
	StateChange         string `json:"stateChange"`
}

type ObservedProtectedApplyPoststate struct {
	ProviderAccountUUID string                    `json:"providerAccountUUID"`
	ProviderTargetID    string                    `json:"providerTargetId"`
	ProviderTargetState string                    `json:"providerTargetState"`
	Spaces              ProtectedApplyStateSpaces `json:"spaces"`
}

// ProtectedFleetApplyPrestate binds an entire provider census and the owner's
// approved topology before a multi-resource create or scale.
type ProtectedFleetApplyPrestate struct {
	ProviderAccountUUID     string                    `json:"providerAccountUUID"`
	Spaces                  ProtectedApplyStateSpaces `json:"spaces"`
	ProviderInventorySHA256 string                    `json:"providerInventorySHA256"`
	TopologyApprovalSHA256  string                    `json:"topologyApprovalSHA256"`
}

type ProtectedFleetApplyRule struct {
	StateChange    string         `json:"stateChange"`
	ExpectedCounts map[string]int `json:"expectedCounts"`
}

type ObservedProtectedFleetApplyPoststate struct {
	ProviderAccountUUID     string                    `json:"providerAccountUUID"`
	Spaces                  ProtectedApplyStateSpaces `json:"spaces"`
	ProviderInventorySHA256 string                    `json:"providerInventorySHA256"`
	ResourceIDs             map[string][]string       `json:"resourceIDs"`
}

type ProtectedFleetApplyTerminalIntent struct {
	SchemaVersion          string                               `json:"schemaVersion"`
	PlanID                 string                               `json:"planId"`
	AttemptID              string                               `json:"attemptId"`
	SourceCommit           string                               `json:"sourceCommit"`
	PlanSHA256             string                               `json:"planSha256"`
	ApprovedPrestate       ProtectedFleetApplyPrestate          `json:"approvedPrestate"`
	ApprovedTransitionRule ProtectedFleetApplyRule              `json:"approvedTransitionRule"`
	ObservedPoststate      ObservedProtectedFleetApplyPoststate `json:"observedPoststate"`
	CanonicalDigest        string                               `json:"canonicalDigest"`
}

// ProtectedApplyTerminalIntent is the server-derived terminal form consumed
// by the independent verifier. CanonicalDigest hashes every field except
// itself using canonical JSON.
type ProtectedApplyTerminalIntent struct {
	SchemaVersion          string                          `json:"schemaVersion"`
	PlanID                 string                          `json:"planId"`
	AttemptID              string                          `json:"attemptId"`
	SourceCommit           string                          `json:"sourceCommit"`
	PlanSHA256             string                          `json:"planSha256"`
	ApprovedPrestate       ProtectedApplyPrestate          `json:"approvedPrestate"`
	ApprovedTransitionRule ProtectedApplyTransitionRule    `json:"approvedTransitionRule"`
	ObservedPoststate      ObservedProtectedApplyPoststate `json:"observedPoststate"`
	CanonicalDigest        string                          `json:"canonicalDigest"`
}

type CapacityPlan struct {
	SchemaVersion string   `json:"schemaVersion"`
	ID            string   `json:"id"`
	Cluster       string   `json:"cluster"`
	Pool          string   `json:"pool"`
	Current       NodePool `json:"current"`
	Proposed      NodePool `json:"proposed"`
	Action        string   `json:"action"`
	Strategy      string   `json:"strategy"`
	Reason        string   `json:"reason,omitempty"`
	SourceDigest  string   `json:"sourceDigest"`
	WorkflowURL   string   `json:"workflowUrl,omitempty"`
	// TemporaryRunnerSSH is an explicit, plan-digest-bound exception for the
	// initial cold-start route. Nil preserves the protected workflow default.
	TemporaryRunnerSSH           *bool                         `json:"temporaryRunnerSSH,omitempty"`
	ProtectedApplyPrestate       *ProtectedApplyPrestate       `json:"protectedApplyPrestate,omitempty"`
	ProtectedApplyTransitionRule *ProtectedApplyTransitionRule `json:"protectedApplyTransitionRule,omitempty"`
	ProtectedFleetApplyPrestate  *ProtectedFleetApplyPrestate  `json:"protectedFleetApplyPrestate,omitempty"`
	ProtectedFleetApplyRule      *ProtectedFleetApplyRule      `json:"protectedFleetApplyRule,omitempty"`
	Findings                     []Finding                     `json:"findings"`
	Digest                       string                        `json:"digest"`
	Signature                    string                        `json:"signature,omitempty"`
}

const ReconciliationSchemaVersion = "norn.fleet-reconciliation/v1"

// ReconciliationRequest is a durable, secret-free checkpoint emitted by the
// protected infrastructure runner. Checkpoints are append-only so a restarted
// runner can discover the last proven phase without trusting its local disk.
type ReconciliationRequest struct {
	SchemaVersion                        string                                `json:"schemaVersion"`
	AttemptID                            string                                `json:"attemptId,omitempty"`
	Phase                                string                                `json:"phase"`
	Status                               string                                `json:"status"`
	CommitSHA                            string                                `json:"commitSha"`
	PlanSHA256                           string                                `json:"planSha256"`
	StateSerial                          int64                                 `json:"stateSerial,omitempty"`
	EvidenceDigest                       string                                `json:"evidenceDigest"`
	ObservedProtectedApplyPoststate      *ObservedProtectedApplyPoststate      `json:"observedProtectedApplyPoststate,omitempty"`
	ProtectedApplyTerminalDigest         string                                `json:"protectedApplyTerminalDigest,omitempty"`
	ObservedProtectedFleetApplyPoststate *ObservedProtectedFleetApplyPoststate `json:"observedProtectedFleetApplyPoststate,omitempty"`
	ProtectedFleetApplyTerminalDigest    string                                `json:"protectedFleetApplyTerminalDigest,omitempty"`
	// IngressInventoryDigest binds a private Fleet hook snapshot to the
	// successful nodes_configured checkpoint. Its host list is stored in the
	// protected reconciliation payload for later route observation.
	IngressInventoryDigest string          `json:"ingressInventoryDigest,omitempty"`
	IngressInventory       json.RawMessage `json:"ingressInventory,omitempty"`
	Message                string          `json:"message,omitempty"`
}

func ValidIngressInventoryCheckpoint(request ReconciliationRequest) bool {
	if request.IngressInventoryDigest == "" && len(request.IngressInventory) == 0 {
		return true
	}
	if request.Phase != "nodes_configured" || request.Status != "succeeded" || len(request.IngressInventory) == 0 || len(request.IngressInventory) > 64<<10 || !strings.HasPrefix(request.IngressInventoryDigest, "sha256:") || len(request.IngressInventoryDigest) != len("sha256:")+64 {
		return false
	}
	value := strings.TrimPrefix(request.IngressInventoryDigest, "sha256:")
	decoded, err := hex.DecodeString(value)
	if err != nil || hex.EncodeToString(decoded) != value {
		return false
	}
	var snapshot struct {
		Cluster     string `json:"cluster"`
		Environment string `json:"environment"`
	}
	if err := json.Unmarshal(request.IngressInventory, &snapshot); err != nil {
		return false
	}
	canonical, err := CanonicalIngressInventory(request.IngressInventory)
	if err != nil {
		return false
	}
	sum := sha256.Sum256(canonical)
	if request.IngressInventoryDigest != "sha256:"+hex.EncodeToString(sum[:]) {
		return false
	}
	_, err = ingress.ParseFleetIngressInventory(canonical, request.IngressInventoryDigest, snapshot.Cluster, snapshot.Environment, 18082)
	return err == nil
}

// CanonicalIngressInventory reproduces the Fleet hook's sorted compact JSON
// plus newline, independent of HTTP field formatting.
func CanonicalIngressInventory(raw json.RawMessage) ([]byte, error) {
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, err
	}
	return append(encoded, '\n'), nil
}

const RunnerAttemptSchemaVersion = "norn.fleet-runner-attempt/v1"

// RunnerFenceBinding is the server-owned fence committed with a protected
// runner attempt. An absent binding belongs only to an older unfenced lane.
type RunnerFenceBinding struct {
	TargetID       string `json:"targetId"`
	Generation     int64  `json:"fenceGeneration"`
	AuthorityEpoch int64  `json:"authorityEpoch"`
}

// RunnerAttempt is the server-owned, restart-safe lease held by a protected
// fleet runner. It never contains credentials or provider state.
type RunnerAttempt struct {
	SchemaVersion   string              `json:"schemaVersion"`
	ID              string              `json:"id"`
	PlanID          string              `json:"planId"`
	Attempt         int                 `json:"attempt"`
	RunnerAttemptID string              `json:"runnerAttemptId"`
	FenceBinding    *RunnerFenceBinding `json:"fenceBinding,omitempty"`
	Status          string              `json:"status"`
	CurrentPhase    string              `json:"currentPhase"`
	CommitSHA       string              `json:"commitSha"`
	// RecoveryWorkflowHeadSHA is the authenticated workflow commit, separate
	// from CommitSHA, which remains the original reviewed plan commit.
	RecoveryWorkflowHeadSHA string `json:"recoveryWorkflowHeadSha,omitempty"`
	PlanSHA256              string `json:"planSha256"`
	WorkflowURL             string `json:"workflowUrl"`
	WorkloadSHA             string `json:"workloadSha,omitempty"`
	// RootAttemptID is output-only server-owned ancestry. Clients cannot set it.
	RootAttemptID           string     `json:"rootAttemptId"`
	RetryOf                 string     `json:"retryOf,omitempty"`
	HeartbeatSequence       int64      `json:"heartbeatSequence"`
	HeartbeatTimeoutSeconds int        `json:"heartbeatTimeoutSeconds"`
	Revision                int64      `json:"revision"`
	StartedAt               time.Time  `json:"startedAt"`
	HeartbeatAt             time.Time  `json:"heartbeatAt"`
	HeartbeatExpiresAt      time.Time  `json:"heartbeatExpiresAt"`
	UpdatedAt               time.Time  `json:"updatedAt"`
	FinishedAt              *time.Time `json:"finishedAt,omitempty"`
	LastError               string     `json:"lastError,omitempty"`
}

type RunnerAttemptCreateRequest struct {
	SchemaVersion           string `json:"schemaVersion"`
	RunnerAttemptID         string `json:"runnerAttemptId"`
	CommitSHA               string `json:"commitSha"`
	PlanSHA256              string `json:"planSha256"`
	WorkflowURL             string `json:"workflowUrl"`
	DispatchNonce           string `json:"dispatchNonce"`
	SourceDispatchRunID     string `json:"sourceDispatchRunId"`
	Resume                  bool   `json:"resume,omitempty"`
	HeartbeatTimeoutSeconds int    `json:"heartbeatTimeoutSeconds"`
}
type RunnerAttemptHeartbeatRequest struct {
	SchemaVersion string `json:"schemaVersion"`
	Phase         string `json:"phase"`
	Sequence      int64  `json:"sequence"`
	Revision      int64  `json:"revision"`
	Message       string `json:"message,omitempty"`
}
type RunnerAttemptAdvanceRequest struct {
	SchemaVersion string `json:"schemaVersion"`
	ExpectedPhase string `json:"expectedPhase"`
	Revision      int64  `json:"revision"`
}
type RunnerAttemptCancelRequest struct {
	SchemaVersion string `json:"schemaVersion"`
	Revision      int64  `json:"revision"`
	Reason        string `json:"reason,omitempty"`
}
type RunnerAttemptRetryRequest struct {
	SchemaVersion   string `json:"schemaVersion"`
	Revision        int64  `json:"revision"`
	RunnerAttemptID string `json:"runnerAttemptId"`
	WorkflowURL     string `json:"workflowUrl"`
	Reason          string `json:"reason,omitempty"`
}

type RunnerAttemptStartRequest struct {
	SchemaVersion   string `json:"schemaVersion"`
	RunnerAttemptID string `json:"runnerAttemptId"`
	CommitSHA       string `json:"commitSha"`
	PlanSHA256      string `json:"planSha256"`
	// DispatchNonce is write-only proof from the protected workflow input. It
	// is hashed for comparison and is never returned or copied into attempts.
	DispatchNonce       string `json:"dispatchNonce"`
	SourceDispatchRunID int64  `json:"sourceDispatchRunId"`
	// PilotRunID is mandatory at the protocol boundary: disposable lanes bind
	// it to the dispatch and current authority, while ordinary lanes send "".
	PilotRunID              string `json:"pilotRunId"`
	Resume                  bool   `json:"resume,omitempty"`
	WorkflowURL             string `json:"workflowUrl,omitempty"`
	HeartbeatTimeoutSeconds int    `json:"heartbeatTimeoutSeconds,omitempty"`
	// Timing classification is derived by the protected runner from its reviewed
	// provider-plan summary. cold_start requires exactly five or seven creates; unknown is
	// the conservative abstention class. It is advisory and never authorizes
	// provider work.
	OperationClass   string `json:"operationClass,omitempty"`
	CreatedNodeCount int    `json:"createdNodeCount,omitempty"`
	// External-Mac only: durable proof that this exact runner has adopted the
	// owner-only one-use authority before any provider-applying transition.
	ApprovalEnvelopeSHA256   string `json:"approvalEnvelopeSHA256,omitempty"`
	ConsumptionReceiptSHA256 string `json:"consumptionReceiptSHA256,omitempty"`
}

type RunnerHeartbeatRequest struct {
	SchemaVersion string `json:"schemaVersion"`
	Phase         string `json:"phase"`
	Sequence      int64  `json:"sequence"`
	Revision      int64  `json:"revision"`
	Message       string `json:"message,omitempty"`
}

type RunnerAdvanceRequest struct {
	SchemaVersion string `json:"schemaVersion"`
	ExpectedPhase string `json:"expectedPhase"`
	Revision      int64  `json:"revision"`
}

type RunnerCancelRequest struct {
	SchemaVersion string `json:"schemaVersion"`
	Revision      int64  `json:"revision"`
	Reason        string `json:"reason"`
}
