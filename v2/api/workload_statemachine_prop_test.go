package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gorilla/websocket"

	"norn/v2/api/config"
	"norn/v2/api/connector"
	"norn/v2/api/database"
	"norn/v2/api/handler"
	"norn/v2/api/model"
	"norn/v2/api/store"
)

type propRecordedRequest struct {
	method string
	path   string
	key    string
	body   string
	opID   string
}

type propStateStore struct {
	mu       sync.Mutex
	ops      []model.Operation
	byID     map[string]int
	gen      map[string]int64
	owner    map[string]string
	leaseEnd map[string]time.Time
	byKey    map[string]store.AcceptedOperation
	catalog  store.DatabaseCatalogRevision
	clock    time.Time
}

func newPropStateStore() *propStateStore {
	return &propStateStore{
		byID:     make(map[string]int),
		gen:      make(map[string]int64),
		owner:    make(map[string]string),
		leaseEnd: make(map[string]time.Time),
		byKey:    make(map[string]store.AcceptedOperation),
		clock:    time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC),
		catalog: store.DatabaseCatalogRevision{
			Revision: 7,
			Catalog: database.Catalog{
				APIVersion: database.APIVersion,
				Services: []database.DatabaseService{{
					APIVersion: database.APIVersion, ID: "staging-pg", Generation: 1, Purpose: database.PurposeApplication,
					Engine: database.EnginePostgreSQL, EngineVersion: "16", ProviderRef: "do:staging-pg",
					Endpoint: database.DatabaseEndpoint{Host: "10.43.0.99", Port: 25060},
					Topology: database.DatabaseTopology{Mode: database.TopologyLocalShared, AvailabilityClass: database.AvailabilitySingleHost},
					TLS:      database.DatabaseTLSPolicy{MinimumMode: database.TLSDisabled},
					Recovery: database.RecoveryPolicy{Capabilities: []database.Capability{database.CapabilityRuntime, database.CapabilityMigration}},
				}},
				Bindings: []database.DatabaseBinding{{
					APIVersion: database.APIVersion, ID: "primary", ServiceID: "staging-pg",
					Database: "norn", Role: "app", Generation: 1,
					CredentialRef: "secret:staging/primary",
					TLS:           database.DatabaseTLS{Mode: database.TLSDisabled},
				}},
				Profiles: []database.DeploymentProfile{{
					APIVersion: database.APIVersion, ID: "staging", Topology: database.DeploymentTopologyLocal,
					AvailabilityClass: database.AvailabilitySingleHost,
					DatabaseBindings:  map[string]string{"primary": "primary"},
				}},
			},
		},
	}
}

func (s *propStateStore) Authority(context.Context) (string, error) {
	return "norn://staging-prop", nil
}

func (s *propStateStore) ActiveDatabaseCatalog(context.Context) (store.DatabaseCatalogRevision, error) {
	return s.catalog, nil
}

func (s *propStateStore) DesiredReplicaCounts(context.Context, string, string) (map[string]int, error) {
	return nil, nil
}

func (s *propStateStore) keyFor(i store.OperationRequestIdentity) string {
	return i.Kind + "|" + i.Resource + "|" + i.Actor.Subject + "|" + i.Key
}

func (s *propStateStore) ResolveIdentity(_ context.Context, i store.OperationRequestIdentity) (store.AcceptedOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if got, ok := s.byKey[s.keyFor(i)]; ok {
		if idx, exists := s.byID[got.Operation.ID]; exists {
			got.Operation = s.ops[idx]
		}
		return got, nil
	}
	return store.AcceptedOperation{}, store.ErrAcceptanceNotFound
}

func (s *propStateStore) Accept(_ context.Context, a store.OperationAcceptance) (store.AcceptedOperation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := s.keyFor(a.Identity)
	if prior, ok := s.byKey[k]; ok {
		if prior.Intent.Fingerprint != a.Fingerprint {
			return store.AcceptedOperation{}, store.ErrAcceptanceConflict
		}
		if idx, exists := s.byID[prior.Operation.ID]; exists {
			prior.Operation = s.ops[idx]
		}
		prior.Replayed = true
		return prior, nil
	}
	if a.Admission.OneActiveMutablePerApp && a.Operation.App != "" {
		for _, op := range s.ops {
			if op.App == a.Operation.App && (op.Status == model.OperationQueued || op.Status == model.OperationRunning) {
				return store.AcceptedOperation{}, &store.AcceptanceAdmissionError{App: a.Operation.App}
			}
		}
	}
	s.ops = append([]model.Operation{a.Operation}, s.ops...)
	s.byID = make(map[string]int, len(s.ops))
	for i := range s.ops {
		s.byID[s.ops[i].ID] = i
	}
	acc := store.AcceptedOperation{
		Operation: a.Operation,
		Intent:    store.SignedAcceptanceIntent{Fingerprint: a.Fingerprint},
	}
	s.byKey[k] = acc
	return acc, nil
}

func (s *propStateStore) ListOperations(_ context.Context, limit int) ([]model.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit > len(s.ops) {
		limit = len(s.ops)
	}
	out := make([]model.Operation, limit)
	copy(out, s.ops[:limit])
	return out, nil
}

func (s *propStateStore) ListOperationsByKind(_ context.Context, kind string, limit int) ([]model.Operation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []model.Operation
	for _, op := range s.ops {
		if op.Kind == kind {
			out = append(out, op)
			if len(out) == limit {
				break
			}
		}
	}
	return out, nil
}

func (s *propStateStore) activeCountForApp(app string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, op := range s.ops {
		if op.App == app && (op.Status == model.OperationQueued || op.Status == model.OperationRunning) {
			n++
		}
	}
	return n
}

func (s *propStateStore) totalOperations() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.ops)
}

func (s *propStateStore) claimNext(workerID string) (*model.Operation, store.OperationClaim, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Claim oldest queued operation first.
	for i := len(s.ops) - 1; i >= 0; i-- {
		if s.ops[i].Status == model.OperationQueued {
			s.ops[i].Status = model.OperationRunning
			s.ops[i].Attempts++
			id := s.ops[i].ID
			s.gen[id]++
			s.owner[id] = workerID
			s.leaseEnd[id] = s.clock.Add(90 * time.Second)
			claim, err := store.NewOperationClaim(id, workerID, s.gen[id])
			if err != nil {
				return nil, store.OperationClaim{}, err
			}
			cp := s.ops[i]
			return &cp, claim, nil
		}
	}
	return nil, store.OperationClaim{}, nil
}

// simulateLeaderLossAndRecover expires any running worker lease and recovers
// the interrupted operation back into queued state for the next leader to claim.
func (s *propStateStore) simulateLeaderLossAndRecover() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	recovered := false
	s.clock = s.clock.Add(2 * time.Minute)
	for i := range s.ops {
		id := s.ops[i].ID
		if s.ops[i].Status == model.OperationRunning && s.clock.After(s.leaseEnd[id]) {
			s.ops[i].Status = model.OperationQueued
			s.owner[id] = ""
			recovered = true
		}
	}
	return recovered
}

func (s *propStateStore) finishClaimed(claim store.OperationClaim, status model.OperationStatus, message string, meta map[string]interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := claim.OperationID()
	idx, ok := s.byID[id]
	if !ok {
		return store.ErrOperationOwnershipLost
	}
	if s.gen[id] != claim.Generation() || s.owner[id] != claim.OwnerID() || s.ops[idx].Status != model.OperationRunning {
		return store.ErrOperationOwnershipLost
	}
	s.ops[idx].Status = status
	s.ops[idx].Message = message
	s.ops[idx].Metadata = meta
	s.owner[id] = ""
	return nil
}

type propNomadCluster struct {
	mu             sync.Mutex
	liveImage      map[string]string
	liveReplicas   map[string]map[string]int
	submitCalls    int
	scaleCalls     int
	restartCalls   int
	migrationCalls int
}

func newPropNomadCluster() *propNomadCluster {
	return &propNomadCluster{
		liveImage:    make(map[string]string),
		liveReplicas: make(map[string]map[string]int),
	}
}

func (c *propNomadCluster) Name() string { return connector.NomadConsul }
func (c *propNomadCluster) Info(context.Context) connector.Info {
	return connector.Info{Name: connector.NomadConsul, Available: true}
}
func (c *propNomadCluster) Validate(*model.InfraSpec, bool) error { return nil }
func (c *propNomadCluster) Healthy(context.Context) error         { return nil }
func (c *propNomadCluster) Submit(_ context.Context, req connector.SubmitRequest) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.submitCalls++
	app := req.Spec.App
	c.liveImage[app] = req.Image
	if c.liveReplicas[app] == nil {
		c.liveReplicas[app] = make(map[string]int)
	}
	for name, proc := range req.Spec.Processes {
		count := proc.DeclaredReplicaCount()
		if proc.Scaling != nil && proc.Scaling.Min > count {
			count = proc.Scaling.Min
		}
		if req.DesiredReplicaCounts != nil {
			if desired, ok := req.DesiredReplicaCounts[name]; ok {
				count = desired
			}
		}
		c.liveReplicas[app][name] = count
	}
	return fmt.Sprintf("eval-%d", c.submitCalls), nil
}
func (c *propNomadCluster) Poll(_ context.Context, app string, region model.ResolvedRegion) ([]connector.Allocation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	healthy := true
	n := c.liveReplicas[app]["web"]
	out := make([]connector.Allocation, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, connector.Allocation{
			ID:         fmt.Sprintf("alloc-%s-%d", app, i),
			Process:    "web",
			Status:     "running",
			Healthy:    &healthy,
			NodeRegion: region.Name,
		})
	}
	return out, nil
}
func (c *propNomadCluster) WaitHealthy(context.Context, string, model.ResolvedRegion, time.Duration) error {
	return nil
}
func (c *propNomadCluster) Promote(context.Context, string, model.ResolvedRegion) error { return nil }
func (c *propNomadCluster) Fail(context.Context, string, model.ResolvedRegion) error    { return nil }
func (c *propNomadCluster) Status(context.Context, string) (string, error)              { return "running", nil }
func (c *propNomadCluster) Restart(_ context.Context, _ string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.restartCalls++
	return nil
}
func (c *propNomadCluster) Scale(_ context.Context, app, group string, count int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.scaleCalls++
	if c.liveReplicas[app] == nil {
		c.liveReplicas[app] = make(map[string]int)
	}
	c.liveReplicas[app][group] = count
	return nil
}
func (c *propNomadCluster) ServiceHealth(context.Context, string) ([]connector.ServiceHealth, error) {
	return nil, nil
}
func (c *propNomadCluster) EndpointOrigin(context.Context, *model.InfraSpec) (string, error) {
	return "", nil
}
func (c *propNomadCluster) JobResourceUsage(context.Context, string) ([]connector.ResourceUsage, error) {
	return nil, nil
}
func (c *propNomadCluster) ClusterStats(context.Context) (int, int, []connector.UptimeEntry, error) {
	return 0, 0, nil, nil
}
func (c *propNomadCluster) StreamLogs(context.Context, string, bool) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("ok\n")), nil
}
func (c *propNomadCluster) ResolveExecTarget(context.Context, string, string, string) (string, string, error) {
	return "", "", nil
}
func (c *propNomadCluster) ExecWebSocket(context.Context, string, string, []string, *websocket.Conn) error {
	return nil
}
func (c *propNomadCluster) RunMigration(_ context.Context, spec *model.InfraSpec, _ string, _ model.ResolvedRegion, _ int64, opID string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.migrationCalls++
	return spec.App + "-migrate-" + shortOpPrefix(opID), nil
}

func (c *propNomadCluster) effectTotal() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.submitCalls + c.scaleCalls + c.restartCalls + c.migrationCalls
}

const propAppYAML = `schemaVersion: norn.app/v2
name: demo-web
deploy: true
migrations: "./bin/migrate up"
regions:
  nyc3:
    nomadRegion: global
databases:
  - name: primary
    purpose: application
    capabilities: [runtime, migration]
    runtime:
      env: DATABASE_URL
processes:
  web:
    port: 8080
    scaling:
      min: 2
      max: 3
    health:
      path: /healthz
`

// TestWorkloadStateMachineRandomizedInvariants runs 500 randomized command and
// fault sequences over etcdOperatorWorkloadRuntime (deploy, migrate, scale,
// rollback, restart, idempotent-replay, conflicting-key, leader-loss, retry)
// and checks three invariants after every step:
//  1. Single active mutable operation per app at any instant.
//  2. Nomad desired state (image and replica count) matches accepted etcd state.
//  3. Idempotent replay never creates a duplicate operation or Nomad submission.
func TestWorkloadStateMachineRandomizedInvariants(t *testing.T) {
	const (
		totalIterations = 500
		stepsPerSession = 16
		shardCount      = 8
	)
	opPrincipal := handler.AccessPrincipal{
		Source:   handler.AccessPrincipalSourceManagedToken,
		TokenID:  "tok-prop",
		DeviceID: "dev-prop",
		Scopes:   []string{handler.ScopeAPIRead, handler.ScopeAPIWrite},
	}

	for shard := 0; shard < shardCount; shard++ {
		shard := shard
		t.Run(fmt.Sprintf("shard-%d", shard), func(t *testing.T) {
			t.Parallel()
			for iter := shard; iter < totalIterations; iter += shardCount {
				seed := uint64(0x4e4f524e00000000) + uint64(iter)
				rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))

				st := newPropStateStore()
				nomadCluster := newPropNomadCluster()
				rt := &etcdOperatorWorkloadRuntime{
					cfg:        &config.Config{DatabaseProfile: "staging"},
					store:      st,
					identities: fakeOpIdentityStore{},
					workloads:  nomadCluster,
					migrations: nomadCluster,
				}
				exec := &etcdOperatorWorkloadExecutor{rt: rt}
				router := chi.NewRouter()
				registerEtcdOperatorWorkloadRoutes(router, rt, withPrincipal(opPrincipal), withPrincipal(opPrincipal))

				var acceptedHistory []propRecordedRequest
				var activeClaim *store.OperationClaim
				var activeOp *model.Operation
				keySeq := 0
				nextKey := func(prefix string) string {
					keySeq++
					return fmt.Sprintf("%s-iter-%d-k-%d", prefix, iter, keySeq)
				}

				doHTTP := func(method, path, key, body string) *httptest.ResponseRecorder {
					req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
					req.Header.Set("Content-Type", "application/json")
					if key != "" {
						req.Header.Set("Idempotency-Key", key)
					}
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, req)
					return rec
				}

				checkInvariants := func(step int, action string) {
					// Invariant 1: At most one active mutable operation per app.
					if active := st.activeCountForApp("demo-web"); active > 1 {
						t.Fatalf("seed=%#x iter=%d step=%d (%s): invariant 1 violated: %d active mutable operations for demo-web (want <= 1)", seed, iter, step, action, active)
					}
					// Invariant 2: When quiescent (0 active ops), Nomad desired state equals accepted etcd state.
					if st.activeCountForApp("demo-web") == 0 {
						ops, err := st.ListOperations(context.Background(), 100)
						if err != nil {
							t.Fatalf("seed=%#x list ops: %v", seed, err)
						}
						expectedImage := ""
						expectedReplicas := 2 // declared scaling.min in propAppYAML
						foundScale := false
						for _, op := range ops {
							if op.App != "demo-web" || op.Status != model.OperationSucceeded {
								continue
							}
							if expectedImage == "" && (op.Kind == etcdOperatorDeployKind || op.Kind == etcdOperatorRollbackKind) {
								expectedImage, _ = op.Payload["image"].(string)
							}
							if !foundScale && op.Kind == etcdOperatorScaleKind {
								if c, ok := intFromAny(op.Payload["count"]); ok {
									expectedReplicas = c
									foundScale = true
								}
							}
						}
						if expectedImage != "" {
							gotImage := nomadCluster.liveImage["demo-web"]
							gotReplicas := nomadCluster.liveReplicas["demo-web"]["web"]
							if gotImage != expectedImage || gotReplicas != expectedReplicas {
								t.Fatalf("seed=%#x iter=%d step=%d (%s): invariant 2 violated: nomad=(image=%q, replicas=%d) != etcd=(image=%q, replicas=%d)",
									seed, iter, step, action, gotImage, gotReplicas, expectedImage, expectedReplicas)
							}
						}
					}
				}

				// Always begin each session with an initial filesystem-first deploy so the app exists,
				// then interleave randomized mutations, faults, replays, and worker execution.
				initKey := nextKey("deploy")
				initBodyBytes, _ := json.Marshal(etcdOperatorDeployRequest{
					Image:         "ghcr.io/acme/demo-web:v1",
					CommitSHA:     strings.Repeat("1", 40),
					InfraSpecYAML: propAppYAML,
				})
				initRec := doHTTP(http.MethodPost, "/api/v1/apps/demo-web/deploy", initKey, string(initBodyBytes))
				if initRec.Code != http.StatusAccepted {
					t.Fatalf("seed=%#x initial deploy status=%d body=%s", seed, initRec.Code, initRec.Body.String())
				}
				var initPayload map[string]any
				_ = json.Unmarshal(initRec.Body.Bytes(), &initPayload)
				acceptedHistory = append(acceptedHistory, propRecordedRequest{
					method: http.MethodPost,
					path:   "/api/v1/apps/demo-web/deploy",
					key:    initKey,
					body:   string(initBodyBytes),
					opID:   fmt.Sprint(initPayload["operationId"]),
				})
				checkInvariants(0, "initial-deploy-accept")

				for step := 1; step <= stepsPerSession; step++ {
					actionRoll := rng.IntN(9)
					actionName := ""

					switch actionRoll {
					case 0, 1: // deploy new image
						actionName = "deploy"
						ver := 2 + rng.IntN(6)
						bodyBytes, _ := json.Marshal(etcdOperatorDeployRequest{
							Image:         fmt.Sprintf("ghcr.io/acme/demo-web:v%d", ver),
							CommitSHA:     fmt.Sprintf("%040d", ver),
							InfraSpecYAML: propAppYAML,
						})
						wasActive := st.activeCountForApp("demo-web") > 0
						key := nextKey("deploy")
						rec := doHTTP(http.MethodPost, "/api/v1/apps/demo-web/deploy", key, string(bodyBytes))
						if wasActive {
							if rec.Code != http.StatusConflict {
								t.Fatalf("seed=%#x iter=%d step=%d: concurrent deploy while active returned %d (want 409): %s", seed, iter, step, rec.Code, rec.Body.String())
							}
						} else {
							if rec.Code != http.StatusAccepted {
								t.Fatalf("seed=%#x iter=%d step=%d: deploy returned %d (want 202): %s", seed, iter, step, rec.Code, rec.Body.String())
							}
							var resp map[string]any
							_ = json.Unmarshal(rec.Body.Bytes(), &resp)
							acceptedHistory = append(acceptedHistory, propRecordedRequest{
								method: http.MethodPost, path: "/api/v1/apps/demo-web/deploy", key: key, body: string(bodyBytes), opID: fmt.Sprint(resp["operationId"]),
							})
						}

					case 2: // standalone migrate
						actionName = "migrate"
						ver := 1 + rng.IntN(5)
						bodyBytes, _ := json.Marshal(etcdOperatorMigrateRequest{
							Image: fmt.Sprintf("ghcr.io/acme/demo-web:v%d", ver),
						})
						wasActive := st.activeCountForApp("demo-web") > 0
						key := nextKey("migrate")
						rec := doHTTP(http.MethodPost, "/api/v1/apps/demo-web/migrations", key, string(bodyBytes))
						if wasActive {
							if rec.Code != http.StatusConflict {
								t.Fatalf("seed=%#x iter=%d step=%d: concurrent migrate while active returned %d (want 409): %s", seed, iter, step, rec.Code, rec.Body.String())
							}
						} else if rec.Code == http.StatusAccepted {
							var resp map[string]any
							_ = json.Unmarshal(rec.Body.Bytes(), &resp)
							acceptedHistory = append(acceptedHistory, propRecordedRequest{
								method: http.MethodPost, path: "/api/v1/apps/demo-web/migrations", key: key, body: string(bodyBytes), opID: fmt.Sprint(resp["operationId"]),
							})
						}

					case 3: // scale within bounds (2 or 3)
						actionName = "scale"
						count := 2 + rng.IntN(2)
						bodyBytes, _ := json.Marshal(etcdOperatorScaleRequest{Group: "web", Count: count})
						wasActive := st.activeCountForApp("demo-web") > 0
						key := nextKey("scale")
						rec := doHTTP(http.MethodPost, "/api/v1/apps/demo-web/scale", key, string(bodyBytes))
						if wasActive {
							if rec.Code != http.StatusConflict {
								t.Fatalf("seed=%#x iter=%d step=%d: concurrent scale while active returned %d (want 409): %s", seed, iter, step, rec.Code, rec.Body.String())
							}
						} else if rec.Code != http.StatusAccepted {
							t.Fatalf("seed=%#x iter=%d step=%d: scale to %d returned %d (want 202): %s", seed, iter, step, count, rec.Code, rec.Body.String())
						} else {
							var resp map[string]any
							_ = json.Unmarshal(rec.Body.Bytes(), &resp)
							acceptedHistory = append(acceptedHistory, propRecordedRequest{
								method: http.MethodPost, path: "/api/v1/apps/demo-web/scale", key: key, body: string(bodyBytes), opID: fmt.Sprint(resp["operationId"]),
							})
						}

					case 4: // rollback
						actionName = "rollback"
						wasActive := st.activeCountForApp("demo-web") > 0
						key := nextKey("rollback")
						rec := doHTTP(http.MethodPost, "/api/v1/apps/demo-web/rollback", key, "{}")
						if wasActive && rec.Code == http.StatusAccepted {
							t.Fatalf("seed=%#x iter=%d step=%d: rollback accepted while another op was active", seed, iter, step)
						}
						if rec.Code == http.StatusAccepted {
							var resp map[string]any
							_ = json.Unmarshal(rec.Body.Bytes(), &resp)
							acceptedHistory = append(acceptedHistory, propRecordedRequest{
								method: http.MethodPost, path: "/api/v1/apps/demo-web/rollback", key: key, body: "{}", opID: fmt.Sprint(resp["operationId"]),
							})
						}

					case 5: // restart
						actionName = "restart"
						wasActive := st.activeCountForApp("demo-web") > 0
						key := nextKey("restart")
						rec := doHTTP(http.MethodPost, "/api/v1/apps/demo-web/restart", key, "")
						if wasActive {
							if rec.Code != http.StatusConflict {
								t.Fatalf("seed=%#x iter=%d step=%d: concurrent restart while active returned %d (want 409): %s", seed, iter, step, rec.Code, rec.Body.String())
							}
						} else if rec.Code == http.StatusAccepted {
							var resp map[string]any
							_ = json.Unmarshal(rec.Body.Bytes(), &resp)
							acceptedHistory = append(acceptedHistory, propRecordedRequest{
								method: http.MethodPost, path: "/api/v1/apps/demo-web/restart", key: key, body: "", opID: fmt.Sprint(resp["operationId"]),
							})
						}

					case 6: // idempotent replay + conflicting key reuse (Invariant 3)
						actionName = "idempotent-replay"
						target := acceptedHistory[rng.IntN(len(acceptedHistory))]
						opsBefore := st.totalOperations()
						effectsBefore := nomadCluster.effectTotal()
						rec := doHTTP(target.method, target.path, target.key, target.body)
						if rec.Code != http.StatusOK {
							t.Fatalf("seed=%#x iter=%d step=%d: idempotent replay of %s returned %d (want 200): %s", seed, iter, step, target.path, rec.Code, rec.Body.String())
						}
						var resp map[string]any
						_ = json.Unmarshal(rec.Body.Bytes(), &resp)
						if fmt.Sprint(resp["operationId"]) != target.opID || resp["replayed"] != true {
							t.Fatalf("seed=%#x iter=%d step=%d: replay mismatch got=%v want opID=%s", seed, iter, step, resp, target.opID)
						}
						if st.totalOperations() != opsBefore || nomadCluster.effectTotal() != effectsBefore {
							t.Fatalf("seed=%#x iter=%d step=%d: invariant 3 violated: replay double-submitted (ops %d->%d, effects %d->%d)",
								seed, iter, step, opsBefore, st.totalOperations(), effectsBefore, nomadCluster.effectTotal())
						}
						// Also verify reusing a deploy key with a different image fails with 409 Conflict.
						if strings.HasSuffix(target.path, "/deploy") {
							conflictBody, _ := json.Marshal(etcdOperatorDeployRequest{
								Image:         "ghcr.io/acme/demo-web:v999-conflict",
								InfraSpecYAML: propAppYAML,
							})
							conflictRec := doHTTP(target.method, target.path, target.key, string(conflictBody))
							if conflictRec.Code != http.StatusConflict {
								t.Fatalf("seed=%#x iter=%d step=%d: conflicting key reuse returned %d (want 409)", seed, iter, step, conflictRec.Code)
							}
						}

					case 7: // leader-loss mid-claim + stale-leader fencing check
						actionName = "leader-loss"
						if activeClaim == nil {
							op, claim, err := st.claimNext("leader-a")
							if err != nil {
								t.Fatalf("seed=%#x claim: %v", seed, err)
							}
							if op != nil {
								activeOp = op
								activeClaim = &claim
							}
						}
						if activeClaim != nil {
							staleClaim := *activeClaim
							if st.simulateLeaderLossAndRecover() {
								// Successor leader-b claims the recovered operation; stale leader-a's finish must be fenced out!
								newOp, newClaim, err := st.claimNext("leader-b")
								if err != nil || newOp == nil {
									t.Fatalf("seed=%#x successor claim failed: op=%v err=%v", seed, newOp, err)
								}
								if err := st.finishClaimed(staleClaim, model.OperationFailed, "stale leader write", nil); err == nil {
									t.Fatalf("seed=%#x stale leader claim was allowed to overwrite successor generation", seed)
								}
								activeOp = newOp
								activeClaim = &newClaim
							}
						}

					case 8: // worker executes and finishes active operation
						actionName = "worker-execute"
						if activeClaim == nil {
							op, claim, err := st.claimNext("leader-active")
							if err != nil {
								t.Fatalf("seed=%#x claim: %v", seed, err)
							}
							if op != nil {
								activeOp = op
								activeClaim = &claim
							}
						}
						if activeClaim != nil && activeOp != nil {
							res, err := exec.ExecuteOperation(context.Background(), activeOp, *activeClaim)
							if err != nil {
								t.Fatalf("seed=%#x execute %s: %v", seed, activeOp.Kind, err)
							}
							if err := st.finishClaimed(*activeClaim, res.Status, res.Message, res.Metadata); err != nil {
								t.Fatalf("seed=%#x finish %s: %v", seed, activeOp.Kind, err)
							}
							activeClaim = nil
							activeOp = nil
						}
					}

					checkInvariants(step, actionName)
				}

				// Drain any remaining queued or claimed operation at end of session and re-verify quiescence invariant.
				if activeClaim != nil && activeOp != nil {
					res, err := exec.ExecuteOperation(context.Background(), activeOp, *activeClaim)
					if err != nil {
						t.Fatalf("seed=%#x drain active %s: %v", seed, activeOp.Kind, err)
					}
					if err := st.finishClaimed(*activeClaim, res.Status, res.Message, res.Metadata); err != nil {
						t.Fatalf("seed=%#x finish drained %s: %v", seed, activeOp.Kind, err)
					}
					activeClaim = nil
					activeOp = nil
				}
				for {
					op, claim, err := st.claimNext("leader-drain")
					if err != nil {
						t.Fatalf("seed=%#x drain claim: %v", seed, err)
					}
					if op == nil {
						break
					}
					res, err := exec.ExecuteOperation(context.Background(), op, claim)
					if err != nil {
						t.Fatalf("seed=%#x drain execute %s: %v", seed, op.Kind, err)
					}
					if err := st.finishClaimed(claim, res.Status, res.Message, res.Metadata); err != nil {
						t.Fatalf("seed=%#x drain finish %s: %v", seed, op.Kind, err)
					}
				}
				checkInvariants(stepsPerSession+1, "final-drain")
			}
		})
	}
}
