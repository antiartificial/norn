package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/etcdstore"
	"norn/v2/api/handler"
)

// A one-shot local process per role. The test supervisor remains the trust root.
// No bearer or signing key is passed as a command argument or environment value.
type observationIssue struct {
	Endpoint, Prefix, Secret, Scope string
}

func TestDisposableObservationIssuer(t *testing.T) {
	if os.Getenv("NORN_TEST_OBSERVATION_ISSUER_CHILD") != "1" {
		t.Skip("only run as the local authority test's child")
	}
	out := os.NewFile(3, "issued")
	if out == nil {
		t.Fatal("missing private output descriptor")
	}
	defer out.Close()
	var req observationIssue
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 2049))
	if err != nil || len(input) > 2048 || json.Unmarshal(input, &req) != nil {
		t.Fatal("invalid local issuer request")
	}
	const root = "/norn-test/fleet-target-routes/"
	id, err := uuid.Parse(strings.TrimPrefix(req.Prefix, root))
	if err != nil || id.Version() != 4 || req.Prefix != root+id.String() || !localObservationEndpoints(req.Endpoint) || len(req.Secret) < 32 {
		t.Fatal("invalid local scope")
	}
	var subject string
	switch req.Scope {
	case handler.ScopeAPIRead:
		subject = "qualification-observation-reader"
	case handler.ScopeFleetLifecycleWorkloadVerify:
		subject = "fleet-lifecycle-workload-verifier:work-staging"
	default:
		t.Fatal("unsupported role")
	}
	client, err := clientv3.New(clientv3.Config{Endpoints: strings.Split(req.Endpoint, ","), DialTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal("local registry unavailable")
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	bearer, _, err := handler.IssueManagedAccessToken(ctx, req.Secret, etcdstore.NewAuthStore(client, req.Prefix), subject, []string{req.Scope}, 5*time.Minute)
	if err != nil || len(bearer) > 2048 {
		t.Fatal("issuance failed")
	}
	if _, err = out.WriteString(bearer); err != nil {
		t.Fatal("private handoff failed")
	}
}

func issueObservationCredential(t *testing.T, registry *etcdstore.AuthStore, request observationIssue) (string, string) {
	t.Helper()
	if os.Getenv("NORN_TEST_SEPARATE_OBSERVATION_ISSUER") != "1" {
		subject := "qualification-observation-reader"
		if request.Scope == handler.ScopeFleetLifecycleWorkloadVerify {
			subject = "fleet-lifecycle-workload-verifier:work-staging"
		}
		bearer, record, err := handler.IssueManagedAccessToken(t.Context(), request.Secret, registry, subject, []string{request.Scope}, 5*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return bearer, record.JTI
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	msg, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestDisposableObservationIssuer$")
	cmd.Stdin = bytes.NewReader(msg)
	cmd.ExtraFiles = []*os.File{w}
	cmd.Env = []string{"NORN_TEST_OBSERVATION_ISSUER_CHILD=1", "HOME=" + t.TempDir(), "PATH=/usr/bin:/bin"}
	err = cmd.Run()
	w.Close()
	if err != nil {
		t.Fatalf("isolated issuer failed: %v", err)
	}
	raw, err := readObservationBearer(ctx, r)
	if err != nil {
		t.Fatal("credential delivery failed")
	}
	principal, ok := handler.VerifyAccessTokenWithIdentityStore(request.Secret, string(raw), time.Time{}, registry)
	if !ok || principal.TokenID == "" || len(principal.Scopes) != 1 || principal.Scopes[0] != request.Scope {
		t.Fatal("issued registry identity not confirmed")
	}
	t.Log("separate issuer exited, registry verified", request.Scope)
	return string(raw), principal.TokenID
}

func localObservationEndpoints(endpoints string) bool {
	for _, endpoint := range strings.Split(endpoints, ",") {
		raw, ok := strings.CutPrefix(endpoint, "http://")
		address, err := netip.ParseAddrPort(raw)
		if !ok || err != nil || address.String() != raw || address.Port() == 0 || address.Addr() != netip.MustParseAddr("127.0.0.1") {
			return false
		}
	}
	return true
}

func readObservationBearer(ctx context.Context, r io.Reader) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(io.LimitReader(r, 2049))
	if err != nil || len(raw) > 2048 || len(raw) == 0 || bytes.Count(raw, []byte(".")) != 2 || !bytes.Equal(bytes.TrimSpace(raw), raw) {
		return nil, errors.New("malformed private handoff")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return raw, nil
}

func TestObservationIssuerBoundaries(t *testing.T) {
	good := "http://127.0.0.1:21453"
	if !localObservationEndpoints(good + ",http://127.0.0.1:21454") {
		t.Fatal("local endpoint list rejected")
	}
	for _, invalid := range []string{"", good + ",", "http://127.0.0.1:0", "http://127.0.0.1:65536", "http://localhost:1234", good + "/", good + ",http://192.0.2.1:1234", "https://127.0.0.1:1234", "http://user@127.0.0.1:1234"} {
		if localObservationEndpoints(invalid) {
			t.Errorf("unexpected endpoint acceptance %q", invalid)
		}
	}
	for _, invalid := range []string{"", "partial", "first.second", "a.b.c\n", "a.b." + strings.Repeat("x", 2045)} {
		if _, err := readObservationBearer(t.Context(), strings.NewReader(invalid)); err == nil {
			t.Error("invalid handoff accepted")
		}
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := readObservationBearer(ctx, strings.NewReader("a.b.c")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("expired issuer handoff accepted")
	}
}
