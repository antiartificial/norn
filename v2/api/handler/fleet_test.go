package handler

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"norn/v2/api/config"
	"norn/v2/api/fleet"
	"norn/v2/api/model"
)

func TestValidateFleetDocumentReturnsTypedInvalidReport(t *testing.T) {
	h := New(nil, nil, nil, nil, &config.Config{}, nil, nil, nil, nil, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/fleet/validate", strings.NewReader(`{"document":"apiVersion: wrong\nkind: Cluster\ncluster: {}\nnodePools: {}\n"}`))
	rec := httptest.NewRecorder()
	h.ValidateFleetDocument(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var report fleet.ValidationReport
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Valid || report.SchemaVersion != "norn.validation-report/v1" {
		t.Fatalf("report=%#v", report)
	}
}

func TestValidateInfraSpecDocumentRejectsUnknownFieldsAsFinding(t *testing.T) {
	h := New(nil, nil, nil, nil, &config.Config{NetworkMode: "local"}, nil, nil, nil, nil, nil, nil)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/validate/infraspec", strings.NewReader(`{"document":"name: toy\ndeploy: false\nprocesses: {web: {command: run}}\ntyop: true\n"}`))
	rec := httptest.NewRecorder()
	h.ValidateInfraSpecDocument(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "infraspec.document.decode-failed") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var report model.ValidationResult
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.SchemaVersion != "norn.validation-report/v1" || report.DocumentKind != "infraspec" {
		t.Fatalf("report lacks typed versioning: %#v", report)
	}
}

func TestDocumentValidatorsHonorAdvertisedDocumentLimit(t *testing.T) {
	h := New(nil, nil, nil, nil, &config.Config{NetworkMode: "local"}, nil, nil, nil, nil, nil, nil)
	// The OpenAPI contract permits 65,536 document characters. JSON framing
	// makes that request larger than the ordinary 64 KiB control payload cap.
	document := "#" + strings.Repeat("x", 65535)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/fleet/validate", strings.NewReader(`{"document":`+strconv.Quote(document)+`}`))
	rec := httptest.NewRecorder()
	h.ValidateFleetDocument(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("large document status=%d body=%s", rec.Code, rec.Body.String())
	}

	tooLarge := document + "x"
	req = httptest.NewRequest(http.MethodPost, "/api/v1/fleet/validate", strings.NewReader(`{"document":`+strconv.Quote(tooLarge)+`}`))
	rec = httptest.NewRecorder()
	h.ValidateFleetDocument(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "validation_document_too_large") {
		t.Fatalf("oversized document status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBuildCapacityPlanRequiresBlueGreenForSizeChangeAndSigns(t *testing.T) {
	pool := fleet.NodePool{Size: "small", Min: 2, Desired: 2, Max: 8, Replacement: fleet.Replacement{Strategy: "blueGreen"}}
	inventory := &fleet.Inventory{Digest: "sha256:source", Document: &fleet.Document{Cluster: fleet.Cluster{Name: "production-nyc3"}, Metadata: fleet.Metadata{WorkflowURL: "https://example.test/apply"}}}
	if _, err := buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{Size: "large", Strategy: "rolling"}, "audit-key"); err == nil {
		t.Fatal("rolling size replacement accepted")
	}
	plan, err := buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{Size: "large"}, "audit-key")
	if err != nil {
		t.Fatal(err)
	}
	if plan.Action != "replace" || !strings.HasPrefix(plan.Digest, "sha256:") || !strings.HasPrefix(plan.Signature, "hmac-sha256:") {
		t.Fatalf("plan = %#v", plan)
	}
	canonical, err := canonicalCapacityPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	if plan.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("digest = %q, want digest of canonical plan", plan.Digest)
	}
	mac := hmac.New(sha256.New, []byte("audit-key"))
	_, _ = mac.Write([]byte(plan.Digest))
	if plan.Signature != "hmac-sha256:"+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("signature does not authenticate plan digest: %q", plan.Signature)
	}
	plan.Proposed.Desired++
	modified, err := canonicalCapacityPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	modifiedSum := sha256.Sum256(modified)
	if plan.Digest == "sha256:"+hex.EncodeToString(modifiedSum[:]) {
		t.Fatal("plan digest did not detect a proposed-capacity change")
	}
}

func TestBuildCapacityPlanBindsExplicitTemporaryRunnerSSH(t *testing.T) {
	pool := fleet.NodePool{Size: "small", Min: 2, Desired: 2, Max: 8, Replacement: fleet.Replacement{Strategy: "blueGreen"}}
	inventory := &fleet.Inventory{Digest: "sha256:source", Document: &fleet.Document{Cluster: fleet.Cluster{Name: "production-nyc3"}}}
	disabled := false
	plan, err := buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{TemporaryRunnerSSH: &disabled}, "audit-key")
	if err != nil {
		t.Fatal(err)
	}
	if plan.TemporaryRunnerSSH == nil || *plan.TemporaryRunnerSSH {
		t.Fatalf("plan did not retain explicit false: %#v", plan.TemporaryRunnerSSH)
	}
	if !New(nil, nil, nil, nil, &config.Config{Profile: "production", AuditSigningKey: "audit-key"}, nil, nil, nil, nil, nil, nil).verifyCapacityPlan(plan) {
		t.Fatal("signed plan with explicit SSH semantic was rejected")
	}
	enabled := true
	plan.TemporaryRunnerSSH = &enabled
	if New(nil, nil, nil, nil, &config.Config{Profile: "production", AuditSigningKey: "audit-key"}, nil, nil, nil, nil, nil, nil).verifyCapacityPlan(plan) {
		t.Fatal("plan signature did not detect a temporary-runner-ssh change")
	}
}

func TestBuildCapacityPlanSignsSingleTargetPrestate(t *testing.T) {
	pool := fleet.NodePool{Size: "small", Min: 1, Desired: 1, Max: 2}
	inventory := &fleet.Inventory{Digest: "sha256:source", Document: &fleet.Document{Cluster: fleet.Cluster{Name: "staging"}}}
	prestate := &fleet.ProtectedApplyPrestate{ProviderAccountUUID: "account", ProviderTargetID: "target", ProviderTargetState: "present", Spaces: fleet.ProtectedApplyStateSpaces{Bucket: "bucket", Key: "key", Lineage: "lineage", Serial: 1, VersionID: "version", RawSHA256: strings.Repeat("a", 64)}}
	request := fleet.PlanRequest{ProtectedApplyPrestate: prestate, ProtectedApplyTransitionRule: &fleet.ProtectedApplyTransitionRule{ProviderTargetState: "present", StateChange: "write"}}
	if _, err := buildCapacityPlan(inventory, "app", pool, request, ""); err == nil {
		t.Fatal("unsigned single-target protected plan was accepted")
	}
	if _, err := buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{ProtectedApplyPrestate: prestate}, "audit-key"); err == nil {
		t.Fatal("incomplete single-target protected plan was accepted")
	}
	plan, err := buildCapacityPlan(inventory, "app", pool, request, "audit-key")
	if err != nil {
		t.Fatal(err)
	}
	h := New(nil, nil, nil, nil, &config.Config{Profile: "production", AuditSigningKey: "audit-key"}, nil, nil, nil, nil, nil, nil)
	if plan.ProtectedApplyPrestate == nil || plan.ProtectedApplyTransitionRule == nil || !h.verifyCapacityPlan(plan) {
		t.Fatal("signed single-target plan lost its protected contract")
	}
	plan.ProtectedApplyPrestate.Spaces.Serial++
	if h.verifyCapacityPlan(plan) {
		t.Fatal("plan signature did not detect a single-target prestate change")
	}
}

func TestBuildCapacityPlanSignsWholeFleetPrestate(t *testing.T) {
	pool := fleet.NodePool{Size: "small", Min: 1, Desired: 1, Max: 2}
	inventory := &fleet.Inventory{Digest: "sha256:source", Document: &fleet.Document{Cluster: fleet.Cluster{Name: "tk-staging-nyc3"}}}
	counts := map[string]int{"digitalocean_database_cluster": 1, "digitalocean_droplet": 7, "digitalocean_firewall": 2, "digitalocean_loadbalancer": 1, "digitalocean_project": 1, "digitalocean_vpc": 1, "digitalocean_vpc_peering": 1}
	pre := &fleet.ProtectedFleetApplyPrestate{ProviderAccountUUID: "account", Spaces: fleet.ProtectedApplyStateSpaces{Bucket: "bucket", Key: "key", Lineage: "lineage", Serial: 24, VersionID: "version", RawSHA256: strings.Repeat("a", 64)}, ProviderInventorySHA256: strings.Repeat("b", 64), TopologyApprovalSHA256: strings.Repeat("c", 64)}
	rule := &fleet.ProtectedFleetApplyRule{StateChange: "write", ExpectedCounts: counts}
	request := fleet.PlanRequest{ProtectedFleetApplyPrestate: pre, ProtectedFleetApplyRule: rule}
	if _, err := buildCapacityPlan(inventory, "control", pool, request, ""); err == nil {
		t.Fatal("unsigned whole-fleet plan was accepted")
	}
	plan, err := buildCapacityPlan(inventory, "control", pool, request, "audit-key")
	if err != nil {
		t.Fatal(err)
	}
	if plan.ProtectedFleetApplyPrestate == nil || plan.ProtectedFleetApplyRule == nil || !New(nil, nil, nil, nil, &config.Config{Profile: "production", AuditSigningKey: "audit-key"}, nil, nil, nil, nil, nil, nil).verifyCapacityPlan(plan) {
		t.Fatal("signed whole-fleet plan lost its protected contract")
	}
	plan.ProtectedFleetApplyPrestate.TopologyApprovalSHA256 = strings.Repeat("d", 64)
	if New(nil, nil, nil, nil, &config.Config{Profile: "production", AuditSigningKey: "audit-key"}, nil, nil, nil, nil, nil, nil).verifyCapacityPlan(plan) {
		t.Fatal("plan signature did not detect a changed topology approval")
	}
}

func TestFleetGitHubRequiresAnAuthenticCapacityPlan(t *testing.T) {
	pool := fleet.NodePool{Size: "small", Min: 2, Desired: 2, Max: 8}
	inventory := &fleet.Inventory{Digest: "sha256:source", Document: &fleet.Document{Cluster: fleet.Cluster{Name: "production-nyc3"}}}
	plan, err := buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{Desired: intPointer(3)}, "audit-key")
	if err != nil {
		t.Fatal(err)
	}
	h := New(nil, nil, nil, nil, &config.Config{Profile: "production", AuditSigningKey: "audit-key"}, nil, nil, nil, nil, nil, nil)
	if !h.verifyCapacityPlan(plan) {
		t.Fatal("authentic signed plan was rejected")
	}
	plan.Proposed.Desired = 4
	if h.verifyCapacityPlan(plan) {
		t.Fatal("tampered plan was accepted")
	}
	plan, err = buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if h.verifyCapacityPlan(plan) {
		t.Fatal("unsigned plan was accepted in production")
	}
}

func TestFleetEnvironmentMatchesControlPlaneLane(t *testing.T) {
	if !fleetEnvironmentMatchesControlPlane("staging", "staging/nyc3", nil) {
		t.Fatal("matching staging fleet was rejected")
	}
	if fleetEnvironmentMatchesControlPlane("staging", "production/nyc3", nil) {
		t.Fatal("staging control plane accepted a production fleet root")
	}
	if fleetEnvironmentMatchesControlPlane("production", "staging/nyc3", nil) {
		t.Fatal("production control plane accepted a staging fleet root")
	}
	if !fleetEnvironmentMatchesControlPlane("development", "production/nyc3", nil) {
		t.Fatal("development control plane should retain local Fleet management compatibility")
	}
}

func intPointer(value int) *int { return &value }

func TestBuildCapacityPlanRejectsBlankSize(t *testing.T) {
	pool := fleet.NodePool{Size: "small", Min: 2, Desired: 2, Max: 8}
	inventory := &fleet.Inventory{Digest: "sha256:source", Document: &fleet.Document{Cluster: fleet.Cluster{Name: "production-nyc3"}}}
	if _, err := buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{Size: ""}, "audit-key"); err != nil {
		t.Fatalf("empty optional size should preserve current size: %v", err)
	}
	// HTTP request normalization rejects whitespace before it reaches this builder.
	if _, err := buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{Size: " "}, "audit-key"); err == nil {
		t.Fatal("blank VM size accepted")
	}
}

func TestUnsignedCapacityPlanDigestIncludesUnsignedWarning(t *testing.T) {
	pool := fleet.NodePool{Size: "small", Min: 2, Desired: 2, Max: 8}
	inventory := &fleet.Inventory{Digest: "sha256:source", Document: &fleet.Document{Cluster: fleet.Cluster{Name: "production-nyc3"}}}
	plan, err := buildCapacityPlan(inventory, "app", pool, fleet.PlanRequest{}, "")
	if err != nil {
		t.Fatal(err)
	}
	unsignedWarning := false
	for _, finding := range plan.Findings {
		if finding.Code == "fleet.plan.unsigned-development" {
			unsignedWarning = true
			break
		}
	}
	if !unsignedWarning {
		t.Fatalf("unsigned plan warning missing: %#v", plan.Findings)
	}
	canonical, err := canonicalCapacityPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	if plan.Digest != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("unsigned warning was not included in digest: %q", plan.Digest)
	}
}

func TestFleetInventoryRequiresReadScopeAndRedactsConfigPath(t *testing.T) {
	unconfigured, err := New(nil, nil, nil, nil, &config.Config{}, nil, nil, nil, nil, nil, nil).loadFleetInventory()
	if err != nil || unconfigured.Configured || unconfigured.Source != "" {
		t.Fatalf("unconfigured inventory = %#v, err=%v", unconfigured, err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "production-fleet.yaml")
	document := `apiVersion: norn.dev/fleet/v1
kind: Cluster
cluster: {name: production-nyc3, provider: digitalocean, region: nyc3}
nodePools:
  app:
    size: s-4vcpu-8gb
    min: 2
    desired: 2
    max: 8
    replacement: {strategy: blueGreen, requireCapacityHeadroom: true, requireReadiness: true}
`
	if err := os.WriteFile(path, []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	h := New(nil, nil, nil, nil, &config.Config{FleetConfig: path}, nil, nil, nil, nil, nil, nil)

	unauthorized := httptest.NewRecorder()
	h.FleetInventory(unauthorized, httptest.NewRequest(http.MethodGet, "/api/v1/fleet/node-pools", nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated inventory status=%d body=%s", unauthorized.Code, unauthorized.Body.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/fleet/node-pools", nil)
	req = WithAccessPrincipal(req, &AccessPrincipal{Scopes: []string{ScopeAPIRead}})
	rec := httptest.NewRecorder()
	h.FleetInventory(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("inventory status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), dir) || !strings.Contains(rec.Body.String(), `"source":"production-fleet.yaml"`) {
		t.Fatalf("inventory leaked configured path: %s", rec.Body.String())
	}
}

func TestFleetIngressInventoryDigestOnlyBindsSuccessfulConfiguration(t *testing.T) {
	snapshot := json.RawMessage(`{"cluster":"norn-staging","environment":"staging/nyc3","ingressNodes":[{"name":"ingress-01","privateIP":"10.43.0.21"},{"name":"ingress-02","privateIP":"10.43.0.22"}],"nodesFileSHA256":"` + strings.Repeat("a", 64) + `","schemaVersion":"norn.fleet-ingress-inventory/v1"}`)
	canonical, err := fleet.CanonicalIngressInventory(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(canonical)
	request := fleet.ReconciliationRequest{
		SchemaVersion: fleet.ReconciliationSchemaVersion, AttemptID: uuid.NewString(),
		Phase: "nodes_configured", Status: "succeeded", CommitSHA: strings.Repeat("a", 40),
		PlanSHA256: strings.Repeat("b", 64), EvidenceDigest: "sha256:" + strings.Repeat("c", 64),
		IngressInventoryDigest: "sha256:" + hex.EncodeToString(sum[:]), IngressInventory: snapshot,
	}
	if err := validateFleetReconciliationRequest(request); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []fleet.ReconciliationRequest{
		func() fleet.ReconciliationRequest { copy := request; copy.Phase = "readiness_verified"; return copy }(),
		func() fleet.ReconciliationRequest { copy := request; copy.Status = "failed"; return copy }(),
		func() fleet.ReconciliationRequest {
			copy := request
			copy.IngressInventoryDigest = "sha256:" + strings.Repeat("D", 64)
			return copy
		}(),
		func() fleet.ReconciliationRequest { copy := request; copy.IngressInventory = nil; return copy }(),
		func() fleet.ReconciliationRequest {
			copy := request
			copy.IngressInventory = json.RawMessage(strings.Replace(string(snapshot), "10.43.0.22", "10.43.0.23", 1))
			return copy
		}(),
	} {
		if err := validateFleetReconciliationRequest(invalid); err == nil {
			t.Fatalf("invalid inventory checkpoint accepted: %+v", invalid)
		}
	}
}

func TestWholeFleetCheckpointRequiresOneTerminalForm(t *testing.T) {
	ids := map[string][]string{}
	for _, kind := range []string{"digitalocean_database_cluster", "digitalocean_droplet",
		"digitalocean_firewall", "digitalocean_loadbalancer", "digitalocean_project",
		"digitalocean_vpc", "digitalocean_vpc_peering"} {
		ids[kind] = []string{}
	}
	ids["digitalocean_droplet"] = []string{"100"}
	post := &fleet.ObservedProtectedFleetApplyPoststate{
		ProviderAccountUUID: "work-account",
		Spaces: fleet.ProtectedApplyStateSpaces{
			Bucket: "norn-work-fleet-state", Key: "staging/nyc3/terraform.tfstate",
			Lineage: "11111111-1111-4111-8111-111111111111",
			Serial:  25, VersionID: "after", RawSHA256: strings.Repeat("a", 64),
		},
		ProviderInventorySHA256: strings.Repeat("b", 64),
		ResourceIDs:             ids,
	}
	request := fleet.ReconciliationRequest{
		SchemaVersion: fleet.ReconciliationSchemaVersion, AttemptID: uuid.NewString(),
		Phase: "postchange_verified", Status: "succeeded",
		CommitSHA: strings.Repeat("c", 40), PlanSHA256: strings.Repeat("d", 64),
		EvidenceDigest:                       "sha256:" + strings.Repeat("e", 64),
		ObservedProtectedFleetApplyPoststate: post,
		ProtectedFleetApplyTerminalDigest:    "sha256:" + strings.Repeat("f", 64),
	}
	if err := validateFleetReconciliationRequest(request); err != nil {
		t.Fatalf("whole-fleet checkpoint rejected: %v", err)
	}
	request.ObservedProtectedApplyPoststate = &fleet.ObservedProtectedApplyPoststate{}
	if err := validateFleetReconciliationRequest(request); err == nil {
		t.Fatal("mixed terminal forms accepted")
	}
	request.ObservedProtectedApplyPoststate = nil
	request.Status = "failed"
	if err := validateFleetReconciliationRequest(request); err == nil {
		t.Fatal("failed checkpoint carried terminal poststate")
	}
}

func TestFleetReconciliationRequestAndTransitionAreBoundAndOrdered(t *testing.T) {
	request := fleet.ReconciliationRequest{
		SchemaVersion: fleet.ReconciliationSchemaVersion,
		AttemptID:     uuid.NewString(),
		Phase:         "prechange_verified", Status: "succeeded",
		CommitSHA: strings.Repeat("a", 40), PlanSHA256: strings.Repeat("b", 64),
		StateSerial: 7, EvidenceDigest: "sha256:" + strings.Repeat("c", 64),
	}
	if err := validateFleetReconciliationRequest(request); err != nil {
		t.Fatal(err)
	}
	withoutAttempt := request
	withoutAttempt.AttemptID = ""
	if err := validateFleetReconciliationRequest(withoutAttempt); err == nil {
		t.Fatal("unbound reconciliation evidence was accepted")
	}
	plan := &model.Operation{Kind: "fleet.capacity-plan", Payload: map[string]interface{}{
		"action": "replace", "current": map[string]interface{}{"desired": 2}, "proposed": map[string]interface{}{"desired": 2},
	}}
	if err := validateFleetReconciliationTransition(plan, nil, request); err != nil {
		t.Fatal(err)
	}
	existing := []model.Operation{{Kind: "fleet.reconciliation", Status: model.OperationSucceeded, Payload: map[string]interface{}{
		"phase": request.Phase, "commitSha": request.CommitSHA, "planSha256": request.PlanSHA256,
	}}}
	next := request
	next.Phase = "provider_applying"
	next.StateSerial = 0
	if err := validateFleetReconciliationTransition(plan, existing, next); err != nil {
		t.Fatal(err)
	}
	next.Phase = "readiness_verified"
	if err := validateFleetReconciliationTransition(plan, existing, next); err == nil {
		t.Fatal("out-of-order readiness checkpoint accepted")
	}
	next = request
	next.CommitSHA = strings.Repeat("d", 40)
	if err := validateFleetReconciliationTransition(plan, existing, next); err == nil {
		t.Fatal("checkpoint binding change accepted")
	}
}

func TestFleetWorkloadEvidenceRequiresActiveCurrentAttemptLease(t *testing.T) {
	now := time.Now().UTC()
	attempt := fleet.RunnerAttempt{Status: "running", CurrentPhase: "provider_applying", HeartbeatExpiresAt: now.Add(time.Minute)}
	request := fleet.ReconciliationRequest{Phase: "provider_applying"}
	if err := validateActiveFleetAttemptEvidence(attempt, request, now); err != nil {
		t.Fatalf("active current attempt rejected: %v", err)
	}
	attempt.Status = "abandoned"
	if err := validateActiveFleetAttemptEvidence(attempt, request, now); err == nil {
		t.Fatal("abandoned attempt evidence accepted")
	}
	attempt.Status = "running"
	attempt.HeartbeatExpiresAt = now
	if err := validateActiveFleetAttemptEvidence(attempt, request, now); err == nil {
		t.Fatal("expired runner lease evidence accepted")
	}
	attempt.HeartbeatExpiresAt = now.Add(time.Minute)
	request.Phase = "infrastructure_applied"
	if err := validateActiveFleetAttemptEvidence(attempt, request, now); err == nil {
		t.Fatal("future phase evidence accepted")
	}
}

func TestFleetReconciliationCompleteRequiresDrainForReplacement(t *testing.T) {
	commit := strings.Repeat("a", 40)
	planSHA := strings.Repeat("b", 64)
	checkpoint := func(phase string) model.Operation {
		return model.Operation{Kind: "fleet.reconciliation", Status: model.OperationSucceeded, Payload: map[string]interface{}{
			"phase": phase, "commitSha": commit, "planSha256": planSHA,
		}}
	}
	existing := []model.Operation{
		checkpoint("prechange_verified"), checkpoint("provider_applying"), checkpoint("infrastructure_applied"),
		checkpoint("inventory_generated"), checkpoint("nodes_configured"), checkpoint("nodes_enrolled"), checkpoint("readiness_verified"),
	}
	request := fleet.ReconciliationRequest{Phase: "complete", Status: "succeeded", CommitSHA: commit, PlanSHA256: planSHA}
	replacePlan := &model.Operation{Payload: map[string]interface{}{"action": "replace"}}
	if err := validateFleetReconciliationTransition(replacePlan, existing, request); err == nil {
		t.Fatal("replacement completed before drain")
	}
	existing = append(existing, checkpoint("old_nodes_drained"))
	if err := validateFleetReconciliationTransition(replacePlan, existing, request); err != nil {
		t.Fatal(err)
	}
	scaleUpPlan := &model.Operation{Payload: map[string]interface{}{
		"action": "scale", "current": map[string]interface{}{"desired": 2}, "proposed": map[string]interface{}{"desired": 3},
	}}
	if err := validateFleetReconciliationTransition(scaleUpPlan, existing[2:7], request); err != nil {
		t.Fatalf("scale-up completion unexpectedly required drain: %v", err)
	}
}

func TestFleetRunnerReconciliationReadRequiresBoundAttemptAndFiltersRecords(t *testing.T) {
	owner := AccessPrincipal{Scopes: []string{ScopeFleetOperate}}
	if !fleetRunnerReconciliationReadNeedsAttemptID(owner) {
		t.Fatal("fleet:operate read was allowed without an attemptId")
	}
	if fleetRunnerReconciliationReadNeedsAttemptID(AccessPrincipal{Scopes: []string{ScopeAPIRead}}) {
		t.Fatal("api:read unexpectedly required an attemptId")
	}
	attemptID := uuid.NewString()
	otherID := uuid.NewString()
	operations := []model.Operation{
		{ID: "bound", Payload: map[string]interface{}{"attemptId": attemptID}},
		{ID: "other", Payload: map[string]interface{}{"attemptId": otherID}},
		{ID: "legacy", Payload: map[string]interface{}{"phase": "inventory_generated"}},
	}
	filtered := filterFleetReconciliationsForAttempt(operations, attemptID)
	if len(filtered) != 1 || filtered[0].ID != "bound" {
		t.Fatalf("runner reconciliation read leaked records: %#v", filtered)
	}
}

func TestFleetReconciliationIdempotencyIsPrincipalAndRequestBound(t *testing.T) {
	request := fleet.ReconciliationRequest{Phase: "inventory_generated", CommitSHA: strings.Repeat("a", 40)}
	planID := uuid.NewString()
	firstKey, digest := fleetReconciliationIdempotency(AccessPrincipal{Subject: "runner-one"}, planID, "retry", request)
	secondKey, _ := fleetReconciliationIdempotency(AccessPrincipal{Subject: "runner-two"}, planID, "retry", request)
	if firstKey == secondKey || digest == "" {
		t.Fatal("reconciliation idempotency was not bound")
	}
	op := &model.Operation{Kind: "fleet.reconciliation", Metadata: map[string]interface{}{"requestDigest": digest}}
	if !matchesFleetReconciliationRequest(op, digest) || matchesFleetReconciliationRequest(op, "sha256:other") {
		t.Fatal("reconciliation replay matching is incorrect")
	}
}
