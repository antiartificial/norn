package githubapp

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"norn/v2/api/fleet"
)

// Share only the encoded test fixture. Each client still reads and parses its
// own private file and signs requests against its own test server.
var testAppPEM = sync.OnceValues(func() ([]byte, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}), nil
})

func testClient(t *testing.T, handler http.Handler) *Client {
	t.Helper()
	encoded, err := testAppPEM()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(t.TempDir(), "github-app.pem")
	if err := os.WriteFile(keyPath, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := New(Config{
		AppID: "1234", InstallationID: 5678, PrivateKeyFile: keyPath,
		Repository: "acme/norn-fleet", DefaultBranch: "main",
		Environment:  "production",
		ConfigPath:   "environments/production/nyc3/cluster.yaml",
		PlanWorkflow: "plan.yml", ApplyWorkflow: "apply.yml", APIBaseURL: server.URL,
	}, server.Client())
	if err != nil {
		t.Fatal(err)
	}
	client.now = func() time.Time { return time.Unix(1_800_000_000, 0).UTC() }
	return client
}

func TestPrivateKeyRejectsSymlinkAndNonOwnerOnlyPermissions(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "key.pem")
	encoded := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "key-link.pem")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Client{cfg: Config{PrivateKeyFile: link}}).privateKey(); err == nil {
		t.Fatal("symlinked Fleet GitHub App key accepted")
	}
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Client{cfg: Config{PrivateKeyFile: path}}).privateKey(); err == nil {
		t.Fatal("group-readable Fleet GitHub App key accepted")
	}
}

func tokenResponse(w http.ResponseWriter, r *http.Request, permissions map[string]string) bool {
	if r.URL.Path != "/app/installations/5678/access_tokens" {
		return false
	}
	var claims jwt.MapClaims
	_, _, err := jwt.NewParser().ParseUnverified(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), &claims)
	if err != nil || claims["iss"] != "1234" {
		http.Error(w, "bad app jwt", http.StatusUnauthorized)
		return true
	}
	var request struct {
		Repositories []string          `json:"repositories"`
		Permissions  map[string]string `json:"permissions"`
	}
	_ = json.NewDecoder(r.Body).Decode(&request)
	if len(request.Repositories) != 1 || request.Repositories[0] != "norn-fleet" {
		http.Error(w, "repository token was not narrowed", http.StatusBadRequest)
		return true
	}
	if len(request.Permissions) != len(permissions) {
		http.Error(w, "permission token included an unexpected scope", http.StatusBadRequest)
		return true
	}
	for name, value := range permissions {
		if request.Permissions[name] != value {
			http.Error(w, "permission token was not narrowed", http.StatusBadRequest)
			return true
		}
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"token":"installation-token","expires_at":"2027-01-15T09:00:00Z"}`)
	return true
}

func TestStatusUsesRepositoryScopedShortLivedAuthentication(t *testing.T) {
	tokenRequests := 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/installations/5678/access_tokens" {
			tokenRequests++
		}
		if tokenResponse(w, r, map[string]string{"metadata": "read"}) {
			return
		}
		if r.URL.Path == "/repos/acme/norn-fleet" && r.Header.Get("Authorization") == "Bearer installation-token" {
			fmt.Fprint(w, `{"full_name":"acme/norn-fleet"}`)
			return
		}
		http.NotFound(w, r)
	}))
	status := client.Status(context.Background())
	if !status.Configured || !status.Connected || status.Repository != "acme/norn-fleet" || status.Environment != "production" {
		t.Fatalf("status = %#v", status)
	}
	if second := client.Status(context.Background()); !second.Connected || tokenRequests != 1 {
		t.Fatalf("status token was not safely reused: connected=%v requests=%d", second.Connected, tokenRequests)
	}
}

func TestCreatePullRequestBindsSourceDigestAndUsesDeterministicBranch(t *testing.T) {
	document := []byte(`apiVersion: norn.dev/fleet/v1
kind: Cluster
metadata:
  repository: acme/norn-fleet
cluster:
  name: production-nyc3
  provider: digitalocean
  region: nyc3
nodePools:
  app:
    size: s-4vcpu-8gb
    min: 2
    desired: 2
    max: 8
    replacement:
      strategy: blueGreen
      requireCapacityHeadroom: true
      requireReadiness: true
`)
	planID := "11111111-1111-4111-8111-111111111111"
	branch := "norn/plan-" + planID
	var updatedDesired int
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenResponse(w, r, map[string]string{"contents": "write", "pull_requests": "write"}) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/contents/"):
			fmt.Fprintf(w, `{"content":%q,"encoding":"base64","sha":"file-sha","size":%d}`, base64.StdEncoding.EncodeToString(document), len(document))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/git/ref/heads/main"):
			fmt.Fprint(w, `{"object":{"sha":"base-sha"}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/refs"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["ref"] != "refs/heads/"+branch || body["sha"] != "base-sha" {
				http.Error(w, "bad deterministic ref", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/contents/"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			decoded, _ := base64.StdEncoding.DecodeString(body["content"])
			parsed, _ := fleet.ParseAndValidate(decoded)
			updatedDesired = parsed.NodePools["app"].Desired
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls"):
			fmt.Fprint(w, `{"number":7,"html_url":"https://github.com/acme/norn-fleet/pull/7","state":"open"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	proposed := fleet.NodePool{Size: "s-4vcpu-8gb", Min: 2, Desired: 3, Max: 8, Replacement: fleet.Replacement{Strategy: "blueGreen", RequireCapacityHeadroom: true, RequireReadiness: true}}
	result, err := client.CreatePullRequest(context.Background(), planID, "sha256:plan", "app", "scale", proposed, fleet.Digest(document), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Number != 7 || result.Branch != branch || updatedDesired != 3 {
		t.Fatalf("result=%#v desired=%d", result, updatedDesired)
	}
	_, err = client.CreatePullRequest(context.Background(), planID, "sha256:plan", "app", "scale", proposed, "sha256:"+strings.Repeat("0", 64), nil, nil)
	if !errorsIs(err, ErrStalePlan) {
		t.Fatalf("stale plan error = %v", err)
	}
}

func TestCreatePullRequestNoDesiredChangeWritesImmutableReceipt(t *testing.T) {
	document := []byte(`apiVersion: norn.dev/fleet/v1
kind: Cluster
metadata:
  repository: acme/norn-fleet
cluster:
  name: production-nyc3
  provider: digitalocean
  region: nyc3
nodePools:
  app:
    size: s-4vcpu-8gb
    min: 2
    desired: 2
    max: 8
    replacement:
      strategy: blueGreen
      requireCapacityHeadroom: true
      requireReadiness: true
`)
	proposed := fleet.NodePool{Size: "s-4vcpu-8gb", Min: 2, Desired: 2, Max: 8, Replacement: fleet.Replacement{Strategy: "blueGreen", RequireCapacityHeadroom: true, RequireReadiness: true}}
	planDigest := "sha256:" + strings.Repeat("a", 64)
	sourceDigest := fleet.Digest(document)
	receipts := map[string][]byte{}
	branches := map[string]bool{}
	pulls := map[string]int{}
	var configWrites int
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenResponse(w, r, map[string]string{"contents": "write", "pull_requests": "write"}) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/contents/environments/production/nyc3/cluster.yaml"):
			fmt.Fprintf(w, `{"content":%q,"encoding":"base64","sha":"file-sha","size":%d}`, base64.StdEncoding.EncodeToString(document), len(document))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/contents/.norn/fleet-plan-receipts/"):
			content, ok := receipts[r.URL.Path]
			if !ok {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"content":%q,"encoding":"base64","sha":"receipt-sha","size":%d}`, base64.StdEncoding.EncodeToString(content), len(content))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/git/ref/heads/main"):
			fmt.Fprint(w, `{"object":{"sha":"base-sha"}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/refs"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			branch := strings.TrimPrefix(body["ref"], "refs/heads/")
			if branches[branch] {
				http.Error(w, "exists", http.StatusUnprocessableEntity)
				return
			}
			branches[branch] = true
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/contents/.norn/fleet-plan-receipts/"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if _, ok := body["sha"]; ok {
				http.Error(w, "new receipt must not send a source file SHA", http.StatusBadRequest)
				return
			}
			content, _ := base64.StdEncoding.DecodeString(body["content"])
			var receipt struct {
				SchemaVersion string         `json:"schemaVersion"`
				PlanID        string         `json:"planID"`
				PlanDigest    string         `json:"planDigest"`
				SourceDigest  string         `json:"sourceDigest"`
				Proposed      fleet.NodePool `json:"proposed"`
			}
			if err := json.Unmarshal(content, &receipt); err != nil || receipt.SchemaVersion != "norn.fleet-plan-review-receipt/v1" || receipt.PlanDigest != planDigest || receipt.SourceDigest != sourceDigest || !reflect.DeepEqual(receipt.Proposed, proposed) {
				http.Error(w, "invalid immutable receipt", http.StatusBadRequest)
				return
			}
			receipts[r.URL.Path] = content
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/contents/"):
			configWrites++
			http.Error(w, "no-op capacity plan must not rewrite the cluster", http.StatusBadRequest)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
			branch := strings.TrimPrefix(r.URL.Query().Get("head"), "acme:")
			if number := pulls[branch]; number > 0 {
				fmt.Fprintf(w, `[{"number":%d,"html_url":"https://github.com/acme/norn-fleet/pull/%d","state":"open","merged_at":null}]`, number, number)
			} else {
				fmt.Fprint(w, `[]`)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls"):
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			branch, _ := body["head"].(string)
			pulls[branch] = len(pulls) + 1
			fmt.Fprintf(w, `{"number":%d,"html_url":"https://github.com/acme/norn-fleet/pull/%d","state":"open"}`, pulls[branch], pulls[branch])
		default:
			http.NotFound(w, r)
		}
	}))
	firstPlanID := "33333333-3333-4333-8333-333333333333"
	secondPlanID := "44444444-4444-4444-8444-444444444444"
	first, err := client.CreatePullRequest(context.Background(), firstPlanID, planDigest, "app", "scale", proposed, sourceDigest, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreatePullRequest(context.Background(), firstPlanID, planDigest, "app", "scale", proposed, sourceDigest, nil, nil); err != nil {
		t.Fatalf("durable reuse of same no-op plan failed: %v", err)
	}
	second, err := client.CreatePullRequest(context.Background(), secondPlanID, planDigest, "app", "scale", proposed, sourceDigest, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Number == second.Number || len(receipts) != 2 || configWrites != 0 {
		t.Fatalf("receipt PRs=%#v/%#v receipts=%d configWrites=%d", first, second, len(receipts), configWrites)
	}
	if _, err := client.CreatePullRequest(context.Background(), "55555555-5555-4555-8555-555555555555", planDigest, "app", "scale", proposed, "sha256:"+strings.Repeat("0", 64), nil, nil); !errorsIs(err, ErrStalePlan) {
		t.Fatalf("no-op stale source error = %v", err)
	}
	if len(receipts) != 2 {
		t.Fatalf("stale no-op plan wrote a receipt")
	}
}

func TestPlanReviewReceiptBindsExplicitTemporaryRunnerSSH(t *testing.T) {
	planID := "66666666-6666-4666-8666-666666666666"
	planDigest := "sha256:" + strings.Repeat("a", 64)
	sourceDigest := "sha256:" + strings.Repeat("b", 64)
	value := false
	_, encoded, err := planReviewReceipt(planID, planDigest, sourceDigest, "control", "reconcile", fleet.NodePool{Desired: 3}, &value, nil)
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		TemporaryRunnerSSH *bool `json:"temporaryRunnerSSH"`
	}
	if err := json.Unmarshal(encoded, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.TemporaryRunnerSSH == nil || *receipt.TemporaryRunnerSSH {
		t.Fatalf("receipt did not bind explicit false: %s", encoded)
	}
	_, defaultEncoded, err := planReviewReceipt(planID, planDigest, sourceDigest, "control", "reconcile", fleet.NodePool{Desired: 3}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt.TemporaryRunnerSSH = nil
	if err := json.Unmarshal(defaultEncoded, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.TemporaryRunnerSSH == nil || *receipt.TemporaryRunnerSSH {
		t.Fatalf("default receipt did not explicitly bind false: %s", defaultEncoded)
	}
	value = true
	_, enabledEncoded, err := planReviewReceipt(planID, planDigest, sourceDigest, "control", "reconcile", fleet.NodePool{Desired: 3}, &value, nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt.TemporaryRunnerSSH = nil
	if err := json.Unmarshal(enabledEncoded, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.TemporaryRunnerSSH == nil || !*receipt.TemporaryRunnerSSH {
		t.Fatalf("explicit true was not retained: %s", enabledEncoded)
	}
}

func TestPlanReviewReceiptV2BindsSignedProtectedCapacityPlan(t *testing.T) {
	const planID = "77777777-7777-4777-8777-777777777777"
	planDigest := "sha256:" + strings.Repeat("a", 64)
	sourceDigest := "sha256:" + strings.Repeat("b", 64)
	proposed := fleet.NodePool{Desired: 3}
	prestate := &fleet.ProtectedApplyPrestate{
		ProviderAccountUUID: "account",
		ProviderTargetID:    "target",
		ProviderTargetState: "present",
		Spaces: fleet.ProtectedApplyStateSpaces{
			Bucket: "bucket", Key: "state/key", Lineage: "lineage", Serial: 4, VersionID: "version", RawSHA256: strings.Repeat("c", 64),
		},
	}
	rule := &fleet.ProtectedApplyTransitionRule{ProviderTargetState: "present", StateChange: "write"}
	plan := &fleet.CapacityPlan{
		ID: planID, Digest: planDigest, Signature: "hmac-sha256:" + strings.Repeat("d", 64), SourceDigest: sourceDigest,
		Pool: "control", Action: "reconcile", Proposed: proposed, ProtectedApplyPrestate: prestate, ProtectedApplyTransitionRule: rule,
	}
	_, encoded, err := planReviewReceipt(planID, planDigest, sourceDigest, "control", "reconcile", proposed, nil, plan)
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		SchemaVersion                string                             `json:"schemaVersion"`
		PlanDigest                   string                             `json:"planDigest"`
		PlanSignature                string                             `json:"planSignature"`
		ProtectedApplyPrestate       fleet.ProtectedApplyPrestate       `json:"protectedApplyPrestate"`
		ProtectedApplyTransitionRule fleet.ProtectedApplyTransitionRule `json:"protectedApplyTransitionRule"`
	}
	if err := json.Unmarshal(encoded, &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.SchemaVersion != "norn.fleet-plan-review-receipt/v2" || receipt.PlanDigest != plan.Digest || receipt.PlanSignature != plan.Signature || !reflect.DeepEqual(receipt.ProtectedApplyPrestate, *prestate) || !reflect.DeepEqual(receipt.ProtectedApplyTransitionRule, *rule) {
		t.Fatalf("receipt does not bind the signed protected capacity plan: %s", encoded)
	}
	tampered := *plan
	tampered.ProtectedApplyPrestate = &fleet.ProtectedApplyPrestate{ProviderAccountUUID: prestate.ProviderAccountUUID, ProviderTargetID: "other-target", ProviderTargetState: prestate.ProviderTargetState, Spaces: prestate.Spaces}
	_, tamperedEncoded, err := planReviewReceipt(planID, planDigest, sourceDigest, "control", "reconcile", proposed, nil, &tampered)
	if err != nil || bytes.Equal(encoded, tamperedEncoded) {
		t.Fatalf("protected field change did not change the receipt: %v", err)
	}
}

func TestWholeFleetPlanReviewReceiptBindsSignedTopology(t *testing.T) {
	planID := "88888888-8888-4888-8888-888888888888"
	digest := "sha256:" + strings.Repeat("a", 64)
	source := "sha256:" + strings.Repeat("b", 64)
	pre := &fleet.ProtectedFleetApplyPrestate{
		ProviderAccountUUID:     "work-account",
		Spaces:                  fleet.ProtectedApplyStateSpaces{Bucket: "bucket", Key: "state", Lineage: "lineage", Serial: 24, VersionID: "old", RawSHA256: strings.Repeat("c", 64)},
		ProviderInventorySHA256: strings.Repeat("d", 64),
		TopologyApprovalSHA256:  strings.Repeat("e", 64),
	}
	rule := &fleet.ProtectedFleetApplyRule{StateChange: "write", ExpectedCounts: map[string]int{
		"digitalocean_database_cluster": 1, "digitalocean_droplet": 7,
		"digitalocean_firewall": 0, "digitalocean_loadbalancer": 0,
		"digitalocean_project": 0, "digitalocean_vpc": 0,
		"digitalocean_vpc_peering": 0,
	}}
	plan := &fleet.CapacityPlan{ID: planID, Digest: digest, Signature: "hmac-sha256:" + strings.Repeat("f", 64),
		SourceDigest: source, Pool: "control", Action: "reconcile",
		ProtectedFleetApplyPrestate: pre, ProtectedFleetApplyRule: rule}
	if !protectedPlanReviewReceipt(plan) {
		t.Fatal("whole-fleet plan was not classified as protected")
	}
	path, encoded, err := planReviewReceipt(planID, digest, source, "control", "reconcile", plan.Proposed, nil, plan)
	if err != nil || path != ".norn/fleet-plan-receipts/"+planID+".json" {
		t.Fatalf("whole-fleet receipt failed: %q %v", path, err)
	}
	var receipt struct {
		SchemaVersion     string                            `json:"schemaVersion"`
		PlanDigest        string                            `json:"planDigest"`
		ProtectedPrestate fleet.ProtectedFleetApplyPrestate `json:"protectedFleetApplyPrestate"`
		ProtectedRule     fleet.ProtectedFleetApplyRule     `json:"protectedFleetApplyRule"`
	}
	if err := json.Unmarshal(encoded, &receipt); err != nil || receipt.SchemaVersion != "norn.fleet-plan-review-receipt/v3" || receipt.PlanDigest != digest || !reflect.DeepEqual(receipt.ProtectedPrestate, *pre) || !reflect.DeepEqual(receipt.ProtectedRule, *rule) {
		t.Fatalf("whole-fleet receipt does not bind reviewed plan: %v", err)
	}
	tampered := *plan
	tampered.ProtectedApplyPrestate = &fleet.ProtectedApplyPrestate{}
	if _, _, err := planReviewReceipt(planID, digest, source, "control", "reconcile", plan.Proposed, nil, &tampered); err == nil {
		t.Fatal("mixed terminal forms were accepted")
	}
}

func TestCreatePullRequestWritesV2ReceiptWithTopologyChange(t *testing.T) {
	document := []byte("apiVersion: norn.dev/fleet/v1\nkind: Cluster\nmetadata:\n  repository: acme/norn-fleet\n  environment: production\ncluster:\n  name: production-nyc3\n  provider: digitalocean\n  region: nyc3\nnodePools:\n  control:\n    size: s-4vcpu-8gb\n    min: 2\n    desired: 2\n    max: 3\n    replacement:\n      strategy: blueGreen\n      requireCapacityHeadroom: true\n      requireReadiness: true\n")
	parsed, report := fleet.ParseAndValidate(document)
	if parsed == nil || report == nil || !report.Valid {
		t.Fatal("test fleet document invalid")
	}
	const planID = "88888888-8888-4888-8888-888888888888"
	proposed := parsed.NodePools["control"]
	proposed.Desired = 3
	plan := &fleet.CapacityPlan{
		ID: planID, Digest: "sha256:" + strings.Repeat("a", 64), Signature: "hmac-sha256:" + strings.Repeat("b", 64), SourceDigest: fleet.Digest(document),
		Pool: "control", Action: "scale", Proposed: proposed,
		ProtectedApplyPrestate:       &fleet.ProtectedApplyPrestate{ProviderAccountUUID: "account", ProviderTargetID: "target", ProviderTargetState: "present", Spaces: fleet.ProtectedApplyStateSpaces{Bucket: "bucket", Key: "state/key", Lineage: "lineage", Serial: 4, VersionID: "version", RawSHA256: strings.Repeat("c", 64)}},
		ProtectedApplyTransitionRule: &fleet.ProtectedApplyTransitionRule{ProviderTargetState: "present", StateChange: "write"},
	}
	var configWrites, receiptWrites int
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenResponse(w, r, map[string]string{"contents": "write", "pull_requests": "write"}) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/contents/environments/production/nyc3/cluster.yaml"):
			fmt.Fprintf(w, `{"content":%q,"encoding":"base64","sha":"file-sha","size":%d}`, base64.StdEncoding.EncodeToString(document), len(document))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/git/ref/heads/main"):
			fmt.Fprint(w, `{"object":{"sha":"base-sha"}}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git/refs"):
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/contents/environments/production/nyc3/cluster.yaml"):
			configWrites++
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			updated, _ := base64.StdEncoding.DecodeString(body["content"])
			got, gotReport := fleet.ParseAndValidate(updated)
			if got == nil || gotReport == nil || !gotReport.Valid || got.NodePools["control"].Desired != proposed.Desired {
				http.Error(w, "changed topology missing", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/contents/.norn/fleet-plan-receipts/"):
			receiptWrites++
			if configWrites != 1 {
				http.Error(w, "receipt preceded topology change", http.StatusBadRequest)
				return
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			encoded, _ := base64.StdEncoding.DecodeString(body["content"])
			var receipt struct {
				SchemaVersion string `json:"schemaVersion"`
				PlanDigest    string `json:"planDigest"`
				PlanSignature string `json:"planSignature"`
			}
			if err := json.Unmarshal(encoded, &receipt); err != nil || receipt.SchemaVersion != "norn.fleet-plan-review-receipt/v2" || receipt.PlanDigest != plan.Digest || receipt.PlanSignature != plan.Signature {
				http.Error(w, "protected receipt missing", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pulls"):
			fmt.Fprint(w, `{"number":7,"html_url":"https://github.com/acme/norn-fleet/pull/7","state":"open"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	if _, err := client.CreatePullRequest(context.Background(), plan.ID, plan.Digest, plan.Pool, plan.Action, plan.Proposed, plan.SourceDigest, nil, plan); err != nil {
		t.Fatal(err)
	}
	if configWrites != 1 || receiptWrites != 1 {
		t.Fatalf("topology writes=%d receipt writes=%d", configWrites, receiptWrites)
	}
}

func TestDispatchDiscoversMergedReviewAndBoundPlanArtifact(t *testing.T) {
	planID := "22222222-2222-4222-8222-222222222222"
	planSHA := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	nonce := strings.Repeat("c", 64)
	var archive bytes.Buffer
	zipWriter := zip.NewWriter(&archive)
	entry, _ := zipWriter.Create("fleet-plan.sha256")
	_, _ = entry.Write([]byte(planSHA + "\n"))
	_ = zipWriter.Close()
	var dispatched map[string]any
	var pullVersion, planVersion, planEvent string
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs"):
			fmt.Fprint(w, `{"workflow_runs":[]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
			fmt.Fprint(w, `[{"number":8,"html_url":"https://github.com/acme/norn-fleet/pull/8","state":"closed","merged_at":"2027-01-15T08:00:00Z"}]`)
		case r.URL.Path == "/repos/acme/norn-fleet/pulls/8":
			pullVersion = r.Header.Get("X-GitHub-Api-Version")
			if pullVersion != pullMergeCommitAPIVersion {
				fmt.Fprint(w, `{"merged_at":"2027-01-15T08:00:00Z"}`)
				return
			}
			fmt.Fprintf(w, `{"merge_commit_sha":%q,"merged_at":"2027-01-15T08:00:00Z"}`, headSHA)
		case strings.Contains(r.URL.Path, "/actions/workflows/plan.yml/runs"):
			planVersion = r.Header.Get("X-GitHub-Api-Version")
			planEvent = r.URL.Query().Get("event")
			fmt.Fprintf(w, `{"workflow_runs":[{"id":91,"head_sha":%q,"status":"completed","conclusion":"success"}]}`, headSHA)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/91/artifacts":
			fmt.Fprint(w, `{"artifacts":[{"id":92,"name":"fleet-plan-production-nyc3-91","expired":false}]}`)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/artifacts/92/zip":
			_, _ = w.Write(archive.Bytes())
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/dispatches"):
			_ = json.NewDecoder(r.Body).Decode(&dispatched)
			fmt.Fprint(w, `{"workflow_run_id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93"}`)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93":
			fmt.Fprintf(w, `{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
		default:
			http.NotFound(w, r)
		}
	}))
	approved, err := client.ResolveApprovedPlan(context.Background(), planID, "production/nyc3")
	if err != nil {
		t.Fatal(err)
	}
	if pullVersion != pullMergeCommitAPIVersion || planVersion != apiVersion || planEvent != "push" {
		t.Fatalf("GitHub plan provenance: pullVersion=%q planVersion=%q event=%q", pullVersion, planVersion, planEvent)
	}
	result, err := client.DispatchBoundPlan(context.Background(), planID, "production/nyc3", true, approved, nonce)
	if err != nil {
		t.Fatal(err)
	}
	inputs := dispatched["inputs"].(map[string]any)
	if result.RunID != 93 || result.ApprovedHeadSHA != headSHA || inputs["environment"] != "production" || inputs["fleet_environment"] != "production/nyc3" || inputs["plan_run_id"] != "91" || inputs["plan_sha256"] != planSHA || inputs["norn_plan_id"] != planID || inputs["allow_destructive"] != "true" || inputs["dispatch_nonce"] != nonce || dispatched["return_run_details"] != true {
		t.Fatalf("result=%#v dispatch=%#v", result, dispatched)
	}
}

func TestPilotDispatchResolvesMergedManualPlanArtifact(t *testing.T) {
	planID := "32323232-3232-4232-8232-323232323232"
	planSHA := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	const pilotRunID = "pilot261006c"
	var archive bytes.Buffer
	zipWriter := zip.NewWriter(&archive)
	entry, _ := zipWriter.Create("fleet-plan.sha256")
	_, _ = entry.Write([]byte(planSHA + "\n"))
	entry, _ = zipWriter.Create("pilot-run-id.txt")
	_, _ = entry.Write([]byte(pilotRunID + "\n"))
	_ = zipWriter.Close()
	var planRunQuery url.Values
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
			fmt.Fprintf(w, `[{"number":8,"html_url":"https://github.com/acme/norn-fleet/pull/8","state":"closed","merged_at":"2026-10-10T05:34:34Z","head":{"ref":%q,"sha":%q},"base":{"ref":"main"}}]`, "norn/plan-"+planID, strings.Repeat("c", 40))
		case r.URL.Path == "/repos/acme/norn-fleet/pulls/8":
			fmt.Fprintf(w, `{"merge_commit_sha":%q,"merged_at":"2026-10-10T05:34:34Z"}`, headSHA)
		case strings.Contains(r.URL.Path, "/actions/workflows/plan.yml/runs"):
			planRunQuery = r.URL.Query()
			fmt.Fprintf(w, `{"workflow_runs":[{"id":91,"head_sha":%q,"status":"completed","conclusion":"success"}]}`, headSHA)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/91/artifacts":
			fmt.Fprint(w, `{"artifacts":[{"id":92,"name":"fleet-plan-disposable-fleet-nyc3-91","expired":false}]}`)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/artifacts/92/zip":
			_, _ = w.Write(archive.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	client.cfg.PilotRunID = pilotRunID
	client.cfg.ConfigPath = "environments/disposable/fleet/nyc3/cluster.yaml"

	approved, err := client.ResolveApprovedPlan(context.Background(), planID, "disposable/fleet/nyc3")
	if err != nil {
		t.Fatal(err)
	}
	if approved.PlanRunID != 91 || approved.PlanSHA != planSHA || approved.ApprovedHeadSHA != headSHA || approved.PilotRunID != pilotRunID {
		t.Fatalf("resolved pilot plan = %#v", approved)
	}
	if got := planRunQuery.Get("event"); got != "workflow_dispatch" {
		t.Fatalf("pilot resolver selected event %q for the merged-main plan run", got)
	}
	if planRunQuery.Get("per_page") != "25" || planRunQuery.Get("page") != "1" {
		t.Fatalf("pilot resolver requested an unbounded plan-run page: %v", planRunQuery)
	}
}

func TestPilotDispatchFindsMergedPlanOnSecondBoundedPage(t *testing.T) {
	planID := "43434343-4343-4434-8434-434343434343"
	headSHA := strings.Repeat("b", 40)
	planSHA := strings.Repeat("a", 64)
	const pilotRunID = "pilot261012a"
	var archive bytes.Buffer
	zipWriter := zip.NewWriter(&archive)
	entry, _ := zipWriter.Create("fleet-plan.sha256")
	_, _ = entry.Write([]byte(planSHA + "\n"))
	entry, _ = zipWriter.Create("pilot-run-id.txt")
	_, _ = entry.Write([]byte(pilotRunID + "\n"))
	_ = zipWriter.Close()
	var pages []string
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls"):
			fmt.Fprint(w, `[{"number":8,"html_url":"https://github.com/acme/norn-fleet/pull/8","state":"closed","merged_at":"2026-10-13T23:39:30Z"}]`)
		case r.URL.Path == "/repos/acme/norn-fleet/pulls/8":
			fmt.Fprintf(w, `{"merge_commit_sha":%q,"merged_at":"2026-10-13T23:39:30Z"}`, headSHA)
		case strings.Contains(r.URL.Path, "/actions/workflows/plan.yml/runs"):
			if r.URL.Query().Get("event") != "workflow_dispatch" {
				http.Error(w, "pilot plan must be manually dispatched", http.StatusBadRequest)
				return
			}
			if r.URL.Query().Get("per_page") != "25" {
				http.Error(w, "plan page is too large", http.StatusBadRequest)
				return
			}
			page := r.URL.Query().Get("page")
			pages = append(pages, page)
			if page == "1" {
				runs := make([]map[string]any, 25)
				for index := range runs {
					runs[index] = map[string]any{"id": index + 1, "head_sha": strings.Repeat("c", 40), "status": "completed", "conclusion": "success"}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"workflow_runs": runs})
			} else if page == "2" {
				fmt.Fprintf(w, `{"workflow_runs":[{"id":91,"head_sha":%q,"status":"completed","conclusion":"success"}]}`, headSHA)
			} else {
				http.Error(w, "unexpected plan page", http.StatusBadRequest)
			}
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/91/artifacts":
			fmt.Fprint(w, `{"artifacts":[{"id":92,"name":"fleet-plan-disposable-fleet-nyc3-91","expired":false}]}`)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/artifacts/92/zip":
			_, _ = w.Write(archive.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	client.cfg.PilotRunID = pilotRunID
	client.cfg.ConfigPath = "environments/disposable/fleet/nyc3/cluster.yaml"
	approved, err := client.ResolveApprovedPlan(context.Background(), planID, "disposable/fleet/nyc3")
	if err != nil {
		t.Fatal(err)
	}
	if approved.PlanRunID != 91 || approved.PlanSHA != planSHA || !reflect.DeepEqual(pages, []string{"1", "2"}) {
		t.Fatalf("approved=%#v pages=%v", approved, pages)
	}
}

func TestRecoverBoundPlanDoesNotRecoverCancelledHashMatchedRun(t *testing.T) {
	planID := "77777777-7777-4777-8777-777777777777"
	nonce := strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte(nonce))
	nonceHash := hex.EncodeToString(sum[:])
	headSHA := strings.Repeat("b", 40)
	approved := &Dispatch{PlanRunID: 91, PlanSHA: strings.Repeat("c", 64), ApprovedHeadSHA: headSHA}
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "read"}) {
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs"):
			fmt.Fprint(w, `{"workflow_runs":[{"id":93}]}`)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93":
			fmt.Fprintf(w, `{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"status":"completed","conclusion":"cancelled","actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
		default:
			http.NotFound(w, r)
		}
	}))
	client.pause = func(time.Duration) {}
	result, err := client.RecoverBoundPlan(context.Background(), planID, "production/nyc3", approved, nonceHash)
	if !errors.Is(err, ErrDispatchAmbiguous) || result != nil {
		t.Fatalf("cancelled run was accepted as recovered: result=%#v err=%v", result, err)
	}
}

func TestExternalMacDispatchCarriesAndPinsPilotRunID(t *testing.T) {
	planID := "25252525-2525-4252-8252-252525252525"
	planSHA := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	nonce := strings.Repeat("c", 64)
	pilotRunID := "pilot20260907"
	var dispatched map[string]any
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs"):
			fmt.Fprint(w, `{"workflow_runs":[]}`)
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/dispatches"):
			_ = json.NewDecoder(r.Body).Decode(&dispatched)
			fmt.Fprint(w, `{"workflow_run_id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93"}`)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93":
			fmt.Fprintf(w, `{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, applyRunDisplayTitle("disposable/external-mac/nyc3", pilotRunID, planID, nonce))
		default:
			http.NotFound(w, r)
		}
	}))
	client.cfg.PilotRunID = pilotRunID
	client.cfg.ConfigPath = "environments/disposable/external-mac/nyc3/cluster.yaml"
	approved := &Dispatch{PlanRunID: 91, PlanSHA: planSHA, ApprovedHeadSHA: headSHA, PilotRunID: pilotRunID}
	result, err := client.DispatchBoundPlan(context.Background(), planID, "disposable/external-mac/nyc3", false, approved, nonce)
	if err != nil {
		t.Fatal(err)
	}
	inputs := dispatched["inputs"].(map[string]any)
	if result.PilotRunID != pilotRunID || inputs["pilot_run_id"] != pilotRunID || inputs["fleet_environment"] != "disposable/external-mac/nyc3" {
		t.Fatalf("result=%#v dispatch=%#v", result, dispatched)
	}

	approved.PilotRunID = "pilot20260908"
	if _, err := client.DispatchBoundPlan(context.Background(), planID, "disposable/external-mac/nyc3", false, approved, nonce); err == nil {
		t.Fatal("dispatch accepted a pilot run different from the durable approved binding")
	}
}

func TestExternalMacRerunRequiresTerminalFailureAndObservedAttemptIncrement(t *testing.T) {
	planID := "26262626-2626-4262-8262-262626262626"
	planSHA := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	nonce := strings.Repeat("c", 64)
	nonceSum := sha256.Sum256([]byte(nonce))
	nonceHash := hex.EncodeToString(nonceSum[:])
	pilotRunID := "pilot20260907"
	postCount, getCount := 0, 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		if r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93" {
			getCount++
			attempt := 1
			status, conclusion := "completed", "failure"
			if postCount > 0 {
				attempt, status, conclusion = 2, "queued", ""
			}
			fmt.Fprintf(w, `{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"status":%q,"conclusion":%q,"run_attempt":%d,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, applyRunDisplayTitle("disposable/external-mac/nyc3", pilotRunID, planID, nonce), status, conclusion, attempt)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93/rerun" {
			postCount++
			w.WriteHeader(http.StatusCreated)
			return
		}
		http.NotFound(w, r)
	}))
	client.cfg.PilotRunID = pilotRunID
	client.cfg.ConfigPath = "environments/disposable/external-mac/nyc3/cluster.yaml"
	approved := &Dispatch{PlanRunID: 91, PlanSHA: planSHA, ApprovedHeadSHA: headSHA, PilotRunID: pilotRunID}
	result, err := client.RerunBoundExternalMacPlan(context.Background(), planID, "disposable/external-mac/nyc3", false, approved, nonceHash, strings.Repeat("d", 64), 93, 1)
	if err != nil || result.RunAttempt != 2 || postCount != 1 || getCount < 2 {
		t.Fatalf("rerun result=%#v err=%v post=%d get=%d", result, err, postCount, getCount)
	}
}

func TestExternalMacRerunNeverPostsForNonterminalOrWrongAttempt(t *testing.T) {
	planID := "27272727-2727-4272-8272-272727272727"
	planSHA := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	nonce := strings.Repeat("c", 64)
	pilotRunID := "pilot20260907"
	nonceSum := sha256.Sum256([]byte(nonce))
	nonceHash := hex.EncodeToString(nonceSum[:])
	postCount := 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		if r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93" {
			fmt.Fprintf(w, `{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"status":"in_progress","conclusion":"","run_attempt":1,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, applyRunDisplayTitle("disposable/external-mac/nyc3", pilotRunID, planID, nonce))
			return
		}
		if r.Method == http.MethodPost {
			postCount++
			w.WriteHeader(http.StatusCreated)
			return
		}
		http.NotFound(w, r)
	}))
	client.cfg.PilotRunID = pilotRunID
	client.cfg.ConfigPath = "environments/disposable/external-mac/nyc3/cluster.yaml"
	approved := &Dispatch{PlanRunID: 91, PlanSHA: planSHA, ApprovedHeadSHA: headSHA, PilotRunID: client.cfg.PilotRunID}
	if _, err := client.RerunBoundExternalMacPlan(context.Background(), planID, "disposable/external-mac/nyc3", false, approved, nonceHash, strings.Repeat("d", 64), 93, 1); !errors.Is(err, ErrRerunIneligible) || postCount != 0 {
		t.Fatalf("nonterminal rerun err=%v post=%d", err, postCount)
	}
}

func TestExternalMacRerunTreatsSkippedGenerationAsAmbiguous(t *testing.T) {
	planID := "28282828-2828-4282-8282-282828282828"
	planSHA := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	nonce := strings.Repeat("c", 64)
	pilotRunID := "pilot20260907"
	nonceSum := sha256.Sum256([]byte(nonce))
	nonceHash := hex.EncodeToString(nonceSum[:])
	postCount := 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		if r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93" {
			attempt := 1
			status, conclusion := "completed", "failure"
			if postCount > 0 {
				// A manual/out-of-band rerun advanced the run by more than the
				// generation Norn submitted.  It must not be adopted.
				attempt, status, conclusion = 3, "queued", ""
			}
			fmt.Fprintf(w, `{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"status":%q,"conclusion":%q,"run_attempt":%d,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, applyRunDisplayTitle("disposable/external-mac/nyc3", pilotRunID, planID, nonce), status, conclusion, attempt)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93/rerun" {
			postCount++
			w.WriteHeader(http.StatusCreated)
			return
		}
		http.NotFound(w, r)
	}))
	client.cfg.PilotRunID = pilotRunID
	client.cfg.ConfigPath = "environments/disposable/external-mac/nyc3/cluster.yaml"
	approved := &Dispatch{PlanRunID: 91, PlanSHA: planSHA, ApprovedHeadSHA: headSHA, PilotRunID: client.cfg.PilotRunID}
	if _, err := client.RerunBoundExternalMacPlan(context.Background(), planID, "disposable/external-mac/nyc3", false, approved, nonceHash, strings.Repeat("d", 64), 93, 1); !errors.Is(err, ErrDispatchAmbiguous) || postCount != 1 {
		t.Fatalf("skipped-generation rerun err=%v post=%d", err, postCount)
	}
}

func TestFindApplyRunRequiresFullBoundWorkflowIdentity(t *testing.T) {
	planID := "33333333-3333-4333-8333-333333333333"
	nonce := strings.Repeat("d", 64)
	headSHA := strings.Repeat("e", 40)
	approved := &Dispatch{PlanRunID: 91, PlanSHA: strings.Repeat("f", 64), ApprovedHeadSHA: headSHA}
	title := applyRunDisplayTitle("production/nyc3", "", planID, nonce)
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs") {
			fmt.Fprintf(w, `{"workflow_runs":[{"id":99,"html_url":"https://github.com/acme/norn-fleet/actions/runs/99","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml","name":%q,"display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}]}`, headSHA, title, title)
			return
		}
		if r.URL.Path == "/repos/acme/norn-fleet/actions/runs/99" {
			fmt.Fprintf(w, `{"id":99,"html_url":"https://github.com/acme/norn-fleet/actions/runs/99","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml","name":%q,"display_title":%q,"inputs":null,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, title, title)
			return
		}
		http.NotFound(w, r)
	}))
	run, err := client.findApplyRun(context.Background(), "installation-token", planID, "production/nyc3", approved, nonce, "norn[bot]")
	if err != nil || run == nil || run.RunID != 99 {
		t.Fatalf("environment-bound apply run = %#v, %v", run, err)
	}
}

func TestFindApplyRunFetchesOnlyLocallyMatchedRuns(t *testing.T) {
	planID := "34343434-3434-4434-8434-343434343434"
	nonce := strings.Repeat("d", 64)
	headSHA := strings.Repeat("e", 40)
	approved := &Dispatch{PlanRunID: 91, PlanSHA: strings.Repeat("f", 64), ApprovedHeadSHA: headSHA}
	const matchedRunID = 199
	getCount := 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs") {
			if r.URL.Query().Get("per_page") != "25" {
				t.Fatal("apply run listing must use bounded pages")
			}
			page, err := strconv.Atoi(r.URL.Query().Get("page"))
			if err != nil || page < 1 || page > 4 {
				t.Fatal("apply run page differs")
			}
			start := 100 + (page-1)*25
			end := start + 25
			var body strings.Builder
			body.WriteString(`{"workflow_runs":[`)
			for id := start; id < end; id++ {
				if id > start {
					body.WriteByte(',')
				}
				listedNonce := strings.Repeat("a", 64)
				if id == matchedRunID {
					listedNonce = nonce
				}
				fmt.Fprintf(&body, `{"id":%d,"html_url":"https://github.com/acme/norn-fleet/actions/runs/%d","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}`, id, id, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+listedNonce)
			}
			body.WriteString(`]}`)
			fmt.Fprint(w, body.String())
			return
		}
		if r.URL.Path == "/repos/acme/norn-fleet/actions/runs/199" {
			getCount++
			fmt.Fprintf(w, `{"id":199,"html_url":"https://github.com/acme/norn-fleet/actions/runs/199","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
			return
		}
		t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
	}))
	run, err := client.findApplyRun(context.Background(), "installation-token", planID, "production/nyc3", approved, nonce, "norn[bot]")
	if err != nil || run == nil || run.RunID != matchedRunID || getCount != 1 {
		t.Fatalf("run=%#v err=%v fetched=%d", run, err, getCount)
	}
}

func TestReconcileObservedPilotApplyRejectsChangedBindingAndEffects(t *testing.T) {
	if err := verifyObservedPilotApplyInputs(nil); err != nil {
		t.Fatalf("GitHub REST inputs:null must defer to the exact step and nonce evidence: %v", err)
	}
	inputs := map[string]string{
		"fleet_environment": "disposable/fleet/nyc3", "pilot_run_id": "pilot261006c",
		"plan_run_id": "37893643367", "plan_sha256": observedPilotPlanSHA,
		"norn_plan_id": observedPilotPlanID, "dispatch_nonce": observedPilotNonce,
		"allow_destructive": "true", "approval_envelope_sha256": "",
	}
	if err := verifyObservedPilotApplyInputs(inputs); err != nil {
		t.Fatalf("exact inputs rejected: %v", err)
	}
	if err := verifyObservedPilotApplyInputs(nil); err != nil {
		t.Fatalf("GitHub REST inputs:null must defer to exact workflow-step and nonce evidence: %v", err)
	}
	for name, mutate := range map[string]func(map[string]string){
		"wrong nonce":    func(v map[string]string) { v["dispatch_nonce"] = strings.Repeat("0", 64) },
		"wrong artifact": func(v map[string]string) { v["plan_sha256"] = strings.Repeat("0", 64) },
		"extra input":    func(v map[string]string) { v["unexpected"] = "value" },
		"missing input":  func(v map[string]string) { delete(v, "approval_envelope_sha256") },
	} {
		t.Run(name, func(t *testing.T) {
			value := make(map[string]string, len(inputs))
			for key, item := range inputs {
				value[key] = item
			}
			mutate(value)
			if err := verifyObservedPilotApplyInputs(value); err == nil {
				t.Fatal("altered inputs accepted")
			}
		})
	}
	steps := observedPilotApplySteps()
	for index, step := range steps {
		if step.Conclusion != "skipped" {
			continue
		}
		t.Run(fmt.Sprintf("effect step %d must remain skipped", step.Number), func(t *testing.T) {
			changed := append([]reconciliationStep(nil), steps...)
			changed[index].Conclusion = "success"
			if reflect.DeepEqual(changed, observedPilotApplySteps()) {
				t.Fatal("executed effect accepted")
			}
		})
	}
	for name, mutate := range map[string]func([]reconciliationStep) []reconciliationStep{
		"extra step": func(v []reconciliationStep) []reconciliationStep {
			return append(v, reconciliationStep{94, "unexpected", "completed", "success"})
		},
		"duplicate step":         func(v []reconciliationStep) []reconciliationStep { v[1] = v[0]; return v },
		"missing step":           func(v []reconciliationStep) []reconciliationStep { return v[:len(v)-1] },
		"main apply ran":         func(v []reconciliationStep) []reconciliationStep { v[37].Conclusion = "success"; return v },
		"node configuration ran": func(v []reconciliationStep) []reconciliationStep { v[38].Conclusion = "success"; return v },
		"TLS gate changed":       func(v []reconciliationStep) []reconciliationStep { v[18].Conclusion = "success"; return v },
		"cleanup changed":        func(v []reconciliationStep) []reconciliationStep { v[39].Conclusion = "success"; return v },
	} {
		t.Run(name, func(t *testing.T) {
			changed := append([]reconciliationStep(nil), steps...)
			if reflect.DeepEqual(mutate(changed), observedPilotApplySteps()) {
				t.Fatal("altered step sequence accepted")
			}
		})
	}
}

func TestReconcileObservedPilotApplyAcceptsOnlyStableBoundRun(t *testing.T) {
	approved := &Dispatch{PlanRunID: observedPilotPlanRunID, PlanSHA: observedPilotPlanSHA, ApprovedHeadSHA: observedPilotHeadSHA, PilotRunID: "pilot261006c"}
	inputs := map[string]string{"fleet_environment": "disposable/fleet/nyc3", "pilot_run_id": "pilot261006c", "plan_run_id": "37893643367", "plan_sha256": observedPilotPlanSHA, "norn_plan_id": observedPilotPlanID, "dispatch_nonce": observedPilotNonce, "allow_destructive": "true", "approval_envelope_sha256": ""}
	planRun := applyRun{ID: observedPilotPlanRunID, HTMLURL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", observedPilotRepository, observedPilotPlanRunID), Event: "workflow_dispatch", HeadSHA: observedPilotHeadSHA, HeadBranch: "main", Path: ".github/workflows/plan.yml@main", Name: "plan", Status: "completed", Conclusion: "success", RunAttempt: 1}
	applyRun := applyRun{ID: observedPilotRunID, HTMLURL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", observedPilotRepository, observedPilotRunID), Event: "workflow_dispatch", HeadSHA: observedPilotHeadSHA, HeadBranch: "main", Path: ".github/workflows/apply.yml", Name: observedPilotTitle, DisplayTitle: observedPilotTitle, Status: "completed", Conclusion: "cancelled", RunAttempt: 1, Inputs: inputs}
	applyRun.Repository.FullName = observedPilotRepository
	applyRun.Actor.Login, applyRun.Actor.Type = "norn-fleet-pilot-antiartificial[bot]", "Bot"
	labels := []string{"self-hosted", "norn-fleet-protected", "norn-pilot-pilot261006c", "Linux"}
	jobs := []reconciliationJob{
		{ID: observedPilotAdmissionID, RunID: observedPilotRunID, RunAttempt: 1, Name: "pilot_admission", Status: "completed", Conclusion: "success", StartedAt: "2026-10-09T06:28:50Z", CompletedAt: "2026-10-09T06:28:53Z", RunnerID: 229, RunnerName: observedPilotRunnerName, Labels: labels, Steps: observedPilotAdmissionSteps()},
		{ID: observedPilotApplyJobID, RunID: observedPilotRunID, RunAttempt: 1, Name: "apply", Status: "completed", Conclusion: "cancelled", StartedAt: "2026-10-09T06:28:56Z", CompletedAt: "2026-10-09T06:42:44Z", RunnerID: 229, RunnerName: observedPilotRunnerName, Labels: labels, Steps: observedPilotApplySteps()},
	}
	var archive bytes.Buffer
	zipWriter := zip.NewWriter(&archive)
	for name, value := range map[string]string{"fleet-plan.sha256": observedPilotPlanSHA + "\n", "pilot-run-id.txt": "pilot261006c\n"} {
		file, err := zipWriter.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.Write([]byte(value))
	}
	if err := zipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	newClient := func(t *testing.T, mutateSecond string, runAttempt int) *Client {
		t.Helper()
		applyReads, jobReads := 0, 0
		client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tokenResponse(w, r, map[string]string{"actions": "read", "contents": "read"}) {
				return
			}
			switch r.URL.Path {
			case fmt.Sprintf("/repos/%s/actions/runs/%d", observedPilotRepository, observedPilotPlanRunID):
				_ = json.NewEncoder(w).Encode(planRun)
			case fmt.Sprintf("/repos/%s/actions/runs/%d/artifacts", observedPilotRepository, observedPilotPlanRunID):
				fmt.Fprintf(w, `{"artifacts":[{"id":1,"name":"fleet-plan-disposable-fleet-nyc3-%d","expired":false}]}`, observedPilotPlanRunID)
			case fmt.Sprintf("/repos/%s/actions/artifacts/1/zip", observedPilotRepository):
				if mutateSecond != "artifact mismatch" {
					_, _ = w.Write(archive.Bytes())
					return
				}
				var wrong bytes.Buffer
				bad := zip.NewWriter(&wrong)
				for name, value := range map[string]string{"fleet-plan.sha256": strings.Repeat("0", 64), "pilot-run-id.txt": "pilot261006c\n"} {
					file, _ := bad.Create(name)
					_, _ = file.Write([]byte(value))
				}
				_ = bad.Close()
				_, _ = w.Write(wrong.Bytes())
			case fmt.Sprintf("/repos/%s/actions/runs/%d", observedPilotRepository, observedPilotRunID):
				applyReads++
				value := applyRun
				value.Inputs = nil // GitHub REST currently returns `inputs: null` for this run.
				value.RunAttempt = runAttempt
				if mutateSecond == "run" && applyReads == 2 {
					value.UpdatedAt = "2026-10-09T06:43:00Z"
				}
				switch mutateSecond {
				case "wrong nonce input":
					value.Inputs = cloneStringMap(inputs)
					value.Inputs["dispatch_nonce"] = strings.Repeat("0", 64)
				case "wrong plan input":
					value.Inputs = cloneStringMap(inputs)
					value.Inputs["norn_plan_id"] = "11111111-1111-4111-8111-111111111111"
				case "wrong fleet input":
					value.Inputs = cloneStringMap(inputs)
					value.Inputs["fleet_environment"] = "disposable/external-mac/nyc3"
				case "extra input":
					value.Inputs = cloneStringMap(inputs)
					value.Inputs["extra"] = "unexpected"
				case "changed head":
					value.HeadSHA = strings.Repeat("0", 40)
				case "wrong workflow name":
					value.Name = "unrelated workflow title"
				case "exact input set":
					value.Inputs = cloneStringMap(inputs)
				}
				_ = json.NewEncoder(w).Encode(value)
			case fmt.Sprintf("/repos/%s/actions/runs/%d/jobs", observedPilotRepository, observedPilotRunID):
				jobReads++
				values := append([]reconciliationJob(nil), jobs...)
				for i := range values {
					values[i].Labels = append([]string(nil), values[i].Labels...)
					values[i].Steps = append([]reconciliationStep(nil), values[i].Steps...)
				}
				if mutateSecond == "jobs" && jobReads == 2 {
					values[1].CompletedAt = "2026-10-09T06:43:00Z"
				}
				switch mutateSecond {
				case "extra job":
					values = append(values, values[1])
				case "duplicate job":
					values[1] = values[0]
				case "missing job":
					values = values[:1]
				case "bad admission":
					values[0].Conclusion = "failure"
				case "wrong runner":
					values[0].RunnerName = "untrusted-runner"
				case "duplicate step":
					values[1].Steps[1] = values[1].Steps[0]
				case "missing step":
					values[1].Steps = values[1].Steps[:len(values[1].Steps)-1]
				case "target apply ran":
					values[1].Steps[37].Conclusion = "success"
				case "node configuration ran":
					values[1].Steps[38].Conclusion = "success"
				case "TLS gate changed":
					values[1].Steps[18].Conclusion = "success"
				case "cleanup changed":
					values[1].Steps[39].Conclusion = "success"
				}
				_ = json.NewEncoder(w).Encode(struct {
					TotalCount int                 `json:"total_count"`
					Jobs       []reconciliationJob `json:"jobs"`
				}{len(values), values})
			default:
				http.NotFound(w, r)
			}
		}))
		client.cfg.Repository = observedPilotRepository
		client.cfg.Environment = "staging"
		client.cfg.PilotRunID = "pilot261006c"
		client.cfg.ConfigPath = "environments/disposable/fleet/nyc3/cluster.yaml"
		return client
	}
	call := func(c *Client) (*PilotApplyReconciliation, error) {
		return c.ReconcileObservedPilotApply(context.Background(), observedPilotPlanID, "disposable/fleet/nyc3", true, approved, testObservedPilotNonceHash())
	}
	t.Run("exact outcome is accepted without claiming no-write", func(t *testing.T) {
		result, err := call(newClient(t, "", 1))
		if err != nil {
			t.Fatal(err)
		}
		if result.TargetApply != "skipped" || result.RunnerSSHCleanup != "console-failed-before-cleanup-plan-apply" || result.WholeProviderEffects != "no-workflow-provider-resource-mutation-evidenced" || result.Outcome != "verified-no-provider-resource-apply" {
			t.Fatalf("unexpected reconciliation result: %#v", result)
		}
	})
	t.Run("exact REST input object is accepted when present", func(t *testing.T) {
		if _, err := call(newClient(t, "exact input set", 1)); err != nil {
			t.Fatalf("exact input set rejected: %v", err)
		}
	})
	for _, tc := range []struct {
		name, mutate string
		attempt      int
	}{
		{"changed run snapshot", "run", 1}, {"changed job snapshot", "jobs", 1}, {"rerun", "", 2},
		{"mismatched artifact", "artifact mismatch", 1},
		{"wrong workflow name", "wrong workflow name", 1}, {"wrong nonce input", "wrong nonce input", 1}, {"wrong plan input", "wrong plan input", 1},
		{"wrong fleet input", "wrong fleet input", 1}, {"extra input", "extra input", 1}, {"changed head", "changed head", 1},
		{"extra job", "extra job", 1}, {"duplicate job", "duplicate job", 1}, {"missing job", "missing job", 1},
		{"failed admission", "bad admission", 1}, {"wrong runner", "wrong runner", 1},
		{"duplicate step", "duplicate step", 1}, {"missing step", "missing step", 1},
		{"target apply executed", "target apply ran", 1}, {"configuration executed", "node configuration ran", 1},
		{"TLS gate changed", "TLS gate changed", 1}, {"cleanup changed", "cleanup changed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := call(newClient(t, tc.mutate, tc.attempt)); err == nil {
				t.Fatal("non-exact final snapshot accepted")
			}
		})
	}
	wrongApproval := *approved
	wrongApproval.PlanSHA = strings.Repeat("0", 64)
	if _, err := newClient(t, "", 1).ReconcileObservedPilotApply(context.Background(), observedPilotPlanID, "disposable/fleet/nyc3", true, &wrongApproval, testObservedPilotNonceHash()); err == nil {
		t.Fatal("wrong approved artifact binding accepted")
	}
	if _, err := newClient(t, "", 1).ReconcileObservedPilotApply(context.Background(), observedPilotPlanID, "disposable/fleet/nyc3", false, approved, testObservedPilotNonceHash()); err == nil {
		t.Fatal("dispatch with a different destructive-approval binding accepted")
	}
	if _, err := newClient(t, "", 1).ReconcileObservedPilotApply(context.Background(), observedPilotPlanID, "disposable/fleet/nyc3", true, approved, strings.Repeat("0", 64)); err == nil {
		t.Fatal("wrong persisted nonce hash accepted")
	}
}

func cloneStringMap(values map[string]string) map[string]string {
	cloned := make(map[string]string, len(values))
	for key, value := range values {
		cloned[key] = value
	}
	return cloned
}

func testObservedPilotNonceHash() string {
	digest := sha256.Sum256([]byte(observedPilotNonce))
	return hex.EncodeToString(digest[:])
}

func TestDispatchBoundPlanPrefersPersistedExactRun(t *testing.T) {
	planID := "44444444-4444-4444-8444-444444444444"
	nonce := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	workflowURL := "https://github.com/acme/norn-fleet/actions/runs/77"
	approved := &Dispatch{RunID: 77, URL: workflowURL, PlanRunID: 71, PlanSHA: strings.Repeat("c", 64), ApprovedHeadSHA: headSHA}
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		if r.URL.Path == "/repos/acme/norn-fleet/actions/runs/77" {
			fmt.Fprintf(w, `{"id":77,"html_url":%q,"event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}`, workflowURL, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
			return
		}
		t.Fatalf("unexpected recovery request: %s %s", r.Method, r.URL.Path)
	}))
	result, err := client.DispatchBoundPlan(context.Background(), planID, "production/nyc3", true, approved, nonce)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Existing || result.RunID != 77 || result.URL != workflowURL {
		t.Fatalf("persisted dispatch recovery = %#v", result)
	}
}

func TestDispatchLostResponseFindsExactRunWithoutSecondPost(t *testing.T) {
	planID := "55555555-5555-4555-8555-555555555555"
	nonce := strings.Repeat("a", 64)
	headSHA := strings.Repeat("b", 40)
	approved := &Dispatch{PlanRunID: 91, PlanSHA: strings.Repeat("c", 64), ApprovedHeadSHA: headSHA}
	postCount, listCount := 0, 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs"):
			listCount++
			if listCount < 3 {
				fmt.Fprint(w, `{"workflow_runs":[]}`)
			} else {
				fmt.Fprintf(w, `{"workflow_runs":[{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}]}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
			}
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/dispatches"):
			postCount++
			http.Error(w, "temporary gateway failure", http.StatusBadGateway)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93":
			fmt.Fprintf(w, `{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
		default:
			http.NotFound(w, r)
		}
	}))
	client.pause = func(time.Duration) {}
	result, err := client.DispatchBoundPlan(context.Background(), planID, "production/nyc3", true, approved, nonce)
	if err != nil || result.RunID != 93 || !result.Existing || postCount != 1 {
		t.Fatalf("lost response result=%#v err=%v posts=%d", result, err, postCount)
	}
}

func TestDispatchLostResponseWithoutExactRunFailsClosed(t *testing.T) {
	planID := "66666666-6666-4666-8666-666666666666"
	nonce := strings.Repeat("a", 64)
	approved := &Dispatch{PlanRunID: 91, PlanSHA: strings.Repeat("c", 64), ApprovedHeadSHA: strings.Repeat("b", 40)}
	postCount := 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "write", "contents": "read", "pull_requests": "read"}) {
			return
		}
		if strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs") {
			fmt.Fprint(w, `{"workflow_runs":[]}`)
			return
		}
		if r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/dispatches") {
			postCount++
			http.Error(w, "temporary", http.StatusBadGateway)
			return
		}
		http.NotFound(w, r)
	}))
	client.pause = func(time.Duration) {}
	if _, err := client.DispatchBoundPlan(context.Background(), planID, "production/nyc3", true, approved, nonce); !errors.Is(err, ErrDispatchAmbiguous) || postCount != 1 {
		t.Fatalf("ambiguous response err=%v posts=%d", err, postCount)
	}
}

func TestRecoverBoundPlanFindsHashMatchedRunAfterCrashWithoutPosting(t *testing.T) {
	planID := "77777777-7777-4777-8777-777777777777"
	nonce := strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte(nonce))
	nonceHash := hex.EncodeToString(sum[:])
	headSHA := strings.Repeat("b", 40)
	approved := &Dispatch{PlanRunID: 91, PlanSHA: strings.Repeat("c", 64), ApprovedHeadSHA: headSHA}
	listCount, postCount := 0, 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "read"}) {
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs"):
			listCount++
			if listCount == 1 {
				fmt.Fprint(w, `{"workflow_runs":[]}`)
			} else {
				fmt.Fprintf(w, `{"workflow_runs":[{"id":92,"html_url":"https://github.com/acme/norn-fleet/actions/runs/92","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}},{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}]}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+strings.Repeat("d", 64), headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
			}
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/92":
			fmt.Fprintf(w, `{"id":92,"html_url":"https://github.com/acme/norn-fleet/actions/runs/92","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+strings.Repeat("d", 64))
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93":
			fmt.Fprintf(w, `{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"status":"completed","conclusion":"success","actor":{"login":"norn[bot]","type":"Bot"}}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
		case r.Method == http.MethodPost:
			postCount++
			t.Fatal("hash-only recovery attempted a second workflow POST")
		default:
			http.NotFound(w, r)
		}
	}))
	client.pause = func(time.Duration) {}
	result, err := client.RecoverBoundPlan(context.Background(), planID, "production/nyc3", approved, nonceHash)
	if err != nil || result.RunID != 93 || !result.Existing || postCount != 0 || listCount < 2 {
		t.Fatalf("crash recovery result=%#v err=%v posts=%d lists=%d", result, err, postCount, listCount)
	}
}

func TestRecoverBoundPlanRejectsMultipleHashMatches(t *testing.T) {
	planID := "88888888-8888-4888-8888-888888888888"
	nonce := strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte(nonce))
	nonceHash := hex.EncodeToString(sum[:])
	headSHA := strings.Repeat("b", 40)
	approved := &Dispatch{PlanRunID: 91, PlanSHA: strings.Repeat("c", 64), ApprovedHeadSHA: headSHA}
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "read"}) {
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs"):
			fmt.Fprintf(w, `{"workflow_runs":[{"id":93,"html_url":"https://github.com/acme/norn-fleet/actions/runs/93","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}},{"id":94,"html_url":"https://github.com/acme/norn-fleet/actions/runs/94","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}]}`, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
		case r.URL.Path == "/repos/acme/norn-fleet/actions/runs/93", r.URL.Path == "/repos/acme/norn-fleet/actions/runs/94":
			id := strings.TrimPrefix(r.URL.Path, "/repos/acme/norn-fleet/actions/runs/")
			fmt.Fprintf(w, `{"id":%s,"html_url":"https://github.com/acme/norn-fleet/actions/runs/%s","event":"workflow_dispatch","head_sha":%q,"head_branch":"main","path":".github/workflows/apply.yml@main","name":"apply","display_title":%q,"actor":{"login":"norn[bot]","type":"Bot"}}`, id, id, headSHA, "Apply production/nyc3 pilot  Norn plan "+planID+" nonce "+nonce)
		case r.Method == http.MethodPost:
			t.Fatal("hash-only recovery attempted a workflow POST")
		default:
			http.NotFound(w, r)
		}
	}))
	client.pause = func(time.Duration) {}
	if _, err := client.RecoverBoundPlan(context.Background(), planID, "production/nyc3", approved, nonceHash); !errors.Is(err, ErrDispatchAmbiguous) {
		t.Fatalf("multiple hash matches err=%v", err)
	} else {
		var failure *DispatchRecoveryFailure
		if !errors.As(err, &failure) || failure.Stage != "multiple-matches" {
			t.Fatalf("multiple hash match diagnostic=%#v err=%v", failure, err)
		}
	}
}

func TestRecoverBoundPlanClassifiesRunListFailureWithoutLeakingResponse(t *testing.T) {
	planID := "99999999-9999-4999-8999-999999999999"
	approved := &Dispatch{PlanRunID: 91, PlanSHA: strings.Repeat("c", 64), ApprovedHeadSHA: strings.Repeat("b", 40)}
	const providerDetail = "private-provider-response-marker"
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			fmt.Fprint(w, `{"slug":"norn"}`)
			return
		}
		if tokenResponse(w, r, map[string]string{"actions": "read"}) {
			return
		}
		if strings.Contains(r.URL.Path, "/actions/workflows/apply.yml/runs") {
			http.Error(w, providerDetail, http.StatusForbidden)
			return
		}
		http.NotFound(w, r)
	}))
	_, err := client.RecoverBoundPlan(context.Background(), planID, "production/nyc3", approved, strings.Repeat("d", 64))
	var failure *DispatchRecoveryFailure
	if !errors.Is(err, ErrDispatchAmbiguous) || !errors.As(err, &failure) || failure.Stage != "run-list" {
		t.Fatalf("run list failure diagnostic=%#v err=%v", failure, err)
	}
	if strings.Contains(err.Error(), providerDetail) {
		t.Fatalf("provider response leaked through recovery error: %v", err)
	}
}

func TestReconcileFailedPlanVerificationIsNonceBoundAndProvesNoWrite(t *testing.T) {
	planID := "4c7f76a4-4714-4d3a-956e-421958ae7a2f"
	approvedSHA := strings.Repeat("5", 40)
	applySHA := strings.Repeat("d", 40)
	planSHA := strings.Repeat("a", 64)
	nonce := strings.Repeat("b", 64)
	nonceSum := sha256.Sum256([]byte(nonce))
	nonceHash := hex.EncodeToString(nonceSum[:])
	pilotID := "pilot261006c"
	approved := &Dispatch{PlanRunID: 37595768647, PlanSHA: planSHA, ApprovedHeadSHA: approvedSHA, PilotRunID: pilotID}

	for _, tc := range []struct {
		name   string
		mutate func(*applyRun, *[]map[string]string)
	}{
		{name: "exact pre-provider failure"},
		{name: "wrong nonce", mutate: func(run *applyRun, _ *[]map[string]string) {
			run.DisplayTitle = applyRunDisplayTitle("disposable/fleet/nyc3", pilotID, planID, strings.Repeat("c", 64))
		}},
		{name: "wrong plan", mutate: func(run *applyRun, _ *[]map[string]string) {
			run.DisplayTitle = applyRunDisplayTitle("disposable/fleet/nyc3", pilotID, "11111111-1111-4111-8111-111111111111", nonce)
		}},
		{name: "wrong plan input", mutate: func(run *applyRun, _ *[]map[string]string) {
			run.Inputs["norn_plan_id"] = "11111111-1111-4111-8111-111111111111"
		}},
		{name: "wrong environment", mutate: func(run *applyRun, _ *[]map[string]string) {
			run.DisplayTitle = applyRunDisplayTitle("disposable/external-mac/nyc3", pilotID, planID, nonce)
		}},
		{name: "wrong environment input", mutate: func(run *applyRun, _ *[]map[string]string) {
			run.Inputs["fleet_environment"] = "disposable/external-mac/nyc3"
		}},
		{name: "wrong nonce input", mutate: func(run *applyRun, _ *[]map[string]string) { run.Inputs["dispatch_nonce"] = strings.Repeat("c", 64) }},
		{name: "other actor", mutate: func(run *applyRun, _ *[]map[string]string) { run.Actor.Login = "other[bot]" }},
		{name: "wrong repository", mutate: func(run *applyRun, _ *[]map[string]string) { run.Repository.FullName = "acme/other" }},
		{name: "wrong workflow ref", mutate: func(run *applyRun, _ *[]map[string]string) { run.Path = ".github/workflows/apply.yml@feature" }},
		{name: "nonfailed run", mutate: func(run *applyRun, _ *[]map[string]string) { run.Conclusion = "success" }},
		{name: "post barrier step running", mutate: func(_ *applyRun, steps *[]map[string]string) {
			(*steps)[len(*steps)-1]["status"] = "in_progress"
			(*steps)[len(*steps)-1]["conclusion"] = ""
		}},
		{name: "unexpected prior step", mutate: func(_ *applyRun, steps *[]map[string]string) {
			*steps = append((*steps)[:6], append([]map[string]string{{"name": "Unexpected provider action", "status": "completed", "conclusion": "success"}}, (*steps)[6:]...)...)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			title := applyRunDisplayTitle("disposable/fleet/nyc3", pilotID, planID, nonce)
			run := applyRun{ID: 37598259437, HTMLURL: "https://github.com/acme/norn-fleet/actions/runs/37598259437", Event: "workflow_dispatch", HeadSHA: applySHA, HeadBranch: "main", Path: ".github/workflows/apply.yml@main", Name: "apply", DisplayTitle: title, Status: "completed", Conclusion: "failure", RunAttempt: 1}
			run.Repository.FullName = "acme/norn-fleet"
			run.Actor.Login, run.Actor.Type = "norn-fleet-pilot-antiartificial[bot]", "Bot"
			run.Inputs = map[string]string{"fleet_environment": "disposable/fleet/nyc3", "pilot_run_id": pilotID, "plan_run_id": "37595768647", "plan_sha256": planSHA, "norn_plan_id": planID, "dispatch_nonce": nonce, "allow_destructive": "true", "approval_envelope_sha256": ""}
			steps := []map[string]string{
				{"name": "Reject GitHub workflow reruns", "status": "completed", "conclusion": "skipped"},
				{"name": "Require exact protected pilot effect runner", "status": "completed", "conclusion": "success"},
				{"name": "Validate manual approval inputs", "status": "completed", "conclusion": "success"},
				{"name": "Checkout", "status": "completed", "conclusion": "success"},
				{"name": "Prepare pinned disposable provider inventory runtime", "status": "completed", "conclusion": "success"},
				{"name": "Validate selected Fleet topology before provider apply", "status": "completed", "conclusion": "success"},
				{"name": "Verify the approved plan workflow run", "status": "completed", "conclusion": "failure"},
				{"name": "Download approved review artifact", "status": "completed", "conclusion": "skipped"},
			}
			if tc.mutate != nil {
				tc.mutate(&run, &steps)
			}
			client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/app" {
					fmt.Fprint(w, `{"slug":"norn-fleet-pilot-antiartificial"}`)
					return
				}
				if tokenResponse(w, r, map[string]string{"actions": "read"}) {
					return
				}
				switch r.URL.Path {
				case "/repos/acme/norn-fleet/actions/workflows/apply.yml/runs":
					fmt.Fprintf(w, `{"workflow_runs":[{"id":%d}]}`, run.ID)
				case "/repos/acme/norn-fleet/actions/runs/37598259437":
					_ = json.NewEncoder(w).Encode(run)
				case "/repos/acme/norn-fleet/actions/runs/37598259437/jobs":
					admission := map[string]interface{}{"name": "pilot_admission", "status": "completed", "conclusion": "success", "steps": []map[string]string{{"name": "Require selected admission runner", "status": "completed", "conclusion": "success"}, {"name": "admit", "status": "completed", "conclusion": "success"}}}
					apply := map[string]interface{}{"name": "apply", "status": "completed", "conclusion": "failure", "steps": steps}
					_ = json.NewEncoder(w).Encode(map[string]interface{}{"total_count": 2, "jobs": []interface{}{admission, apply}})
				default:
					http.NotFound(w, r)
				}
			}))
			client.cfg.PilotRunID = pilotID
			client.cfg.ConfigPath = "environments/disposable/fleet/nyc3/cluster.yaml"
			result, err := client.ReconcileFailedPlanVerification(context.Background(), planID, "disposable/fleet/nyc3", true, approved, nonceHash)
			if tc.name == "exact pre-provider failure" {
				if err != nil || result == nil || result.Outcome != "verified-no-write" || result.Dispatch != nil {
					t.Fatalf("lookup-only no-write result=%+v err=%v", result, err)
				}
			} else if err == nil || result != nil {
				t.Fatalf("adversarial run accepted as no-write: result=%+v err=%v", result, err)
			}
		})
	}
}

func TestConfigRejectsTraversalAndNonGitHubProductionAPI(t *testing.T) {
	_, err := New(Config{AppID: "1", InstallationID: 2, PrivateKeyFile: "key", Repository: "acme/fleet", Environment: "staging", ConfigPath: "../secret.yaml"}, nil)
	if err == nil {
		t.Fatal("path traversal was accepted")
	}
	_, err = New(Config{AppID: "1", InstallationID: 2, PrivateKeyFile: "key", Repository: "acme/fleet", Environment: "production", ConfigPath: "fleet.yaml", APIBaseURL: "https://example.test", Production: true}, nil)
	if err == nil {
		t.Fatal("non-GitHub production API was accepted")
	}
}

func TestConfigRequiresExplicitFleetEnvironment(t *testing.T) {
	_, err := New(Config{AppID: "1", InstallationID: 2, PrivateKeyFile: "key", Repository: "acme/fleet", ConfigPath: "fleet.yaml"}, nil)
	if err == nil {
		t.Fatal("fleet GitHub configuration without an explicit environment was accepted")
	}
	_, err = New(Config{AppID: "1", InstallationID: 2, PrivateKeyFile: "key", Repository: "acme/fleet", Environment: "development", ConfigPath: "fleet.yaml"}, nil)
	if err == nil {
		t.Fatal("unsupported fleet GitHub environment was accepted")
	}
}

func TestConfigAdmitsOnlyAllowlistedRunBoundDisposableFleetRoots(t *testing.T) {
	for configPath, wantRoot := range map[string]string{
		"environments/disposable/fleet/nyc3/cluster.yaml":        "disposable/fleet/nyc3",
		"environments/disposable/external-mac/nyc3/cluster.yaml": "disposable/external-mac/nyc3",
	} {
		t.Run(wantRoot, func(t *testing.T) {
			valid := Config{AppID: "1", InstallationID: 2, PrivateKeyFile: "key", Repository: "acme/fleet", Environment: "staging", PilotRunID: "pilot20260907", ConfigPath: configPath}
			client, err := New(valid, nil)
			if err != nil || client.fleetRoot() != wantRoot {
				t.Fatalf("allowlisted disposable config rejected: client=%v err=%v", client, err)
			}
		})
	}
	valid := Config{AppID: "1", InstallationID: 2, PrivateKeyFile: "key", Repository: "acme/fleet", Environment: "staging", PilotRunID: "bad-run-id", ConfigPath: "environments/disposable/fleet/nyc3/cluster.yaml"}
	if _, err := New(valid, nil); err == nil {
		t.Fatal("noncanonical disposable run ID accepted")
	}
	valid.PilotRunID = "pilot20260907"
	valid.ConfigPath = "environments/disposable/other/nyc3/cluster.yaml"
	if _, err := New(valid, nil); err == nil {
		t.Fatal("arbitrary disposable root accepted")
	}
}

func TestConfigRetainsCanonicalStagingAndProductionFleetRoots(t *testing.T) {
	for environment := range map[string]struct{}{"staging": {}, "production": {}} {
		t.Run(environment, func(t *testing.T) {
			valid := Config{AppID: "1", InstallationID: 2, PrivateKeyFile: "key", Repository: "acme/fleet", Environment: environment, ConfigPath: "environments/" + environment + "/nyc3/cluster.yaml"}
			client, err := New(valid, nil)
			if err != nil || client.fleetRoot() != environment+"/nyc3" {
				t.Fatalf("canonical %s config rejected: client=%v err=%v", environment, client, err)
			}
		})
	}
}

func TestPilotPlanArtifactRefusesSameHeadDifferentRunBinding(t *testing.T) {
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	sha, _ := writer.Create("fleet-plan.sha256")
	_, _ = sha.Write([]byte(strings.Repeat("a", 64) + "\n"))
	pilot, _ := writer.Create("pilot-run-id.txt")
	_, _ = pilot.Write([]byte("pilot20260908\n"))
	_ = writer.Close()
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/norn-fleet/actions/runs/91/artifacts":
			fmt.Fprint(w, `{"artifacts":[{"id":92,"name":"fleet-plan-disposable-fleet-nyc3-91","expired":false}]}`)
		case "/repos/acme/norn-fleet/actions/artifacts/92/zip":
			_, _ = w.Write(archive.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	client.cfg.PilotRunID = "pilot20260907"
	if _, err := client.planArtifactSHA(context.Background(), "token", 91, "disposable/fleet/nyc3"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("wrong pilot artifact binding err=%v, want ErrNotReady", err)
	}
}

func errorsIs(err, target error) bool {
	return err == target || (err != nil && strings.Contains(err.Error(), target.Error()))
}

func TestIssueRepoReadTokenIsOneRepoContentsReadAndNeverCached(t *testing.T) {
	mints := 0
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenResponse(w, r, map[string]string{"contents": "read"}) {
			mints++
			return
		}
		t.Errorf("unexpected request %s", r.URL.Path)
	}))
	for i := 0; i < 2; i++ {
		token, expires, err := client.IssueRepoReadToken(context.Background())
		if err != nil || token != "installation-token" || !expires.Equal(time.Date(2027, 1, 15, 9, 0, 0, 0, time.UTC)) {
			t.Fatalf("token %q %v err %v", token, expires, err)
		}
	}
	if mints != 2 {
		t.Fatalf("each repo-read token is a fresh mint, got %d", mints)
	}
}

func TestRevokeRepoReadTokenDeletesWithTheTokenItself(t *testing.T) {
	var got string
	client := testClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/installation/token" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		got = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	if err := client.RevokeRepoReadToken(context.Background(), "ghs_x"); err != nil || got != "Bearer ghs_x" {
		t.Fatalf("auth %q err %v", got, err)
	}
}
