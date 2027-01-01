package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// ErrLifecycleRequestNotSent identifies a local validation refusal before any
// lifecycle mutation request was attempted. Transport errors do not use it.
var ErrLifecycleRequestNotSent = errors.New("this lifecycle request was not sent")

type Client struct {
	BaseURL    string
	Token      string
	HTTPClient *http.Client
}

// EventBounds describes the durable event window advertised by the v3 control
// API. PrunedThroughCursor remains meaningful even when the retained window is
// empty.
type EventBounds struct {
	OldestCursor        int64 `json:"oldestCursor"`
	LatestCursor        int64 `json:"latestCursor"`
	PrunedThroughCursor int64 `json:"prunedThroughCursor"`
	RetainedEvents      int64 `json:"retainedEvents"`
}

type EventRetention struct {
	Mode             string `json:"mode"`
	AutomaticPruning bool   `json:"automaticPruning"`
	ReplayPageSize   int    `json:"replayPageSize"`
}

// EventStreamInfo is the discovery response clients use before retaining or
// replaying an event cursor.
type EventStreamInfo struct {
	ProtocolVersion int            `json:"protocolVersion"`
	Bounds          EventBounds    `json:"bounds"`
	Retention       EventRetention `json:"retention"`
	GapDetection    bool           `json:"gapDetection"`
}

func New(baseURL string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   firstNonEmpty(os.Getenv("NORN_TOKEN"), os.Getenv("NORN_API_TOKEN")),
		HTTPClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// App types matching API responses

type AppStatus struct {
	Spec              *InfraSpec        `json:"spec"`
	NomadStatus       string            `json:"nomadStatus"`
	Healthy           bool              `json:"healthy"`
	Allocations       []Allocation      `json:"allocations"`
	AllocationSummary AllocationSummary `json:"allocationSummary"`
}

type Endpoint struct {
	URL    string `json:"url"`
	Region string `json:"region,omitempty"`
}

type ServiceManifest struct {
	Version     int                     `json:"version"`
	GeneratedAt string                  `json:"generatedAt"`
	NetworkMode string                  `json:"networkMode,omitempty"`
	Contract    ServiceManifestContract `json:"contract"`
	Services    []ServiceManifestEntry  `json:"services"`
}

type ServiceManifestEntry struct {
	Name         string              `json:"name"`
	App          string              `json:"app"`
	Process      string              `json:"process"`
	Type         string              `json:"type"`
	Status       string              `json:"status"`
	HealthPath   string              `json:"healthPath,omitempty"`
	Metrics      *ServiceMetrics     `json:"metrics,omitempty"`
	Reachability ServiceReachability `json:"reachability"`
	Endpoints    []Endpoint          `json:"endpoints,omitempty"`
	Instances    []ServiceInstance   `json:"instances,omitempty"`
	Metadata     map[string]string   `json:"metadata,omitempty"`
}

type ServiceMetrics struct {
	Enabled      bool                `json:"enabled"`
	Path         string              `json:"path"`
	ServiceName  string              `json:"serviceName,omitempty"`
	Reachability ServiceReachability `json:"reachability"`
	Instances    []ServiceInstance   `json:"instances,omitempty"`
}

type ServiceManifestContract struct {
	Schema             string   `json:"schema"`
	ProcessTypes       []string `json:"processTypes"`
	ReachabilityScopes []string `json:"reachabilityScopes"`
}

type ServiceReachability struct {
	EndpointScope string `json:"endpointScope"`
	InstanceScope string `json:"instanceScope"`
	Exposure      string `json:"exposure"`
	Routable      bool   `json:"routable"`
}

type ServiceInstance struct {
	ID                string `json:"id,omitempty"`
	AllocationID      string `json:"allocationId,omitempty"`
	Node              string `json:"node,omitempty"`
	Address           string `json:"address,omitempty"`
	Port              int    `json:"port,omitempty"`
	Status            string `json:"status,omitempty"`
	Region            string `json:"region,omitempty"`
	NodePool          string `json:"nodePool,omitempty"`
	PlacementSource   string `json:"placementSource,omitempty"`
	PlacementVerified bool   `json:"placementVerified"`
}

type InfraSpec struct {
	App            string             `json:"name"`
	Processes      map[string]Process `json:"processes"`
	Repo           *RepoSpec          `json:"repo,omitempty"`
	Endpoints      []Endpoint         `json:"endpoints,omitempty"`
	Infrastructure *Infrastructure    `json:"infrastructure,omitempty"`
}

type Process struct {
	Port     int    `json:"port,omitempty"`
	Command  string `json:"command,omitempty"`
	Schedule string `json:"schedule,omitempty"`
	Timezone string `json:"timezone,omitempty"`
	Metrics  *struct {
		Enabled bool   `json:"enabled,omitempty"`
		Path    string `json:"path,omitempty"`
		Port    int    `json:"port,omitempty"`
	} `json:"metrics,omitempty"`
}

type RepoSpec struct {
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"`
}

type Infrastructure struct {
	Postgres      *PostgresInfra      `json:"postgres,omitempty"`
	Kafka         *KafkaInfra         `json:"kafka,omitempty"`
	Redis         *RedisInfra         `json:"redis,omitempty"`
	NATS          *NATSInfra          `json:"nats,omitempty"`
	ObjectStorage *ObjectStorageInfra `json:"objectStorage,omitempty"`
}

type PostgresInfra struct {
	Database string `json:"database"`
}

type KafkaInfra struct {
	Topics []string `json:"topics,omitempty"`
}

type RedisInfra struct {
	Namespace string `json:"namespace,omitempty"`
}

type NATSInfra struct {
	Streams []string `json:"streams,omitempty"`
}

type ObjectStorageInfra struct {
	Provider string                `json:"provider,omitempty"`
	Buckets  []ObjectStorageBucket `json:"buckets,omitempty"`
}

type ObjectStorageBucket struct {
	Name   string `json:"name"`
	Access string `json:"access,omitempty"`
	Public bool   `json:"public,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	Env    string `json:"env,omitempty"`
}

type Allocation struct {
	ID        string `json:"id"`
	TaskGroup string `json:"taskGroup"`
	Status    string `json:"status"`
	Lifecycle string `json:"lifecycle"`
	Healthy   *bool  `json:"healthy,omitempty"`
	NodeID    string `json:"nodeId,omitempty"`
	StartedAt string `json:"startedAt,omitempty"`
}

type AllocationSummary struct {
	Running   int                               `json:"running"`
	Active    int                               `json:"active"`
	Retained  int                               `json:"retained"`
	Total     int                               `json:"total"`
	ByProcess map[string]ProcessAllocationCount `json:"byProcess,omitempty"`
	ByStatus  map[string]int                    `json:"byStatus,omitempty"`
}

type ProcessAllocationCount struct {
	Running  int `json:"running"`
	Active   int `json:"active"`
	Retained int `json:"retained"`
	Total    int `json:"total"`
}

type HealthStatus struct {
	Status   string            `json:"status"`
	Services map[string]string `json:"services"`
	Network  NetworkStatus     `json:"network,omitempty"`
}

type SecretStatus struct {
	App                 string   `json:"app"`
	Declared            []string `json:"declared"`
	Encrypted           []string `json:"encrypted"`
	MissingEncrypted    []string `json:"missingEncrypted"`
	EncryptedUndeclared []string `json:"encryptedUndeclared"`
	PlainEnvWarnings    []string `json:"plainEnvWarnings"`
	OK                  bool     `json:"ok"`
}

type SecretMigrationPlan struct {
	GeneratedAt string                `json:"generatedAt"`
	App         string                `json:"app,omitempty"`
	Items       []SecretMigrationItem `json:"items"`
	Count       int                   `json:"count"`
}

type SecretMigrationItem struct {
	App       string `json:"app"`
	Field     string `json:"field"`
	Key       string `json:"key"`
	Declared  bool   `json:"declared"`
	Encrypted bool   `json:"encrypted"`
	Action    string `json:"action"`
}

type MigrationPlanApp struct {
	App   string              `json:"app"`
	Items []MigrationPlanItem `json:"items"`
}

type MigrationPlanItem struct {
	Key        string `json:"key"`
	Declared   bool   `json:"declared"`
	Encrypted  bool   `json:"encrypted"`
	InPlainEnv bool   `json:"inPlainEnv"`
	Action     string `json:"action"`
}

type NetworkStatus struct {
	Mode       string `json:"mode,omitempty"`
	BindAddr   string `json:"bindAddr,omitempty"`
	NomadAddr  string `json:"nomadAddr,omitempty"`
	ConsulAddr string `json:"consulAddr,omitempty"`
}

type RuntimeInfo struct {
	Backend      string   `json:"backend"`
	Version      string   `json:"version"`
	Available    bool     `json:"available"`
	TaskDriver   string   `json:"taskDriver"`
	BuildCmd     string   `json:"buildCmd"`
	Capabilities []string `json:"capabilities"`
}

type RuntimeBackend struct {
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Current   bool   `json:"current"`
}

type WorkloadConnector struct {
	Name            string   `json:"name"`
	Scheduler       string   `json:"scheduler"`
	Discovery       string   `json:"discovery"`
	Runtime         string   `json:"runtime"`
	Available       bool     `json:"available"`
	ProductionReady bool     `json:"productionReady"`
	LocalOnly       bool     `json:"localOnly"`
	Capabilities    []string `json:"capabilities"`
	Limitations     []string `json:"limitations"`
}

type RuntimeResponse struct {
	Active     RuntimeInfo         `json:"active"`
	Backends   []RuntimeBackend    `json:"backends"`
	Connector  WorkloadConnector   `json:"connector"`
	Connectors []WorkloadConnector `json:"connectors"`
}

type Deployment struct {
	ID            string   `json:"id"`
	App           string   `json:"app"`
	CommitSHA     string   `json:"commitSha"`
	ImageTag      string   `json:"imageTag"`
	SagaID        string   `json:"sagaId"`
	Status        string   `json:"status"`
	SourceKind    string   `json:"sourceKind,omitempty"`
	SourceRef     string   `json:"sourceRef,omitempty"`
	SourceDirty   bool     `json:"sourceDirty,omitempty"`
	SourceChanges []string `json:"sourceChanges,omitempty"`
	StartedAt     string   `json:"startedAt"`
}

type DeploymentStep struct {
	DeploymentID string                 `json:"deploymentId"`
	App          string                 `json:"app"`
	SagaID       string                 `json:"sagaId"`
	Step         string                 `json:"step"`
	Status       string                 `json:"status"`
	Attempt      int                    `json:"attempt,omitempty"`
	StartedAt    string                 `json:"startedAt"`
	FinishedAt   string                 `json:"finishedAt,omitempty"`
	DurationMs   int64                  `json:"durationMs,omitempty"`
	Message      string                 `json:"message,omitempty"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
}

type SagaEvent struct {
	ID        string            `json:"id"`
	SagaID    string            `json:"sagaId"`
	Timestamp string            `json:"timestamp"`
	Source    string            `json:"source"`
	App       string            `json:"app"`
	Category  string            `json:"category"`
	Action    string            `json:"action"`
	Message   string            `json:"message"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

type ValidationResult struct {
	App      string              `json:"app"`
	Valid    bool                `json:"valid"`
	Findings []ValidationFinding `json:"findings"`
}

type ValidationFinding struct {
	Severity    string `json:"severity"`
	Code        string `json:"code,omitempty"`
	Field       string `json:"field"`
	Message     string `json:"message"`
	Remediation string `json:"remediation,omitempty"`
}

type FleetValidationReport struct {
	SchemaVersion string              `json:"schemaVersion"`
	DocumentKind  string              `json:"documentKind"`
	Name          string              `json:"name,omitempty"`
	Valid         bool                `json:"valid"`
	Findings      []ValidationFinding `json:"findings"`
}

type FleetNodePool struct {
	Size        string            `json:"size"`
	Min         int               `json:"min"`
	Desired     int               `json:"desired"`
	Max         int               `json:"max"`
	Labels      map[string]string `json:"labels,omitempty"`
	Replacement struct {
		Strategy                string `json:"strategy,omitempty"`
		RequireCapacityHeadroom bool   `json:"requireCapacityHeadroom,omitempty"`
		DrainTimeout            string `json:"drainTimeout,omitempty"`
		RequireReadiness        bool   `json:"requireReadiness,omitempty"`
	} `json:"replacement,omitempty"`
}

type FleetInventory struct {
	SchemaVersion string                   `json:"schemaVersion"`
	Configured    bool                     `json:"configured"`
	Source        string                   `json:"source,omitempty"`
	Digest        string                   `json:"digest,omitempty"`
	Document      *FleetDocument           `json:"document,omitempty"`
	Validation    *FleetValidationReport   `json:"validation,omitempty"`
	NodePools     map[string]FleetNodePool `json:"nodePools"`
}

type FleetGitHubStatus struct {
	SchemaVersion string `json:"schemaVersion"`
	Configured    bool   `json:"configured"`
	Connected     bool   `json:"connected"`
	Repository    string `json:"repository,omitempty"`
	Installation  int64  `json:"installationId,omitempty"`
	Environment   string `json:"environment,omitempty"`
	PilotRunID    string `json:"pilotRunId,omitempty"`
	DefaultBranch string `json:"defaultBranch,omitempty"`
	ConfigPath    string `json:"configPath,omitempty"`
	PlanWorkflow  string `json:"planWorkflow,omitempty"`
	ApplyWorkflow string `json:"applyWorkflow,omitempty"`
	Message       string `json:"message,omitempty"`
}

// FleetDocument is the read-only, versioned source document returned with a
// configured inventory. It deliberately contains no provider credentials.
type FleetDocument struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Repository  string `json:"repository,omitempty"`
		Environment string `json:"environment,omitempty"`
		WorkflowURL string `json:"workflowUrl,omitempty"`
	} `json:"metadata,omitempty"`
	Cluster struct {
		Name     string `json:"name"`
		Provider string `json:"provider"`
		Region   string `json:"region"`
	} `json:"cluster"`
	NodePools        map[string]FleetNodePool `json:"nodePools"`
	ManagedDatabases []struct {
		Name    string `json:"name"`
		Engine  string `json:"engine"`
		Size    string `json:"size"`
		Region  string `json:"region"`
		Network struct {
			Exposure string `json:"exposure"`
			TLS      string `json:"tls"`
		} `json:"network"`
		ReadReplica *struct {
			Name   string `json:"name"`
			Region string `json:"region"`
		} `json:"readReplica,omitempty"`
	} `json:"managedDatabases,omitempty"`
}

type StatsResponse struct {
	Deploys struct {
		Total          int    `json:"total"`
		Success        int    `json:"success"`
		Failed         int    `json:"failed"`
		MostPopularApp string `json:"mostPopularApp,omitempty"`
		MostPopularN   int    `json:"mostPopularN,omitempty"`
	} `json:"deploys"`
	AppCount          int           `json:"appCount"`
	TotalAllocs       int           `json:"totalAllocs"`
	RunningAllocs     int           `json:"runningAllocs"`
	UptimeLeaderboard []UptimeEntry `json:"uptimeLeaderboard"`
}

type UptimeEntry struct {
	AllocID   string `json:"allocId"`
	JobID     string `json:"jobId"`
	TaskGroup string `json:"taskGroup"`
	Uptime    string `json:"uptime"`
	NodeName  string `json:"nodeName"`
	StartedAt string `json:"startedAt"`
}

type Snapshot struct {
	Filename  string `json:"filename"`
	Database  string `json:"database"`
	CommitSHA string `json:"commitSha,omitempty"`
	Timestamp string `json:"timestamp"`
	CreatedAt string `json:"createdAt,omitempty"`
	Size      int64  `json:"size"`
}

type RestoreReceipt struct {
	Status             string    `json:"status"`
	App                string    `json:"app"`
	Database           string    `json:"database"`
	Snapshot           Snapshot  `json:"snapshot"`
	PreRestoreSnapshot *Snapshot `json:"preRestoreSnapshot,omitempty"`
	RestoredAt         string    `json:"restoredAt"`
}

type SnapshotRetentionReceipt struct {
	Status     string     `json:"status"`
	App        string     `json:"app"`
	Keep       int        `json:"keep"`
	DryRun     bool       `json:"dryRun"`
	Kept       []Snapshot `json:"kept"`
	Pruned     []Snapshot `json:"pruned"`
	WouldPrune []Snapshot `json:"wouldPrune,omitempty"`
	AppliedAt  string     `json:"appliedAt"`
}

type AccessEvent struct {
	Timestamp  string `json:"timestamp"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Status     int    `json:"status"`
	DurationMs int64  `json:"durationMs"`
	ClientIP   string `json:"clientIp,omitempty"`
	Forwarded  string `json:"forwarded,omitempty"`
	CFIP       string `json:"cfConnectingIp,omitempty"`
	CFEmail    string `json:"cfAccessEmail,omitempty"`
	UserAgent  string `json:"userAgent,omitempty"`
}

type AccessObservation struct {
	App        string `json:"app"`
	Process    string `json:"process,omitempty"`
	Endpoint   string `json:"endpoint,omitempty"`
	Source     string `json:"source,omitempty"`
	ObservedAt string `json:"observedAt,omitempty"`
	Count      int64  `json:"count,omitempty"`
	Status     int    `json:"status,omitempty"`
}

type AccessPatternResponse struct {
	WindowHours    int             `json:"windowHours"`
	IdleAfterHours int             `json:"idleAfterHours"`
	Patterns       []AccessPattern `json:"patterns"`
}

type AccessPattern struct {
	App               string           `json:"app"`
	Process           string           `json:"process"`
	Type              string           `json:"type"`
	Status            string           `json:"status"`
	Endpoints         []string         `json:"endpoints,omitempty"`
	Sources           []string         `json:"sources,omitempty"`
	WindowHours       int              `json:"windowHours"`
	TotalRequests     int64            `json:"totalRequests"`
	Successes         int64            `json:"successes"`
	ClientErrors      int64            `json:"clientErrors"`
	ServerErrors      int64            `json:"serverErrors"`
	FirstSeen         string           `json:"firstSeen,omitempty"`
	LastSeen          string           `json:"lastSeen,omitempty"`
	QuietForHours     *float64         `json:"quietForHours,omitempty"`
	ActiveHours       int              `json:"activeHours"`
	ActiveWeekdays    []int            `json:"activeWeekdays,omitempty"`
	PeakHourUTC       *int             `json:"peakHourUtc,omitempty"`
	HourlyUTC         map[string]int64 `json:"hourlyUtc"`
	WeekdayUTC        map[string]int64 `json:"weekdayUtc"`
	IdleCandidate     bool             `json:"idleCandidate"`
	IdleReason        string           `json:"idleReason,omitempty"`
	RecommendedAction string           `json:"recommendedAction"`
	Confidence        string           `json:"confidence"`
}

type CloudflareAccessStatus struct {
	Configured         bool     `json:"configured"`
	APITokenConfigured bool     `json:"apiTokenConfigured"`
	ZoneIDConfigured   bool     `json:"zoneIdConfigured"`
	LogpushConfigured  bool     `json:"logpushConfigured"`
	HostnameCount      int      `json:"hostnameCount"`
	Hostnames          []string `json:"hostnames,omitempty"`
}

type CloudflareSyncReceipt struct {
	WindowHours int                      `json:"windowHours"`
	Since       string                   `json:"since"`
	Until       string                   `json:"until"`
	Hosts       []CloudflareHostSyncInfo `json:"hosts"`
	Recorded    int                      `json:"recorded"`
	Skipped     int                      `json:"skipped"`
	Errors      []string                 `json:"errors,omitempty"`
}

type CloudflareHostSyncInfo struct {
	Hostname string `json:"hostname"`
	App      string `json:"app"`
	Process  string `json:"process"`
	Recorded int    `json:"recorded"`
	Error    string `json:"error,omitempty"`
}

type BeaconEvent struct {
	ID                  string                 `json:"id"`
	Source              string                 `json:"source"`
	App                 string                 `json:"app,omitempty"`
	Environment         string                 `json:"environment,omitempty"`
	Type                string                 `json:"type"`
	Severity            string                 `json:"severity"`
	State               string                 `json:"state,omitempty"`
	Title               string                 `json:"title"`
	Body                string                 `json:"body"`
	DedupeKey           string                 `json:"dedupeKey"`
	OccurredAt          string                 `json:"occurredAt"`
	AcknowledgedAt      string                 `json:"acknowledgedAt,omitempty"`
	AcknowledgedBy      string                 `json:"acknowledgedBy,omitempty"`
	AcknowledgementNote string                 `json:"acknowledgementNote,omitempty"`
	SnoozedUntil        string                 `json:"snoozedUntil,omitempty"`
	Metadata            map[string]interface{} `json:"metadata,omitempty"`
}

type AlertRule struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Severity    string   `json:"severity"`
	EventTypes  []string `json:"eventTypes"`
	Description string   `json:"description"`
	Runbook     string   `json:"runbook,omitempty"`
}

type CronState struct {
	App      string    `json:"app"`
	Process  string    `json:"process"`
	Paused   bool      `json:"paused"`
	Schedule string    `json:"schedule"`
	Runs     []CronRun `json:"runs,omitempty"`
}

type CronRun struct {
	JobID     string `json:"jobId"`
	Status    string `json:"status"`
	StartedAt string `json:"startedAt"`
}

type FuncExecution struct {
	ID         string `json:"id"`
	App        string `json:"app"`
	Process    string `json:"process"`
	Status     string `json:"status"`
	ExitCode   int    `json:"exitCode,omitempty"`
	StartedAt  string `json:"startedAt"`
	FinishedAt string `json:"finishedAt,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
}

type ContextDBOpsSummary struct {
	GeneratedAt    string                      `json:"generatedAt"`
	App            *AppStatus                  `json:"app,omitempty"`
	Services       []ServiceManifestEntry      `json:"services"`
	WebURL         string                      `json:"webUrl,omitempty"`
	WorkerURL      string                      `json:"workerUrl,omitempty"`
	Worker         *ContextDBWorkerStatus      `json:"worker,omitempty"`
	ProviderGate   ContextDBProviderGate       `json:"providerGate"`
	Queue          ContextDBReviewQueue        `json:"queue"`
	WorkerRuns     []ContextDBWorkerRun        `json:"workerRuns"`
	FeedbackEvents []ContextDBFeedbackEvent    `json:"feedbackEvents"`
	Rollbacks      []ContextDBFeedbackRollback `json:"rollbacks"`
	Snapshots      []Snapshot                  `json:"snapshots"`
	Deployments    []Deployment                `json:"deployments"`
	Secrets        *SecretStatus               `json:"secrets,omitempty"`
	AccessEvents   []AccessEvent               `json:"accessEvents"`
	Warnings       []string                    `json:"warnings,omitempty"`
}

type ContextDBProviderGate struct {
	Ready               bool   `json:"ready"`
	Reason              string `json:"reason,omitempty"`
	ProviderBacked      int    `json:"providerBacked"`
	MutationEnabled     int    `json:"mutationEnabled"`
	MissingProviderKeys int    `json:"missingProviderKeys"`
	Warnings            int    `json:"warnings"`
	Errors              int    `json:"errors"`
}

type ContextDBReviewQueue struct {
	Items []ContextDBReviewItem `json:"items"`
	Total int                   `json:"total"`
	Error string                `json:"error,omitempty"`
}

type ContextDBReviewItem struct {
	ReviewID string `json:"review_id"`
	NodeID   string `json:"node_id"`
	Type     string `json:"type"`
	Status   string `json:"status"`
	Owner    string `json:"owner"`
	Reason   string `json:"reason"`
}

type ContextDBWorkerStatus struct {
	Status string                `json:"status"`
	Worker string                `json:"worker"`
	DryRun bool                  `json:"dry_run"`
	Policy ContextDBPolicyReport `json:"policy"`
}

type ContextDBPolicyReport struct {
	GeneratedAt string                     `json:"generated_at"`
	DryRun      bool                       `json:"dry_run"`
	Namespaces  []ContextDBNamespacePolicy `json:"namespaces"`
	Totals      ContextDBPolicyTotals      `json:"totals"`
}

type ContextDBNamespacePolicy struct {
	Namespace             string   `json:"namespace"`
	Mode                  string   `json:"mode"`
	PolicyPreset          string   `json:"policy_preset"`
	DryRun                bool     `json:"dry_run"`
	Evaluator             string   `json:"evaluator"`
	Provider              string   `json:"provider"`
	ProviderKeyRequired   bool     `json:"provider_key_required"`
	ProviderKeyConfigured bool     `json:"provider_key_configured"`
	AllowedActions        []string `json:"allowed_actions"`
	MutationAllowed       bool     `json:"mutation_allowed"`
	Warnings              []string `json:"warnings"`
	OK                    bool     `json:"ok"`
	Error                 string   `json:"error"`
}

type ContextDBPolicyTotals struct {
	Namespaces          int `json:"namespaces"`
	MutationEnabled     int `json:"mutation_enabled"`
	ProviderBacked      int `json:"provider_backed"`
	MissingProviderKeys int `json:"missing_provider_keys"`
	Warnings            int `json:"warnings"`
	Errors              int `json:"errors"`
}

type ContextDBWorkerRun struct {
	CycleID     string                       `json:"cycle_id"`
	Namespace   string                       `json:"namespace"`
	Mode        string                       `json:"mode"`
	Evaluator   string                       `json:"evaluator"`
	DryRun      bool                         `json:"dry_run"`
	Scanned     int                          `json:"scanned"`
	Applied     int                          `json:"applied"`
	Skipped     int                          `json:"skipped"`
	Errors      int                          `json:"errors"`
	GeneratedAt string                       `json:"generated_at"`
	Decisions   []ContextDBWorkerRunDecision `json:"decisions,omitempty"`
}

type ContextDBWorkerRunDecision struct {
	ReviewID              string `json:"review_id"`
	NodeID                string `json:"node_id"`
	Type                  string `json:"type"`
	Action                string `json:"action"`
	Applied               bool   `json:"applied"`
	Reason                string `json:"reason"`
	FeedbackEventID       string `json:"feedback_event_id,omitempty"`
	ReviewDecisionEventID string `json:"review_decision_event_id,omitempty"`
}

type ContextDBFeedbackEvent struct {
	EventID    string  `json:"event_id"`
	Namespace  string  `json:"namespace"`
	NodeID     string  `json:"node_id"`
	Action     string  `json:"action"`
	Reason     string  `json:"reason"`
	Confidence float64 `json:"confidence"`
	TxTime     string  `json:"tx_time"`
}

type ContextDBFeedbackRollback struct {
	EventID            string  `json:"event_id"`
	RolledBackEventID  string  `json:"rolled_back_event_id"`
	NodeID             string  `json:"node_id"`
	Action             string  `json:"action"`
	PreviousConfidence float64 `json:"previous_confidence"`
	RestoredConfidence float64 `json:"restored_confidence"`
	Reason             string  `json:"reason"`
	Owner              string  `json:"owner"`
	TxTime             string  `json:"tx_time"`
}

type PlatformOpsSummary struct {
	GeneratedAt   string                   `json:"generatedAt"`
	NetworkMode   string                   `json:"networkMode,omitempty"`
	Services      PlatformServiceSummary   `json:"services"`
	Deployments   PlatformDeploySummary    `json:"deployments"`
	Operations    PlatformOperationSummary `json:"operations"`
	Secrets       PlatformSecretSummary    `json:"secrets"`
	Snapshots     []PlatformSnapshotStatus `json:"snapshots"`
	Access        PlatformAccessSummary    `json:"access"`
	Observability PlatformObserveSummary   `json:"observability"`
	Warnings      []string                 `json:"warnings,omitempty"`
}

type Operation struct {
	ID            string                 `json:"id"`
	Kind          string                 `json:"kind"`
	App           string                 `json:"app,omitempty"`
	SagaID        string                 `json:"sagaId,omitempty"`
	Ref           string                 `json:"ref,omitempty"`
	Status        string                 `json:"status"`
	Risk          string                 `json:"risk,omitempty"`
	Source        string                 `json:"source,omitempty"`
	Message       string                 `json:"message,omitempty"`
	Payload       map[string]interface{} `json:"payload,omitempty"`
	Metadata      map[string]interface{} `json:"metadata,omitempty"`
	Attempts      int                    `json:"attempts,omitempty"`
	MaxAttempts   int                    `json:"maxAttempts,omitempty"`
	LockedBy      string                 `json:"lockedBy,omitempty"`
	LockedUntil   string                 `json:"lockedUntil,omitempty"`
	NextAttemptAt string                 `json:"nextAttemptAt,omitempty"`
	LastError     string                 `json:"lastError,omitempty"`
	StartedAt     string                 `json:"startedAt"`
	UpdatedAt     string                 `json:"updatedAt"`
	FinishedAt    string                 `json:"finishedAt,omitempty"`
}

type PlatformOperationSummary struct {
	Recent   []Operation    `json:"recent"`
	Active   []Operation    `json:"active"`
	ByKind   map[string]int `json:"byKind"`
	ByStatus map[string]int `json:"byStatus"`
}

type WebhookDelivery struct {
	ID         string                 `json:"id"`
	Provider   string                 `json:"provider"`
	Event      string                 `json:"event,omitempty"`
	DeliveryID string                 `json:"deliveryId,omitempty"`
	Repository string                 `json:"repository,omitempty"`
	Ref        string                 `json:"ref,omitempty"`
	Branch     string                 `json:"branch,omitempty"`
	App        string                 `json:"app,omitempty"`
	SagaID     string                 `json:"sagaId,omitempty"`
	Status     string                 `json:"status"`
	Reason     string                 `json:"reason,omitempty"`
	RemoteAddr string                 `json:"remoteAddr,omitempty"`
	UserAgent  string                 `json:"userAgent,omitempty"`
	Payload    map[string]interface{} `json:"payload,omitempty"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
	ReceivedAt string                 `json:"receivedAt"`
	UpdatedAt  string                 `json:"updatedAt"`
}

type WebhookReplayResponse struct {
	SagaID      string `json:"sagaId"`
	OperationID string `json:"operationId"`
	App         string `json:"app"`
	Mode        string `json:"mode"`
	Status      string `json:"status"`
	Replayed    bool   `json:"replayed,omitempty"`
}

type EnqueueResponse struct {
	SagaID      string `json:"sagaId"`
	OperationID string `json:"operationId"`
	Status      string `json:"status"`
	Replayed    bool   `json:"replayed,omitempty"`
}

type PlatformReleaseList struct {
	Current  string            `json:"current,omitempty"`
	Releases []PlatformRelease `json:"releases"`
}

type PlatformRelease struct {
	SHA            string `json:"sha"`
	Version        string `json:"version"`
	DisplayVersion string `json:"displayVersion,omitempty"`
	CreatedAt      string `json:"createdAt"`
	Path           string `json:"path"`
	Current        bool   `json:"current"`
}

type PlatformServiceSummary struct {
	Total    int            `json:"total"`
	ByType   map[string]int `json:"byType"`
	ByStatus map[string]int `json:"byStatus"`
	Public   int            `json:"public"`
	Private  int            `json:"private"`
	Local    int            `json:"local"`
	Internal int            `json:"internal"`
}

type PlatformDeploySummary struct {
	Recent     []Deployment `json:"recent"`
	Dirty      []Deployment `json:"dirty"`
	Failed     int          `json:"failed"`
	Successful int          `json:"successful"`
}

type PlatformSecretSummary struct {
	OK             int            `json:"ok"`
	NeedsAttention int            `json:"needsAttention"`
	MigrationItems int            `json:"migrationItems"`
	Apps           []SecretStatus `json:"apps"`
}

type PlatformSnapshotStatus struct {
	App       string    `json:"app"`
	Database  string    `json:"database,omitempty"`
	Keep      int       `json:"keep"`
	Count     int       `json:"count"`
	OverLimit int       `json:"overLimit"`
	Latest    *Snapshot `json:"latest,omitempty"`
}

type PlatformAccessSummary struct {
	Recent      []AccessEvent  `json:"recent"`
	TotalRecent int            `json:"totalRecent"`
	ByStatus    map[string]int `json:"byStatus"`
	ByClientIP  map[string]int `json:"byClientIp"`
}

type PlatformObserveSummary struct {
	Enabled         bool   `json:"enabled"`
	LogsEnabled     bool   `json:"logsEnabled"`
	LogFormat       string `json:"logFormat"`
	ServiceName     string `json:"serviceName,omitempty"`
	OTLPEndpoint    string `json:"otlpEndpoint,omitempty"`
	BundleAvailable bool   `json:"bundleAvailable"`
	Retention       string `json:"retention,omitempty"`
}

type ObservabilityBundle struct {
	GeneratedAt       string            `json:"generatedAt"`
	Retention         string            `json:"retention"`
	PrometheusConfig  string            `json:"prometheusConfig"`
	AlertRules        string            `json:"alertRules"`
	GrafanaDatasource string            `json:"grafanaDatasource"`
	GrafanaDashboard  string            `json:"grafanaDashboard"`
	ServiceSpecs      map[string]string `json:"serviceSpecs"`
}

type ObservabilityInstallReceipt struct {
	Status    string   `json:"status"`
	AppsDir   string   `json:"appsDir"`
	Installed []string `json:"installed"`
	Skipped   []string `json:"skipped,omitempty"`
	Files     []string `json:"files"`
}

type ProductionReadinessReport struct {
	Schema      string                     `json:"schema"`
	GeneratedAt string                     `json:"generatedAt"`
	Status      string                     `json:"status"`
	Summary     ProductionReadinessSummary `json:"summary"`
	Checks      []ProductionReadinessCheck `json:"checks"`
}

type ProductionReadinessSummary struct {
	Passed   int `json:"passed"`
	Warnings int `json:"warnings"`
	Failed   int `json:"failed"`
	Total    int `json:"total"`
}

type ProductionReadinessCheck struct {
	ID          string         `json:"id"`
	Category    string         `json:"category"`
	Status      string         `json:"status"`
	Title       string         `json:"title"`
	Detail      string         `json:"detail"`
	Remediation string         `json:"remediation,omitempty"`
	Evidence    map[string]any `json:"evidence,omitempty"`
}

type MutationAuditEvent struct {
	ID               string                 `json:"id"`
	RequestID        string                 `json:"requestId,omitempty"`
	PrincipalSubject string                 `json:"principalSubject"`
	DeviceID         string                 `json:"deviceId,omitempty"`
	KeyID            string                 `json:"keyId,omitempty"`
	Scopes           []string               `json:"scopes,omitempty"`
	Method           string                 `json:"method"`
	Path             string                 `json:"path"`
	Status           int                    `json:"status"`
	Outcome          string                 `json:"outcome"`
	StartedAt        string                 `json:"startedAt"`
	DurationMs       int64                  `json:"durationMs"`
	Integrity        string                 `json:"integrity"`
	Incident         *MutationAuditIncident `json:"incident,omitempty"`
}

type MutationAuditIncident struct {
	ID             string `json:"id"`
	AuditEventID   string `json:"auditEventId"`
	ReasonCode     string `json:"reasonCode"`
	Explanation    string `json:"explanation"`
	AcknowledgedBy string `json:"acknowledgedBy"`
	AcknowledgedAt string `json:"acknowledgedAt"`
	KeyID          string `json:"keyId,omitempty"`
	Integrity      string `json:"integrity"`
}

type RecoveryDrill struct {
	ID          string            `json:"id"`
	Kind        string            `json:"kind"`
	Target      string            `json:"target,omitempty"`
	Status      string            `json:"status"`
	InitiatedBy string            `json:"initiatedBy"`
	Evidence    map[string]string `json:"evidence,omitempty"`
	StartedAt   string            `json:"startedAt"`
	FinishedAt  string            `json:"finishedAt,omitempty"`
}

// API methods

func (c *Client) Health() (*HealthStatus, error) {
	var h HealthStatus
	if err := c.get("/api/health", &h); err != nil {
		return nil, err
	}
	return &h, nil
}

func (c *Client) RuntimeInfo() (*RuntimeResponse, error) {
	var response RuntimeResponse
	if err := c.get("/api/v1/host/runtime", &response); err != nil {
		return nil, err
	}
	return &response, nil
}

func (c *Client) ProductionReadiness() (*ProductionReadinessReport, error) {
	var report ProductionReadinessReport
	if err := c.get("/api/v1/production/readiness", &report); err != nil {
		return nil, err
	}
	return &report, nil
}

func (c *Client) MutationAudits(limit int) ([]MutationAuditEvent, error) {
	var response struct {
		Events []MutationAuditEvent `json:"events"`
	}
	if err := c.get(fmt.Sprintf("/api/v1/audit/mutations?limit=%d", limit), &response); err != nil {
		return nil, err
	}
	return response.Events, nil
}

func (c *Client) AcknowledgeMutationAuditIncident(id, reasonCode, explanation string) (*MutationAuditIncident, error) {
	body, _ := json.Marshal(map[string]string{"reasonCode": reasonCode, "explanation": explanation})
	var incident MutationAuditIncident
	if err := c.postJSON("/api/v1/audit/mutations/"+url.PathEscape(id)+"/incident", string(body), &incident); err != nil {
		return nil, err
	}
	return &incident, nil
}

func (c *Client) RecoveryDrills(limit int) ([]RecoveryDrill, error) {
	var response struct {
		Drills []RecoveryDrill `json:"drills"`
	}
	if err := c.get(fmt.Sprintf("/api/v1/production/drills?limit=%d", limit), &response); err != nil {
		return nil, err
	}
	return response.Drills, nil
}

func (c *Client) StartRecoveryDrill(kind, target string) (*RecoveryDrill, error) {
	body, _ := json.Marshal(map[string]string{"kind": kind, "target": target})
	var drill RecoveryDrill
	if err := c.postJSON("/api/v1/production/drills", string(body), &drill); err != nil {
		return nil, err
	}
	return &drill, nil
}

func (c *Client) CompleteRecoveryDrill(id, status string, evidence map[string]string) (*RecoveryDrill, error) {
	body, _ := json.Marshal(map[string]interface{}{"status": status, "evidence": evidence})
	var drill RecoveryDrill
	if err := c.postJSON("/api/v1/production/drills/"+url.PathEscape(id)+"/complete", string(body), &drill); err != nil {
		return nil, err
	}
	return &drill, nil
}

func (c *Client) ListApps() ([]AppStatus, error) {
	var apps []AppStatus
	if err := c.get("/api/v1/apps", &apps); err != nil {
		return nil, err
	}
	return apps, nil
}

func (c *Client) ServiceManifest() (*ServiceManifest, error) {
	var manifest ServiceManifest
	if err := c.get("/api/v1/services/manifest", &manifest); err != nil {
		return nil, err
	}
	return &manifest, nil
}

func (c *Client) ContextDBOps(namespace, mode string, limit int) (*ContextDBOpsSummary, error) {
	values := url.Values{}
	if namespace != "" {
		values.Set("namespace", namespace)
	}
	if mode != "" {
		values.Set("mode", mode)
	}
	if limit > 0 {
		values.Set("limit", fmt.Sprintf("%d", limit))
	}
	path := "/api/ops/contextdb"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var summary ContextDBOpsSummary
	if err := c.get(path, &summary); err != nil {
		return nil, err
	}
	return &summary, nil
}

func (c *Client) PlatformOps() (*PlatformOpsSummary, error) {
	var summary PlatformOpsSummary
	if err := c.get("/api/ops/platform", &summary); err != nil {
		return nil, err
	}
	return &summary, nil
}

// ActiveOperationCount reads the complete drain surface used by platform
// smoke. Queued Fleet apply-dispatch receipts are retained in Norn's shared
// control database, but do not mutate Mini workloads and are preserved by the
// Mini platform-upgrade drain. A running Fleet dispatch and every other active
// operation still block smoke. PlatformOps is a recent-activity view and may
// contain only a bounded window of operations.
func (c *Client) ActiveOperationCount(excludeID string) (int, error) {
	values := url.Values{}
	if excludeID = strings.TrimSpace(excludeID); excludeID != "" {
		values.Set("excludeId", excludeID)
	}
	path := "/api/v1/operations/active"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var result struct {
		Count      int         `json:"count"`
		Operations []Operation `json:"operations"`
	}
	if err := c.get(path, &result); err != nil {
		return 0, err
	}
	if result.Count != len(result.Operations) || len(result.Operations) >= 100 {
		return 0, fmt.Errorf("active operation response is inconsistent or may be truncated")
	}
	active := 0
	seen := make(map[string]struct{}, len(result.Operations))
	for _, operation := range result.Operations {
		if operation.ID == "" || operation.Kind == "" || (operation.Status != "queued" && operation.Status != "running") {
			return 0, fmt.Errorf("active operation response contains a malformed entry")
		}
		if _, exists := seen[operation.ID]; exists {
			return 0, fmt.Errorf("active operation response contains duplicate IDs")
		}
		seen[operation.ID] = struct{}{}
		if operation.ID == strings.TrimSpace(excludeID) {
			continue
		}
		if operation.Kind == "fleet.github.apply-dispatch" && operation.Status == "queued" {
			continue
		}
		active++
	}
	return active, nil
}

func (c *Client) ObservabilityBundle() (*ObservabilityBundle, error) {
	var bundle ObservabilityBundle
	if err := c.get("/api/observability/bundle", &bundle); err != nil {
		return nil, err
	}
	return &bundle, nil
}

func (c *Client) InstallObservabilityServices(overwrite bool) (*ObservabilityInstallReceipt, error) {
	path := "/api/observability/services/install"
	if overwrite {
		path += "?overwrite=true"
	}
	var receipt ObservabilityInstallReceipt
	if err := c.postJSON(path, "{}", &receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}

func (c *Client) ListOperations(active bool, limit int) ([]Operation, error) {
	values := url.Values{}
	if active {
		values.Set("active", "true")
	}
	if limit > 0 {
		values.Set("limit", fmt.Sprintf("%d", limit))
	}
	path := "/api/v1/operations"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var resp struct {
		Operations []Operation `json:"operations"`
	}
	if err := c.get(path, &resp); err != nil {
		return nil, err
	}
	return resp.Operations, nil
}

func (c *Client) GetOperation(id string) (*Operation, error) {
	var op Operation
	if err := c.get("/api/v1/operations/"+url.PathEscape(id), &op); err != nil {
		return nil, err
	}
	return &op, nil
}

func (c *Client) QueuePlatformPreflight(ref, idempotencyKey string) (*Operation, error) {
	return c.queueMaintenance("/api/v1/platform/preflights", idempotencyKey, map[string]interface{}{"ref": ref})
}

func (c *Client) QueuePlatformUpgrade(ref, mode, drainMode, idempotencyKey string) (*Operation, error) {
	return c.queueMaintenance("/api/v1/platform/upgrades", idempotencyKey, map[string]interface{}{"ref": ref, "mode": mode, "drainMode": drainMode})
}

func (c *Client) QueuePlatformSmoke(idempotencyKey string) (*Operation, error) {
	return c.queueMaintenance("/api/v1/platform/smoke", idempotencyKey, map[string]interface{}{})
}

func (c *Client) QueuePlatformRollback(sha, idempotencyKey string) (*Operation, error) {
	return c.queueMaintenance("/api/v1/platform/rollbacks", idempotencyKey, map[string]interface{}{"sha": sha})
}

func (c *Client) QueueHostAssurance(idempotencyKey string) (*Operation, error) {
	return c.queueMaintenance("/api/v1/host/assurances", idempotencyKey, map[string]interface{}{})
}

func (c *Client) queueMaintenance(path, idempotencyKey string, request map[string]interface{}) (*Operation, error) {
	body, _ := json.Marshal(request)
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+path, strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKey)
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		responseBody, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(responseBody))
	}
	var op Operation
	if err := json.NewDecoder(resp.Body).Decode(&op); err != nil {
		return nil, err
	}
	return &op, nil
}

func (c *Client) ListEvents(app, eventType, severity string, limit int) ([]BeaconEvent, int, error) {
	values := url.Values{}
	if app != "" {
		values.Set("app", app)
	}
	if eventType != "" {
		values.Set("type", eventType)
	}
	if severity != "" {
		values.Set("severity", severity)
	}
	if limit > 0 {
		values.Set("limit", fmt.Sprintf("%d", limit))
	}
	path := "/api/events"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var resp struct {
		Events []BeaconEvent `json:"events"`
		Total  int           `json:"total"`
	}
	if err := c.get(path, &resp); err != nil {
		return nil, 0, err
	}
	return resp.Events, resp.Total, nil
}

func (c *Client) ListCorrelatedEvents(correlationKey string, limit int) ([]BeaconEvent, error) {
	return c.ListCorrelatedEventsScoped(correlationKey, limit, "", "", "")
}

func (c *Client) ListCorrelatedEventsScoped(correlationKey string, limit int, source, app, environment string) ([]BeaconEvent, error) {
	values := url.Values{}
	values.Set("key", correlationKey)
	if limit > 0 {
		values.Set("limit", fmt.Sprintf("%d", limit))
	}
	if source != "" {
		values.Set("source", source)
	}
	if app != "" {
		values.Set("app", app)
	}
	if environment != "" {
		values.Set("environment", environment)
	}
	path := "/api/events/correlated?" + values.Encode()
	var resp struct {
		Events []BeaconEvent `json:"events"`
	}
	if err := c.get(path, &resp); err != nil {
		return nil, err
	}
	return resp.Events, nil
}

type ActiveIncident struct {
	CorrelationKey string `json:"correlationKey"`
	Source         string `json:"source"`
	App            string `json:"app"`
	Environment    string `json:"environment,omitempty"`
	LatestSeverity string `json:"latestSeverity"`
	LatestType     string `json:"latestType"`
	LatestTitle    string `json:"latestTitle"`
	EventCount     int    `json:"eventCount"`
	FirstSeen      string `json:"firstSeen"`
	LastSeen       string `json:"lastSeen"`
	OpenCount      int    `json:"openCount"`
	LatestEventID  string `json:"latestEventId"`
}

type OperatorInbox struct {
	GeneratedAt string                     `json:"generatedAt"`
	Summary     OperatorInboxSummary       `json:"summary"`
	Items       []OperatorInboxItem        `json:"items"`
	Actions     []OperatorActionDescriptor `json:"actions"`
}

type OperatorInboxSummary struct {
	OpenIncidents      int `json:"openIncidents"`
	ActiveOperations   int `json:"activeOperations"`
	DeployRisks        int `json:"deployRisks"`
	CronRisks          int `json:"cronRisks"`
	SnapshotRisks      int `json:"snapshotRisks"`
	SecretRisks        int `json:"secretRisks"`
	WakeTargets        int `json:"wakeTargets"`
	RecommendedActions int `json:"recommendedActions"`
}

type OperatorInboxItem struct {
	ID             string                 `json:"id"`
	Kind           string                 `json:"kind"`
	App            string                 `json:"app,omitempty"`
	Process        string                 `json:"process,omitempty"`
	Severity       string                 `json:"severity"`
	Status         string                 `json:"status,omitempty"`
	Title          string                 `json:"title"`
	Body           string                 `json:"body,omitempty"`
	CorrelationKey string                 `json:"correlationKey,omitempty"`
	DedupeKey      string                 `json:"dedupeKey,omitempty"`
	OccurredAt     string                 `json:"occurredAt,omitempty"`
	Action         string                 `json:"action,omitempty"`
	ActionURL      string                 `json:"actionUrl,omitempty"`
	Evidence       []string               `json:"evidence,omitempty"`
	Metadata       map[string]interface{} `json:"metadata,omitempty"`
}

type OperatorCronOverview struct {
	GeneratedAt string              `json:"generatedAt"`
	Entries     []OperatorCronEntry `json:"entries"`
}

type OperatorCronEntry struct {
	App             string   `json:"app"`
	Process         string   `json:"process"`
	Schedule        string   `json:"schedule"`
	Timezone        string   `json:"timezone"`
	Paused          bool     `json:"paused"`
	Status          string   `json:"status,omitempty"`
	ParentJobID     string   `json:"parentJobId"`
	LastRunAtLocal  string   `json:"lastRunAtLocal,omitempty"`
	NextRunAtLocal  string   `json:"nextRunAtLocal,omitempty"`
	ChildrenPending int64    `json:"childrenPending,omitempty"`
	ChildrenRunning int64    `json:"childrenRunning,omitempty"`
	ChildrenDead    int64    `json:"childrenDead,omitempty"`
	Risk            string   `json:"risk,omitempty"`
	Evidence        []string `json:"evidence,omitempty"`
}

type OperatorWakeTargets struct {
	GeneratedAt string               `json:"generatedAt"`
	Targets     []OperatorWakeTarget `json:"targets"`
}

type OperatorWakeTarget struct {
	App       string   `json:"app"`
	Process   string   `json:"process"`
	Endpoint  string   `json:"endpoint"`
	Exposure  string   `json:"exposure"`
	Status    string   `json:"status"`
	Instances int      `json:"instances"`
	Ready     bool     `json:"ready"`
	WakeURL   string   `json:"wakeUrl"`
	Evidence  []string `json:"evidence,omitempty"`
}

type OperatorDeployConfidence struct {
	GeneratedAt string                        `json:"generatedAt"`
	Apps        []OperatorDeployConfidenceApp `json:"apps"`
}

type OperatorDeployConfidenceApp struct {
	App             string       `json:"app"`
	Confidence      string       `json:"confidence"`
	Recent          []Deployment `json:"recent"`
	LastStatus      string       `json:"lastStatus,omitempty"`
	AutoRollback    bool         `json:"autoRollback"`
	CanaryProcesses []string     `json:"canaryProcesses,omitempty"`
	Evidence        []string     `json:"evidence,omitempty"`
	PreflightURL    string       `json:"preflightUrl"`
	DeployURL       string       `json:"deployUrl"`
}

type OperatorSnapshotReadiness struct {
	GeneratedAt string                         `json:"generatedAt"`
	Apps        []OperatorSnapshotReadinessApp `json:"apps"`
}

type OperatorSnapshotReadinessApp struct {
	App          string    `json:"app"`
	Database     string    `json:"database,omitempty"`
	Status       string    `json:"status"`
	Keep         int       `json:"keep"`
	Count        int       `json:"count"`
	OverLimit    int       `json:"overLimit"`
	Latest       *Snapshot `json:"latest,omitempty"`
	RemoteExport bool      `json:"remoteExport"`
	PreRestore   bool      `json:"preRestore"`
	Evidence     []string  `json:"evidence,omitempty"`
	ListURL      string    `json:"listUrl"`
	ExportURL    string    `json:"exportUrl"`
}

type OperatorAuthHints struct {
	GeneratedAt string             `json:"generatedAt"`
	Principles  []string           `json:"principles"`
	Patterns    []OperatorAuthHint `json:"patterns"`
}

type OperatorAuthHint struct {
	Name       string   `json:"name"`
	UseWhen    string   `json:"useWhen"`
	Command    string   `json:"command"`
	Evidence   []string `json:"evidence,omitempty"`
	SecretSafe bool     `json:"secretSafe"`
}

type OperatorActionCatalog struct {
	GeneratedAt string                     `json:"generatedAt"`
	Actions     []OperatorActionDescriptor `json:"actions"`
}

type OperatorActionDescriptor struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	BodySchema  string   `json:"bodySchema,omitempty"`
	Risk        string   `json:"risk"`
	MobileReady bool     `json:"mobileReady"`
	Requires    []string `json:"requires,omitempty"`
}

type EventReconcileDecision struct {
	EventID  string   `json:"eventId"`
	App      string   `json:"app,omitempty"`
	Type     string   `json:"type"`
	Severity string   `json:"severity"`
	Title    string   `json:"title"`
	Action   string   `json:"action"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence,omitempty"`
}

type EventReconcileResponse struct {
	DryRun      bool                     `json:"dryRun"`
	Scanned     int                      `json:"scanned"`
	Reconciled  int                      `json:"reconciled"`
	NeedsReview int                      `json:"needsReview"`
	Decisions   []EventReconcileDecision `json:"decisions"`
}

func (c *Client) ListActiveIncidents(limit int) ([]ActiveIncident, error) {
	values := url.Values{}
	if limit > 0 {
		values.Set("limit", fmt.Sprintf("%d", limit))
	}
	path := "/api/events/active"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var resp struct {
		Incidents []ActiveIncident `json:"incidents"`
	}
	if err := c.get(path, &resp); err != nil {
		return nil, err
	}
	return resp.Incidents, nil
}

func (c *Client) OperatorInbox() (*OperatorInbox, error) {
	var resp OperatorInbox
	if err := c.get("/api/operator/inbox", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) OperatorCronOverview() (*OperatorCronOverview, error) {
	var resp OperatorCronOverview
	if err := c.get("/api/operator/cron", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) OperatorWakeTargets() (*OperatorWakeTargets, error) {
	var resp OperatorWakeTargets
	if err := c.get("/api/operator/wake-targets", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) OperatorDeployConfidence() (*OperatorDeployConfidence, error) {
	var resp OperatorDeployConfidence
	if err := c.get("/api/operator/deploy-confidence", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) OperatorSnapshotReadiness() (*OperatorSnapshotReadiness, error) {
	var resp OperatorSnapshotReadiness
	if err := c.get("/api/operator/snapshot-readiness", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) OperatorAuthHints() (*OperatorAuthHints, error) {
	var resp OperatorAuthHints
	if err := c.get("/api/operator/auth-hints", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) OperatorActions() (*OperatorActionCatalog, error) {
	var resp OperatorActionCatalog
	if err := c.get("/api/operator/actions", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ReconcileEvents(app string, limit int, dryRun bool, by string) (*EventReconcileResponse, error) {
	body, _ := json.Marshal(map[string]interface{}{
		"app":    app,
		"limit":  limit,
		"dryRun": dryRun,
		"by":     by,
	})
	var resp EventReconcileResponse
	if err := c.postJSON("/api/events/reconcile", string(body), &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) GetEvent(id string) (*BeaconEvent, error) {
	var event BeaconEvent
	if err := c.get("/api/events/"+url.PathEscape(id), &event); err != nil {
		return nil, err
	}
	return &event, nil
}

func (c *Client) AcknowledgeEvent(id, by, note string) (*BeaconEvent, error) {
	body, _ := json.Marshal(map[string]string{"by": by, "note": note})
	var event BeaconEvent
	if err := c.postJSON("/api/events/"+url.PathEscape(id)+"/ack", string(body), &event); err != nil {
		return nil, err
	}
	return &event, nil
}

func (c *Client) SnoozeEvent(id, by, note, duration, until string) (*BeaconEvent, error) {
	body, _ := json.Marshal(map[string]string{
		"by":       by,
		"note":     note,
		"duration": duration,
		"until":    until,
	})
	var event BeaconEvent
	if err := c.postJSON("/api/events/"+url.PathEscape(id)+"/snooze", string(body), &event); err != nil {
		return nil, err
	}
	return &event, nil
}

func (c *Client) OpenEvent(id string) (*BeaconEvent, error) {
	var event BeaconEvent
	if err := c.postJSON("/api/events/"+url.PathEscape(id)+"/open", "{}", &event); err != nil {
		return nil, err
	}
	return &event, nil
}

func (c *Client) AlertRules() ([]AlertRule, error) {
	var resp struct {
		Rules []AlertRule `json:"rules"`
	}
	if err := c.get("/api/alerts/rules", &resp); err != nil {
		return nil, err
	}
	return resp.Rules, nil
}

func (c *Client) PlatformReleases() (*PlatformReleaseList, error) {
	var releases PlatformReleaseList
	if err := c.get("/api/v1/releases", &releases); err != nil {
		return nil, err
	}
	return &releases, nil
}

func (c *Client) DeploymentSteps(deploymentID string) ([]DeploymentStep, error) {
	var resp struct {
		Steps []DeploymentStep `json:"steps"`
	}
	if err := c.get("/api/v1/deployments/"+url.PathEscape(deploymentID)+"/steps", &resp); err != nil {
		return nil, err
	}
	return resp.Steps, nil
}

func (c *Client) ListWebhookDeliveries(limit int) ([]WebhookDelivery, error) {
	values := url.Values{}
	if limit > 0 {
		values.Set("limit", fmt.Sprintf("%d", limit))
	}
	path := "/api/webhooks/deliveries"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var resp struct {
		Deliveries []WebhookDelivery `json:"deliveries"`
	}
	if err := c.get(path, &resp); err != nil {
		return nil, err
	}
	return resp.Deliveries, nil
}

func (c *Client) ReplayWebhookDelivery(id, mode, idempotencyKey string) (*WebhookReplayResponse, error) {
	body := fmt.Sprintf(`{"mode":%q}`, mode)
	var resp WebhookReplayResponse
	if err := c.postJSONWithIdempotency("/api/webhooks/deliveries/"+url.PathEscape(id)+"/replay", body, idempotencyKey, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) ContextDBRollbackFeedback(eventID, namespace, mode, reason, owner string) (*ContextDBFeedbackRollback, error) {
	values := url.Values{}
	if namespace != "" {
		values.Set("namespace", namespace)
	}
	if mode != "" {
		values.Set("mode", mode)
	}
	path := "/api/ops/contextdb/feedback/" + url.PathEscape(eventID) + "/rollback"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	body, _ := json.Marshal(map[string]string{"reason": reason, "owner": owner})
	var receipt ContextDBFeedbackRollback
	if err := c.postJSON(path, string(body), &receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}

func (c *Client) GetApp(id string) (*AppStatus, error) {
	var app AppStatus
	if err := c.get("/api/v1/apps/"+url.PathEscape(id), &app); err != nil {
		return nil, err
	}
	return &app, nil
}

type DeployWithSpecRequest struct {
	Image         string `json:"image,omitempty"`
	Ref           string `json:"ref,omitempty"`
	CommitSHA     string `json:"commitSha,omitempty"`
	Region        string `json:"region,omitempty"`
	InfraSpecYAML string `json:"infraspecYaml,omitempty"`
	RunMigrations *bool  `json:"runMigrations,omitempty"`
}

func (c *Client) Deploy(appID, ref, idempotencyKey string) (*EnqueueResponse, error) {
	body := fmt.Sprintf(`{"ref":%q}`, ref)
	var resp EnqueueResponse
	if err := c.postJSONWithIdempotency("/api/apps/"+appID+"/deploy", body, idempotencyKey, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) DeployWithSpec(appID string, req DeployWithSpecRequest, idempotencyKey string) (*EnqueueResponse, error) {
	encoded, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	var resp EnqueueResponse
	if err := c.postJSONWithIdempotency("/api/v1/apps/"+url.PathEscape(appID)+"/deploy", string(encoded), idempotencyKey, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) Preflight(appID, ref, idempotencyKey string) (*EnqueueResponse, error) {
	body := fmt.Sprintf(`{"ref":%q}`, ref)
	var resp EnqueueResponse
	if err := c.postJSONWithIdempotency("/api/apps/"+appID+"/preflight", body, idempotencyKey, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) Rollback(appID, idempotencyKey string) (*EnqueueResponse, error) {
	var resp EnqueueResponse
	if err := c.postJSONWithIdempotency("/api/apps/"+appID+"/rollback", "{}", idempotencyKey, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) Restart(appID, idempotencyKey string) (*Operation, error) {
	var operation Operation
	if err := c.postJSONWithIdempotency("/api/v1/apps/"+appID+"/restart", "{}", idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) StreamLogs(appID string) (io.ReadCloser, error) {
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+"/api/apps/"+appID+"/logs?follow=true", nil)
	if err != nil {
		return nil, err
	}
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func (c *Client) Exec(appID, process string, argv []string) (*websocket.Conn, error) {
	params := url.Values{}
	if process != "" {
		params.Set("process", process)
	}
	if len(argv) > 0 {
		encoded, err := json.Marshal(argv)
		if err != nil {
			return nil, err
		}
		params.Set("argv", string(encoded))
	}
	wsURL := c.WebSocketURLFor("/api/apps/" + appID + "/exec")
	if encoded := params.Encode(); encoded != "" {
		wsURL += "?" + encoded
	}
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, c.WebSocketHeaders())
	if err != nil {
		return nil, fmt.Errorf("exec websocket: %w", err)
	}
	return conn, nil
}

func (c *Client) GetSagaEvents(sagaID string) ([]SagaEvent, error) {
	var events []SagaEvent
	if err := c.get("/api/saga/"+sagaID, &events); err != nil {
		return nil, err
	}
	return events, nil
}

func (c *Client) ListRecentSaga(app string, limit int) ([]SagaEvent, error) {
	path := fmt.Sprintf("/api/saga?limit=%d", limit)
	if app != "" {
		path += "&app=" + app
	}
	var events []SagaEvent
	if err := c.get(path, &events); err != nil {
		return nil, err
	}
	return events, nil
}

func (c *Client) ListDeployments(app string) ([]Deployment, error) {
	path := "/api/v1/deployments"
	if app != "" {
		path += "?app=" + app
	}
	var response struct {
		Deployments []Deployment `json:"deployments"`
	}
	if err := c.get(path, &response); err != nil {
		return nil, err
	}
	return response.Deployments, nil
}

func (c *Client) ListSecrets(appID string) ([]string, error) {
	var secrets []string
	if err := c.get("/api/apps/"+appID+"/secrets", &secrets); err != nil {
		return nil, err
	}
	return secrets, nil
}

func (c *Client) SecretsStatusAll() ([]SecretStatus, error) {
	var statuses []SecretStatus
	if err := c.get("/api/secrets/status", &statuses); err != nil {
		return nil, err
	}
	return statuses, nil
}

func (c *Client) SecretsStatusApp(appID string) (*SecretStatus, error) {
	var status SecretStatus
	if err := c.get("/api/apps/"+appID+"/secrets/status", &status); err != nil {
		return nil, err
	}
	return &status, nil
}

func (c *Client) SecretsMigrationPlan(appID string) (*SecretMigrationPlan, error) {
	path := "/api/secrets/migration-plan"
	if appID != "" {
		path += "?app=" + url.QueryEscape(appID)
	}
	var plan SecretMigrationPlan
	if err := c.get(path, &plan); err != nil {
		return nil, err
	}
	return &plan, nil
}

func (c *Client) SecretsMigrationPlanApps(app string) ([]MigrationPlanApp, error) {
	path := "/api/secrets/migration-plan"
	if app != "" {
		path += "?app=" + url.QueryEscape(app)
	}
	var resp struct {
		Apps []MigrationPlanApp `json:"apps"`
	}
	if err := c.get(path, &resp); err != nil {
		return nil, err
	}
	return resp.Apps, nil
}

func (c *Client) Forge(appID, idempotencyKey string) (*Operation, error) {
	var operation Operation
	if err := c.postJSONWithIdempotency("/api/apps/"+url.PathEscape(appID)+"/forge", "{}", idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) Teardown(appID, idempotencyKey string) (*Operation, error) {
	var operation Operation
	if err := c.postJSONWithIdempotency("/api/apps/"+url.PathEscape(appID)+"/teardown", "{}", idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) CloudflaredIngress() ([]string, error) {
	var resp struct {
		Hostnames []string `json:"hostnames"`
	}
	if err := c.get("/api/cloudflared/ingress", &resp); err != nil {
		return nil, err
	}
	return resp.Hostnames, nil
}

func (c *Client) ToggleEndpoint(appID, hostname string, enabled bool, idempotencyKey string) (*Operation, error) {
	body := fmt.Sprintf(`{"hostname":%q,"enabled":%t}`, hostname, enabled)
	var operation Operation
	if err := c.postJSONWithIdempotency("/api/apps/"+url.PathEscape(appID)+"/endpoints/toggle", body, idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) ValidateAll(strictSecrets bool) ([]ValidationResult, error) {
	var results []ValidationResult
	path := "/api/validate"
	if strictSecrets {
		path += "?strictSecrets=true"
	}
	if err := c.get(path, &results); err != nil {
		return nil, err
	}
	return results, nil
}

func (c *Client) ValidateApp(appID string, strictSecrets bool) (*ValidationResult, error) {
	var result ValidationResult
	path := "/api/validate/" + appID
	if strictSecrets {
		path += "?strictSecrets=true"
	}
	if err := c.get(path, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) ValidateInfraSpecDocument(document, fleetDocument string, strictSecrets bool) (*ValidationResult, error) {
	body, err := json.Marshal(map[string]string{"document": document, "fleetDocument": fleetDocument})
	if err != nil {
		return nil, err
	}
	path := "/api/v1/validate/infraspec"
	if strictSecrets {
		path += "?strictSecrets=true"
	}
	var result ValidationResult
	if err := c.postJSON(path, string(body), &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) ValidateFleetDocument(document string) (*FleetValidationReport, error) {
	body, err := json.Marshal(map[string]string{"document": document})
	if err != nil {
		return nil, err
	}
	var result FleetValidationReport
	if err := c.postJSON("/api/v1/fleet/validate", string(body), &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) FleetInventory() (*FleetInventory, error) {
	var inventory FleetInventory
	if err := c.get("/api/v1/fleet/node-pools", &inventory); err != nil {
		return nil, err
	}
	return &inventory, nil
}

func (c *Client) FleetGitHubStatus() (*FleetGitHubStatus, error) {
	var status FleetGitHubStatus
	if err := c.get("/api/v1/fleet/github", &status); err != nil {
		return nil, err
	}
	return &status, nil
}

func (c *Client) CreateFleetPullRequest(planID string) (*Operation, error) {
	var operation Operation
	if err := c.postJSON("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/github/pull-request", `{}`, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) DispatchFleetApply(planID string, allowDestructive bool) (*Operation, error) {
	return c.DispatchFleetApplyWithScaleUpApproval(planID, allowDestructive, 0)
}

func (c *Client) DispatchFleetApplyWithScaleUpApproval(planID string, allowDestructive bool, approvalRunID int64) (*Operation, error) {
	if approvalRunID < 0 {
		return nil, fmt.Errorf("scale-up approval run ID must be positive")
	}
	body, err := json.Marshal(map[string]any{"allowDestructive": allowDestructive, "scaleUpApprovalRunId": approvalRunID})
	if err != nil {
		return nil, err
	}
	var operation Operation
	if err := c.postJSON("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/github/dispatch", string(body), &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

// FleetGitHubPreparation intentionally exposes the raw nonce only in the
// immediate authenticated prepare response. Callers must store it privately.
type FleetGitHubPreparation struct {
	PlanID                 string `json:"planId"`
	PlanRunID              int64  `json:"planRunId"`
	PlanSHA256             string `json:"planSha256"`
	ApprovedHeadSHA        string `json:"approvedHeadSha"`
	DispatchNonceSHA256    string `json:"dispatchNonceSHA256"`
	DispatchNonce          string `json:"dispatchNonce"`
	ApprovalEnvelopeSHA256 string `json:"approvalEnvelopeSHA256"`
}

func (c *Client) ResetFleetApplyPreparation(planID string, allowDestructive bool) error {
	body, err := json.Marshal(map[string]any{"allowDestructive": allowDestructive, "confirmLostNonce": true})
	if err != nil {
		return err
	}
	return c.postJSON("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/github/prepare/reset", string(body), nil)
}

func (c *Client) PrepareFleetApply(planID string, allowDestructive bool) (*FleetGitHubPreparation, error) {
	body, err := json.Marshal(map[string]bool{"allowDestructive": allowDestructive})
	if err != nil {
		return nil, err
	}
	var result FleetGitHubPreparation
	if err := c.postJSON("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/github/prepare", string(body), &result); err != nil {
		return nil, err
	}
	return &result, nil
}

type FleetGitHubReconciliation struct {
	Outcome   string    `json:"outcome"`
	Operation Operation `json:"operation"`
}

func (c *Client) ReconcileFleetGitHub(planID, kind string) (*FleetGitHubReconciliation, error) {
	body, err := json.Marshal(map[string]string{"kind": kind})
	if err != nil {
		return nil, err
	}
	var result FleetGitHubReconciliation
	if err := c.postJSON("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/github/reconcile", string(body), &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) ExecuteFleetApply(planID string, allowDestructive bool, nonce, approvalEnvelopeSHA256 string) (*Operation, error) {
	body, err := json.Marshal(map[string]any{"allowDestructive": allowDestructive, "dispatchNonce": nonce, "approvalEnvelopeSHA256": approvalEnvelopeSHA256})
	if err != nil {
		return nil, err
	}
	var operation Operation
	if err := c.postJSON("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/github/execute", string(body), &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) RerunFleetApply(planID string, allowDestructive bool, approvalEnvelopeSHA256 string) (*Operation, error) {
	body, err := json.Marshal(map[string]any{"allowDestructive": allowDestructive, "approvalEnvelopeSHA256": approvalEnvelopeSHA256})
	if err != nil {
		return nil, err
	}
	var operation Operation
	if err := c.postJSON("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/github/rerun", string(body), &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) PlanFleetCapacity(pool string, desired *int, size, strategy, reason string, temporaryRunnerSSH *bool, idempotencyKey string) (*Operation, error) {
	request := map[string]interface{}{"size": size, "strategy": strategy, "reason": reason}
	if desired != nil {
		request["desired"] = *desired
	}
	if temporaryRunnerSSH != nil {
		request["temporaryRunnerSSH"] = *temporaryRunnerSSH
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var operation Operation
	if err := c.postJSONWithIdempotency("/api/v1/fleet/node-pools/"+url.PathEscape(pool)+"/plan", string(body), idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

type FleetReconciliationList struct {
	SchemaVersion   string      `json:"schemaVersion"`
	PlanID          string      `json:"planId"`
	Reconciliations []Operation `json:"reconciliations"`
	Count           int         `json:"count"`
}

type FleetRunnerAttempt struct {
	SchemaVersion           string                 `json:"schemaVersion"`
	ID                      string                 `json:"id"`
	PlanID                  string                 `json:"planId"`
	Attempt                 int                    `json:"attempt"`
	RunnerAttemptID         string                 `json:"runnerAttemptId,omitempty"`
	Status                  string                 `json:"status"`
	CurrentPhase            string                 `json:"currentPhase"`
	CommitSHA               string                 `json:"commitSha"`
	PlanSHA256              string                 `json:"planSha256"`
	WorkflowURL             string                 `json:"workflowUrl,omitempty"`
	RetryOf                 string                 `json:"retryOf,omitempty"`
	HeartbeatSequence       int64                  `json:"heartbeatSequence"`
	HeartbeatTimeoutSeconds int                    `json:"heartbeatTimeoutSeconds"`
	Revision                int64                  `json:"revision"`
	StartedAt               string                 `json:"startedAt"`
	PhaseStartedAt          string                 `json:"phaseStartedAt"`
	HeartbeatAt             string                 `json:"heartbeatAt"`
	HeartbeatExpiresAt      string                 `json:"heartbeatExpiresAt"`
	UpdatedAt               string                 `json:"updatedAt"`
	FinishedAt              string                 `json:"finishedAt,omitempty"`
	LastError               string                 `json:"lastError,omitempty"`
	Metadata                map[string]interface{} `json:"metadata,omitempty"`
	Timing                  *FleetRunnerTiming     `json:"timing,omitempty"`
}

type FleetTimingRange struct {
	LowMs  int64 `json:"lowMs"`
	HighMs int64 `json:"highMs"`
}

type FleetTimingCompletionRange struct {
	EarliestAt string `json:"earliestAt"`
	LatestAt   string `json:"latestAt"`
}

type FleetTimingProvenance struct {
	Method                string            `json:"method"`
	ConfiguredRange       *FleetTimingRange `json:"configuredRange,omitempty"`
	SampleCount           int               `json:"sampleCount"`
	SuccessfulSampleCount int               `json:"successfulSampleCount"`
	Exclusions            []string          `json:"exclusions"`
}

type FleetTimingPhase struct {
	Name               string            `json:"name"`
	State              string            `json:"state"`
	ElapsedMs          int64             `json:"elapsedMs"`
	EstimatedRemaining *FleetTimingRange `json:"estimatedRemaining,omitempty"`
}

type FleetRunnerTiming struct {
	SchemaVersion       string                      `json:"schemaVersion"`
	Scope               string                      `json:"scope"`
	AsOf                string                      `json:"asOf"`
	Availability        string                      `json:"availability"`
	OperationClass      string                      `json:"operationClass"`
	ElapsedMs           int64                       `json:"elapsedMs"`
	EstimatedRemaining  *FleetTimingRange           `json:"estimatedRemaining,omitempty"`
	EstimatedTotal      *FleetTimingRange           `json:"estimatedTotal,omitempty"`
	EstimatedCompletion *FleetTimingCompletionRange `json:"estimatedCompletion,omitempty"`
	Confidence          string                      `json:"confidence"`
	Provenance          FleetTimingProvenance       `json:"provenance"`
	Phases              []FleetTimingPhase          `json:"phases"`
}

type FleetRunnerAttemptList struct {
	SchemaVersion string               `json:"schemaVersion"`
	PlanID        string               `json:"planId"`
	Attempts      []FleetRunnerAttempt `json:"attempts"`
	Count         int                  `json:"count"`
	ServerTime    string               `json:"serverTime"`
}

func (c *Client) FleetReconciliations(planID string) (*FleetReconciliationList, error) {
	var result FleetReconciliationList
	if err := c.get("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/reconciliations", &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) FleetRunnerAttempts(planID string) (*FleetRunnerAttemptList, error) {
	var result FleetRunnerAttemptList
	if err := c.get("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/attempts", &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) UpdateSecrets(appID string, secrets map[string]string) error {
	body, err := json.Marshal(secrets)
	if err != nil {
		return err
	}
	return c.put("/api/apps/"+appID+"/secrets", string(body))
}

func (c *Client) DeleteSecret(appID, key string) error {
	return c.del("/api/apps/" + appID + "/secrets/" + key)
}

func (c *Client) Scale(appID, group string, count int) error {
	body := fmt.Sprintf(`{"group":%q,"count":%d}`, group, count)
	var b [16]byte
	_, _ = rand.Read(b[:])
	key := "scale-" + hex.EncodeToString(b[:])
	var out map[string]any
	return c.postJSONWithIdempotency("/api/apps/"+url.PathEscape(appID)+"/scale", body, key, &out)
}

func (c *Client) Stats() (*StatsResponse, error) {
	var s StatsResponse
	if err := c.get("/api/stats", &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (c *Client) ListSnapshots(appID string) ([]Snapshot, error) {
	var snaps []Snapshot
	if err := c.get("/api/v1/apps/"+url.PathEscape(appID)+"/snapshots", &snaps); err != nil {
		return nil, err
	}
	return snaps, nil
}

func (c *Client) RestoreSnapshot(appID, ts string, confirm bool, preRestore bool) (*RestoreReceipt, error) {
	return nil, fmt.Errorf("snapshot restore now requires a durable operation; use QueueSnapshotRestore with an idempotency key")
}

func (c *Client) QueueSnapshotRestore(appID, ts, idempotencyKey, database string) (*Operation, error) {
	path := "/api/apps/" + url.PathEscape(appID) + "/snapshots/" + url.PathEscape(ts) + "/restore?confirm=true"
	if database != "" {
		path += "&database=" + url.QueryEscape(database)
	}
	var operation Operation
	if err := c.postJSONWithIdempotency(path, "{}", idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) QueueSnapshotPrune(appID string, keep int, idempotencyKey, database string) (*Operation, error) {
	path := fmt.Sprintf("/api/apps/%s/snapshots/retention?keep=%d&confirm=true", url.PathEscape(appID), keep)
	if database != "" {
		path += "&database=" + url.QueryEscape(database)
	}
	var operation Operation
	if err := c.postJSONWithIdempotency(path, "{}", idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) ApplySnapshotRetention(appID string, keep int, confirm bool, database string) (*SnapshotRetentionReceipt, error) {
	if confirm {
		return nil, fmt.Errorf("snapshot pruning now requires a durable operation; use QueueSnapshotPrune with an idempotency key")
	}
	path := fmt.Sprintf("/api/apps/%s/snapshots/retention?keep=%d", url.PathEscape(appID), keep)
	if database != "" {
		path += "&database=" + url.QueryEscape(database)
	}
	var receipt SnapshotRetentionReceipt
	if err := c.postJSON(path, "{}", &receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}

type AccessToken struct {
	Token     string   `json:"token"`
	ExpiresAt string   `json:"expiresAt"`
	Note      string   `json:"note"`
	Scopes    []string `json:"scopes"`
}

type DeviceEnrollment struct {
	ID              string   `json:"id"`
	DeviceName      string   `json:"deviceName"`
	Platform        string   `json:"platform"`
	Model           string   `json:"model"`
	AppVersion      string   `json:"appVersion"`
	RequestedScopes []string `json:"requestedScopes"`
	ApprovedScopes  []string `json:"approvedScopes"`
	Status          string   `json:"status"`
	DeviceID        string   `json:"deviceId"`
	CreatedAt       string   `json:"createdAt"`
	ExpiresAt       string   `json:"expiresAt"`
	ApprovedAt      string   `json:"approvedAt"`
	ExchangedAt     string   `json:"exchangedAt"`
}

type DeviceAccessToken struct {
	ID        string   `json:"id"`
	Scopes    []string `json:"scopes"`
	IssuedAt  string   `json:"issuedAt"`
	ExpiresAt string   `json:"expiresAt"`
	RevokedAt string   `json:"revokedAt"`
}

type AccessDevice struct {
	ID         string              `json:"id"`
	Name       string              `json:"name"`
	Platform   string              `json:"platform"`
	Model      string              `json:"model"`
	AppVersion string              `json:"appVersion"`
	CreatedAt  string              `json:"createdAt"`
	LastSeenAt string              `json:"lastSeenAt"`
	RevokedAt  string              `json:"revokedAt"`
	Tokens     []DeviceAccessToken `json:"tokens"`
}

func (c *Client) ListDeviceEnrollments(status string) ([]DeviceEnrollment, error) {
	values := url.Values{}
	if strings.TrimSpace(status) != "" {
		values.Set("status", strings.TrimSpace(status))
	}
	path := "/api/v1/enrollments"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var response struct {
		Enrollments []DeviceEnrollment `json:"enrollments"`
	}
	if err := c.get(path, &response); err != nil {
		return nil, err
	}
	return response.Enrollments, nil
}

func (c *Client) ApproveDeviceEnrollment(userCode string, scopes []string) (*DeviceEnrollment, error) {
	body, _ := json.Marshal(map[string]interface{}{
		"userCode": strings.TrimSpace(userCode),
		"scopes":   scopes,
	})
	var enrollment DeviceEnrollment
	if err := c.postJSON("/api/v1/enrollments/approve", string(body), &enrollment); err != nil {
		return nil, err
	}
	return &enrollment, nil
}

func (c *Client) ListAccessDevices() ([]AccessDevice, error) {
	var response struct {
		Devices []AccessDevice `json:"devices"`
	}
	if err := c.get("/api/v1/devices", &response); err != nil {
		return nil, err
	}
	return response.Devices, nil
}

func (c *Client) RevokeAccessDevice(id string) error {
	return c.del("/api/v1/devices/" + url.PathEscape(strings.TrimSpace(id)))
}

func (c *Client) CreateAccessToken(note, ttl string, scopes []string) (*AccessToken, error) {
	body, _ := json.Marshal(map[string]interface{}{"note": note, "ttl": ttl, "scopes": scopes})
	var token AccessToken
	if err := c.postJSON("/api/access/tokens", string(body), &token); err != nil {
		return nil, err
	}
	return &token, nil
}

func (c *Client) AccessEvents(limit int) ([]AccessEvent, error) {
	var events []AccessEvent
	if limit <= 0 {
		limit = 50
	}
	if err := c.get(fmt.Sprintf("/api/access/events?limit=%d", limit), &events); err != nil {
		return nil, err
	}
	return events, nil
}

func (c *Client) AccessPatterns(window, idleAfter string) (*AccessPatternResponse, error) {
	values := url.Values{}
	if strings.TrimSpace(window) != "" {
		values.Set("window", strings.TrimSpace(window))
	}
	if strings.TrimSpace(idleAfter) != "" {
		values.Set("idleAfter", strings.TrimSpace(idleAfter))
	}
	path := "/api/access/patterns"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	var resp AccessPatternResponse
	if err := c.get(path, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) RecordAccessObservations(observations []AccessObservation) (int, error) {
	body, _ := json.Marshal(map[string]interface{}{"observations": observations})
	var resp struct {
		Recorded int `json:"recorded"`
	}
	if err := c.postJSON("/api/access/observations", string(body), &resp); err != nil {
		return 0, err
	}
	return resp.Recorded, nil
}

func (c *Client) CloudflareAccessStatus() (*CloudflareAccessStatus, error) {
	var status CloudflareAccessStatus
	if err := c.get("/api/access/cloudflare/status", &status); err != nil {
		return nil, err
	}
	return &status, nil
}

func (c *Client) CloudflareAccessSync(window string) (*CloudflareSyncReceipt, error) {
	values := url.Values{}
	if strings.TrimSpace(window) != "" {
		values.Set("window", strings.TrimSpace(window))
	}
	path := "/api/access/cloudflare/sync"
	if encoded := values.Encode(); encoded != "" {
		path += "?" + encoded
	}
	if c.HTTPClient != nil {
		previousTimeout := c.HTTPClient.Timeout
		if previousTimeout < 5*time.Minute {
			c.HTTPClient.Timeout = 5 * time.Minute
			defer func() {
				c.HTTPClient.Timeout = previousTimeout
			}()
		}
	}
	var receipt CloudflareSyncReceipt
	if err := c.postJSON(path, "{}", &receipt); err != nil {
		return nil, err
	}
	return &receipt, nil
}

func (c *Client) CronHistory(appID string) ([]CronState, error) {
	var states []CronState
	if err := c.get("/api/apps/"+appID+"/cron/history", &states); err != nil {
		return nil, err
	}
	return states, nil
}

func (c *Client) CronTrigger(appID, process string) error {
	body := fmt.Sprintf(`{"process":%q}`, process)
	return c.post("/api/apps/"+appID+"/cron/trigger", body)
}

func (c *Client) CronPause(appID, process, idempotencyKey string) (*Operation, error) {
	body := fmt.Sprintf(`{"process":%q}`, process)
	var operation Operation
	if err := c.postJSONWithIdempotency("/api/apps/"+appID+"/cron/pause", body, idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) CronResume(appID, process, idempotencyKey string) (*Operation, error) {
	body := fmt.Sprintf(`{"process":%q}`, process)
	var operation Operation
	if err := c.postJSONWithIdempotency("/api/apps/"+appID+"/cron/resume", body, idempotencyKey, &operation); err != nil {
		return nil, err
	}
	return &operation, nil
}

func (c *Client) CronUpdateSchedule(appID, process, schedule string) error {
	body := fmt.Sprintf(`{"process":%q,"schedule":%q}`, process, schedule)
	return c.put("/api/apps/"+appID+"/cron/schedule", body)
}

func (c *Client) InvokeFunction(appID, process, body string) (*FuncExecution, error) {
	reqBody := fmt.Sprintf(`{"process":%q,"body":%q}`, process, body)
	var exec FuncExecution
	if err := c.postJSON("/api/apps/"+appID+"/invoke", reqBody, &exec); err != nil {
		return nil, err
	}
	return &exec, nil
}

func (c *Client) FunctionHistory(appID string) ([]FuncExecution, error) {
	var execs []FuncExecution
	if err := c.get("/api/apps/"+appID+"/function/history", &execs); err != nil {
		return nil, err
	}
	return execs, nil
}

func (c *Client) WebSocketURL() string {
	return c.WebSocketURLFor("/api/v1/events")
}

// EventStreamURLAfter returns the replay endpoint for a durable cursor.
func (c *Client) EventStreamURLAfter(cursor int64) (string, error) {
	if cursor < 0 {
		return "", fmt.Errorf("event cursor must be non-negative")
	}
	return c.WebSocketURL() + "?after=" + strconv.FormatInt(cursor, 10), nil
}

func (c *Client) EventStreamInfo() (*EventStreamInfo, error) {
	var info EventStreamInfo
	if err := c.get("/api/v1/events/info", &info); err != nil {
		return nil, err
	}
	return &info, nil
}

func (c *Client) WebSocketURLFor(path string) string {
	base := c.BaseURL
	base = strings.Replace(base, "http://", "ws://", 1)
	base = strings.Replace(base, "https://", "wss://", 1)
	return base + path
}

func (c *Client) WebSocketHeaders() http.Header {
	headers := http.Header{}
	if c.Token != "" {
		headers.Set("Authorization", "Bearer "+c.Token)
	}
	return headers
}

// HTTP helpers

func (c *Client) get(path string, v any) error {
	req, err := http.NewRequest(http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (c *Client) post(path, body string) error {
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+path, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

func (c *Client) postJSON(path, body string, v any) error {
	return c.postJSONRequest(path, body, "", v)
}

func (c *Client) postJSONWithIdempotency(path, body, idempotencyKey string, v any) error {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		return fmt.Errorf("idempotency key is required")
	}
	return c.postJSONRequest(path, body, idempotencyKey, v)
}

func (c *Client) postJSONRequest(path, body, idempotencyKey string, v any) error {
	return c.postJSONRequestWithPrecondition(path, body, idempotencyKey, "", "", v)
}

func (c *Client) postJSONRequestWithActor(path, body, idempotencyKey, actorBinding string, v any) error {
	return c.postJSONRequestWithPrecondition(path, body, idempotencyKey, "X-Norn-Lifecycle-Request-Actor", actorBinding, v)
}

func (c *Client) postJSONRequestWithPrecondition(path, body, idempotencyKey, header, actorBinding string, v any) error {
	req, err := http.NewRequest(http.MethodPost, c.BaseURL+path, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if idempotencyKey != "" {
		req.Header.Set("Idempotency-Key", idempotencyKey)
	}
	if actorBinding != "" {
		req.Header.Set(header, actorBinding)
	}
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	if resp.StatusCode == http.StatusNoContent || v == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

func (c *Client) put(path, body string) error {
	req, err := http.NewRequest(http.MethodPut, c.BaseURL+path, strings.NewReader(body))
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

func (c *Client) del(path string) error {
	req, err := http.NewRequest(http.MethodDelete, c.BaseURL+path, nil)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	c.authorize(req)
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

func (c *Client) authorize(req *http.Request) {
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
}

type ResourceSuggestion struct {
	App            string  `json:"app"`
	Process        string  `json:"process"`
	DeclaredMemMB  int     `json:"declaredMemoryMB"`
	DeclaredCPUMHz int     `json:"declaredCpuMHz"`
	UsedMemMB      int     `json:"usedMemoryMB"`
	PeakMemMB      int     `json:"peakMemoryMB"`
	CPUPercent     float64 `json:"cpuPercent"`
	Status         string  `json:"status"`
	Reason         string  `json:"reason"`
}

type TuningRecommendation struct {
	App         string              `json:"app"`
	Process     string              `json:"process"`
	Mode        string              `json:"mode"`
	Confidence  string              `json:"confidence"`
	Current     TuningResourceState `json:"current"`
	Recommended TuningResourceState `json:"recommended"`
	Observed    TuningObserved      `json:"observed"`
	Signals     []TuningSignal      `json:"signals"`
	Actions     []string            `json:"actions"`
	Reasons     []string            `json:"reasons"`
}

type TuningResourceState struct {
	CPU    int `json:"cpuMHz"`
	Memory int `json:"memoryMB"`
	Scale  int `json:"scale"`
}

type TuningObserved struct {
	UsedMemoryMB      int      `json:"usedMemoryMB"`
	PeakMemoryMB      int      `json:"peakMemoryMB"`
	MemoryUtilization float64  `json:"memoryUtilization"`
	CPUPercent        float64  `json:"cpuPercent"`
	AllocationCount   int      `json:"allocationCount"`
	Source            string   `json:"source"`
	AccessRequests    int64    `json:"accessRequests,omitempty"`
	LastAccessAt      string   `json:"lastAccessAt,omitempty"`
	QuietForHours     *float64 `json:"quietForHours,omitempty"`
	IdleCandidate     bool     `json:"idleCandidate,omitempty"`
}

type TuningSignal struct {
	Name      string  `json:"name"`
	Source    string  `json:"source"`
	Metric    string  `json:"metric"`
	Window    string  `json:"window,omitempty"`
	Aggregate string  `json:"aggregate,omitempty"`
	Value     float64 `json:"value,omitempty"`
	Unit      string  `json:"unit,omitempty"`
	Available bool    `json:"available"`
	Reason    string  `json:"reason,omitempty"`
}

// Notification channels

type NotificationChannel struct {
	ID         string   `json:"id"`
	Provider   string   `json:"provider"`
	Name       string   `json:"name"`
	URL        string   `json:"url"`
	Severities []string `json:"severities"`
	CreatedAt  string   `json:"createdAt"`
}

func (c *Client) ListNotificationChannels() ([]NotificationChannel, error) {
	var resp struct {
		Channels []NotificationChannel `json:"channels"`
	}
	if err := c.get("/api/notifications/channels", &resp); err != nil {
		return nil, err
	}
	return resp.Channels, nil
}

func (c *Client) CreateNotificationChannel(provider, name, url, token, userKey string, severities []string) (*NotificationChannel, error) {
	body, _ := json.Marshal(map[string]interface{}{
		"provider":   provider,
		"name":       name,
		"url":        url,
		"token":      token,
		"userKey":    userKey,
		"severities": severities,
	})
	var ch NotificationChannel
	if err := c.postJSON("/api/notifications/channels", string(body), &ch); err != nil {
		return nil, err
	}
	return &ch, nil
}

func (c *Client) DeleteNotificationChannel(id string) error {
	return c.del("/api/notifications/channels/" + url.PathEscape(id))
}

func (c *Client) TestNotificationChannel(id string) error {
	return c.post("/api/notifications/channels/"+url.PathEscape(id)+"/test", "{}")
}

type BootstrapResult struct {
	Created []NotificationChannel `json:"created"`
	Skipped []string              `json:"skipped"`
}

func (c *Client) BootstrapNotificationChannels() (*BootstrapResult, error) {
	var result BootstrapResult
	if err := c.postJSON("/api/notifications/channels/bootstrap", "{}", &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Deploy groups

type DeployGroupInfo struct {
	Name string           `json:"name"`
	Apps []DeployGroupApp `json:"apps"`
}

type DeployGroupApp struct {
	App       string `json:"app"`
	WaitReady bool   `json:"waitReady"`
}

type DeployGroupResult struct {
	Group       string        `json:"group"`
	Ref         string        `json:"ref"`
	OperationID string        `json:"operationId"`
	Replayed    bool          `json:"replayed,omitempty"`
	Deploys     []GroupDeploy `json:"deploys"`
}

type GroupDeploy struct {
	App         string `json:"app"`
	SagaID      string `json:"sagaId,omitempty"`
	OperationID string `json:"operationId,omitempty"`
	Replayed    bool   `json:"replayed,omitempty"`
	Error       string `json:"error,omitempty"`
}

func (c *Client) ListDeployGroups() ([]DeployGroupInfo, error) {
	var resp struct {
		Groups []DeployGroupInfo `json:"groups"`
	}
	if err := c.get("/api/deploy-groups", &resp); err != nil {
		return nil, err
	}
	return resp.Groups, nil
}

func (c *Client) RunDeployGroup(name, ref, idempotencyKey string) (*DeployGroupResult, error) {
	body := fmt.Sprintf(`{"ref":%q}`, ref)
	var result DeployGroupResult
	if err := c.postJSONWithIdempotency("/api/deploy-groups/"+url.PathEscape(name)+"/deploy", body, idempotencyKey, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// Canary

type CanaryStatusResponse struct {
	ID                string `json:"id"`
	JobID             string `json:"jobId"`
	Status            string `json:"status"`
	StatusDescription string `json:"statusDescription"`
	IsCanary          bool   `json:"isCanary"`
}

func (c *Client) CanaryStatus(appID string) (*CanaryStatusResponse, error) {
	var resp CanaryStatusResponse
	if err := c.get("/api/apps/"+url.PathEscape(appID)+"/canary", &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Client) PromoteCanary(appID string) error {
	return c.post("/api/apps/"+url.PathEscape(appID)+"/promote", "{}")
}

// Snapshot export/import

type SnapshotExportResult struct {
	Status string `json:"status"`
	App    string `json:"app"`
	Bucket string `json:"bucket"`
	Key    string `json:"key"`
}

type RemoteSnapshot struct {
	Key          string `json:"key"`
	Size         int64  `json:"size"`
	LastModified string `json:"lastModified"`
}

func (c *Client) ExportSnapshot(appID string) (*SnapshotExportResult, error) {
	var result SnapshotExportResult
	if err := c.postJSON("/api/apps/"+url.PathEscape(appID)+"/snapshots/export", "{}", &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c *Client) ListRemoteSnapshots(appID string) ([]RemoteSnapshot, error) {
	var resp struct {
		Snapshots []RemoteSnapshot `json:"snapshots"`
	}
	if err := c.get("/api/apps/"+url.PathEscape(appID)+"/snapshots/remote", &resp); err != nil {
		return nil, err
	}
	return resp.Snapshots, nil
}

func (c *Client) ImportSnapshot(appID, key string) error {
	body, _ := json.Marshal(map[string]string{"key": key})
	return c.post("/api/apps/"+url.PathEscape(appID)+"/snapshots/import", string(body))
}

func (c *Client) ResourceSuggestions() ([]ResourceSuggestion, error) {
	var resp struct {
		Suggestions []ResourceSuggestion `json:"suggestions"`
	}
	if err := c.get("/api/resources/suggestions", &resp); err != nil {
		return nil, err
	}
	return resp.Suggestions, nil
}

func (c *Client) TuningRecommendations() ([]TuningRecommendation, error) {
	var resp struct {
		Recommendations []TuningRecommendation `json:"recommendations"`
	}
	if err := c.get("/api/tuning/recommendations", &resp); err != nil {
		return nil, err
	}
	return resp.Recommendations, nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// Fleet resource (controller) views and mutations. Shapes are pinned by
// api/contract/control-v1.openapi.yaml.

type FleetConvergeView struct {
	PlanSHA256       string `json:"planSha256"`
	RequiresApproval bool   `json:"requiresApproval"`
	Approved         bool   `json:"approved"`
	Refused          bool   `json:"refused,omitempty"`
}

type FleetResourceDesired struct {
	Generation   int64              `json:"generation"`
	PlanID       string             `json:"planId,omitempty"`
	CommitSHA    string             `json:"commitSha,omitempty"`
	Repository   string             `json:"repository,omitempty"`
	Verification string             `json:"verification,omitempty"`
	AcceptedAt   string             `json:"acceptedAt,omitempty"`
	AcceptedBy   string             `json:"acceptedBy,omitempty"`
	Converge     *FleetConvergeView `json:"converge,omitempty"`
}

type FleetResourceCondition struct {
	Type         string   `json:"type"`
	Status       string   `json:"status"`
	Reason       string   `json:"reason,omitempty"`
	Message      string   `json:"message,omitempty"`
	ObservedAt   string   `json:"observedAt,omitempty"`
	EvidenceRefs []string `json:"evidenceRefs"`
}

type FleetResourceActive struct {
	PlanID          string   `json:"planId"`
	DispatchRunID   string   `json:"dispatchRunId,omitempty"`
	AttemptIDs      []string `json:"attemptIds"`
	FenceGeneration int64    `json:"fenceGeneration"`
	Occupancy       string   `json:"occupancy"`
	OccupancyReason string   `json:"occupancyReason,omitempty"`
	ResumeApproved  bool     `json:"resumeApproved,omitempty"`
	// ResumeNeededAttemptID is the attempt a resume approve must name;
	// CommitSHA is the holder converge plan's commit.
	ResumeNeededAttemptID string `json:"resumeNeededAttemptId,omitempty"`
	CommitSHA             string `json:"commitSha,omitempty"`
}

type FleetResourceLastApplied struct {
	Generation int64  `json:"generation"`
	CommitSHA  string `json:"commitSha"`
	PlanID     string `json:"planId"`
	Reason     string `json:"reason,omitempty"`
}

type FleetResourceStatus struct {
	ObservedGeneration    int64                     `json:"observedGeneration"`
	LastAppliedGeneration int64                     `json:"lastAppliedGeneration"`
	LastApplied           *FleetResourceLastApplied `json:"lastApplied,omitempty"`
	Active                *FleetResourceActive      `json:"active,omitempty"`
	Conditions            []FleetResourceCondition  `json:"conditions"`
	NextAction            string                    `json:"nextAction,omitempty"`
	EvaluatedAt           string                    `json:"evaluatedAt,omitempty"`
}

type FleetResourceBlocker struct {
	Kind      string `json:"kind"`
	Reason    string `json:"reason"`
	Message   string `json:"message,omitempty"`
	Condition string `json:"condition,omitempty"`
	PlanID    string `json:"planId,omitempty"`
}

type FleetApprovalPolicy struct {
	Basis                   string `json:"basis"`
	ProtectedBranch         bool   `json:"protectedBranch"`
	MergedPullRequest       bool   `json:"mergedPullRequest"`
	PlanWorkflowSucceeded   bool   `json:"planWorkflowSucceeded"`
	BoundPlanDigest         bool   `json:"boundPlanDigest"`
	AuthorizedDispatch      bool   `json:"authorizedDispatch"`
	OwnerApprovalEnvelope   bool   `json:"ownerApprovalEnvelope"`
	EnvironmentReviewers    string `json:"environmentReviewers"`
	IndependentReview       string `json:"independentReview"`
	ProtectedBranchVerified *bool  `json:"protectedBranchVerified,omitempty"`
	ValidateWorkflowSucceed *bool  `json:"validateWorkflowSucceeded,omitempty"`
	MergeGate               string `json:"mergeGate,omitempty"`
	DestructiveApproval     string `json:"destructiveApproval,omitempty"`
	ApprovedBy              string `json:"approvedBy,omitempty"`
	RequiredReviews         string `json:"requiredReviews,omitempty"`
}

type FleetControllerLiveness struct {
	State                 string `json:"state"`
	LastRescanAt          string `json:"lastRescanAt,omitempty"`
	RescanIntervalSeconds int64  `json:"rescanIntervalSeconds,omitempty"`
}

type FleetResource struct {
	Name           string                  `json:"name"`
	TargetID       string                  `json:"targetId"`
	Revision       int64                   `json:"revision"`
	AuthorityEpoch int64                   `json:"authorityEpoch"`
	CreatedAt      string                  `json:"createdAt"`
	UpdatedAt      string                  `json:"updatedAt"`
	Desired        FleetResourceDesired    `json:"desired"`
	DesiredHistory []FleetResourceDesired  `json:"desiredHistory"`
	Status         FleetResourceStatus     `json:"status"`
	Blocker        *FleetResourceBlocker   `json:"blocker,omitempty"`
	ApprovalPolicy FleetApprovalPolicy     `json:"approvalPolicy"`
	ExecutionMode  string                  `json:"executionMode,omitempty"`
	Controller     FleetControllerLiveness `json:"controller"`
	ReadAt         string                  `json:"readAt"`
}

type FleetResourceList struct {
	Items      []FleetResource         `json:"items"`
	Next       string                  `json:"next,omitempty"`
	Controller FleetControllerLiveness `json:"controller"`
}

// FleetProviderEvidence is the admin's signed assertion about the old executor
// droplet (ADR 0010). It is not proof; the server cannot check it.
type FleetProviderEvidence struct {
	Provider   string `json:"provider"`
	DropletID  string `json:"dropletId"`
	Status     string `json:"status"`
	ObservedAt string `json:"observedAt"`
	Reference  string `json:"reference,omitempty"`
}

type FleetTargetLastRelease struct {
	PlanID string `json:"planId"`
	Reason string `json:"reason"`
	At     string `json:"at"`
}

// FleetTargetFence is GET targets/{id}/fence.
type FleetTargetFence struct {
	TargetID              string                  `json:"targetId"`
	Generation            int64                   `json:"generation"`
	Held                  bool                    `json:"held"`
	HolderPlanID          string                  `json:"holderPlanId,omitempty"`
	AuthorityEpoch        int64                   `json:"authorityEpoch"`
	CurrentAuthorityEpoch int64                   `json:"currentAuthorityEpoch"`
	Revision              int64                   `json:"revision"`
	LastRelease           *FleetTargetLastRelease `json:"lastRelease,omitempty"`
	Occupancy             string                  `json:"occupancy"`
	OccupancyReason       string                  `json:"occupancyReason,omitempty"`
}

// FleetTarget is GET targets/{id}: identity, aliases and the fence.
type FleetTarget struct {
	TargetID                string           `json:"targetId"`
	Provider                string           `json:"provider"`
	ProviderAccount         string           `json:"providerAccount"`
	StateBackend            string           `json:"stateBackend"`
	CreatedAt               string           `json:"createdAt"`
	RegistrationOperationID string           `json:"registrationOperationId"`
	Aliases                 []string         `json:"aliases"`
	Fence                   FleetTargetFence `json:"fence"`
}

type FleetTargetDirectoryEntry struct {
	TargetID        string   `json:"targetId"`
	Provider        string   `json:"provider"`
	ProviderAccount string   `json:"providerAccount"`
	StateBackend    string   `json:"stateBackend"`
	Aliases         []string `json:"aliases"`
	CreatedAt       string   `json:"createdAt"`
}
type FleetTargetDirectory struct {
	SchemaVersion string                      `json:"schemaVersion"`
	Items         []FleetTargetDirectoryEntry `json:"items"`
	NextCursor    string                      `json:"nextCursor"`
}

func (c *Client) FleetTargets(cursor string) (*FleetTargetDirectory, error) {
	validCursor := regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	if cursor != "" && !validCursor.MatchString(cursor) {
		return nil, fmt.Errorf("invalid target cursor")
	}
	path := "/api/v1/fleet/targets"
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	var result FleetTargetDirectory
	if err := c.get(path, &result); err != nil {
		return nil, err
	}
	if result.SchemaVersion != "norn.fleet-target-directory/v1" || result.Items == nil || len(result.Items) > 50 ||
		(result.NextCursor != "" && (len(result.Items) != 50 || !validCursor.MatchString(result.NextCursor))) {
		return nil, fmt.Errorf("invalid target directory response")
	}
	seen := map[string]bool{}
	for _, item := range result.Items {
		u, err := url.Parse(item.StateBackend)
		_, timeErr := time.Parse(time.RFC3339Nano, item.CreatedAt)
		if !regexp.MustCompile(`^tgt_[0-9a-f]{64}$`).MatchString(item.TargetID) || seen[item.TargetID] || item.Provider == "" || item.ProviderAccount == "" ||
			err != nil || !u.IsAbs() || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || timeErr != nil || item.Aliases == nil {
			return nil, fmt.Errorf("invalid target directory entry")
		}
		aliases := map[string]bool{}
		for _, alias := range item.Aliases {
			if aliases[alias] || !(strings.HasPrefix(alias, "cluster:") && len(alias) > len("cluster:") || strings.HasPrefix(alias, "environment:") && len(alias) > len("environment:")) {
				return nil, fmt.Errorf("invalid target alias")
			}
			aliases[alias] = true
		}
		seen[item.TargetID] = true
	}
	return &result, nil
}

// FleetWatchDecision is the rescan response (controller.WatchDecision).
type FleetWatchDecision struct {
	Resource  string `json:"resource"`
	TipSHA    string `json:"tipSha"`
	Action    string `json:"action"`
	PathClass string `json:"pathClass,omitempty"`
	PlanID    string `json:"planId,omitempty"`
	Code      string `json:"code,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (c *Client) FleetResources(limit int, after string) (*FleetResourceList, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", fmt.Sprint(limit))
	}
	if after != "" {
		q.Set("after", after)
	}
	path := "/api/v1/fleet/resources"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out FleetResourceList
	if err := c.get(path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FleetResource(name string) (*FleetResource, error) {
	var out FleetResource
	if err := c.get("/api/v1/fleet/resources/"+url.PathEscape(name), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RescanFleetResourceConverge requires platform:operate (non-CI). The server
// answers with the watcher's decision, not the resource view.
func (c *Client) RescanFleetResourceConverge(name, idempotencyKey string) (*FleetWatchDecision, error) {
	var out FleetWatchDecision
	if err := c.postJSONWithIdempotency("/api/v1/fleet/resources/"+url.PathEscape(name)+"/converge", "", idempotencyKey, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) fleetOperation(path string, body any, idempotencyKey string) (*Operation, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var op Operation
	if err := c.postJSONWithIdempotency(path, string(raw), idempotencyKey, &op); err != nil {
		return nil, err
	}
	return &op, nil
}

// SetFleetResourceExecutionMode requires admin.
func (c *Client) SetFleetResourceExecutionMode(name, mode string, expectedRevision int64, idempotencyKey string) (*Operation, error) {
	return c.fleetOperation("/api/v1/fleet/resources/"+url.PathEscape(name)+"/execution-mode",
		map[string]any{"mode": mode, "expectedRevision": expectedRevision}, idempotencyKey)
}

// ApproveFleetConverge requires platform:operate (non-CI). resume needs sourceAttemptID.
func (c *Client) ApproveFleetConverge(planID, commitSHA string, resume bool, sourceAttemptID, idempotencyKey string) (*Operation, error) {
	body := map[string]any{"commitSha": commitSHA}
	if resume {
		body["resume"] = true
		body["sourceAttemptId"] = sourceAttemptID
	}
	return c.fleetOperation("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/converge/approve", body, idempotencyKey)
}

// RecordFleetProviderEvidence requires admin (non-CI, no step-up).
func (c *Client) RecordFleetProviderEvidence(planID, sourceAttemptID string, evidence FleetProviderEvidence, idempotencyKey string) (*Operation, error) {
	return c.fleetOperation("/api/v1/fleet/plans/"+url.PathEscape(planID)+"/provider-evidence",
		map[string]any{"sourceAttemptId": sourceAttemptID, "providerEvidence": evidence}, idempotencyKey)
}

func (c *Client) FleetTarget(targetID string) (*FleetTarget, error) {
	var out FleetTarget
	if err := c.get("/api/v1/fleet/targets/"+url.PathEscape(targetID), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RegisterLifecycleTarget records and independently reads back the target
// identity. The key must be reused if either response is unconfirmed.
func (c *Client) RegisterLifecycleTarget(account, backend, alias, key string) (*FleetTarget, error) {
	return c.RegisterLifecycleTargetWithActor(account, backend, alias, key, "")
}

func (c *Client) FleetTargetRegistrationActor() (string, error) {
	var result struct {
		SchemaVersion   string `json:"schemaVersion"`
		ActorSHA256     string `json:"actorSha256"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	}
	if err := c.get("/api/v1/fleet/target-registration-actor", &result); err != nil {
		return "", err
	}
	if result.SchemaVersion != "norn.fleet-target-registration-actor/v1" || len(result.ActorSHA256) != 64 || strings.Trim(result.ActorSHA256, "0123456789abcdef") != "" || result.AuthorizesApply == nil || *result.AuthorizesApply {
		return "", fmt.Errorf("invalid target registration actor response")
	}
	return result.ActorSHA256, nil
}

func (c *Client) RegisterLifecycleTargetWithActor(account, backend, alias, key, actorBinding string) (*FleetTarget, error) {
	account = strings.ToLower(strings.TrimSpace(account))
	alias = strings.TrimSpace(alias)
	u, err := url.Parse(strings.TrimSpace(backend))
	if err != nil || u == nil || !strings.EqualFold(u.Scheme, "s3") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || account == "" || key == "" || !(strings.HasPrefix(alias, "cluster:") && len(alias) > len("cluster:") || strings.HasPrefix(alias, "environment:") && len(alias) > len("environment:")) {
		return nil, fmt.Errorf("account, credential-free s3 state URI and cluster: or environment: alias required")
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	u.Path, u.RawPath = strings.TrimSuffix(u.Path, "/"), strings.TrimSuffix(u.RawPath, "/")
	backend = u.String()
	if strings.TrimSpace(key) != key || len(key) > 200 || (actorBinding != "" && (len(actorBinding) != 64 || strings.Trim(actorBinding, "0123456789abcdef") != "")) {
		return nil, fmt.Errorf("invalid registration key or actor binding")
	}
	body, err := json.Marshal(map[string]any{"provider": "digitalocean", "providerAccount": account, "stateBackend": backend, "aliases": []string{alias}})
	if err != nil {
		return nil, err
	}
	var receipt struct {
		Operation
		TargetActorSHA256 string `json:"targetActorSha256"`
	}
	if err := c.postJSONRequestWithPrecondition("/api/v1/fleet/targets", string(body), key, "X-Norn-Target-Registration-Actor", actorBinding, &receipt); err != nil {
		return nil, err
	}
	if actorBinding != "" && receipt.TargetActorSHA256 != actorBinding {
		return nil, fmt.Errorf("registration actor acknowledgment unconfirmed")
	}
	op := &receipt.Operation
	if op.ID == "" || op.Kind != "fleet.target.register" || op.Status != "succeeded" || len(op.Ref) != 68 || !strings.HasPrefix(op.Ref, "tgt_") || strings.Trim(op.Ref[4:], "0123456789abcdef") != "" {
		return nil, fmt.Errorf("registration receipt unconfirmed")
	}
	target, err := c.FleetTarget(op.Ref)
	if err != nil {
		return nil, err
	}
	found := false
	for _, item := range target.Aliases {
		if item == alias {
			found = true
		}
	}
	if target.TargetID != op.Ref || target.Provider != "digitalocean" || target.ProviderAccount != account || target.StateBackend != backend || !found {
		return nil, fmt.Errorf("registered target identity differs")
	}
	return target, nil
}

func (c *Client) FleetTargetFence(targetID string) (*FleetTargetFence, error) {
	var out FleetTargetFence
	if err := c.get("/api/v1/fleet/targets/"+url.PathEscape(targetID)+"/fence", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReleaseFleetTargetFence requires admin (no step-up).
func (c *Client) ReleaseFleetTargetFence(targetID, mode string, expectedGeneration int64, reason string, evidence *FleetProviderEvidence, idempotencyKey string) (*Operation, error) {
	body := map[string]any{"mode": mode, "expectedGeneration": expectedGeneration}
	if reason != "" {
		body["reason"] = reason
	}
	if evidence != nil {
		body["providerEvidence"] = evidence
	}
	return c.fleetOperation("/api/v1/fleet/targets/"+url.PathEscape(targetID)+"/fence/release", body, idempotencyKey)
}

// AbandonFleetPlan requires admin (no step-up).
func (c *Client) AbandonFleetPlan(planID, reason string, evidence *FleetProviderEvidence, idempotencyKey string) (*Operation, error) {
	body := map[string]any{"planId": planID}
	if reason != "" {
		body["reason"] = reason
	}
	if evidence != nil {
		body["providerEvidence"] = evidence
	}
	return c.fleetOperation("/api/v1/fleet/targets/abandon-plan", body, idempotencyKey)
}

// FleetLifecycleOperation is the read-only lifecycle record; a plan or
// approval here is not evidence that a provider effect completed.
type FleetLifecycleOperation struct {
	SchemaVersion      string `json:"schemaVersion"`
	ID                 string `json:"id"`
	TargetID           string `json:"targetId"`
	Authority          string `json:"authority"`
	Actor              string `json:"actor"`
	Action             string `json:"action"`
	SourceCommit       string `json:"sourceCommit"`
	RequestActorSHA256 string `json:"requestActorSha256,omitempty"`
	Phase              string `json:"phase"`
	Revision           uint64 `json:"revision"`
	Progress           *struct {
		SchemaVersion   string `json:"schemaVersion"`
		Code            string `json:"code"`
		Message         string `json:"message"`
		AuthorizesApply *bool  `json:"authorizesApply"`
		ReleasesFence   *bool  `json:"releasesFence"`
	} `json:"progress,omitempty"`
	PlanSelection                      *FleetLifecyclePlanSelection                 `json:"planSelection,omitempty"`
	PlanLaunch                         *FleetLifecyclePlanLaunch                    `json:"planLaunch,omitempty"`
	PlanVerification                   *FleetLifecyclePlanVerification              `json:"planVerification,omitempty"`
	ExecutionRequest                   *FleetLifecycleExecutionRequest              `json:"executionRequest,omitempty"`
	ExternalRemovalExecutionRequest    *FleetExternalRemovalExecutionRequest        `json:"externalRemovalExecutionRequest,omitempty"`
	ExternalRemovalExecutionDispatch   *FleetExternalRemovalExecutionDispatch       `json:"externalRemovalExecutionDispatch,omitempty"`
	ExternalRemovalExecutionWithdrawal *FleetExternalRemovalExecutionWithdrawal     `json:"externalRemovalExecutionWithdrawal,omitempty"`
	ExternalRemovalExecutionPreflight  *FleetExternalRemovalExecutionPreflight      `json:"externalRemovalExecutionPreflight,omitempty"`
	TerminalDiagnostic                 *FleetLifecycleTerminalDiagnostic            `json:"terminalDiagnostic,omitempty"`
	ExecutionReturned                  *FleetLifecycleExecutionReturned             `json:"executionReturned,omitempty"`
	ExecutionDispatch                  *FleetLifecycleExecutionDispatch             `json:"executionDispatch,omitempty"`
	ExecutionPreflight                 *FleetLifecycleExecutionPreflight            `json:"executionPreflight,omitempty"`
	ApprovalChallenge                  *FleetLifecycleApprovalChallenge             `json:"approvalChallenge,omitempty"`
	ApprovalReviewSelection            *FleetLifecycleApprovalReviewSelection       `json:"approvalReviewSelection,omitempty"`
	ApprovalReview                     *FleetLifecycleApprovalReview                `json:"approvalReview,omitempty"`
	ApprovalDenial                     *LifecycleApprovalDenialObservation          `json:"approvalDenial,omitempty"`
	Inspection                         *FleetExternalRemovalInspection              `json:"inspection,omitempty"`
	InterruptionInspection             *FleetExternalRemovalInterruptionInspection  `json:"interruptionInspection,omitempty"`
	InterruptionObservation            *FleetExternalRemovalInterruptionObservation `json:"interruptionObservation,omitempty"`
	LifecycleInterruptionInspection    *FleetExternalRemovalInterruptionInspection  `json:"lifecycleInterruptionInspection,omitempty"`
	LifecycleInterruptionObservation   *FleetLifecycleInterruptionObservation       `json:"lifecycleInterruptionObservation,omitempty"`
	Plan                               *struct {
		Digest                string `json:"digest"`
		Account               string `json:"account"`
		SourceCommit          string `json:"sourceCommit"`
		DatabaseScopeSHA256   string `json:"databaseScopeSha256"`
		ResourceReviewSHA256  string `json:"resourceReviewSha256"`
		SourceManifestSHA256  string `json:"sourceManifestSha256,omitempty"`
		TeardownOverlaySHA256 string `json:"teardownOverlaySha256,omitempty"`
		State                 struct {
			Absent         bool   `json:"absent,omitempty"`
			Lineage        string `json:"lineage"`
			Serial         uint64 `json:"serial"`
			BackendVersion string `json:"backendVersion"`
			SnapshotSHA256 string `json:"snapshotSha256"`
		} `json:"state"`
	} `json:"plan,omitempty"`
	PlanReview *struct {
		SchemaVersion string `json:"schemaVersion"`
		ReviewSHA256  string `json:"reviewSha256"`
		Resources     []struct {
			Address string `json:"address"`
			Type    string `json:"type"`
			ID      string `json:"id"`
			Change  string `json:"change"`
		} `json:"resources"`
		Outputs []struct {
			Name       string `json:"name"`
			Sensitive  *bool  `json:"sensitive"`
			BeforeJSON string `json:"beforeJson"`
			AfterJSON  string `json:"afterJson"`
		} `json:"outputs"`
		DatabaseAddresses []string `json:"databaseAddresses"`
	} `json:"planReview,omitempty"`
	LifecyclePlanReview *struct {
		SchemaVersion         string `json:"schemaVersion"`
		ReviewSHA256          string `json:"reviewSha256"`
		Action                string `json:"action"`
		PlanRunID             uint64 `json:"planRunId"`
		VerificationAttemptID string `json:"verificationAttemptId,omitempty"`
		Outcome               string `json:"outcome"`
		Resources             []struct {
			Address         string `json:"address"`
			Type            string `json:"type"`
			Change          string `json:"change"`
			BeforeID        string `json:"beforeId"`
			AfterID         string `json:"afterId"`
			TopologyDetails []struct {
				Field        string `json:"field"`
				BeforeJSON   string `json:"beforeJson"`
				AfterJSON    string `json:"afterJson"`
				AfterUnknown bool   `json:"afterUnknown"`
			} `json:"topologyDetails,omitempty"`
		} `json:"resources"`
		Outputs []struct {
			Name         string `json:"name"`
			Sensitive    *bool  `json:"sensitive"`
			BeforeJSON   string `json:"beforeJson"`
			AfterJSON    string `json:"afterJson"`
			AfterUnknown bool   `json:"afterUnknown,omitempty"`
		} `json:"outputs"`
		DatabaseAddresses []string `json:"databaseAddresses"`
	} `json:"lifecyclePlanReview,omitempty"`
	ReservationObservation *struct {
		Status          string `json:"status"`
		ObservedAt      string `json:"observedAt"`
		FenceGeneration int64  `json:"fenceGeneration"`
		AuthorityEpoch  int64  `json:"authorityEpoch"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"reservationObservation,omitempty"`
	ApprovalRequest *struct {
		SchemaVersion string `json:"schemaVersion"`
		OperationID   string `json:"operationId"`
		Binding       struct {
			OperationID           string `json:"operationId"`
			TargetID              string `json:"targetId"`
			AccountID             string `json:"accountId,omitempty"`
			Backend               string `json:"backend,omitempty"`
			StateBackendURI       string `json:"stateBackendURI,omitempty"`
			SourceCommit          string `json:"sourceCommit,omitempty"`
			PlanBinarySHA256      string `json:"planBinarySHA256"`
			PlanJSONSHA256        string `json:"planJSONSHA256,omitempty"`
			HostID                string `json:"hostId"`
			InvocationID          string `json:"invocationId"`
			SpacesWriterKeySHA256 string `json:"spacesWriterKeySHA256,omitempty"`
			SourceManifestSHA256  string `json:"sourceManifestSHA256,omitempty"`
		} `json:"binding"`
		ApprovalBindingSHA256     string `json:"approvalBindingSHA256"`
		RecordedAt                string `json:"recordedAt"`
		AuthorizesApply           *bool  `json:"authorizesApply"`
		RequiresFreshVerification *bool  `json:"requiresFreshVerification"`
	} `json:"approvalRequest,omitempty"`
	AdmissionObservation *struct {
		RecordedAt                    string `json:"recordedAt"`
		JournalAdmittedAt             string `json:"journalAdmittedAt"`
		JournalExpiresAt              string `json:"journalExpiresAt"`
		ObservedAt                    string `json:"observedAt"`
		WriterGeneration              int64  `json:"writerGeneration"`
		BackendFenceHeldAtObservation *bool  `json:"backendFenceHeldAtObservation"`
		Expired                       *bool  `json:"expired"`
		AuthorizesApply               *bool  `json:"authorizesApply"`
	} `json:"admissionObservation,omitempty"`
	StageRequests       []FleetLifecycleStage `json:"stageRequests,omitempty"`
	ApprovalObservation *struct {
		RecordedAt          string `json:"recordedAt"`
		ExpiresAt           string `json:"expiresAt"`
		GitHubRunURL        string `json:"githubRunUrl"`
		OwnerApprovalSHA256 string `json:"ownerApprovalSha256"`
		GitHubReviewSHA256  string `json:"githubReviewSha256"`
		Expired             *bool  `json:"expired"`
		AuthorizesApply     *bool  `json:"authorizesApply"`
	} `json:"approvalObservation,omitempty"`
	ApprovalSHA256    string `json:"approvalSha256,omitempty"`
	ApprovalExpiresAt string `json:"approvalExpiresAt,omitempty"`
	AttemptID         string `json:"attemptId,omitempty"`
	EvidenceSHA256    string `json:"evidenceSha256,omitempty"`
	EffectStart       *struct {
		Status          string `json:"status"`
		RecordedAt      string `json:"recordedAt"`
		FenceGeneration int64  `json:"fenceGeneration"`
		AuthorityEpoch  int64  `json:"authorityEpoch"`
		PreflightSHA256 string `json:"preflightSha256"`
	} `json:"effectStart,omitempty"`
	TerminalObservation *struct {
		RecordedAt                string `json:"recordedAt"`
		PostLineage               string `json:"postLineage"`
		PostSerial                uint64 `json:"postSerial"`
		PostVersion               *int   `json:"postVersion,omitempty"`
		PostBackendVersionID      string `json:"postBackendVersionId"`
		PostStateSHA256           string `json:"postStateSha256"`
		FirstProviderZeroSHA256   string `json:"firstProviderZeroSha256,omitempty"`
		SecondProviderZeroSHA256  string `json:"secondProviderZeroSha256,omitempty"`
		TerminalEvidenceSHA256    string `json:"terminalEvidenceSha256"`
		ReceiptReleasesFence      *bool  `json:"receiptReleasesFence"`
		ProtectedDestroyPerformed *bool  `json:"protectedDestroyPerformed"`
		ContractReport            *struct {
			Status          string `json:"status"`
			PlanJSONSHA256  string `json:"planJsonSha256"`
			PostStateSHA256 string `json:"postStateSha256"`
			InstanceCount   int    `json:"instanceCount"`
		} `json:"contractReport,omitempty"`
	} `json:"terminalObservation,omitempty"`
	ScopedTerminalObservation *struct {
		RecordedAt             string `json:"recordedAt"`
		PostLineage            string `json:"postLineage"`
		PostSerial             uint64 `json:"postSerial"`
		PostBackendVersionID   string `json:"postBackendVersionId"`
		PostStateSHA256        string `json:"postStateSha256"`
		TerminalEvidenceSHA256 string `json:"terminalEvidenceSha256"`
		WorkloadReadiness      string `json:"workloadReadiness"`
		ReleasesFence          *bool  `json:"releasesFence"`
	} `json:"scopedTerminalObservation,omitempty"`
	WorkloadObservation         *FleetLifecycleWorkloadObservation `json:"workloadObservation,omitempty"`
	ReleasePreflightObservation *struct {
		VisibleWritableKeyCount       *int   `json:"visibleWritableKeyCount,omitempty"`
		AttemptID                     string `json:"attemptId"`
		ObservedAt                    string `json:"observedAt"`
		RecordedAt                    string `json:"recordedAt"`
		WriterGeneration              int64  `json:"writerGeneration"`
		ExecutorIsolatedAtObservation *bool  `json:"executorIsolatedAtObservation"`
		WriterKeyAbsentAtObservation  *bool  `json:"writerKeyAbsentAtObservation"`
		NativeLockAbsentAtObservation *bool  `json:"nativeLockAbsentAtObservation"`
		BackendFenceHeldAtObservation *bool  `json:"backendFenceHeldAtObservation"`
		TargetFenceHeldAtObservation  *bool  `json:"targetFenceHeldAtObservation"`
		CredentialsRevoked            *bool  `json:"credentialsRevoked"`
		AuthorizesRelease             *bool  `json:"authorizesRelease"`
	} `json:"releasePreflightObservation,omitempty"`
	HandoffObservation *struct {
		InspectionAttemptID           string `json:"inspectionAttemptId"`
		HandoffAttemptID              string `json:"handoffAttemptId"`
		HandoffIntentSHA256           string `json:"handoffIntentSha256"`
		ObservedAt                    string `json:"observedAt"`
		RecordedAt                    string `json:"recordedAt"`
		WriterGeneration              int64  `json:"writerGeneration"`
		BackendFenceHeldAtObservation *bool  `json:"backendFenceHeldAtObservation"`
		AuthorizesRelease             *bool  `json:"authorizesRelease"`
		AuthorizesApply               *bool  `json:"authorizesApply"`
	} `json:"handoffObservation,omitempty"`
	BackendObservation *struct {
		RecordedAt                    string `json:"recordedAt"`
		JournalCompletedAt            string `json:"journalCompletedAt"`
		WriterGeneration              int64  `json:"writerGeneration"`
		BackendFenceHeldAtObservation *bool  `json:"backendFenceHeldAtObservation"`
		ReceiptReleasesFence          *bool  `json:"receiptReleasesFence"`
	} `json:"backendObservation,omitempty"`
}

// FleetLifecycleWorkloadObservation is historical application evidence. It is
// not a readiness signal and cannot authorize an effect or release a fence.
type FleetLifecycleWorkloadObservation struct {
	SchemaVersion               string `json:"schemaVersion"`
	OperationID                 string `json:"operationId"`
	TargetID                    string `json:"targetId"`
	PlanDigest                  string `json:"planDigest"`
	PostStateSHA256             string `json:"postStateSha256"`
	TerminalEvidenceSHA256      string `json:"terminalEvidenceSha256"`
	ContractSHA256              string `json:"contractSha256"`
	ObservationSHA256           string `json:"observationSha256"`
	NonceSHA256                 string `json:"nonceSha256"`
	ResponseSHA256              string `json:"responseSha256"`
	ObservedAt                  string `json:"observedAt"`
	RecordedAt                  string `json:"recordedAt"`
	ApplicationRequestVerified  *bool  `json:"applicationRequestVerified"`
	CurrentReadinessEstablished *bool  `json:"currentReadinessEstablished"`
	AuthorizesApply             *bool  `json:"authorizesApply"`
	ReleasesFence               *bool  `json:"releasesFence"`
}

func (o *FleetLifecycleWorkloadObservation) UnmarshalJSON(data []byte) error {
	required := map[string]bool{
		"schemaVersion": false, "operationId": false, "targetId": false, "planDigest": false,
		"postStateSha256": false, "terminalEvidenceSha256": false, "contractSha256": false,
		"observationSha256": false, "nonceSha256": false, "responseSha256": false,
		"observedAt": false, "recordedAt": false, "applicationRequestVerified": false,
		"currentReadinessEstablished": false, "authorizesApply": false, "releasesFence": false,
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return fmt.Errorf("workload observation must be one JSON object")
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		seen, allowed := required[name]
		if !ok || !allowed || seen {
			return fmt.Errorf("invalid workload observation member %q", name)
		}
		required[name] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return fmt.Errorf("unterminated workload observation")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("workload observation must be one JSON object")
	}
	for name, present := range required {
		if !present {
			return fmt.Errorf("missing workload observation member %q", name)
		}
	}
	type plain FleetLifecycleWorkloadObservation
	return json.Unmarshal(data, (*plain)(o))
}

var lifecycleAttemptIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validLifecycleAttemptID(value string) bool { return lifecycleAttemptIDPattern.MatchString(value) }

type FleetLifecycleApprovalReviewSelection struct {
	SchemaVersion       string `json:"schemaVersion"`
	OperationID         string `json:"operationId"`
	TargetID            string `json:"targetId"`
	ChallengeSHA256     string `json:"challengeSha256"`
	ReviewRunID         uint64 `json:"reviewRunId"`
	ReplacesReviewRunID uint64 `json:"replacesReviewRunId"`
	RequestedBy         string `json:"requestedBy"`
	RequestedAt         string `json:"requestedAt"`
	AuthorizesApply     *bool  `json:"authorizesApply"`
}
type FleetLifecycleApprovalReview struct {
	ChallengeSHA256                string `json:"challengeSha256"`
	ReviewRunID                    uint64 `json:"reviewRunId"`
	GitHubRunURL                   string `json:"githubRunUrl"`
	ObservedAt                     string `json:"observedAt"`
	RecordedAt                     string `json:"recordedAt"`
	RequiresFreshStateVerification *bool  `json:"requiresFreshStateVerification"`
	AuthorizesApply                *bool  `json:"authorizesApply"`
}

type LifecycleApprovalDenialEvidence struct {
	Decision         string `json:"decision"`
	ChallengeSHA256  string `json:"challengeSha256"`
	ReviewRunID      uint64 `json:"reviewRunId"`
	RequestRunID     uint64 `json:"requestRunId"`
	RepositoryID     uint64 `json:"repositoryId"`
	EnvironmentID    uint64 `json:"environmentId"`
	ReviewerID       uint64 `json:"reviewerId"`
	WorkflowSHA256   string `json:"workflowSha256"`
	TranscriptSHA256 string `json:"transcriptSha256"`
	SourceCommit     string `json:"sourceCommit"`
	ObservedAt       string `json:"observedAt"`
}

type LifecycleApprovalDenialObservation struct {
	ContainedAttestation string                          `json:"containedAttestation,omitempty"`
	SchemaVersion        string                          `json:"schemaVersion"`
	OperationID          string                          `json:"operationId"`
	TargetID             string                          `json:"targetId"`
	Evidence             LifecycleApprovalDenialEvidence `json:"evidence"`
	RecordedAt           string                          `json:"recordedAt"`
	AuthorizesApply      bool                            `json:"authorizesApply"`
	ReleasesFence        bool                            `json:"releasesFence"`
}

func exactLifecycleJSONObject(data []byte, required, optional map[string]bool, label string) error {
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return fmt.Errorf("%s must be one JSON object", label)
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		name, ok := token.(string)
		seen, allowed := required[name]
		if !allowed {
			seen, allowed = optional[name]
		}
		if !ok || !allowed || seen {
			return fmt.Errorf("invalid %s member %q", label, name)
		}
		if _, requiredMember := required[name]; requiredMember {
			required[name] = true
		} else {
			optional[name] = true
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
	}
	if end, err := decoder.Token(); err != nil || end != json.Delim('}') {
		return fmt.Errorf("unterminated %s", label)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("%s must be one JSON object", label)
	}
	for name, present := range required {
		if !present {
			return fmt.Errorf("missing %s member %q", label, name)
		}
	}
	return nil
}

func (e *LifecycleApprovalDenialEvidence) UnmarshalJSON(data []byte) error {
	required := map[string]bool{
		"decision": false, "challengeSha256": false, "reviewRunId": false, "requestRunId": false,
		"repositoryId": false, "environmentId": false, "reviewerId": false, "workflowSha256": false,
		"transcriptSha256": false, "sourceCommit": false, "observedAt": false,
	}
	if err := exactLifecycleJSONObject(data, required, nil, "approval denial evidence"); err != nil {
		return err
	}
	type plain LifecycleApprovalDenialEvidence
	return json.Unmarshal(data, (*plain)(e))
}

func (o *LifecycleApprovalDenialObservation) UnmarshalJSON(data []byte) error {
	required := map[string]bool{
		"schemaVersion": false, "operationId": false, "targetId": false, "evidence": false,
		"recordedAt": false, "authorizesApply": false, "releasesFence": false,
	}
	optional := map[string]bool{"containedAttestation": false}
	if err := exactLifecycleJSONObject(data, required, optional, "approval denial observation"); err != nil {
		return err
	}
	type plain LifecycleApprovalDenialObservation
	if err := json.Unmarshal(data, (*plain)(o)); err != nil {
		return err
	}
	if optional["containedAttestation"] && !validContainedApprovalDenialAttestation(o.ContainedAttestation, o.Evidence) {
		return fmt.Errorf("invalid contained approval denial attestation")
	}
	return nil
}

// The API verifies the collector signature. The CLI checks the readback
// envelope for both legacy and target-bound candidate receipts.
func validContainedApprovalDenialAttestation(value string, evidence LifecycleApprovalDenialEvidence) bool {
	if len(value) > 220 {
		return false
	}
	parts := strings.Split(value, ".")
	if len(parts) != 4 || (parts[0] != "v1" && parts[0] != "v2") || len(parts[2]) != 64 || parts[2] == strings.Repeat("0", 64) || len(parts[3]) != 128 ||
		strings.Trim(parts[2], "0123456789abcdef") != "" || strings.Trim(parts[3], "0123456789abcdef") != "" {
		return false
	}
	requestID, err := strconv.ParseUint(parts[1], 10, 53)
	return err == nil && requestID != 0 && strconv.FormatUint(requestID, 10) == parts[1] && requestID == evidence.RequestRunID && requestID != evidence.ReviewRunID
}

func validContainedApprovalDenialTarget(challenge *FleetLifecycleApprovalChallenge) bool {
	if challenge == nil || challenge.Binding.Target.Provider != "none" || challenge.Binding.Target.ProviderAccount != "isolated-loopback" {
		return false
	}
	const prefix = "contained://qualification/"
	backendID := strings.TrimPrefix(challenge.Binding.Target.StateBackend, prefix)
	return backendID != challenge.Binding.Target.StateBackend && validLifecycleAttemptID(backendID) &&
		backendID[14] == '4' && strings.ContainsRune("89ab", rune(backendID[19])) && backendID != challenge.Binding.OperationID
}

func validLifecycleApprovalReviewSelection(s *FleetLifecycleApprovalReviewSelection, id, challenge string) bool {
	return s != nil && s.SchemaVersion == "norn.fleet-lifecycle-approval-review-selection/v1" && s.OperationID == id && s.TargetID != "" && s.ChallengeSHA256 == challenge && s.ReviewRunID > 0 && s.ReviewRunID <= 1<<53-1 && s.ReplacesReviewRunID <= 1<<53-1 && s.ReplacesReviewRunID != s.ReviewRunID && s.RequestedBy != "" && s.RequestedAt != "" && s.AuthorizesApply != nil && !*s.AuthorizesApply
}

type FleetLifecycleApprovalChallenge struct {
	SchemaVersion string `json:"schemaVersion"`
	Binding       struct {
		SchemaVersion string `json:"schemaVersion"`
		OperationID   string `json:"operationId"`
		TargetID      string `json:"targetId"`
		Target        struct {
			Provider        string `json:"provider"`
			ProviderAccount string `json:"providerAccount"`
			StateBackend    string `json:"stateBackend"`
		} `json:"target"`
		Action                string          `json:"action"`
		SourceCommit          string          `json:"sourceCommit"`
		PlanRunID             uint64          `json:"planRunId"`
		VerificationAttemptID string          `json:"verificationAttemptId"`
		Plan                  json.RawMessage `json:"plan"`
	} `json:"binding"`
	BindingJSON                    string `json:"bindingJson"`
	BindingSHA256                  string `json:"bindingSha256"`
	RequestedBy                    string `json:"requestedBy"`
	RequestedAt                    string `json:"requestedAt"`
	RequiresFreshStateVerification *bool  `json:"requiresFreshStateVerification"`
	Approved                       *bool  `json:"approved"`
	AuthorizesApply                *bool  `json:"authorizesApply"`
}

func lifecycleJSONEqual(left, right []byte) bool {
	var a, b any
	first := json.NewDecoder(strings.NewReader(string(left)))
	first.UseNumber()
	second := json.NewDecoder(strings.NewReader(string(right)))
	second.UseNumber()
	return first.Decode(&a) == nil && second.Decode(&b) == nil && reflect.DeepEqual(a, b)
}

func validLifecycleApprovalChallenge(c *FleetLifecycleApprovalChallenge, id string) bool {
	if c == nil || c.SchemaVersion != "norn.fleet-lifecycle-approval-challenge/v1" || c.Binding.SchemaVersion != "norn.fleet-lifecycle-approval-binding/v1" || c.Binding.OperationID != id || c.Binding.TargetID == "" || c.Binding.Target.Provider == "" || c.Binding.Target.ProviderAccount == "" || c.Binding.Target.StateBackend == "" || c.Binding.Action == "" || c.Binding.SourceCommit == "" || c.Binding.PlanRunID < 1 || !validLifecycleAttemptID(c.Binding.VerificationAttemptID) || c.RequestedBy == "" || c.RequestedAt == "" || c.RequiresFreshStateVerification == nil || !*c.RequiresFreshStateVerification || c.Approved == nil || *c.Approved || c.AuthorizesApply == nil || *c.AuthorizesApply {
		return false
	}
	digest := sha256.Sum256([]byte(c.BindingJSON))
	if hex.EncodeToString(digest[:]) != c.BindingSHA256 {
		return false
	}
	raw, err := json.Marshal(c.Binding)
	if err != nil {
		return false
	}
	return lifecycleJSONEqual(raw, []byte(c.BindingJSON))
}

type FleetExternalRemovalInspection struct {
	Request struct {
		SchemaVersion     string `json:"schemaVersion"`
		OperationID       string `json:"operationId"`
		TargetID          string `json:"targetId"`
		AttemptID         string `json:"attemptId"`
		ReplacesAttemptID string `json:"replacesAttemptId"`
		WriterGeneration  int64  `json:"writerGeneration"`
		RequestedBy       string `json:"requestedBy"`
		RequestedAt       string `json:"requestedAt"`
		AuthorizesRelease *bool  `json:"authorizesRelease"`
	} `json:"request"`
	Claim *struct {
		SchemaVersion     string `json:"schemaVersion"`
		OperationID       string `json:"operationId"`
		AttemptID         string `json:"attemptId"`
		ClaimedBy         string `json:"claimedBy"`
		ClaimedAt         string `json:"claimedAt"`
		AuthorizesRelease *bool  `json:"authorizesRelease"`
	} `json:"claim,omitempty"`
	Failure *struct {
		OperationID       string `json:"operationId"`
		AttemptID         string `json:"attemptId"`
		Code              string `json:"code"`
		ReportedBy        string `json:"reportedBy"`
		RecordedAt        string `json:"recordedAt"`
		AuthorizesRelease *bool  `json:"authorizesRelease"`
	} `json:"failure,omitempty"`
	Status            string `json:"status"`
	AuthorizesRelease *bool  `json:"authorizesRelease"`
}

func validExternalRemovalInspection(v *FleetExternalRemovalInspection, id, target string) bool {
	if v == nil || v.Request.SchemaVersion != "norn.external-removal-inspection-request/v1" || v.Request.OperationID != id || (target != "" && v.Request.TargetID != target) || v.Request.TargetID == "" || !validLifecycleAttemptID(v.Request.AttemptID) || (v.Request.ReplacesAttemptID != "" && !validLifecycleAttemptID(v.Request.ReplacesAttemptID)) || v.Request.WriterGeneration < 1 || v.Request.RequestedBy == "" || v.Request.RequestedAt == "" || v.Request.AuthorizesRelease == nil || *v.Request.AuthorizesRelease || v.AuthorizesRelease == nil || *v.AuthorizesRelease {
		return false
	}
	if v.Status == "queued" {
		return v.Claim == nil && v.Failure == nil
	}
	failed := v.Status == "inspection_failed" || v.Status == "publication_unconfirmed"
	if failed != (v.Failure != nil) || (failed && (v.Failure.OperationID != id || v.Failure.AttemptID != v.Request.AttemptID || v.Failure.Code != v.Status || v.Failure.ReportedBy == "" || v.Failure.RecordedAt == "" || v.Failure.AuthorizesRelease == nil || *v.Failure.AuthorizesRelease)) {
		return false
	}
	if v.Status != "inspection_unconfirmed" && v.Status != "observed" && !failed {
		return false
	}
	return v.Claim != nil && v.Claim.SchemaVersion == "norn.external-removal-inspection-claim/v1" && v.Claim.OperationID == id && v.Claim.AttemptID == v.Request.AttemptID && v.Claim.ClaimedBy != "" && v.Claim.ClaimedAt != "" && v.Claim.AuthorizesRelease != nil && !*v.Claim.AuthorizesRelease
}

type FleetExternalRemovalInterruptionInspection struct {
	Request struct {
		SchemaVersion     string `json:"schemaVersion"`
		OperationID       string `json:"operationId"`
		TargetID          string `json:"targetId"`
		AttemptID         string `json:"attemptId"`
		ReplacesAttemptID string `json:"replacesAttemptId"`
		WriterGeneration  int64  `json:"writerGeneration"`
		RequestedBy       string `json:"requestedBy"`
		RequestedAt       string `json:"requestedAt"`
		AuthorizesRelease *bool  `json:"authorizesRelease"`
	} `json:"request"`
	Claim *struct {
		SchemaVersion     string `json:"schemaVersion"`
		OperationID       string `json:"operationId"`
		AttemptID         string `json:"attemptId"`
		ClaimedBy         string `json:"claimedBy"`
		ClaimedAt         string `json:"claimedAt"`
		AuthorizesRelease *bool  `json:"authorizesRelease"`
	} `json:"claim,omitempty"`
	Failure *struct {
		OperationID       string `json:"operationId"`
		AttemptID         string `json:"attemptId"`
		Code              string `json:"code"`
		ReportedBy        string `json:"reportedBy"`
		RecordedAt        string `json:"recordedAt"`
		AuthorizesRelease *bool  `json:"authorizesRelease"`
	} `json:"failure,omitempty"`
	Status            string `json:"status"`
	AuthorizesRelease *bool  `json:"authorizesRelease"`
}

func validExternalRemovalInterruptionInspection(v *FleetExternalRemovalInterruptionInspection, id, target string) bool {
	return validInterruptionInspection(v, id, target, "norn.external-removal-interruption-inspection-")
}

func validInterruptionInspection(v *FleetExternalRemovalInterruptionInspection, id, target, schema string) bool {
	if v == nil || v.Request.SchemaVersion != schema+"request/v1" || v.Request.OperationID != id || (target != "" && v.Request.TargetID != target) || v.Request.TargetID == "" || !validLifecycleAttemptID(v.Request.AttemptID) || (v.Request.ReplacesAttemptID != "" && !validLifecycleAttemptID(v.Request.ReplacesAttemptID)) || v.Request.WriterGeneration < 1 || v.Request.RequestedBy == "" || v.Request.RequestedAt == "" || v.Request.AuthorizesRelease == nil || *v.Request.AuthorizesRelease || v.AuthorizesRelease == nil || *v.AuthorizesRelease {
		return false
	}
	if v.Status == "queued" {
		return v.Claim == nil && v.Failure == nil
	}
	failed := v.Status == "inspection_failed" || v.Status == "publication_unconfirmed"
	if failed != (v.Failure != nil) || (failed && (v.Failure.OperationID != id || v.Failure.AttemptID != v.Request.AttemptID || v.Failure.Code != v.Status || v.Failure.ReportedBy == "" || v.Failure.RecordedAt == "" || v.Failure.AuthorizesRelease == nil || *v.Failure.AuthorizesRelease)) {
		return false
	}
	if v.Status != "inspection_unconfirmed" && v.Status != "observed" && !failed {
		return false
	}
	return v.Claim != nil && v.Claim.SchemaVersion == schema+"claim/v1" && v.Claim.OperationID == id && v.Claim.AttemptID == v.Request.AttemptID && v.Claim.ClaimedBy != "" && v.Claim.ClaimedAt != "" && v.Claim.AuthorizesRelease != nil && !*v.Claim.AuthorizesRelease
}

type FleetExternalRemovalInterruptionObservation struct {
	SchemaVersion              string `json:"schemaVersion"`
	OperationID                string `json:"operationId"`
	TargetID                   string `json:"targetId"`
	FenceGeneration            int64  `json:"fenceGeneration"`
	AuthorityEpoch             int64  `json:"authorityEpoch"`
	PlanDigest                 string `json:"planDigest"`
	InspectedBy                string `json:"inspectedBy"`
	RecordedAt                 string `json:"recordedAt"`
	AuthorizesApply            *bool  `json:"authorizesApply"`
	AuthorizesRetry            *bool  `json:"authorizesRetry"`
	ReleasesFence              *bool  `json:"releasesFence"`
	ProviderAbsenceEstablished *bool  `json:"providerAbsenceEstablished"`
	ProtectedDestroyPerformed  *bool  `json:"protectedDestroyPerformed"`
	Evidence                   struct {
		AttemptID                 string `json:"attemptId"`
		BindingSHA256             string `json:"bindingSha256"`
		WriterGeneration          int64  `json:"writerGeneration"`
		WriterHolder              string `json:"writerHolder"`
		AuthorityStartObserved    *bool  `json:"authorityStartObserved"`
		JournalStartObserved      *bool  `json:"journalStartObserved"`
		AuthorityTerminalObserved *bool  `json:"authorityTerminalObserved"`
		JournalCompletionObserved *bool  `json:"journalCompletionObserved"`
		ObservationsConsistent    *bool  `json:"observationsConsistent"`
		StateRelation             string `json:"stateRelation"`
		ObservedStateSHA256       string `json:"observedStateSha256"`
		ObservedBackendVersionID  string `json:"observedBackendVersionId"`
		NextAction                string `json:"nextAction"`
		TargetFenceHeld           *bool  `json:"targetFenceHeld"`
		BackendFenceHeld          *bool  `json:"backendFenceHeld"`
		ObservedAt                string `json:"observedAt"`
	} `json:"evidence"`
}

type FleetLifecycleInterruptionObservation struct {
	FleetExternalRemovalInterruptionObservation
	WorkloadReadiness string `json:"workloadReadiness"`
}

type FleetLifecyclePlanSelection struct {
	SchemaVersion   string `json:"schemaVersion"`
	OperationID     string `json:"operationId"`
	TargetID        string `json:"targetId"`
	Action          string `json:"action"`
	SourceCommit    string `json:"sourceCommit"`
	PlanRunID       uint64 `json:"planRunId"`
	RequestedBy     string `json:"requestedBy"`
	RequestedAt     string `json:"requestedAt"`
	AuthorizesApply *bool  `json:"authorizesApply"`
}

type FleetLifecyclePlanLaunch struct {
	Request struct {
		SchemaVersion   string `json:"schemaVersion"`
		OperationID     string `json:"operationId"`
		TargetID        string `json:"targetId"`
		Action          string `json:"action"`
		SourceCommit    string `json:"sourceCommit"`
		RequestedBy     string `json:"requestedBy"`
		RequestedAt     string `json:"requestedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"request"`
	Claim *struct {
		SchemaVersion   string `json:"schemaVersion"`
		OperationID     string `json:"operationId"`
		AttemptID       string `json:"attemptId"`
		ClaimedBy       string `json:"claimedBy"`
		ClaimedAt       string `json:"claimedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"claim,omitempty"`
	Report *struct {
		SchemaVersion         string `json:"schemaVersion"`
		OperationID           string `json:"operationId"`
		AttemptID             string `json:"attemptId"`
		RunID                 uint64 `json:"runId"`
		ReportedBy            string `json:"reportedBy"`
		ReportedAt            string `json:"reportedAt"`
		IndependentlyVerified *bool  `json:"independentlyVerified"`
		AuthorizesApply       *bool  `json:"authorizesApply"`
	} `json:"report,omitempty"`
	Status          string `json:"status"`
	AuthorizesApply *bool  `json:"authorizesApply"`
}

type FleetLifecycleTerminalDiagnostic struct {
	SchemaVersion    string `json:"schemaVersion"`
	OperationID      string `json:"operationId"`
	TargetID         string `json:"targetId"`
	AttemptID        string `json:"attemptId"`
	BindingSHA256    string `json:"bindingSha256"`
	WriterGeneration int64  `json:"writerGeneration"`
	Code             string `json:"code"`
	ReportedBy       string `json:"reportedBy"`
	RecordedAt       string `json:"recordedAt"`
	ReleasesFence    *bool  `json:"releasesFence"`
	AuthorizesApply  *bool  `json:"authorizesApply"`
}

type FleetLifecycleExecutionReturned struct {
	SchemaVersion     string `json:"schemaVersion"`
	OperationID       string `json:"operationId"`
	TargetID          string `json:"targetId"`
	AttemptID         string `json:"attemptId"`
	PlanDigest        string `json:"planDigest"`
	BindingSHA256     string `json:"bindingSha256"`
	WriterGeneration  int64  `json:"writerGeneration"`
	ReportedBy        string `json:"reportedBy"`
	RecordedAt        string `json:"recordedAt"`
	ScopeVerified     *bool  `json:"scopeVerified"`
	WorkloadReadiness string `json:"workloadReadiness"`
	ReleasesFence     *bool  `json:"releasesFence"`
	AuthorizesApply   *bool  `json:"authorizesApply"`
}

var lifecycleDispatchSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)
var lifecycleWorkloadUTC = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$`)
var lifecycleCanonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type FleetExternalRemovalExecutionRequest struct {
	SchemaVersion    string `json:"schemaVersion"`
	OperationID      string `json:"operationId"`
	TargetID         string `json:"targetId"`
	PlanDigest       string `json:"planDigest"`
	BindingSHA256    string `json:"bindingSha256"`
	WriterGeneration int64  `json:"writerGeneration"`
	WriterHolder     string `json:"writerHolder"`
	RequestedBy      string `json:"requestedBy"`
	RequestedAt      string `json:"requestedAt"`
	AuthorizesApply  *bool  `json:"authorizesApply"`
}
type FleetExternalRemovalExecutionDispatch struct {
	SchemaVersion     string `json:"schemaVersion"`
	OperationID       string `json:"operationId"`
	TargetID          string `json:"targetId"`
	PlanDigest        string `json:"planDigest"`
	BindingSHA256     string `json:"bindingSha256"`
	WriterGeneration  int64  `json:"writerGeneration"`
	WriterHolder      string `json:"writerHolder"`
	DispatchID        string `json:"dispatchId"`
	RecordedBy        string `json:"recordedBy"`
	RecordedAt        string `json:"recordedAt"`
	DeliveryConfirmed *bool  `json:"deliveryConfirmed"`
	AuthorizesApply   *bool  `json:"authorizesApply"`
}
type FleetExternalRemovalExecutionWithdrawal struct {
	SchemaVersion    string `json:"schemaVersion"`
	OperationID      string `json:"operationId"`
	TargetID         string `json:"targetId"`
	PlanDigest       string `json:"planDigest"`
	BindingSHA256    string `json:"bindingSha256"`
	WriterGeneration int64  `json:"writerGeneration"`
	WriterHolder     string `json:"writerHolder"`
	WithdrawnBy      string `json:"withdrawnBy"`
	WithdrawnAt      string `json:"withdrawnAt"`
	AuthorizesApply  *bool  `json:"authorizesApply"`
	ReleasesFence    *bool  `json:"releasesFence"`
}
type FleetExternalRemovalExecutionPreflight struct {
	SchemaVersion    string `json:"schemaVersion"`
	OperationID      string `json:"operationId"`
	TargetID         string `json:"targetId"`
	BindingSHA256    string `json:"bindingSha256"`
	WriterGeneration int64  `json:"writerGeneration"`
	Code             string `json:"code"`
	ReportedBy       string `json:"reportedBy"`
	RecordedAt       string `json:"recordedAt"`
	AuthorizesApply  *bool  `json:"authorizesApply"`
}

type FleetLifecycleExecutionDispatch struct {
	SchemaVersion     string `json:"schemaVersion"`
	OperationID       string `json:"operationId"`
	TargetID          string `json:"targetId"`
	AttemptID         string `json:"attemptId"`
	PlanDigest        string `json:"planDigest"`
	BindingSHA256     string `json:"bindingSha256"`
	WriterGeneration  int64  `json:"writerGeneration"`
	RecordedBy        string `json:"recordedBy"`
	RecordedAt        string `json:"recordedAt"`
	DeliveryConfirmed *bool  `json:"deliveryConfirmed"`
	AuthorizesApply   *bool  `json:"authorizesApply"`
}

type FleetLifecycleExecutionPreflight struct {
	SchemaVersion   string  `json:"schemaVersion"`
	OperationID     string  `json:"operationId"`
	TargetID        string  `json:"targetId"`
	ChallengeSHA256 string  `json:"challengeSha256"`
	ReviewRunID     uint64  `json:"reviewRunId"`
	Code            string  `json:"code"`
	Detail          *string `json:"detail,omitempty"`
	ReportedBy      string  `json:"reportedBy"`
	RecordedAt      string  `json:"recordedAt"`
	AuthorizesApply *bool   `json:"authorizesApply"`
}

type FleetLifecycleExecutionClaim struct {
	SchemaVersion   string `json:"schemaVersion"`
	OperationID     string `json:"operationId"`
	AttemptID       string `json:"attemptId"`
	ClaimedBy       string `json:"claimedBy"`
	ClaimedAt       string `json:"claimedAt"`
	AuthorizesApply *bool  `json:"authorizesApply"`
}

type FleetLifecycleExecutionRequest struct {
	Request struct {
		SchemaVersion   string `json:"schemaVersion"`
		OperationID     string `json:"operationId"`
		TargetID        string `json:"targetId"`
		Action          string `json:"action"`
		PlanDigest      string `json:"planDigest"`
		ChallengeSHA256 string `json:"challengeSha256"`
		ReviewRunID     uint64 `json:"reviewRunId"`
		RequestedBy     string `json:"requestedBy"`
		RequestedAt     string `json:"requestedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"request"`
	Claim        *FleetLifecycleExecutionClaim `json:"claim,omitempty"`
	RetiredClaim *FleetLifecycleExecutionClaim `json:"retiredClaim,omitempty"`
	Withdrawal   *struct {
		SchemaVersion      string `json:"schemaVersion"`
		OperationID        string `json:"operationId"`
		TargetID           string `json:"targetId"`
		ChallengeSHA256    string `json:"challengeSha256"`
		ReviewRunID        uint64 `json:"reviewRunId"`
		WithdrawnBy        string `json:"withdrawnBy"`
		WithdrawnAt        string `json:"withdrawnAt"`
		RetiredClaimSHA256 string `json:"retiredClaimSha256,omitempty"`
		AuthorizesApply    *bool  `json:"authorizesApply"`
	} `json:"withdrawal,omitempty"`
	Status          string `json:"status"`
	ReviewCurrent   *bool  `json:"reviewCurrent"`
	AuthorizesApply *bool  `json:"authorizesApply"`
}

type FleetLifecyclePlanVerificationRetry struct {
	SchemaVersion     string `json:"schemaVersion"`
	OperationID       string `json:"operationId"`
	PlanRunID         uint64 `json:"planRunId"`
	Generation        uint64 `json:"generation"`
	PreviousAttemptID string `json:"previousAttemptId"`
	RequestedBy       string `json:"requestedBy"`
	RequestedAt       string `json:"requestedAt"`
	AuthorizesApply   *bool  `json:"authorizesApply"`
}

type FleetLifecyclePlanVerification struct {
	Request struct {
		SchemaVersion   string `json:"schemaVersion"`
		OperationID     string `json:"operationId"`
		TargetID        string `json:"targetId"`
		PlanRunID       uint64 `json:"planRunId"`
		RequestedBy     string `json:"requestedBy"`
		RequestedAt     string `json:"requestedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"request"`
	Claim *struct {
		SchemaVersion   string `json:"schemaVersion"`
		OperationID     string `json:"operationId"`
		PlanRunID       uint64 `json:"planRunId"`
		AttemptID       string `json:"attemptId"`
		Generation      uint64 `json:"generation"`
		ClaimedBy       string `json:"claimedBy"`
		ClaimedAt       string `json:"claimedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"claim,omitempty"`
	Retry        *FleetLifecyclePlanVerificationRetry `json:"retry,omitempty"`
	ClaimedRetry *FleetLifecyclePlanVerificationRetry `json:"claimedRetry,omitempty"`
	Diagnostic   *struct {
		SchemaVersion   string `json:"schemaVersion"`
		OperationID     string `json:"operationId"`
		PlanRunID       uint64 `json:"planRunId"`
		AttemptID       string `json:"attemptId"`
		Generation      uint64 `json:"generation"`
		Code            string `json:"code"`
		ReportedBy      string `json:"reportedBy"`
		RecordedAt      string `json:"recordedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"diagnostic,omitempty"`
	Status          string `json:"status"`
	AuthorizesApply *bool  `json:"authorizesApply"`
}

func validPlanVerification(v *FleetLifecyclePlanVerification, id, target string, runID uint64) bool {
	if v == nil || v.Request.SchemaVersion != "norn.fleet-lifecycle-plan-verification-request/v1" || v.Request.OperationID != id || (target != "" && v.Request.TargetID != target) || v.Request.PlanRunID != runID || v.Request.RequestedBy == "" || v.Request.RequestedAt == "" || v.Request.AuthorizesApply == nil || *v.Request.AuthorizesApply || v.AuthorizesApply == nil || *v.AuthorizesApply {
		return false
	}
	if retry := v.ClaimedRetry; retry != nil {
		if v.Claim == nil || v.Status == "queued" || v.Claim.Generation < 2 || retry.SchemaVersion != "norn.fleet-lifecycle-plan-verification-retry/v1" || retry.OperationID != id || retry.PlanRunID != runID || retry.Generation != v.Claim.Generation || retry.PreviousAttemptID == "" || retry.PreviousAttemptID == v.Claim.AttemptID || retry.RequestedBy == "" || retry.RequestedAt == "" || retry.AuthorizesApply == nil || *retry.AuthorizesApply {
			return false
		}
	}
	if diagnostic := v.Diagnostic; diagnostic != nil {
		if v.Claim == nil || diagnostic.SchemaVersion != "norn.fleet-lifecycle-plan-verification-diagnostic/v1" || diagnostic.OperationID != id || diagnostic.PlanRunID != runID || diagnostic.AttemptID != v.Claim.AttemptID || diagnostic.Generation != v.Claim.Generation || (diagnostic.Code != "plan_checks_unqualified" && diagnostic.Code != "plan_state_review_required" && diagnostic.Code != "plan_inputs_changed") || diagnostic.ReportedBy != v.Claim.ClaimedBy || diagnostic.RecordedAt == "" || diagnostic.AuthorizesApply == nil || *diagnostic.AuthorizesApply || v.Status == "review_recorded" {
			return false
		}
	}
	if v.Status == "queued" {
		return v.Claim == nil && v.Diagnostic == nil
	}
	if v.Status == "retry_queued" {
		return v.Claim != nil && v.Claim.SchemaVersion == "norn.fleet-lifecycle-plan-verification-claim/v1" && v.Claim.OperationID == id && v.Claim.PlanRunID == runID && v.Claim.AttemptID != "" && v.Claim.Generation > 0 && v.Claim.ClaimedBy != "" && v.Claim.ClaimedAt != "" && v.Claim.AuthorizesApply != nil && !*v.Claim.AuthorizesApply && v.Retry != nil && v.Retry.SchemaVersion == "norn.fleet-lifecycle-plan-verification-retry/v1" && v.Retry.OperationID == id && v.Retry.PlanRunID == runID && v.Retry.Generation == v.Claim.Generation+1 && v.Retry.PreviousAttemptID == v.Claim.AttemptID && v.Retry.RequestedAt != "" && v.Retry.RequestedBy != "" && v.Retry.AuthorizesApply != nil && !*v.Retry.AuthorizesApply
	}
	return (v.Status == "dispatch_unconfirmed" || v.Status == "review_recorded") && v.Claim != nil && v.Claim.SchemaVersion == "norn.fleet-lifecycle-plan-verification-claim/v1" && v.Claim.OperationID == id && v.Claim.PlanRunID == runID && v.Claim.ClaimedBy != "" && v.Claim.ClaimedAt != "" && v.Claim.AuthorizesApply != nil && !*v.Claim.AuthorizesApply
}

type FleetLifecycleStage struct {
	Request struct {
		OperationID     string `json:"operationId"`
		TargetID        string `json:"targetId"`
		Stage           string `json:"stage"`
		RequestedAt     string `json:"requestedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"request"`
	Claim *struct {
		OperationID     string `json:"operationId"`
		Stage           string `json:"stage"`
		ClaimedAt       string `json:"claimedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"claim,omitempty"`
	Observation *struct {
		OperationID     string `json:"operationId"`
		Stage           string `json:"stage"`
		Code            string `json:"code"`
		RecordedAt      string `json:"recordedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"observation,omitempty"`
	WaitObservation *struct {
		SchemaVersion   string `json:"schemaVersion"`
		OperationID     string `json:"operationId"`
		Stage           string `json:"stage"`
		Code            string `json:"code"`
		ReportedBy      string `json:"reportedBy"`
		RecordedAt      string `json:"recordedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"waitObservation,omitempty"`
	Progress *struct {
		SchemaVersion   string `json:"schemaVersion"`
		OperationID     string `json:"operationId"`
		Stage           string `json:"stage"`
		ReportedBy      string `json:"reportedBy"`
		RecordedAt      string `json:"recordedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"progress,omitempty"`
	ProgressRecent  bool   `json:"progressRecent"`
	Status          string `json:"status"`
	AuthorizesApply *bool  `json:"authorizesApply"`
}

func validLifecycleStage(stage FleetLifecycleStage, id, target string) bool {
	validStage := map[string]bool{"refresh-inputs": true, "plan": true, "reserve": true, "approval-request": true, "admit": true}
	validStatus := map[string]bool{"queued": true, "dispatch_unconfirmed": true, "evidence_unconfirmed": true, "evidence_recorded": true}
	if stage.Request.OperationID != id || (target != "" && stage.Request.TargetID != target) || !validStage[stage.Request.Stage] ||
		stage.Request.RequestedAt == "" || stage.Request.AuthorizesApply == nil || *stage.Request.AuthorizesApply ||
		stage.AuthorizesApply == nil || *stage.AuthorizesApply || !validStatus[stage.Status] {
		return false
	}
	if stage.Claim != nil && (stage.Claim.OperationID != id || stage.Claim.Stage != stage.Request.Stage || stage.Claim.ClaimedAt == "" || stage.Claim.AuthorizesApply == nil || *stage.Claim.AuthorizesApply) {
		return false
	}
	if observation := stage.Observation; observation != nil {
		validCodes := map[string]bool{"broker_auth_rejected": true, "broker_credential_unavailable": true, "broker_transport_unconfirmed": true, "broker_response_unconfirmed": true, "refresh_inputs_reported": true}
		if (observation.Code == "refresh_inputs_reported" && stage.Request.Stage != "refresh-inputs") || stage.Claim == nil || observation.OperationID != id || observation.Stage != stage.Request.Stage || !validCodes[observation.Code] || observation.RecordedAt == "" || observation.AuthorizesApply == nil || *observation.AuthorizesApply {
			return false
		}
	}
	if stage.Request.Stage == "refresh-inputs" && stage.Status == "evidence_recorded" && (stage.Observation == nil || stage.Observation.Code != "refresh_inputs_reported") {
		return false
	}
	if progress := stage.Progress; progress != nil {
		if stage.Request.Stage != "plan" || stage.Claim == nil || progress.SchemaVersion != "norn.external-removal-stage-progress/v1" || progress.OperationID != id || progress.Stage != "plan" || progress.ReportedBy == "" || progress.RecordedAt == "" || progress.AuthorizesApply == nil || *progress.AuthorizesApply {
			return false
		}
	} else if stage.ProgressRecent {
		return false
	}
	if wait := stage.WaitObservation; wait != nil {
		if (stage.Request.Stage != "admit" && stage.Request.Stage != "refresh-inputs" && stage.Request.Stage != "plan") || wait.SchemaVersion != "norn.external-removal-stage-wait/v1" || wait.OperationID != id || wait.Stage != stage.Request.Stage || (wait.Code != "implementation_unavailable" && wait.Code != "implementation_unconfirmed" && !(stage.Request.Stage == "plan" && (wait.Code == "broker_auth_rejected" || wait.Code == "broker_credential_unavailable"))) || wait.ReportedBy == "" || wait.RecordedAt == "" || wait.AuthorizesApply == nil || *wait.AuthorizesApply {
			return false
		}
	}
	return true
}

func validLifecycleExecutionRequest(result FleetLifecycleOperation) bool {
	if execution := result.ExecutionRequest; execution != nil {
		req := execution.Request
		if result.Plan == nil || result.ApprovalChallenge == nil || req.SchemaVersion != "norn.fleet-lifecycle-execution-request/v1" || req.OperationID != result.ID || req.TargetID != result.TargetID || req.Action != result.Action || req.PlanDigest != result.Plan.Digest || req.ChallengeSHA256 != result.ApprovalChallenge.BindingSHA256 || req.ReviewRunID == 0 || req.ReviewRunID > 1<<53-1 || req.RequestedBy == "" || req.RequestedAt == "" || req.AuthorizesApply == nil || *req.AuthorizesApply || execution.AuthorizesApply == nil || *execution.AuthorizesApply || execution.ReviewCurrent == nil {
			return false
		}
		if execution.Status != "queued" && execution.Status != "dispatch_unconfirmed" && execution.Status != "review_superseded" && execution.Status != "withdrawn" {
			return false
		}
		if execution.Status == "queued" && (!*execution.ReviewCurrent || execution.Claim != nil) || execution.Status == "review_superseded" && (*execution.ReviewCurrent || execution.Claim != nil) || execution.Status == "dispatch_unconfirmed" && execution.Claim == nil {
			return false
		}
		if *execution.ReviewCurrent && (result.ApprovalReviewSelection == nil || result.ApprovalReviewSelection.ReviewRunID != req.ReviewRunID) {
			return false
		}
		if claim := execution.Claim; claim != nil && (claim.SchemaVersion != "norn.fleet-lifecycle-execution-claim/v1" || claim.OperationID != result.ID || claim.AttemptID == "" || claim.ClaimedBy == "" || claim.ClaimedAt == "" || claim.AuthorizesApply == nil || *claim.AuthorizesApply) {
			return false
		}
		if (execution.Status == "withdrawn") != (execution.Withdrawal != nil) {
			return false
		}
		if v := execution.Withdrawal; v != nil && (execution.Claim != nil || result.EffectStart != nil || result.AdmissionObservation != nil || v.SchemaVersion != "norn.fleet-lifecycle-execution-withdrawal/v1" || v.OperationID != result.ID || v.TargetID != result.TargetID || v.ChallengeSHA256 != req.ChallengeSHA256 || v.ReviewRunID != req.ReviewRunID || v.WithdrawnBy == "" || v.WithdrawnAt == "" || v.AuthorizesApply == nil || *v.AuthorizesApply) {
			return false
		}
		if retired := execution.RetiredClaim; retired != nil {
			if execution.Withdrawal == nil || !lifecycleDispatchSHA.MatchString(execution.Withdrawal.RetiredClaimSHA256) || retired.SchemaVersion != "norn.fleet-lifecycle-execution-claim/v1" || retired.OperationID != result.ID || !validLifecycleAttemptID(retired.AttemptID) || retired.ClaimedBy == "" || retired.ClaimedAt == "" || retired.AuthorizesApply == nil || *retired.AuthorizesApply {
				return false
			}
		} else if execution.Withdrawal != nil && execution.Withdrawal.RetiredClaimSHA256 != "" {
			return false
		}
	}
	return true
}

// RetireLifecycleExecutionClaim requests a race-safe withdrawal before any
// backend reservation. A failure after POST remains unconfirmed.
func (c *Client) RetireLifecycleExecutionClaim(operation FleetLifecycleOperation) (*FleetLifecycleExecutionRequest, error) {
	execution := operation.ExecutionRequest
	if operation.ID == "" || execution == nil || execution.Status != "dispatch_unconfirmed" || execution.Claim == nil || !validLifecycleAttemptID(execution.Claim.AttemptID) || operation.ReservationObservation != nil || operation.AdmissionObservation != nil || operation.ExecutionDispatch != nil || operation.EffectStart != nil || !validLifecycleEvidence(operation) {
		return nil, fmt.Errorf("%w: an exact claimed request with no recorded reservation is required", ErrLifecycleRequestNotSent)
	}
	expectedAttempt := execution.Claim.AttemptID
	expectedClaim := *execution.Claim
	expectedRequest := execution.Request
	body, err := json.Marshal(map[string]string{"attemptId": expectedAttempt})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLifecycleRequestNotSent, err)
	}
	var response FleetLifecycleExecutionRequest
	if err = c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(operation.ID)+"/execution-request/retire-claim", string(body), &response); err != nil {
		return nil, err
	}
	operation.ExecutionRequest = &response
	actual := response.Request
	retired := response.RetiredClaim
	if response.Status != "withdrawn" || retired == nil || retired.AttemptID != expectedAttempt || retired.ClaimedBy != expectedClaim.ClaimedBy || retired.ClaimedAt != expectedClaim.ClaimedAt || actual.SchemaVersion != expectedRequest.SchemaVersion || actual.OperationID != expectedRequest.OperationID || actual.TargetID != expectedRequest.TargetID || actual.Action != expectedRequest.Action || actual.PlanDigest != expectedRequest.PlanDigest || actual.ChallengeSHA256 != expectedRequest.ChallengeSHA256 || actual.ReviewRunID != expectedRequest.ReviewRunID || actual.RequestedBy != expectedRequest.RequestedBy || actual.RequestedAt != expectedRequest.RequestedAt || !validLifecycleEvidence(operation) {
		return nil, fmt.Errorf("claim retirement unconfirmed; reopen the operation")
	}
	return &response, nil
}

// WithdrawLifecycleExecution only withdraws an unclaimed request.
func (c *Client) WithdrawLifecycleExecution(operation FleetLifecycleOperation) (*FleetLifecycleExecutionRequest, error) {
	if operation.ID == "" || operation.ExecutionRequest == nil || (operation.ExecutionRequest.Status != "queued" && operation.ExecutionRequest.Status != "review_superseded" && operation.ExecutionRequest.Status != "withdrawn") || !validLifecycleEvidence(operation) {
		return nil, fmt.Errorf("%w: an unclaimed execution request is required; reopen the operation", ErrLifecycleRequestNotSent)
	}
	var result FleetLifecycleExecutionRequest
	expected := operation.ExecutionRequest.Request
	if err := c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(operation.ID)+"/execution-request/withdraw", "", &result); err != nil {
		return nil, err
	}
	operation.ExecutionRequest = &result
	actual := result.Request
	if result.Status != "withdrawn" || !validLifecycleEvidence(operation) || actual.SchemaVersion != expected.SchemaVersion || actual.OperationID != expected.OperationID || actual.TargetID != expected.TargetID || actual.Action != expected.Action || actual.PlanDigest != expected.PlanDigest || actual.ChallengeSHA256 != expected.ChallengeSHA256 || actual.ReviewRunID != expected.ReviewRunID || actual.RequestedBy != expected.RequestedBy || actual.RequestedAt != expected.RequestedAt {
		return nil, fmt.Errorf("withdrawal unconfirmed; reopen the operation")
	}
	return &result, nil
}

func validLifecycleEvidence(result FleetLifecycleOperation) bool {
	if !validLifecycleWorkloadObservation(result) {
		return false
	}
	if p := result.Progress; p != nil {
		validCode, _ := regexp.MatchString(`^[a-z][a-z0-9_]{0,63}$`, p.Code)
		if p.SchemaVersion != "norn.fleet-lifecycle-progress/v1" || !validCode || p.Message == "" || len(p.Message) > 512 || p.AuthorizesApply == nil || *p.AuthorizesApply || p.ReleasesFence == nil || *p.ReleasesFence {
			return false
		}
	}
	if v := result.ExternalRemovalExecutionWithdrawal; v != nil {
		r := result.ExternalRemovalExecutionRequest
		if r == nil || result.ExternalRemovalExecutionDispatch != nil || result.EffectStart != nil || v.SchemaVersion != "norn.external-removal-execution-withdrawal/v1" || v.OperationID != r.OperationID || v.TargetID != r.TargetID || v.PlanDigest != r.PlanDigest || v.BindingSHA256 != r.BindingSHA256 || v.WriterGeneration != r.WriterGeneration || v.WriterHolder != r.WriterHolder || v.WithdrawnBy == "" || v.WithdrawnAt == "" || v.AuthorizesApply == nil || *v.AuthorizesApply || v.ReleasesFence == nil || *v.ReleasesFence {
			return false
		}
	}
	if result.Plan != nil && result.Plan.TeardownOverlaySHA256 != "" && (result.Action != "teardown" || !lifecycleDispatchSHA.MatchString(result.Plan.TeardownOverlaySHA256)) {
		return false
	}
	if result.Plan != nil && result.Plan.SourceManifestSHA256 != "" && !lifecycleDispatchSHA.MatchString(result.Plan.SourceManifestSHA256) {
		return false
	}
	if req := result.ExternalRemovalExecutionRequest; req != nil {
		if result.Action != "reconcile_external_removal" || result.Plan == nil || result.AdmissionObservation == nil || req.SchemaVersion != "norn.external-removal-execution-request/v1" || req.OperationID != result.ID || req.TargetID != result.TargetID || req.PlanDigest != result.Plan.Digest || !lifecycleDispatchSHA.MatchString(req.BindingSHA256) || req.WriterGeneration != result.AdmissionObservation.WriterGeneration || !lifecycleCanonicalUUID.MatchString(req.WriterHolder) || req.RequestedBy == "" || req.RequestedAt == "" || req.AuthorizesApply == nil || *req.AuthorizesApply {
			return false
		}
	}
	if d := result.ExternalRemovalExecutionDispatch; d != nil {
		req := result.ExternalRemovalExecutionRequest
		if req == nil || d.SchemaVersion != "norn.external-removal-execution-dispatch/v1" || d.OperationID != req.OperationID || d.TargetID != req.TargetID || d.PlanDigest != req.PlanDigest || d.BindingSHA256 != req.BindingSHA256 || d.WriterGeneration != req.WriterGeneration || d.WriterHolder != req.WriterHolder || !lifecycleCanonicalUUID.MatchString(d.DispatchID) || d.RecordedBy == "" || d.RecordedAt == "" || d.DeliveryConfirmed == nil || *d.DeliveryConfirmed || d.AuthorizesApply == nil || *d.AuthorizesApply {
			return false
		}
	}
	if p := result.ExternalRemovalExecutionPreflight; p != nil {
		req := result.ExternalRemovalExecutionRequest
		codes := map[string]bool{"authority_unconfirmed": true, "admission_expired": true, "containment_unavailable": true, "containment_unconfirmed": true, "executor_unavailable": true, "executor_not_ready": true}
		if req == nil || p.SchemaVersion != "norn.external-removal-execution-preflight/v1" || p.OperationID != req.OperationID || p.TargetID != req.TargetID || p.BindingSHA256 != req.BindingSHA256 || p.WriterGeneration != req.WriterGeneration || !codes[p.Code] || p.ReportedBy == "" || p.RecordedAt == "" || p.AuthorizesApply == nil || *p.AuthorizesApply {
			return false
		}
	}
	if d := result.TerminalDiagnostic; d != nil {
		r := result.ExecutionReturned
		if r == nil || d.SchemaVersion != "norn.fleet-lifecycle-terminal-diagnostic/v1" || d.OperationID != result.ID || d.TargetID != result.TargetID || d.AttemptID != r.AttemptID || d.BindingSHA256 != r.BindingSHA256 || d.WriterGeneration != r.WriterGeneration || d.Code != "verification_unconfirmed" || d.ReportedBy == "" || d.RecordedAt == "" || d.ReleasesFence == nil || *d.ReleasesFence || d.AuthorizesApply == nil || *d.AuthorizesApply {
			return false
		}
	}

	if r := result.ExecutionReturned; r != nil {
		d := result.ExecutionDispatch
		if d == nil || r.SchemaVersion != "norn.fleet-lifecycle-execution-returned/v1" || r.OperationID != result.ID || r.TargetID != result.TargetID || r.AttemptID != d.AttemptID || r.PlanDigest != d.PlanDigest || r.BindingSHA256 != d.BindingSHA256 || r.WriterGeneration != d.WriterGeneration || r.ReportedBy != d.RecordedBy || r.RecordedAt == "" || r.ScopeVerified == nil || *r.ScopeVerified || r.WorkloadReadiness != "not_checked" || r.ReleasesFence == nil || *r.ReleasesFence || r.AuthorizesApply == nil || *r.AuthorizesApply {
			return false
		}
	}

	if d := result.ExecutionDispatch; d != nil {
		req := result.ExecutionRequest
		if req == nil || req.Claim == nil || d.SchemaVersion != "norn.fleet-lifecycle-execution-dispatch/v1" || d.OperationID != result.ID || d.TargetID != result.TargetID || d.AttemptID != req.Claim.AttemptID || d.RecordedBy != req.Claim.ClaimedBy || d.PlanDigest != req.Request.PlanDigest || len(d.BindingSHA256) != 64 || !lifecycleDispatchSHA.MatchString(d.BindingSHA256) || d.WriterGeneration < 1 || d.RecordedAt == "" || d.DeliveryConfirmed == nil || *d.DeliveryConfirmed || d.AuthorizesApply == nil || *d.AuthorizesApply {
			return false
		}
	}

	if p := result.ExecutionPreflight; p != nil {
		req := result.ExecutionRequest
		codes := map[string]bool{"review_unconfirmed": true, "broker_unavailable": true, "containment_unavailable": true, "containment_unconfirmed": true, "isolation_unconfirmed": true, "protected_scope_unconfirmed": true, "executor_unavailable": true, "executor_not_ready": true, "source_unconfirmed": true, "state_unconfirmed": true, "authority_changed": true}
		if req == nil || p.SchemaVersion != "norn.fleet-lifecycle-execution-preflight/v1" || p.OperationID != result.ID || p.TargetID != result.TargetID || p.ChallengeSHA256 != req.Request.ChallengeSHA256 || p.ReviewRunID != req.Request.ReviewRunID || !codes[p.Code] || (p.Detail != nil && !((p.Code == "isolation_unconfirmed" && (*p.Detail == "containment_unavailable" || *p.Detail == "containment_unconfirmed")) || (p.Code == "protected_scope_unconfirmed" && (*p.Detail == "load_balancer_vpc_unknown" || *p.Detail == "load_balancer_vpc_protected")))) || p.ReportedBy == "" || p.RecordedAt == "" || p.AuthorizesApply == nil || *p.AuthorizesApply {
			return false
		}
	}
	if !validLifecycleExecutionRequest(result) {
		return false
	}
	if launch := result.PlanLaunch; launch != nil {
		req := launch.Request
		if req.SchemaVersion != "norn.fleet-lifecycle-plan-launch-request/v1" || req.OperationID != result.ID || req.TargetID != result.TargetID || req.Action != result.Action || req.SourceCommit != result.SourceCommit || req.RequestedBy == "" || req.RequestedAt == "" || req.AuthorizesApply == nil || *req.AuthorizesApply || launch.AuthorizesApply == nil || *launch.AuthorizesApply {
			return false
		}
		if launch.Status != "queued" && launch.Status != "dispatch_unconfirmed" && launch.Status != "dispatch_reported" && launch.Status != "run_selected" {
			return false
		}
		if launch.Status == "queued" && (launch.Claim != nil || launch.Report != nil) || launch.Status == "dispatch_unconfirmed" && (launch.Claim == nil || launch.Report != nil) || launch.Status == "dispatch_reported" && launch.Report == nil || launch.Status == "run_selected" && result.PlanSelection == nil {
			return false
		}
		if claim := launch.Claim; claim != nil {
			if claim.SchemaVersion != "norn.fleet-lifecycle-plan-launch-claim/v1" || claim.OperationID != result.ID || claim.AttemptID == "" || claim.ClaimedBy == "" || claim.ClaimedAt == "" || claim.AuthorizesApply == nil || *claim.AuthorizesApply {
				return false
			}
		}
		if report := launch.Report; report != nil {
			if launch.Claim == nil || report.SchemaVersion != "norn.fleet-lifecycle-plan-launch-report/v1" || report.OperationID != result.ID || report.AttemptID != launch.Claim.AttemptID || report.ReportedBy != launch.Claim.ClaimedBy || report.ReportedAt == "" || report.RunID == 0 || report.RunID > 1<<53-1 || report.IndependentlyVerified == nil || *report.IndependentlyVerified || report.AuthorizesApply == nil || *report.AuthorizesApply {
				return false
			}
		}
	}
	if selection := result.PlanSelection; selection != nil {
		if selection.SchemaVersion != "norn.fleet-lifecycle-plan-selection/v1" || selection.OperationID != result.ID || selection.TargetID != result.TargetID || selection.Action != result.Action || selection.SourceCommit != result.SourceCommit || selection.PlanRunID == 0 || selection.PlanRunID > 1<<53-1 || selection.RequestedBy == "" || selection.RequestedAt == "" || selection.AuthorizesApply == nil || *selection.AuthorizesApply {
			return false
		}
	}
	if result.PlanVerification != nil && (result.PlanSelection == nil || !validPlanVerification(result.PlanVerification, result.ID, result.TargetID, result.PlanSelection.PlanRunID) || (result.PlanVerification.Status == "review_recorded" && result.LifecyclePlanReview == nil)) {
		return false
	}
	if result.Plan != nil && result.Plan.State.Absent {
		s := result.Plan.State
		if result.Action != "install" || s.Lineage != "" || s.Serial != 0 || s.BackendVersion != "" || s.SnapshotSHA256 != "" {
			return false
		}
	}
	if review := result.LifecyclePlanReview; review != nil {
		if verification := result.PlanVerification; verification != nil && (verification.Status != "review_recorded" || verification.Claim == nil || ((verification.Claim.AttemptID != "" || review.VerificationAttemptID != "") && verification.Claim.AttemptID != review.VerificationAttemptID)) {
			return false
		}
		if result.Plan == nil || result.PlanSelection == nil || review.PlanRunID != result.PlanSelection.PlanRunID || result.Action == "reconcile_external_removal" || review.SchemaVersion != "norn.fleet-lifecycle-plan-review/v1" || review.ReviewSHA256 != result.Plan.ResourceReviewSHA256 || review.Action != result.Action || review.Resources == nil || review.Outputs == nil || review.DatabaseAddresses == nil {
			return false
		}
		unknown := false
		databases := []string{}
		for _, r := range review.Resources {
			if r.Address == "" || r.Type == "" {
				return false
			}
			fields := map[string]map[string]bool{
				"digitalocean_droplet":          {"backups": true, "image": true, "ipv6": true, "monitoring": true, "name": true, "region": true, "size": true},
				"digitalocean_database_cluster": {"engine": true, "name": true, "node_count": true, "region": true, "size": true, "version": true},
				"digitalocean_loadbalancer":     {"algorithm": true, "name": true, "region": true, "size_unit": true},
			}
			if len(r.TopologyDetails) > 16 {
				return false
			}
			priorField := ""
			for _, d := range r.TopologyDetails {
				if !fields[r.Type][d.Field] || (priorField != "" && priorField >= d.Field) || !lifecycleReviewScalar(d.BeforeJSON) || (d.AfterUnknown && d.AfterJSON != "") || (!d.AfterUnknown && !lifecycleReviewScalar(d.AfterJSON)) {
					return false
				}
				priorField = d.Field
			}
			switch r.Change {
			case "unknown":
				unknown = true
			case "create", "update", "delete", "replace":
			default:
				return false
			}
			if result.Action == "refresh" && r.Change != "unknown" {
				return false
			}
			if result.Action == "install" && (r.Change == "delete" || r.Change == "replace") {
				return false
			}
			if result.Action == "teardown" && r.Change != "delete" && r.Change != "unknown" {
				return false
			}
			if r.Type == "digitalocean_database_cluster" || r.Type == "digitalocean_database_db" || r.Type == "digitalocean_database_firewall" {
				databases = append(databases, r.Address)
			}
		}
		if len(databases) != len(review.DatabaseAddresses) {
			return false
		}
		for i := range databases {
			if databases[i] != review.DatabaseAddresses[i] {
				return false
			}
		}
		for _, o := range review.Outputs {
			if o.AfterUnknown {
				unknown = true
			}
		}
		outcome := "changes"
		if unknown {
			outcome = "unknown"
		} else if len(review.Resources) == 0 && len(review.Outputs) == 0 {
			outcome = "no_changes"
		}
		if review.Outcome != outcome {
			return false
		}
		for _, o := range review.Outputs {
			if o.Name == "" || o.Sensitive == nil || (*o.Sensitive && (o.BeforeJSON != "" || o.AfterJSON != "")) || (!*o.Sensitive && (!json.Valid([]byte(o.BeforeJSON)) || (o.AfterUnknown && o.AfterJSON != "") || (!o.AfterUnknown && !json.Valid([]byte(o.AfterJSON))))) {
				return false
			}
		}
	}
	for _, stage := range result.StageRequests {
		if !validLifecycleStage(stage, result.ID, result.TargetID) {
			return false
		}
	}
	start, terminal, backend := result.EffectStart, result.TerminalObservation, result.BackendObservation
	if terminal != nil && (terminal.PostVersion != nil || terminal.FirstProviderZeroSHA256 != "" || terminal.SecondProviderZeroSHA256 != "") {
		if terminal.PostVersion == nil || *terminal.PostVersion < 1 || !lifecycleDispatchSHA.MatchString(terminal.FirstProviderZeroSHA256) || !lifecycleDispatchSHA.MatchString(terminal.SecondProviderZeroSHA256) || terminal.FirstProviderZeroSHA256 == terminal.SecondProviderZeroSHA256 {
			return false
		}
	}
	if terminal != nil && terminal.ContractReport != nil {
		r := terminal.ContractReport
		if result.ApprovalRequest == nil || r.Status != "reported_passed" || !lifecycleDispatchSHA.MatchString(r.PlanJSONSHA256) || r.PlanJSONSHA256 != result.ApprovalRequest.Binding.PlanJSONSHA256 || !lifecycleDispatchSHA.MatchString(r.PostStateSHA256) || r.PostStateSHA256 != terminal.PostStateSHA256 || r.InstanceCount < 1 || r.InstanceCount > 256 {
			return false
		}
	}
	if review := result.PlanReview; review != nil {
		if result.Plan == nil || result.Action != "reconcile_external_removal" || review.SchemaVersion != "norn.external-removal-plan-review/v1" || review.ReviewSHA256 != result.Plan.ResourceReviewSHA256 || len(review.Resources) == 0 || review.Outputs == nil || review.DatabaseAddresses == nil {
			return false
		}
		for _, r := range review.Resources {
			if r.Address == "" || r.Type == "" || r.ID == "" || r.Change != "state_forget_external_absence" {
				return false
			}
		}
		databases := make([]string, 0)
		for _, r := range review.Resources {
			if r.Type == "digitalocean_database_cluster" || r.Type == "digitalocean_database_db" || r.Type == "digitalocean_database_firewall" {
				databases = append(databases, r.Address)
			}
		}
		if len(databases) != len(review.DatabaseAddresses) {
			return false
		}
		for i := range databases {
			if databases[i] != review.DatabaseAddresses[i] {
				return false
			}
		}
		for _, o := range review.Outputs {
			if o.Name == "" || o.Sensitive == nil || (*o.Sensitive && (o.BeforeJSON != "" || o.AfterJSON != "")) || (!*o.Sensitive && (!json.Valid([]byte(o.BeforeJSON)) || !json.Valid([]byte(o.AfterJSON)))) {
				return false
			}
		}
	}
	if reservation := result.ReservationObservation; reservation != nil {
		if result.Plan == nil || reservation.AuthorizesApply == nil || *reservation.AuthorizesApply {
			return false
		}
		switch reservation.Status {
		case "held":
			if reservation.ObservedAt == "" || reservation.FenceGeneration < 1 || reservation.AuthorityEpoch < 1 {
				return false
			}
		case "unconfirmed":
		default:
			return false
		}
	}
	if request := result.ApprovalRequest; request != nil {
		if result.Plan == nil || result.PlanReview == nil || request.SchemaVersion != "norn.external-removal-approval-request/v1" ||
			request.OperationID != result.ID || request.Binding.OperationID != result.ID || request.Binding.TargetID != result.TargetID ||
			request.Binding.PlanBinarySHA256 != result.Plan.Digest || request.Binding.HostID == "" || request.Binding.InvocationID == "" ||
			(request.Binding.SpacesWriterKeySHA256 != "" && (len(request.Binding.SpacesWriterKeySHA256) != 64 || strings.Trim(request.Binding.SpacesWriterKeySHA256, "0123456789abcdef") != "")) ||
			(request.Binding.SourceManifestSHA256 != "" && !lifecycleDispatchSHA.MatchString(request.Binding.SourceManifestSHA256)) ||
			len(request.ApprovalBindingSHA256) != 64 || strings.Trim(request.ApprovalBindingSHA256, "0123456789abcdef") != "" ||
			request.RecordedAt == "" || request.AuthorizesApply == nil || *request.AuthorizesApply || request.RequiresFreshVerification == nil || !*request.RequiresFreshVerification {
			return false
		}
	}
	if admission := result.AdmissionObservation; admission != nil {
		if ((result.Action == "reconcile_external_removal" && result.ApprovalRequest == nil) || (result.Action != "reconcile_external_removal" && result.ApprovalReview == nil)) || admission.RecordedAt == "" || admission.JournalAdmittedAt == "" || admission.JournalExpiresAt == "" || admission.ObservedAt == "" ||
			admission.WriterGeneration < 1 || admission.BackendFenceHeldAtObservation == nil || admission.Expired == nil || admission.AuthorizesApply == nil || *admission.AuthorizesApply {
			return false
		}
	}
	if approval := result.ApprovalObservation; approval != nil {
		prefix := "https://github.com/antiartificial/norn-fleet/actions/runs/"
		run := strings.TrimPrefix(approval.GitHubRunURL, prefix)
		if result.PlanReview == nil || approval.RecordedAt == "" || approval.ExpiresAt == "" || approval.OwnerApprovalSHA256 == "" || approval.GitHubReviewSHA256 == "" || approval.Expired == nil || approval.AuthorizesApply == nil || *approval.AuthorizesApply || run == approval.GitHubRunURL || run == "" || run[0] == '0' {
			return false
		}
		for _, c := range run {
			if c < '0' || c > '9' {
				return false
			}
		}
	}
	if backend != nil && (terminal == nil || backend.RecordedAt == "" || backend.JournalCompletedAt == "" || backend.WriterGeneration < 1 || backend.BackendFenceHeldAtObservation == nil || !*backend.BackendFenceHeldAtObservation || backend.ReceiptReleasesFence == nil || *backend.ReceiptReleasesFence) {
		return false
	}
	if challenge := result.ApprovalChallenge; challenge != nil {
		if !validLifecycleApprovalChallenge(challenge, result.ID) || result.Plan == nil || result.PlanSelection == nil || result.PlanVerification == nil || result.PlanVerification.Claim == nil || result.PlanVerification.Status != "review_recorded" || challenge.Binding.TargetID != result.TargetID || challenge.Binding.Action != result.Action || challenge.Binding.SourceCommit != result.SourceCommit || challenge.Binding.PlanRunID != result.PlanSelection.PlanRunID || challenge.Binding.VerificationAttemptID != result.PlanVerification.Claim.AttemptID || challenge.Binding.Target.ProviderAccount != result.Plan.Account {
			return false
		}
		raw, err := json.Marshal(result.Plan)
		if err != nil {
			return false
		}
		if !lifecycleJSONEqual(raw, challenge.Binding.Plan) {
			return false
		}
		if result.LifecyclePlanReview == nil {
			return false
		}
		for _, resource := range result.LifecyclePlanReview.Resources {
			if resource.Change == "unknown" {
				return false
			}
		}
	}
	if selection := result.ApprovalReviewSelection; selection != nil {
		if result.ApprovalChallenge == nil || !validLifecycleApprovalReviewSelection(selection, result.ID, result.ApprovalChallenge.BindingSHA256) || selection.TargetID != result.TargetID {
			return false
		}
	}
	if review := result.ApprovalReview; review != nil {
		selection := result.ApprovalReviewSelection
		if selection == nil || review.ChallengeSHA256 != selection.ChallengeSHA256 || review.ReviewRunID != selection.ReviewRunID || review.GitHubRunURL != fmt.Sprintf("https://github.com/antiartificial/norn-fleet/actions/runs/%d", selection.ReviewRunID) || review.ObservedAt == "" || review.RecordedAt == "" || review.RequiresFreshStateVerification == nil || !*review.RequiresFreshStateVerification || review.AuthorizesApply == nil || *review.AuthorizesApply {
			return false
		}
	}
	if !validLifecycleApprovalDenial(result) {
		return false
	}
	if v := result.LifecycleInterruptionInspection; v != nil {
		if result.Action == "reconcile_external_removal" || result.AdmissionObservation == nil || !validInterruptionInspection(v, result.ID, result.TargetID, "norn.reviewed-lifecycle-interruption-inspection-") || v.Request.WriterGeneration != result.AdmissionObservation.WriterGeneration || (v.Status == "observed") != (result.LifecycleInterruptionObservation != nil) {
			return false
		}
	} else if result.LifecycleInterruptionObservation != nil {
		return false
	}
	if o := result.LifecycleInterruptionObservation; o != nil {
		v, e := result.LifecycleInterruptionInspection, o.Evidence
		if result.Plan == nil || o.SchemaVersion != "norn.reviewed-lifecycle-interruption-observation/v1" || o.OperationID != result.ID || o.TargetID != result.TargetID || o.PlanDigest != result.Plan.Digest || o.FenceGeneration < 1 || o.AuthorityEpoch < 1 || v.Claim == nil || o.InspectedBy != v.Claim.ClaimedBy || o.RecordedAt == "" || o.AuthorizesApply == nil || *o.AuthorizesApply || o.AuthorizesRetry == nil || *o.AuthorizesRetry || o.ReleasesFence == nil || *o.ReleasesFence || o.WorkloadReadiness != "not_checked" || e.AttemptID != v.Request.AttemptID || e.WriterGeneration != v.Request.WriterGeneration || !lifecycleDispatchSHA.MatchString(e.BindingSHA256) || e.WriterHolder == "" || e.ObservedAt == "" || e.AuthorityStartObserved == nil || e.JournalStartObserved == nil || e.AuthorityTerminalObserved == nil || e.JournalCompletionObserved == nil || e.ObservationsConsistent == nil || e.TargetFenceHeld == nil || !*e.TargetFenceHeld || e.BackendFenceHeld == nil || !*e.BackendFenceHeld {
			return false
		}
		if (e.ObservedStateSHA256 == "") != (e.ObservedBackendVersionID == "") || (e.ObservedStateSHA256 != "" && !lifecycleDispatchSHA.MatchString(e.ObservedStateSHA256)) || !map[string]bool{"matches_authority_terminal": true, "matches_reviewed_state": true, "same_bytes_different_version": true, "different_state": true, "state_absent": true}[e.StateRelation] || !map[string]bool{"inspect_unconfirmed_start": true, "inspect_interrupted_effect": true, "inspect_terminal_and_journal": true, "investigate_conflicting_records": true, "investigate_current_state": true, "review_held_fence_recovery": true}[e.NextAction] {
			return false
		}
	}
	if v := result.InterruptionInspection; v != nil {
		if result.Action != "reconcile_external_removal" || result.AdmissionObservation == nil || !validExternalRemovalInterruptionInspection(v, result.ID, result.TargetID) || v.Request.WriterGeneration != result.AdmissionObservation.WriterGeneration || (v.Status == "observed") != (result.InterruptionObservation != nil) {
			return false
		}
	} else if result.InterruptionObservation != nil {
		return false
	}
	if o := result.InterruptionObservation; o != nil {
		v := result.InterruptionInspection
		e := o.Evidence
		if result.Plan == nil || o.SchemaVersion != "norn.external-removal-interruption-observation/v1" || o.OperationID != result.ID || o.TargetID != result.TargetID || o.PlanDigest != result.Plan.Digest || o.FenceGeneration < 1 || o.AuthorityEpoch < 1 || v.Claim == nil || o.InspectedBy != v.Claim.ClaimedBy || o.RecordedAt == "" || o.AuthorizesApply == nil || *o.AuthorizesApply || o.AuthorizesRetry == nil || *o.AuthorizesRetry || o.ReleasesFence == nil || *o.ReleasesFence || o.ProviderAbsenceEstablished == nil || *o.ProviderAbsenceEstablished || o.ProtectedDestroyPerformed == nil || *o.ProtectedDestroyPerformed || e.AttemptID != v.Request.AttemptID || e.WriterGeneration != v.Request.WriterGeneration || len(e.BindingSHA256) != 64 || strings.Trim(e.BindingSHA256, "0123456789abcdef") != "" || len(e.ObservedStateSHA256) != 64 || strings.Trim(e.ObservedStateSHA256, "0123456789abcdef") != "" || e.WriterHolder == "" || e.ObservedBackendVersionID == "" || e.ObservedAt == "" || e.AuthorityStartObserved == nil || e.JournalStartObserved == nil || e.AuthorityTerminalObserved == nil || e.JournalCompletionObserved == nil || e.ObservationsConsistent == nil || e.TargetFenceHeld == nil || !*e.TargetFenceHeld || e.BackendFenceHeld == nil || !*e.BackendFenceHeld {
			return false
		}
		if !map[string]bool{"matches_authority_terminal": true, "matches_reviewed_state": true, "same_bytes_different_version": true, "different_state": true}[e.StateRelation] || !map[string]bool{"inspect_unconfirmed_start": true, "inspect_interrupted_effect": true, "inspect_terminal_and_journal": true, "investigate_conflicting_records": true, "investigate_current_state": true, "review_held_fence_recovery": true}[e.NextAction] {
			return false
		}
	}
	if inspection := result.Inspection; inspection != nil {
		if backend == nil || !validExternalRemovalInspection(inspection, result.ID, result.TargetID) || inspection.Request.WriterGeneration != backend.WriterGeneration || (inspection.Status == "observed" && (result.ReleasePreflightObservation == nil || result.ReleasePreflightObservation.AttemptID != inspection.Request.AttemptID)) {
			return false
		}
	}
	if p := result.ReleasePreflightObservation; p != nil {
		if (p.VisibleWritableKeyCount != nil && (*p.VisibleWritableKeyCount < 0 || *p.VisibleWritableKeyCount > 20000)) || backend == nil || !validLifecycleAttemptID(p.AttemptID) || p.ObservedAt == "" || p.RecordedAt == "" || p.WriterGeneration != backend.WriterGeneration ||
			p.ExecutorIsolatedAtObservation == nil || !*p.ExecutorIsolatedAtObservation || p.WriterKeyAbsentAtObservation == nil || !*p.WriterKeyAbsentAtObservation ||
			p.NativeLockAbsentAtObservation == nil || !*p.NativeLockAbsentAtObservation || p.BackendFenceHeldAtObservation == nil || !*p.BackendFenceHeldAtObservation ||
			p.TargetFenceHeldAtObservation == nil || !*p.TargetFenceHeldAtObservation || p.CredentialsRevoked == nil || *p.CredentialsRevoked || p.AuthorizesRelease == nil || *p.AuthorizesRelease {
			return false
		}
	}
	if p := result.HandoffObservation; p != nil {
		if backend == nil || !validLifecycleAttemptID(p.InspectionAttemptID) || !validLifecycleAttemptID(p.HandoffAttemptID) ||
			!lifecycleDispatchSHA.MatchString(p.HandoffIntentSHA256) || p.ObservedAt == "" || p.RecordedAt == "" || p.WriterGeneration != backend.WriterGeneration ||
			p.BackendFenceHeldAtObservation == nil || !*p.BackendFenceHeldAtObservation || p.AuthorizesRelease == nil || *p.AuthorizesRelease || p.AuthorizesApply == nil || *p.AuthorizesApply {
			return false
		}
	}
	if start == nil {
		return terminal == nil && result.ScopedTerminalObservation == nil
	}
	if start.RecordedAt == "" || start.FenceGeneration < 1 || start.AuthorityEpoch < 1 {
		return false
	}
	switch start.Status {
	case "outcome_unknown":
		return terminal == nil && result.ScopedTerminalObservation == nil
	case "scope_verified":
		scoped := result.ScopedTerminalObservation
		return result.Action != "reconcile_external_removal" && result.ApprovalReview != nil && result.AdmissionObservation != nil && terminal == nil && scoped != nil && scoped.RecordedAt != "" && scoped.PostLineage != "" && scoped.PostBackendVersionID != "" && scoped.PostStateSHA256 != "" && scoped.TerminalEvidenceSHA256 != "" && scoped.WorkloadReadiness == "not_checked" && scoped.ReleasesFence != nil && !*scoped.ReleasesFence
	case "poststate_verified":
		return result.ScopedTerminalObservation == nil && terminal != nil && terminal.RecordedAt != "" && terminal.PostLineage != "" && terminal.PostBackendVersionID != "" && terminal.PostStateSHA256 != "" && terminal.TerminalEvidenceSHA256 != "" && terminal.ReceiptReleasesFence != nil && !*terminal.ReceiptReleasesFence && terminal.ProtectedDestroyPerformed != nil && !*terminal.ProtectedDestroyPerformed
	default:
		return false
	}
}

func validLifecycleApprovalDenial(result FleetLifecycleOperation) bool {
	denial := result.ApprovalDenial
	if denial == nil {
		return true
	}
	selection := result.ApprovalReviewSelection
	challenge := result.ApprovalChallenge
	e := denial.Evidence
	if challenge == nil {
		return false
	}
	target := challenge.Binding.Target
	contained := target.Provider == "none" || strings.HasPrefix(target.StateBackend, "contained:")
	if contained != (denial.ContainedAttestation != "") {
		return false
	}
	if contained && (!validContainedApprovalDenialTarget(challenge) ||
		result.TargetID == "" || strings.ContainsAny(result.TargetID, "\r\n") ||
		challenge.Binding.TargetID != result.TargetID || challenge.Binding.OperationID != result.ID ||
		selection == nil || selection.TargetID != result.TargetID || selection.OperationID != result.ID ||
		!validContainedApprovalDenialAttestation(denial.ContainedAttestation, e)) {
		return false
	}
	if result.Action == "reconcile_external_removal" || result.Phase != "planned" || selection == nil ||
		result.ApprovalReview != nil || result.ExecutionRequest != nil || result.AdmissionObservation != nil || result.EffectStart != nil ||
		denial.SchemaVersion != "norn.fleet-lifecycle-approval-denial/v1" || denial.OperationID != result.ID || denial.TargetID != result.TargetID ||
		e.Decision != "deny" || e.ChallengeSHA256 != selection.ChallengeSHA256 || e.ChallengeSHA256 != challenge.BindingSHA256 ||
		e.ReviewRunID != selection.ReviewRunID || e.ReviewRunID == 0 || e.ReviewRunID > 1<<53-1 ||
		e.RequestRunID == 0 || e.RequestRunID > 1<<53-1 || e.RequestRunID == e.ReviewRunID ||
		e.RepositoryID != 1344250967 || e.EnvironmentID != 24542354162 || e.ReviewerID != 3674118 ||
		e.WorkflowSHA256 != "95971883e5e1904ae6ed00077b279d4e8c08a881a0fbfb785f9242fe45748ad7" ||
		!lifecycleDispatchSHA.MatchString(e.TranscriptSHA256) || e.SourceCommit == "" || e.SourceCommit != result.SourceCommit ||
		denial.AuthorizesApply || denial.ReleasesFence {
		return false
	}
	if !lifecycleWorkloadUTC.MatchString(e.ObservedAt) || !lifecycleWorkloadUTC.MatchString(denial.RecordedAt) {
		return false
	}
	observedAt, observedErr := time.Parse(time.RFC3339Nano, e.ObservedAt)
	recordedAt, recordedErr := time.Parse(time.RFC3339Nano, denial.RecordedAt)
	delta := recordedAt.Sub(observedAt)
	return observedErr == nil && recordedErr == nil && delta >= -30*time.Second && delta <= 2*time.Minute
}

func validLifecycleWorkloadObservation(result FleetLifecycleOperation) bool {
	o := result.WorkloadObservation
	if o == nil {
		return true
	}
	terminal := result.ScopedTerminalObservation
	if (result.Action != "install" && result.Action != "change") || result.EffectStart == nil || result.EffectStart.Status != "scope_verified" || result.Plan == nil || terminal == nil || terminal.WorkloadReadiness != "not_checked" ||
		o.SchemaVersion != "norn.fleet-lifecycle-workload-observation/v1" || o.OperationID != result.ID || o.TargetID != result.TargetID ||
		o.PlanDigest != result.Plan.Digest || o.PostStateSHA256 != terminal.PostStateSHA256 || o.TerminalEvidenceSHA256 != terminal.TerminalEvidenceSHA256 ||
		o.ApplicationRequestVerified == nil || !*o.ApplicationRequestVerified || o.CurrentReadinessEstablished == nil || *o.CurrentReadinessEstablished ||
		o.AuthorizesApply == nil || *o.AuthorizesApply || o.ReleasesFence == nil || *o.ReleasesFence {
		return false
	}
	for _, value := range []string{o.PlanDigest, o.PostStateSHA256, o.TerminalEvidenceSHA256, o.ContractSHA256, o.ObservationSHA256, o.NonceSHA256, o.ResponseSHA256} {
		if !lifecycleDispatchSHA.MatchString(value) {
			return false
		}
	}
	if !lifecycleWorkloadUTC.MatchString(o.ObservedAt) || !lifecycleWorkloadUTC.MatchString(o.RecordedAt) || !lifecycleWorkloadUTC.MatchString(terminal.RecordedAt) {
		return false
	}
	observedAt, observedErr := time.Parse(time.RFC3339Nano, o.ObservedAt)
	recordedAt, recordedErr := time.Parse(time.RFC3339Nano, o.RecordedAt)
	terminalAt, terminalErr := time.Parse(time.RFC3339Nano, terminal.RecordedAt)
	return observedErr == nil && recordedErr == nil && terminalErr == nil && !observedAt.Before(terminalAt) && !observedAt.After(recordedAt) && recordedAt.Sub(observedAt) <= 2*time.Minute
}

func lifecycleReviewScalar(raw string) bool {
	if len(raw) == 0 || len(raw) > 512 {
		return false
	}
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return false
	}
	switch value.(type) {
	case nil, bool, float64, string:
		return true
	default:
		return false
	}
}

func (c *Client) WithdrawExternalRemovalExecution(operation FleetLifecycleOperation) (*FleetExternalRemovalExecutionWithdrawal, error) {
	if operation.ID == "" || operation.Action != "reconcile_external_removal" || operation.ExternalRemovalExecutionRequest == nil || operation.ExternalRemovalExecutionDispatch != nil || operation.EffectStart != nil || !validLifecycleEvidence(operation) {
		return nil, fmt.Errorf("%w: an undispatched reconciliation request is required; reopen the operation", ErrLifecycleRequestNotSent)
	}
	var result FleetExternalRemovalExecutionWithdrawal
	if err := c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(operation.ID)+"/external-removal-execution-request/withdraw", "", &result); err != nil {
		return nil, err
	}
	operation.ExternalRemovalExecutionWithdrawal = &result
	if !validLifecycleEvidence(operation) {
		return nil, fmt.Errorf("withdrawal unconfirmed; reopen the operation")
	}
	return &result, nil
}

func (c *Client) SelectLifecycleApprovalReview(id, challenge string, run, replaces uint64) (*FleetLifecycleApprovalReviewSelection, error) {
	if id == "" || challenge == "" || run < 1 || run > 1<<53-1 || replaces > 1<<53-1 || run == replaces {
		return nil, fmt.Errorf("exact review run and previous selection required")
	}
	raw, err := json.Marshal(map[string]uint64{"reviewRunId": run, "replacesReviewRunId": replaces})
	if err != nil {
		return nil, err
	}
	var result FleetLifecycleApprovalReviewSelection
	if err = c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/approval-review-selection", string(raw), &result); err != nil {
		return nil, err
	}
	if !validLifecycleApprovalReviewSelection(&result, id, challenge) || result.ReviewRunID != run || result.ReplacesReviewRunID != replaces {
		return nil, fmt.Errorf("review selection unconfirmed; reopen operation")
	}
	return &result, nil
}

func (c *Client) RequestLifecycleApprovalChallenge(id string) (*FleetLifecycleApprovalChallenge, error) {
	if id == "" {
		return nil, fmt.Errorf("exact operation required")
	}
	var result FleetLifecycleApprovalChallenge
	if err := c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/approval-challenge", "", &result); err != nil {
		return nil, err
	}
	if !validLifecycleApprovalChallenge(&result, id) {
		return nil, fmt.Errorf("approval challenge unconfirmed; reopen the operation")
	}
	return &result, nil
}

func (c *Client) RequestExternalRemovalInspection(id, attempt, replaces string) (*FleetExternalRemovalInspection, error) {
	if id == "" || !validLifecycleAttemptID(attempt) || (replaces != "" && !validLifecycleAttemptID(replaces)) || attempt == replaces {
		return nil, fmt.Errorf("exact operation, new attempt UUID and prior attempt are required")
	}
	raw, err := json.Marshal(map[string]string{"replacesAttemptId": replaces})
	if err != nil {
		return nil, err
	}
	var result FleetExternalRemovalInspection
	if err = c.postJSONWithIdempotency("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/external-removal-inspection", string(raw), attempt, &result); err != nil {
		return nil, err
	}
	if !validExternalRemovalInspection(&result, id, "") || result.Request.AttemptID != attempt || result.Request.ReplacesAttemptID != replaces {
		return nil, fmt.Errorf("inspection request unconfirmed; reopen the operation")
	}
	return &result, nil
}

func (c *Client) RequestExternalRemovalInterruptionInspection(id, attempt, replaces string) (*FleetExternalRemovalInterruptionInspection, error) {
	if id == "" || !validLifecycleAttemptID(attempt) || (replaces != "" && !validLifecycleAttemptID(replaces)) || attempt == replaces {
		return nil, fmt.Errorf("exact operation, new attempt UUID and prior attempt are required")
	}
	raw, err := json.Marshal(map[string]string{"replacesAttemptId": replaces})
	if err != nil {
		return nil, err
	}
	var result FleetExternalRemovalInterruptionInspection
	if err = c.postJSONWithIdempotency("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/external-removal-interruption-inspection", string(raw), attempt, &result); err != nil {
		return nil, err
	}
	if !validExternalRemovalInterruptionInspection(&result, id, "") || result.Request.AttemptID != attempt || result.Request.ReplacesAttemptID != replaces {
		return nil, fmt.Errorf("inspection request unconfirmed; reopen the operation")
	}
	return &result, nil
}

func (c *Client) RequestLifecycleInterruptionInspection(id, attempt, replaces string) (*FleetExternalRemovalInterruptionInspection, error) {
	if id == "" || !validLifecycleAttemptID(attempt) || (replaces != "" && !validLifecycleAttemptID(replaces)) || attempt == replaces {
		return nil, fmt.Errorf("exact operation, new attempt UUID and prior attempt are required")
	}
	raw, err := json.Marshal(map[string]string{"replacesAttemptId": replaces})
	if err != nil {
		return nil, err
	}
	var result FleetExternalRemovalInterruptionInspection
	if err = c.postJSONWithIdempotency("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/interruption-inspection", string(raw), attempt, &result); err != nil {
		return nil, err
	}
	if !validInterruptionInspection(&result, id, "", "norn.reviewed-lifecycle-interruption-inspection-") || result.Request.AttemptID != attempt || result.Request.ReplacesAttemptID != replaces {
		return nil, fmt.Errorf("inspection request unconfirmed; reopen the operation")
	}
	return &result, nil
}

func (c *Client) RequestExternalRemovalStage(id, stage string) (*FleetLifecycleStage, error) {
	if id == "" || !map[string]bool{"refresh-inputs": true, "plan": true, "reserve": true, "approval-request": true, "admit": true}[stage] {
		return nil, fmt.Errorf("exact operation and stage are required")
	}
	var result FleetLifecycleStage
	if err := c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/external-removal-stages/"+url.PathEscape(stage), "", &result); err != nil {
		return nil, err
	}
	if !validLifecycleStage(result, id, "") || result.Request.Stage != stage {
		return nil, fmt.Errorf("stage request is unconfirmed; inspect the operation")
	}
	return &result, nil
}

func (c *Client) SelectLifecyclePlanRun(id string, runID uint64) (*FleetLifecyclePlanSelection, error) {
	if id == "" || runID == 0 || runID > 1<<53-1 {
		return nil, fmt.Errorf("exact operation and plan run are required")
	}
	body, err := json.Marshal(map[string]uint64{"planRunId": runID})
	if err != nil {
		return nil, err
	}
	var result FleetLifecyclePlanSelection
	if err = c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/plan-selection", string(body), &result); err != nil {
		return nil, err
	}
	if result.SchemaVersion != "norn.fleet-lifecycle-plan-selection/v1" || result.OperationID != id || result.PlanRunID != runID || result.TargetID == "" || result.Action == "" || result.SourceCommit == "" || result.RequestedBy == "" || result.RequestedAt == "" || result.AuthorizesApply == nil || *result.AuthorizesApply {
		return nil, fmt.Errorf("selection is unconfirmed; reopen the operation")
	}
	return &result, nil
}

func (c *Client) RequestLifecyclePlanLaunch(operation FleetLifecycleOperation) (*FleetLifecyclePlanLaunch, error) {
	if operation.ID == "" || operation.TargetID == "" || operation.SourceCommit == "" || operation.Phase != "requested" || operation.Plan != nil || operation.PlanSelection != nil || operation.PlanLaunch != nil || operation.EffectStart != nil || !map[string]bool{"install": true, "change": true, "refresh": true, "teardown": true}[operation.Action] {
		return nil, fmt.Errorf("%w: an unstarted requested operation without a selected or launched plan is required", ErrLifecycleRequestNotSent)
	}
	var result FleetLifecyclePlanLaunch
	if err := c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(operation.ID)+"/plan-launch", "", &result); err != nil {
		return nil, err
	}
	operation.PlanLaunch = &result
	if !validLifecycleEvidence(operation) {
		return nil, fmt.Errorf("launch request unconfirmed; reopen the operation")
	}
	return &result, nil
}

// RequestLifecycleExecution queues only the reviewed operation; it grants no effect.
func (c *Client) RequestLifecycleExecution(operation FleetLifecycleOperation) (*FleetLifecycleExecutionRequest, error) {
	if operation.Plan != nil && operation.Plan.TeardownOverlaySHA256 != "" {
		return nil, fmt.Errorf("%w: teardown source overlay execution is not yet qualified", ErrLifecycleRequestNotSent)
	}
	if operation.Plan == nil || !lifecycleDispatchSHA.MatchString(operation.Plan.SourceManifestSHA256) {
		return nil, fmt.Errorf("%w: review lacks an initialized source manifest; inspect any held fences before creating a new operation and approval", ErrLifecycleRequestNotSent)
	}
	if operation.ID == "" || operation.TargetID == "" || operation.Phase != "planned" || operation.Plan == nil || operation.ApprovalChallenge == nil || operation.ApprovalReviewSelection == nil || operation.ApprovalReview == nil || operation.EffectStart != nil || operation.ExecutionRequest != nil || operation.ApprovalReview.ReviewRunID != operation.ApprovalReviewSelection.ReviewRunID || operation.ApprovalReview.ChallengeSHA256 != operation.ApprovalChallenge.BindingSHA256 {
		return nil, fmt.Errorf("%w: a planned operation with a current independently observed review and no existing execution request is required", ErrLifecycleRequestNotSent)
	}
	var result FleetLifecycleExecutionRequest
	if err := c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(operation.ID)+"/execution-request", "", &result); err != nil {
		return nil, err
	}
	operation.ExecutionRequest = &result
	if !validLifecycleExecutionRequest(operation) || result.Request.ReviewRunID != operation.ApprovalReview.ReviewRunID {
		return nil, fmt.Errorf("execution request unconfirmed; reopen the operation")
	}
	return &result, nil
}

// RequestExternalRemovalExecution records intent only; it grants no effect.
func (c *Client) RequestExternalRemovalExecution(operation FleetLifecycleOperation) (*FleetExternalRemovalExecutionRequest, error) {
	a := operation.AdmissionObservation
	if operation.ApprovalRequest == nil || !lifecycleDispatchSHA.MatchString(operation.ApprovalRequest.Binding.SourceManifestSHA256) {
		return nil, fmt.Errorf("%w: review lacks an initialized source manifest; inspect any held fences before creating a new operation and approval", ErrLifecycleRequestNotSent)
	}
	if operation.ID == "" || operation.TargetID == "" || operation.Action != "reconcile_external_removal" || operation.Phase != "planned" || operation.Plan == nil || a == nil || a.Expired == nil || *a.Expired || a.BackendFenceHeldAtObservation == nil || !*a.BackendFenceHeldAtObservation || operation.ReservationObservation == nil || operation.ReservationObservation.Status != "held" || operation.EffectStart != nil || operation.ExternalRemovalExecutionRequest != nil || !validLifecycleEvidence(operation) {
		return nil, fmt.Errorf("%w: a planned, unstarted operation with unexpired admission and a held reservation is required", ErrLifecycleRequestNotSent)
	}
	var result FleetExternalRemovalExecutionRequest
	if err := c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(operation.ID)+"/external-removal-execution-request", "", &result); err != nil {
		return nil, err
	}
	operation.ExternalRemovalExecutionRequest = &result
	if !validLifecycleEvidence(operation) {
		return nil, fmt.Errorf("execution request unconfirmed; reopen the operation")
	}
	return &result, nil
}

func (c *Client) RequestLifecyclePlanVerification(id string, runID uint64) (*FleetLifecyclePlanVerification, error) {
	if id == "" || runID == 0 || runID > 1<<53-1 {
		return nil, fmt.Errorf("exact operation and selected run required")
	}
	var result FleetLifecyclePlanVerification
	if err := c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/plan-verification", "", &result); err != nil {
		return nil, err
	}
	if !validPlanVerification(&result, id, "", runID) {
		return nil, fmt.Errorf("verification request unconfirmed; reopen the operation")
	}
	return &result, nil
}

func (c *Client) RetryLifecyclePlanVerification(id string, runID uint64, attemptID string) (*FleetLifecyclePlanVerification, error) {
	if id == "" || runID == 0 || runID > 1<<53-1 || attemptID == "" {
		return nil, fmt.Errorf("exact operation, plan run and attempt required")
	}
	body, err := json.Marshal(map[string]string{"attemptId": attemptID})
	if err != nil {
		return nil, err
	}
	var result FleetLifecyclePlanVerification
	if err = c.postJSON("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id)+"/plan-verification/retry", string(body), &result); err != nil {
		return nil, err
	}
	if !validPlanVerification(&result, id, "", runID) || result.Status != "retry_queued" || result.Retry == nil || result.Retry.PreviousAttemptID != attemptID {
		return nil, fmt.Errorf("verification retry unconfirmed; reopen the operation")
	}
	return &result, nil
}

type FleetLifecycleDirectoryEntry struct {
	ID        string `json:"id"`
	TargetID  string `json:"targetId"`
	Action    string `json:"action"`
	CreatedAt string `json:"createdAt"`
}
type FleetLifecycleDirectory struct {
	SchemaVersion string                         `json:"schemaVersion"`
	Items         []FleetLifecycleDirectoryEntry `json:"items"`
	NextCursor    string                         `json:"nextCursor"`
}

type FleetLifecycleControllerPoll struct {
	Report *struct {
		SchemaVersion   string `json:"schemaVersion"`
		Status          string `json:"status"`
		ReportedBy      string `json:"reportedBy"`
		RecordedAt      string `json:"recordedAt"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	} `json:"report"`
	Recency         string `json:"recency"`
	Readiness       string `json:"readiness"`
	AuthorizesApply *bool  `json:"authorizesApply"`
	reportPresent   bool
}

func (p *FleetLifecycleControllerPoll) UnmarshalJSON(raw []byte) error {
	type plain FleetLifecycleControllerPoll
	var decoded plain
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	*p = FleetLifecycleControllerPoll(decoded)
	_, p.reportPresent = fields["report"]
	return nil
}

func (c *Client) FleetLifecycleControllerPoll() (*FleetLifecycleControllerPoll, error) {
	var value FleetLifecycleControllerPoll
	if err := c.get("/api/v1/fleet/lifecycle/execution-controller/poll", &value); err != nil {
		return nil, err
	}
	if !value.reportPresent || value.AuthorizesApply == nil || *value.AuthorizesApply || value.Readiness != "not_checked" {
		return nil, fmt.Errorf("invalid controller polling evidence")
	}
	if value.Report == nil {
		if value.Recency != "never_recorded" {
			return nil, fmt.Errorf("invalid controller polling evidence")
		}
		return &value, nil
	}
	r := value.Report
	_, timeErr := time.Parse(time.RFC3339Nano, r.RecordedAt)
	if r.SchemaVersion != "norn.fleet-lifecycle-controller-poll/v1" || (r.Status != "poll_completed" && r.Status != "poll_failed") || r.ReportedBy == "" || timeErr != nil || r.AuthorizesApply == nil || *r.AuthorizesApply || (value.Recency != "recent" && value.Recency != "stale" && value.Recency != "clock_unconfirmed") {
		return nil, fmt.Errorf("invalid controller polling evidence")
	}
	return &value, nil
}

func (c *Client) FleetLifecycleDirectory(cursor string) (*FleetLifecycleDirectory, error) {
	if cursor != "" && !validLifecycleAttemptID(cursor) {
		return nil, fmt.Errorf("invalid lifecycle cursor")
	}
	path := "/api/v1/fleet/lifecycle/operations"
	if cursor != "" {
		path += "?cursor=" + url.QueryEscape(cursor)
	}
	var result FleetLifecycleDirectory
	if err := c.get(path, &result); err != nil {
		return nil, err
	}
	if result.SchemaVersion != "norn.fleet-lifecycle-directory/v1" || result.Items == nil || len(result.Items) > 50 || (result.NextCursor != "" && (len(result.Items) != 50 || result.NextCursor != result.Items[len(result.Items)-1].ID)) {
		return nil, fmt.Errorf("invalid lifecycle directory response")
	}
	seen := map[string]bool{}
	for _, item := range result.Items {
		if !validLifecycleAttemptID(item.ID) || seen[item.ID] || len(item.TargetID) != 68 || !strings.HasPrefix(item.TargetID, "tgt_") || strings.Trim(item.TargetID[4:], "0123456789abcdef") != "" || item.CreatedAt == "" {
			return nil, fmt.Errorf("invalid lifecycle directory entry")
		}
		switch item.Action {
		case "install", "change", "refresh", "teardown", "reconcile_external_removal":
		default:
			return nil, fmt.Errorf("invalid lifecycle directory action")
		}
		seen[item.ID] = true
	}
	return &result, nil
}

// A JSON null would otherwise decode as a missing optional pointer. Historical
// records may omit these observations, but a present member must carry evidence.
func (o *FleetLifecycleOperation) UnmarshalJSON(data []byte) error {
	type plain FleetLifecycleOperation
	var wire struct {
		plain
		WorkloadRaw json.RawMessage `json:"workloadObservation"`
		DenialRaw   json.RawMessage `json:"approvalDenial"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	if wire.WorkloadRaw != nil {
		var observation FleetLifecycleWorkloadObservation
		if err := json.Unmarshal(wire.WorkloadRaw, &observation); err != nil {
			return err
		}
		wire.plain.WorkloadObservation = &observation
	}
	if wire.DenialRaw != nil {
		var denial LifecycleApprovalDenialObservation
		if err := json.Unmarshal(wire.DenialRaw, &denial); err != nil {
			return err
		}
		wire.plain.ApprovalDenial = &denial
	}
	*o = FleetLifecycleOperation(wire.plain)
	return nil
}

func (c *Client) FleetLifecycleOperation(id string) (*FleetLifecycleOperation, error) {
	var result FleetLifecycleOperation
	if err := c.get("/api/v1/fleet/lifecycle/operations/"+url.PathEscape(id), &result); err != nil {
		return nil, err
	}
	if result.SchemaVersion != "norn.fleet-lifecycle-operation/v1" || result.ID != id || result.Phase == "" || result.Revision == 0 {
		return nil, fmt.Errorf("invalid lifecycle operation response")
	}
	if !validLifecycleEvidence(result) {
		return nil, fmt.Errorf("invalid lifecycle start evidence response")
	}
	return &result, nil
}

func (c *Client) RequestFleetLifecycle(targetID, action, sourceCommit, idempotencyKey string) (*FleetLifecycleOperation, error) {
	return c.RequestFleetLifecycleWithActor(targetID, action, sourceCommit, idempotencyKey, "")
}

func (c *Client) FleetLifecycleRequestActor() (string, error) {
	var result struct {
		SchemaVersion   string `json:"schemaVersion"`
		ActorSHA256     string `json:"actorSha256"`
		AuthorizesApply *bool  `json:"authorizesApply"`
	}
	if err := c.get("/api/v1/fleet/lifecycle/request-actor", &result); err != nil {
		return "", err
	}
	if result.SchemaVersion != "norn.fleet-lifecycle-request-actor/v1" || len(result.ActorSHA256) != 64 || strings.Trim(result.ActorSHA256, "0123456789abcdef") != "" || result.AuthorizesApply == nil || *result.AuthorizesApply {
		return "", fmt.Errorf("invalid lifecycle request actor response")
	}
	return result.ActorSHA256, nil
}

func (c *Client) RequestFleetLifecycleWithActor(targetID, action, sourceCommit, idempotencyKey, actorBinding string) (*FleetLifecycleOperation, error) {
	if strings.TrimSpace(idempotencyKey) != idempotencyKey || idempotencyKey == "" || len(idempotencyKey) > 200 || (actorBinding != "" && (len(actorBinding) != 64 || strings.Trim(actorBinding, "0123456789abcdef") != "")) {
		return nil, fmt.Errorf("%w: invalid request key or actor binding", ErrLifecycleRequestNotSent)
	}
	body, err := json.Marshal(map[string]string{"targetId": targetID, "action": action, "sourceCommit": sourceCommit})
	if err != nil {
		return nil, err
	}
	var result FleetLifecycleOperation
	if err := c.postJSONRequestWithActor("/api/v1/fleet/lifecycle/requests", string(body), idempotencyKey, actorBinding, &result); err != nil {
		return nil, err
	}
	if result.SchemaVersion != "norn.fleet-lifecycle-operation/v1" || result.ID == "" || result.TargetID != targetID || result.Action != action || result.SourceCommit != sourceCommit || result.Phase == "" || result.Revision == 0 || (actorBinding != "" && result.RequestActorSHA256 != actorBinding) {
		return nil, fmt.Errorf("invalid lifecycle request response; retry with the same idempotency key")
	}
	if !validLifecycleEvidence(result) {
		return nil, fmt.Errorf("invalid lifecycle start evidence; retain the idempotency key and inspect the authority")
	}
	return &result, nil
}
