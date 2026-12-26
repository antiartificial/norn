package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/config"
	"norn/v2/api/handler"
	"norn/v2/api/startup"
)

func localReviewRuntime(cfg *config.Config, b startup.ControlBackendConfig, kv clientv3.KV) bool {
	_, ok := localReviewInstallation(cfg, b, kv)
	return ok
}

func TestLocalReviewInstall(t *testing.T) {
	for _, kind := range []string{"receipt", "observer", "extra", "recreate", "receipt-only"} {
		t.Run(kind, func(t *testing.T) { checkLocalInstallation(t, kind) })
	}
}
func checkLocalInstallation(t *testing.T, kind string) {
	cfg := config.Config{Profile: "development", EnvironmentExplicit: true, Environment: "development", RequireExplicitAuth: true, APIToken: uuid.NewString()}
	b := startup.ControlBackendConfig{Backend: startup.BackendEtcd, EtcdEndpoints: []string{os.Getenv("NORN_TEST_ETCD_ENDPOINTS")}, EtcdPrefix: containedInstallPrefix + uuid.NewString()}
	if b.EtcdEndpoints[0] == "" {
		t.Skip("requires private etcd")
	}
	if !localReviewMode(&cfg, b) {
		t.Fatal("invalid fixture")
	}
	secure := b
	secure.EtcdEndpoints = []string{"https://127.0.0.1:1234"}
	if localReviewMode(&cfg, secure) {
		t.Fatal("accepted incomplete TLS")
	}
	secure.EtcdCAFile, secure.EtcdCertFile, secure.EtcdKeyFile = "/fixture/ca", "/fixture/cert", "/fixture/key"
	if !localReviewMode(&cfg, secure) {
		t.Fatal("rejected loopback client TLS")
	}
	secure.EtcdEndpoints = b.EtcdEndpoints
	if localReviewMode(&cfg, secure) {
		t.Fatal("accepted TLS downgrade")
	}
	for _, endpoint := range []string{"http://localhost:1234", "http://127.0.0.1:0", "http://127.0.0.1:1234/path", "http://example.invalid:2379"} {
		other := b
		other.EtcdEndpoints = []string{endpoint}
		if localReviewMode(&cfg, other) {
			t.Fatal("accepted external or malformed endpoint")
		}
	}
	for _, env := range []string{"staging", "production", ""} {
		other := cfg
		other.Environment = env
		if localReviewMode(&other, b) {
			t.Fatal("accepted non-local environment")
		}
	}
	other := b
	other.EtcdPrefix = "/norn"
	if localReviewMode(&cfg, other) {
		t.Fatal("accepted ordinary prefix")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "bundle")
	if err = os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err = installLocalReview(&cfg, b, dir); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c, err := newEtcdClient(b)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	defer c.Delete(ctx, b.EtcdPrefix+"/", clientv3.WithPrefix())
	read := func(name string) []byte {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("private file required", name)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	key := ed25519.NewKeyFromSeed(read("collector.seed"))
	if strings.TrimSpace(string(read("collector.pub"))) != hex.EncodeToString(key.Public().(ed25519.PublicKey)) {
		t.Fatal("collector pin mismatch")
	}
	if !strings.HasPrefix(string(read("prepared")), b.EtcdPrefix+"\n"+string(read("collector.pub"))) {
		t.Fatal("completion receipt mismatch")
	}
	observerKey := ed25519.NewKeyFromSeed(read("bot-observer.seed"))
	observerPin := strings.TrimSpace(string(read("bot-observer.pub")))
	if observerPin != hex.EncodeToString(observerKey.Public().(ed25519.PublicKey)) || observerPin == strings.TrimSpace(string(read("collector.pub"))) {
		t.Fatal("independent observer mismatch")
	}
	runtime := cfg
	runtime.BindAddr = "127.0.0.1"
	runtime.FleetContainedReviewVerifierEnabled = true
	runtime.FleetLifecyclePlanVerifierEnabled = true
	runtime.FleetLifecycleApprovalChallengeEnabled = true
	runtime.FleetContainedReviewPublicKey = strings.TrimSpace(string(read("collector.pub")))
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	if localReviewRuntime(&runtime, b, c) {
		t.Fatal("missing receipt")
	}
	creds := filepath.Join(root, "api")
	if err = os.Mkdir(creds, 0700); err != nil {
		t.Fatal(err)
	}
	if err = syncLocalBundle(creds, map[string][]byte{"receipt": read("prepared"), "api-token": []byte(cfg.APIToken), "audit-key": []byte(uuid.NewString())}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIALS_DIRECTORY", creds)
	t.Setenv("NORN_LOCAL_REVIEW_RECEIPT", "")
	t.Setenv("NORN_LOCAL_REVIEW_BUNDLE", "")
	if loadLocalReviewCredentials(&runtime, b, creds) == nil {
		t.Fatal("mixed key sources")
	}
	runtime.APIToken = ""
	if err = loadLocalReviewCredentials(&runtime, b, creds); err != nil {
		t.Fatal(err)
	}
	if runtime.APIToken != cfg.APIToken {
		t.Fatal("wrong installation key")
	}
	for _, bad := range []string{dir, filepath.Join(root, "missing")} {
		candidate := runtime
		candidate.APIToken = ""
		candidate.AuditSigningKey = ""
		if loadLocalReviewCredentials(&candidate, b, bad) == nil {
			t.Fatal("invalid credential directory")
		}
	}
	if pin, ok := localReviewInstallation(&runtime, b, c); !ok || pin != observerPin {
		t.Fatal("matching receipt refused")
	}
	failed := b
	failed.EtcdPrefix = containedInstallPrefix + uuid.NewString()
	defer c.Delete(ctx, failed.EtcdPrefix, clientv3.WithPrefix())
	if err := installLocalReviewWith(&cfg, failed, filepath.Join(root, "lost-receipt"), func(dir string, files map[string][]byte) error {
		if _, ok := files["prepared"]; ok {
			return os.ErrInvalid
		}
		return syncLocalBundle(dir, files)
	}); err != os.ErrInvalid {
		t.Fatal("receipt failure not propagated", err)
	}
	staged, err := c.Get(ctx, failed.EtcdPrefix+"/", clientv3.WithPrefix())
	if err != nil || len(staged.Kvs) != 0 {
		t.Fatal("receipt failure activated registry")
	}
	interrupted := b
	interrupted.EtcdPrefix = containedInstallPrefix + uuid.NewString()
	defer c.Delete(ctx, interrupted.EtcdPrefix, clientv3.WithPrefix())
	broken := filepath.Join(root, "partial")
	if err := installLocalReviewWith(&cfg, interrupted, broken, func(dir string, files map[string][]byte) error {
		if err := syncLocalBundle(dir, map[string][]byte{"operator.token": files["operator.token"]}); err != nil {
			t.Fatal(err)
		}
		return os.ErrInvalid
	}); err != os.ErrInvalid {
		t.Fatal("missing simulated publication failure", err)
	}
	partial, err := c.Get(ctx, interrupted.EtcdPrefix+"/", clientv3.WithPrefix())
	if err != nil || len(partial.Kvs) != 0 {
		t.Fatal("partial credentials active")
	}
	if _, err := os.Stat(filepath.Join(broken, "prepared")); !os.IsNotExist(err) {
		t.Fatal("partial completion receipt")
	}
	if installLocalReview(&cfg, interrupted, filepath.Join(root, "retry")) == nil {
		t.Fatal("ambiguous reservation reused")
	}
	rows, err := c.Get(ctx, b.EtcdPrefix+"/auth/token/", clientv3.WithPrefix())
	if err != nil || len(rows.Kvs) != 3 {
		t.Fatal("registry")
	}
	roles := map[string][]string{"collector": {handler.ScopeAPIRead}, "publisher": {handler.ScopeFleetContainedReviewVerify}, "operator": {handler.ScopeAPIRead, handler.ScopePlatformOperate}}
	for _, row := range rows.Kvs {
		record, err := loadEtcdBootstrapToken(ctx, c, b.EtcdPrefix, filepath.Base(string(row.Key)))
		if err != nil {
			t.Fatal(err)
		}
		role := strings.TrimSuffix(strings.TrimPrefix(record.Subject, "fleet-contained-review-"), ":qualification")
		if role == "verifier" {
			role = "publisher"
		}
		expected, ok := roles[role]
		if !ok || !sameBootstrapScopes(expected, record.Scopes) {
			t.Fatalf("unexpected role or scopes %s %v", role, record.Scopes)
		}
		token, err := handler.SignManagedAccessToken(cfg.APIToken, record)
		if err != nil || token != strings.TrimSpace(string(read(role+".token"))) {
			t.Fatal("registry and credential differ")
		}
		delete(roles, role)
	}
	if installLocalReview(&cfg, b, dir) == nil {
		t.Fatal("clobbered bundle")
	}
	second := filepath.Join(root, "second")
	if installLocalReview(&cfg, b, second) == nil {
		t.Fatal("reissued")
	}
	entries, err := os.ReadDir(second)
	if err != nil || len(entries) != 0 {
		t.Fatal("published on occupied prefix")
	}
	ids, err := installedRoleIDs(c, b.EtcdPrefix)
	if err != nil || len(ids) != 3 {
		t.Fatal("original roles unavailable", err)
	}
	_, revision := verifiedLocalInstallation(&runtime, b, c)
	guard := installedRegistryGuard(c, b.EtcdPrefix, revision, true, ids)
	if !guard(ctx) {
		t.Fatal("original registry rejected")
	}
	defer func() {
		if guard(ctx) {
			t.Error("altered registry still authorized")
		}
	}()
	// Simulate a registry change after authentication, before commit.
	fenced := containedKV{KV: c, Lease: c, installed: installationComparisons(b.EtcdPrefix, revision, true, ids)}
	probeKey := b.EtcdPrefix + "/v3/fleet-lifecycle/guard-test"
	pending := fenced.Txn(ctx).If(clientv3.Compare(clientv3.Version(probeKey), "=", 0)).Then(clientv3.OpPut(probeKey, "first")).Else(clientv3.OpPut(probeKey, "second"))
	defer func() {
		if _, err := pending.Commit(); err != errRegistryUnconfirmed {
			t.Errorf("expected registry refusal, got %v", err)
		}
		if r, err := c.Get(ctx, probeKey); err != nil || len(r.Kvs) != 0 {
			t.Error("unconfirmed transaction affected store")
		}
	}()
	switch kind {
	case "extra":
		if _, err := c.Put(ctx, b.EtcdPrefix+"/auth/token/unexpected", "{}"); err != nil {
			t.Fatal(err)
		}
		return
	case "recreate":
		key := string(rows.Kvs[0].Key)
		if _, err := c.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Put(ctx, key, string(rows.Kvs[0].Value)); err != nil {
			t.Fatal(err)
		}
		return
	case "receipt-only":
		if _, err := c.Put(ctx, b.EtcdPrefix+"/qualification/receipt", string(read("prepared"))); err != nil {
			t.Fatal(err)
		}
		return
	}
	if kind == "observer" {
		if _, err := c.Put(ctx, b.EtcdPrefix+"/qualification/bot-observer-pin", observerPin); err != nil {
			t.Fatal(err)
		}
		if localReviewRuntime(&runtime, b, c) {
			t.Fatal("replaced observer pin accepted")
		}
		return
	}
	// Even replacing a record with the identical bytes must break the
	// original atomic installation provenance.
	first := rows.Kvs[0]
	if _, err := c.Put(ctx, string(first.Key), string(first.Value)); err != nil {
		t.Fatal(err)
	}
	if _, err := installedRoleIDs(c, b.EtcdPrefix); err == nil {
		t.Fatal("replacement registry record accepted")
	}
	if _, err := c.Put(ctx, b.EtcdPrefix+"/qualification/receipt", string(read("prepared"))); err != nil {
		t.Fatal(err)
	}
	if localReviewRuntime(&runtime, b, c) {
		t.Fatal("replaced receipt accepted")
	}

}
