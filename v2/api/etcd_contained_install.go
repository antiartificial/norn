package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/config"
	"norn/v2/api/handler"
	"norn/v2/api/internal/containedreview"
	"norn/v2/api/startup"
	"norn/v2/api/store"
)

const containedInstallArgument = "--norn-local-review-bootstrap"
const containedInstallPrefix = "/norn-local-qualification/"

func localReviewMode(cfg *config.Config, b startup.ControlBackendConfig) bool {
	return cfg != nil && len(cfg.APIToken) >= 32 && localReviewTransport(cfg, b)
}

func localReviewTransport(cfg *config.Config, b startup.ControlBackendConfig) bool {
	if cfg == nil || cfg.Profile != "development" || !cfg.EnvironmentExplicit || cfg.Environment != "development" ||
		!cfg.RequireExplicitAuth || cfg.FleetContainedReviewVerifierEnabled || cfg.FleetContainedReviewPublicKey != "" ||
		b.Backend != startup.BackendEtcd || b.SourceValidation || len(b.EtcdEndpoints) != 1 ||
		b.EtcdUsername != "" || b.EtcdPassword != "" {
		return false
	}
	scheme := "http"
	if b.EtcdCAFile != "" || b.EtcdCertFile != "" || b.EtcdKeyFile != "" {
		for _, path := range []string{b.EtcdCAFile, b.EtcdCertFile, b.EtcdKeyFile} {
			if !filepath.IsAbs(path) || filepath.Clean(path) != path {
				return false
			}
		}
		scheme = "https"
	}
	endpoint := regexp.MustCompile("^" + scheme + `://127\.0\.0\.1:([1-9][0-9]{0,4})$`).FindStringSubmatch(b.EtcdEndpoints[0])
	if endpoint == nil {
		return false
	}
	port, _ := strconv.Atoi(endpoint[1])
	id, err := uuid.Parse(strings.TrimPrefix(b.EtcdPrefix, containedInstallPrefix))
	return port <= 65535 && err == nil && id.Version() == 4 && id.Variant() == uuid.RFC4122 && b.EtcdPrefix == containedInstallPrefix+id.String()
}

// Bind new mutual TLS installations to their endpoint and trust bundle.
// The runtime uses a different client identity from the installer.
func registryTransportBinding(b startup.ControlBackendConfig) (string, error) {
	if b.EtcdCAFile == "" {
		return "", nil
	}
	ca, err := os.ReadFile(b.EtcdCAFile)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(ca)
	return "mtls-v1 " + b.EtcdEndpoints[0] + " " + hex.EncodeToString(digest[:]) + "\n", nil
}

// A fresh disposable installation only. Never resume an ambiguous commit or
// activate any bearer before the installer has synced the entire private bundle.
func installLocalReview(cfg *config.Config, b startup.ControlBackendConfig, dir string) error {
	return installLocalReviewWith(cfg, b, dir, syncLocalBundle)
}

func installLocalReviewWith(cfg *config.Config, b startup.ControlBackendConfig, dir string, stage func(string, map[string][]byte) error) error {
	if !localReviewMode(cfg, b) {
		return errors.New("isolated development review bootstrap required")
	}
	parent := filepath.Dir(dir)
	real, err := filepath.EvalSymlinks(parent)
	info, statErr := os.Stat(parent)
	if err != nil || statErr != nil || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || real != parent || !info.IsDir() || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("private installer directory required")
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	client, err := newEtcdClient(b)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	now := time.Now().UTC()
	secret, prefix := cfg.APIToken, b.EtcdPrefix
	marker, err := newEtcdBootstrapRecord(etcdBootstrapRequest{Output: filepath.Join(dir, "publisher.token"), Subject: "fleet-contained-review-verifier:qualification", Scopes: []string{handler.ScopeFleetContainedReviewVerify}, TTL: time.Hour}, secret, now)
	if err != nil {
		return err
	}
	writes := []clientv3.Op{}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	observerPub, observerKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	observerPin := hex.EncodeToString(observerPub)
	if !containedreview.ValidPin(observerPin) || observerPin == hex.EncodeToString(pub) {
		return errors.New("independent observer key unavailable")
	}
	files := map[string][]byte{"bot-observer.seed": observerKey.Seed(), "bot-observer.pub": []byte(observerPin + "\n"), "collector.seed": key.Seed(), "collector.pub": []byte(hex.EncodeToString(pub) + "\n")}
	roles := []string{"publisher", "collector", "operator"}
	markerLine := ""
	reservePin := os.Getenv("NORN_LOCAL_REVIEW_RESERVER_CERT_SHA256")
	if reservePin != "" && os.Getenv("NORN_LOCAL_REVIEW_HELD_READERS") != "1" {
		return errors.New("local reservation requires held readers")
	}
	if flag := os.Getenv("NORN_LOCAL_REVIEW_HELD_READERS"); flag != "" {
		if flag != "1" || b.EtcdCAFile == "" {
			return errors.New("isolated held readers require mutual TLS")
		}
		roles = append(roles, "journal", "authority")
		runtimePin := os.Getenv("NORN_LOCAL_REVIEW_RUNTIME_CERT_SHA256")
		installer, readErr := os.ReadFile(b.EtcdCertFile)
		installerHash := sha256.Sum256(installer)
		if readErr != nil || !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(runtimePin) || runtimePin == hex.EncodeToString(installerHash[:]) {
			return errors.New("pin a separate isolated runtime certificate")
		}
		if reservePin != "" {
			if !regexp.MustCompile("^[a-f0-9]{64}$").MatchString(reservePin) || reservePin == runtimePin || reservePin == hex.EncodeToString(installerHash[:]) {
				return errors.New("pin a distinct local reservation certificate")
			}
			writes = append(writes, clientv3.OpPut(prefix+reservePinKey, reservePin))
		}
		markerLine = "runtime-cert-v1 " + runtimePin + "\n" + readerMarker
	}
	for _, role := range roles {
		record := &marker.Token
		if role != "publisher" {
			scopes := []string{handler.ScopeAPIRead}
			if role == "operator" {
				scopes = append(scopes, handler.ScopePlatformOperate)
			}
			record, err = handler.NewManagedAccessTokenRecord("fleet-contained-review-"+role+":qualification", scopes, time.Hour, now)
			if err != nil {
				return err
			}
		}
		raw, err := json.Marshal(record)
		if err != nil {
			return err
		}
		writes = append(writes, clientv3.OpPut(etcdBootstrapTokenKey(prefix, record.JTI), string(raw)))
		bearer, err := handler.SignManagedAccessToken(secret, record)
		if err != nil {
			return err
		}
		files[role+".token"] = []byte(bearer + "\n")
	}
	reservation := uuid.NewString()
	result, err := client.Txn(ctx).If(clientv3.Compare(clientv3.Version(prefix+"/"), "=", 0).WithPrefix(), clientv3.Compare(clientv3.Version(prefix), "=", 0)).Then(clientv3.OpPut(prefix, reservation)).Commit()
	if err != nil || !result.Succeeded {
		return errors.New("fresh registry not confirmed, quarantine installation")
	}
	// Until the final transaction the prefix holds only a non-secret
	// reservation. File failures and process death cannot enable partial roles.
	if err = stage(dir, files); err != nil {
		return err
	}
	// A prepared file alone carries no authority. Only the matching
	// registry transaction commits it with the roles, pin and bootstrap.
	binding, err := registryTransportBinding(b)
	if err != nil {
		return err
	}
	receipt := prefix + "\n" + hex.EncodeToString(pub) + "\n" + reservation + "\n" + observerPin + "\n" + markerLine + binding
	if err = stage(dir, map[string][]byte{"prepared": []byte(receipt)}); err != nil {
		return err
	}
	published := time.Now().UTC()
	marker.PublishedAt = &published
	encoded, err := json.Marshal(marker)
	if err != nil {
		return err
	}
	writes = append(writes, clientv3.OpPut(prefix+"/qualification/bot-observer-pin", observerPin), clientv3.OpPut(prefix+"/qualification/receipt", receipt), clientv3.OpPut(prefix+"/qualification/collector-pin", hex.EncodeToString(pub)), clientv3.OpPut(etcdBootstrapMarkerKey(prefix), string(encoded)), clientv3.OpDelete(prefix))
	result, err = client.Txn(ctx).If(clientv3.Compare(clientv3.Value(prefix), "=", reservation),
		clientv3.Compare(clientv3.ModRevision(prefix), "=", result.Header.Revision),
		clientv3.Compare(clientv3.Version(prefix+"/"), "=", 0).WithPrefix()).Then(writes...).Commit()
	if err != nil || !result.Succeeded {
		return errors.New("publication unconfirmed, quarantine installation")
	}
	return nil
}

func syncLocalBundle(dir string, files map[string][]byte) error {
	parent := filepath.Dir(dir)
	for name, data := range files {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(data)
		if errors.Join(err, f.Sync(), f.Close()) != nil {
			return errors.New("incomplete private bundle, quarantine installation")
		}
	}
	for _, path := range []string{dir, parent} {
		d, err := os.Open(path)
		if err != nil {
			return err
		}
		if errors.Join(d.Sync(), d.Close()) != nil {
			return errors.New("private bundle durability unconfirmed")
		}
	}
	return nil
}

func localReviewInstallation(cfg *config.Config, b startup.ControlBackendConfig, kv clientv3.KV) (string, bool) {
	pin, revision := verifiedLocalInstallation(cfg, b, kv)
	return pin, revision > 0
}

func verifiedLocalInstallation(cfg *config.Config, b startup.ControlBackendConfig, kv clientv3.KV) (string, int64) {
	return verifyLocalMode(cfg, b, kv, false)
}
func verifyLocalMode(cfg *config.Config, b startup.ControlBackendConfig, kv clientv3.KV, reserve bool) (string, int64) {
	if cfg == nil || cfg.BindAddr != "127.0.0.1" || cfg.FleetGitHubRepository != "" || cfg.FleetLifecycleExecutionRequestEnabled || cfg.FleetLifecycleExecutionVerifierEnabled || !cfg.FleetContainedReviewVerifierEnabled || !cfg.FleetLifecyclePlanVerifierEnabled || !cfg.FleetLifecycleApprovalChallengeEnabled {
		return "", 0
	}
	base := *cfg
	base.FleetContainedReviewVerifierEnabled = false
	base.FleetContainedReviewPublicKey = ""
	if !localReviewMode(&base, b) {
		return "", 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	path := filepath.Join(os.Getenv("CREDENTIALS_DIRECTORY"), "receipt")
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", 0
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 512 || info.Mode().Perm()&0022 != 0 {
		return "", 0
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.HasPrefix(string(data), b.EtcdPrefix+"\n"+cfg.FleetContainedReviewPublicKey+"\n") {
		return "", 0
	}
	result, err := kv.Txn(ctx).Then(clientv3.OpGet(b.EtcdPrefix+"/qualification/collector-pin"), clientv3.OpGet(b.EtcdPrefix+"/qualification/receipt"), clientv3.OpGet(b.EtcdPrefix+"/qualification/bot-observer-pin")).Commit()
	if err != nil || len(result.Responses) != 3 {
		return "", 0
	}
	pin := result.Responses[0].GetResponseRange().Kvs
	receipt := result.Responses[1].GetResponseRange().Kvs
	valid := len(pin) == 1 && len(receipt) == 1 && pin[0].Version == 1 && receipt[0].Version == 1 && pin[0].CreateRevision == receipt[0].CreateRevision && string(pin[0].Value) == cfg.FleetContainedReviewPublicKey && string(receipt[0].Value) == string(data)
	if !valid {
		return "", 0
	}
	binding, err := registryTransportBinding(b)
	if err != nil || !strings.HasSuffix(string(data), binding) {
		return "", 0
	}
	text := strings.TrimSuffix(string(data), binding)
	readers := strings.HasSuffix(text, readerMarker)
	if (reserve && !readers) || (readers && binding == "") {
		return "", 0
	}
	if readers {
		cert, readErr := os.ReadFile(b.EtcdCertFile)
		digest := sha256.Sum256(cert)
		suffix := "runtime-cert-v1 " + hex.EncodeToString(digest[:]) + "\n" + readerMarker
		if reserve {
			row, e := kv.Get(ctx, b.EtcdPrefix+reservePinKey)
			if e != nil || row == nil || len(row.Kvs) != 1 || row.Kvs[0].CreateRevision != receipt[0].CreateRevision || row.Kvs[0].Version != 1 || string(row.Kvs[0].Value) != hex.EncodeToString(digest[:]) || strings.HasSuffix(text, suffix) {
				return "", 0
			}
			parts := strings.Split(strings.TrimSuffix(text, readerMarker), "\n")
			if len(parts) != 6 || !regexp.MustCompile("^runtime-cert-v1 [a-f0-9]{64}$").MatchString(parts[4]) {
				return "", 0
			}
			suffix = parts[4] + "\n" + readerMarker
		}
		if readErr != nil || !strings.HasSuffix(text, suffix) {
			return "", 0
		}
		text = strings.TrimSuffix(text, suffix)
	}
	lines := strings.Split(text, "\n")
	if (len(lines) != 4 && len(lines) != 5) || lines[len(lines)-1] != "" || uuid.Validate(lines[2]) != nil {
		return "", 0
	}
	observer := result.Responses[2].GetResponseRange().Kvs
	// Original three-line installations retain manual review only.
	if len(lines) == 4 {
		if readers || len(observer) != 0 {
			return "", 0
		}
		return "", receipt[0].CreateRevision
	}
	if len(observer) != 1 || observer[0].Version != 1 || observer[0].CreateRevision != receipt[0].CreateRevision || string(observer[0].Value) != lines[3] || !containedreview.ValidPin(lines[3]) || lines[3] == cfg.FleetContainedReviewPublicKey {
		return "", 0
	}
	return lines[3], receipt[0].CreateRevision
}

// Only credentials from the original atomic installation may enter this
// router. A later credential with an identical subject is not a substitute.
func installedRoleIDs(kv clientv3.KV, prefix string) (map[string]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := kv.Txn(ctx).Then(clientv3.OpGet(prefix+"/qualification/receipt"), clientv3.OpGet(prefix+"/auth/token/", clientv3.WithPrefix(), clientv3.WithLimit(6))).Commit()
	invalid := errors.New("isolated identity set unconfirmed")
	if err != nil || len(result.Responses) != 2 {
		return nil, invalid
	}
	receipt := result.Responses[0].GetResponseRange().Kvs
	records := result.Responses[1].GetResponseRange().Kvs
	if len(receipt) != 1 || receipt[0].Version != 1 {
		return nil, invalid
	}
	expected := map[string][]string{
		"fleet-contained-review-collector:qualification": {handler.ScopeAPIRead},
		"fleet-contained-review-operator:qualification":  {handler.ScopeAPIRead, handler.ScopePlatformOperate},
		"fleet-contained-review-verifier:qualification":  {handler.ScopeFleetContainedReviewVerify},
	}
	if strings.Contains(string(receipt[0].Value), "\n"+readerMarker+"mtls-v1 ") {
		expected[journalSubject] = []string{handler.ScopeAPIRead}
		expected[authoritySubject] = []string{handler.ScopeAPIRead}
	}
	if len(records) != len(expected) {
		return nil, invalid
	}
	ids := map[string]string{}
	for _, row := range records {
		var token store.AccessToken
		if row.Version != 1 || row.CreateRevision != receipt[0].CreateRevision || json.Unmarshal(row.Value, &token) != nil || token.JTI == "" || string(row.Key) != etcdBootstrapTokenKey(prefix, token.JTI) || !token.ExpiresAt.After(time.Now()) || token.RevokedAt != nil {
			return nil, invalid
		}
		scopes, ok := expected[token.Subject]
		if !ok || !sameBootstrapScopes(scopes, token.Scopes) {
			return nil, invalid
		}
		ids[token.Subject] = token.JTI
		delete(expected, token.Subject)
	}
	return ids, nil
}

// Verify all installation keys in one linearizable snapshot. A same-value
// rewrite or delete/recreate cannot restore the original modification revision.
func installedRegistryGuard(kv clientv3.KV, prefix string, revision int64, observer bool, ids map[string]string) func(context.Context) bool {
	return func(parent context.Context) bool {
		if revision <= 0 || !validReaderSet(ids) {
			return false
		}
		ctx, cancel := context.WithTimeout(parent, 3*time.Second)
		defer cancel()
		expected := installationComparisons(prefix, revision, observer, ids)
		result, err := kv.Txn(ctx).If(expected...).Then(clientv3.OpGet(prefix+"/auth/token/", clientv3.WithPrefix(), clientv3.WithCountOnly())).Commit()
		return err == nil && result != nil && result.Succeeded && len(result.Responses) == 1 && result.Responses[0].GetResponseRange() != nil && result.Responses[0].GetResponseRange().Count == int64(len(ids))
	}
}

func installationComparisons(prefix string, revision int64, observer bool, ids map[string]string) []clientv3.Cmp {
	if revision <= 0 || !validReaderSet(ids) {
		return nil
	}
	expected := []clientv3.Cmp{}
	for _, key := range []string{"/qualification/receipt", "/qualification/collector-pin"} {
		expected = append(expected, clientv3.Compare(clientv3.ModRevision(prefix+key), "=", revision))
	}
	observerRevision := int64(0)
	if observer {
		observerRevision = revision
	}
	expected = append(expected, clientv3.Compare(clientv3.ModRevision(prefix+"/qualification/bot-observer-pin"), "=", observerRevision))
	for _, id := range ids {
		expected = append(expected, clientv3.Compare(clientv3.ModRevision(etcdBootstrapTokenKey(prefix, id)), "=", revision))
	}

	// No token added after the original atomic issuance may coexist.
	return append(expected, clientv3.Compare(clientv3.ModRevision(prefix+"/auth/token/"), "=", revision).WithPrefix())
}
