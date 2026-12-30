package labbootstrap

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalBootstrap(t *testing.T) {
	if err := RunLocal(t.Context(), "fixture-run"); err != nil {
		t.Fatal(err)
	}
	if err := RunLocal(t.Context(), "../unsafe"); err == nil {
		t.Fatal("accepted invalid run")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(RunLocal(ctx, "fixture-run"), context.Canceled) {
		t.Fatal("ignored cancellation")
	}
}

func TestLocalBootstrapRejectsBrokenHandoff(t *testing.T) {
	const run = "fixture-run"
	for _, mode := range []string{"missing", "route-binding", "bad-ca", "unresolved", "outside", "issuer", "audience", "token", "expired", "host", "callback", "wrong-method", "missing-route", "status-down", "wrong-bearer", "replay"} {
		t.Run(mode, func(t *testing.T) {
			h := &runnerHandler{bearer: rand.Text()}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if mode == "status-down" && r.URL.Path == statusRoute.Path {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				h.ServeHTTP(w, r)
			}))
			defer server.Close()
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			b, err := stage(dir, run, server, h.bearer)
			if err != nil {
				t.Fatal(err)
			}
			replace := func(name, data string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
				b.manifest.Digests[name] = sha256.Sum256([]byte(data))
			}
			switch mode {
			case "missing":
				if err := os.Remove(filepath.Join(dir, "private/runner-route")); err != nil {
					t.Fatal(err)
				}
			case "route-binding":
				replace("private/runner-route", routeFile(b.config.HostID, b.config.Endpoint, runnerRoutes()[:2]))
			case "bad-ca":
				replace("private/database-ca.pem", "untrusted")
			case "unresolved":
				b.config.Resolve = func(context.Context, string) ([]net.IP, error) { return nil, errors.New("fixture resolution failure") }
			case "outside":
				b.config.Resolve = func(context.Context, string) ([]net.IP, error) { return []net.IP{net.IPv4(192, 0, 2, 1)}, nil }
			case "issuer":
				b.identity.issuer = "other"
			case "audience":
				b.identity.audience = "other"
			case "token":
				b.token = "unknown"
			case "expired":
				b.identity.claims.ExpiresAt = time.Now().Add(-time.Second)
			case "host":
				b.identity.claims.HostID = "another-host"
			case "callback":
				b.identity.claims.Callback += "/"
			case "wrong-method":
				b.identity.claims.Routes[2].Method = http.MethodGet
			case "missing-route":
				b.identity.claims.Routes = b.identity.claims.Routes[:2]
			case "wrong-bearer":
				replace("private/callback", b.config.Callback+"\nwrong")
			case "replay":
				if err := b.check(t.Context(), run); err != nil {
					t.Fatal(err)
				}
			}
			err = b.check(t.Context(), run)
			if err == nil {
				t.Fatal("accepted invalid handoff")
			}
			if strings.Contains(err.Error(), h.bearer) || strings.Contains(err.Error(), b.token) {
				t.Fatal("leaked credential")
			}
			if mode != "replay" && h.accepted.Load() {
				t.Fatal("unexpected authenticated callback")
			}
		})
	}
}
