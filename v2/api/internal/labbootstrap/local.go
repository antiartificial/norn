package labbootstrap

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"norn/v2/api/internal/labidentity"
)

var (
	localRun      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
	enrollRoute   = labidentity.Route{Method: http.MethodPost, Path: "/runner/enroll"}
	statusRoute   = labidentity.Route{Method: http.MethodGet, Path: "/runner/status"}
	callbackRoute = labidentity.Route{Method: http.MethodPost, Path: "/runner/callback"}
)

func runnerRoutes() []labidentity.Route {
	return []labidentity.Route{enrollRoute, statusRoute, callbackRoute}
}

// The staged route inventory must agree with both the local runner contract
// and the independent identity claims, even when the file digest is valid.
func routeFile(host, endpoint string, routes []labidentity.Route) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n%s\n", host, endpoint)
	for _, r := range routes {
		fmt.Fprintf(&b, "%s %s\n", r.Method, r.Path)
	}
	return b.String()
}

// RunLocal stages a synthetic runner and exercises the complete handoff on
// loopback. Success is local evidence only. It grants no deployment authority.
func RunLocal(ctx context.Context, run string) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if !localRun.MatchString(run) {
		return errors.New("invalid bootstrap rehearsal run")
	}
	dir, err := os.MkdirTemp("", "norn-bootstrap-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	bearer := rand.Text()
	handler := &runnerHandler{bearer: bearer}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: handler}}
	server.StartTLS()
	defer server.Close()
	bundle, err := stage(dir, run, server, bearer)
	if err != nil {
		return err
	}
	if err = bundle.check(ctx, run); err != nil {
		return err
	}
	if !handler.accepted.Load() {
		return errors.New("missing authenticated callback")
	}
	return ctx.Err()
}

// A fresh opaque token represents one synthetic OIDC issuance. The lookup
// models verified claims, not a real identity provider or JWT implementation.
type issuance struct {
	token, issuer, audience string
	claims                  labidentity.Claims
}

func (i *issuance) verify(_ context.Context, token string) (labidentity.Claims, error) {
	if i.token != token || i.issuer != "https://issuer.invalid" || i.audience != "local-runner" {
		return labidentity.Claims{}, errors.New("unrecognized rehearsal identity")
	}
	return i.claims, nil
}

type runnerHandler struct {
	bearer   string
	accepted atomic.Bool
}

func (h *runnerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch (labidentity.Route{Method: r.Method, Path: r.RequestURI}) {
	case enrollRoute, statusRoute:
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	case callbackRoute:
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+h.bearer)) != 1 || !h.accepted.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type bundle struct {
	dir, token string
	manifest   Manifest
	identity   *issuance
	config     labidentity.Config
}

func stage(dir, run string, server *httptest.Server, bearer string) (*bundle, error) {
	if err := os.Mkdir(filepath.Join(dir, "private"), 0700); err != nil {
		return nil, err
	}
	// The test certificate covers *.example.com. No system resolver is used.
	endpoint := "https://runner.example.com:" + fmt.Sprint(server.Listener.Addr().(*net.TCPAddr).Port)
	callback := endpoint + callbackRoute.Path
	host := "runner-" + run
	issue := &issuance{token: rand.Text(), issuer: "https://issuer.invalid", audience: "local-runner", claims: labidentity.Claims{
		HostID: host, Callback: callback, Routes: runnerRoutes(), ExpiresAt: time.Now().Add(time.Minute),
	}}
	b := &bundle{
		dir: dir, token: issue.token, identity: issue,
		manifest: Manifest{Run: run, Digests: make(map[string][32]byte)},
		config: labidentity.Config{
			Endpoint: endpoint, HostID: host, Callback: callback, Verify: issue.verify,
			Resolve: func(_ context.Context, hostname string) ([]net.IP, error) {
				if hostname != "runner.example.com" {
					return nil, errors.New("unknown rehearsal hostname")
				}
				return []net.IP{net.IPv4(127, 0, 0, 1)}, nil
			},
		},
	}
	files := map[string]string{
		"validator":               "fixture-validator/" + run,
		"requirements.lock":       "fixture-requirements/v1",
		"db-companion":            "fixture-companion/" + run,
		"private/ssh-closure":     "closed/" + host,
		"private/database-ca.pem": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})),
		"private/runner-route":    routeFile(host, endpoint, runnerRoutes()),
		"private/callback":        callback + "\n" + bearer,
	}
	for name, mode := range required {
		data := []byte(files[name])
		b.manifest.Digests[name] = sha256.Sum256(data)
		if err := os.WriteFile(filepath.Join(dir, name), data, mode); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func (b *bundle) check(ctx context.Context, run string) error {
	if err := Verify(b.dir, filepath.Join(b.dir, "private"), run, b.manifest); err != nil {
		return err
	}
	c := b.config
	routes, err := os.ReadFile(filepath.Join(b.dir, "private/runner-route"))
	if err != nil {
		return err
	}
	if c.HostID != "runner-"+run || c.Callback != c.Endpoint+callbackRoute.Path ||
		string(routes) != routeFile(c.HostID, c.Endpoint, runnerRoutes()) {
		return errors.New("runner route binding mismatch")
	}
	c.Routes = runnerRoutes()
	ca, err := os.ReadFile(filepath.Join(b.dir, "private/database-ca.pem"))
	if err != nil {
		return err
	}
	c.Roots = x509.NewCertPool()
	if !c.Roots.AppendCertsFromPEM(ca) {
		return errors.New("invalid rehearsal CA")
	}
	data, err := os.ReadFile(filepath.Join(b.dir, "private/callback"))
	if err != nil {
		return err
	}
	callback, bearer, ok := strings.Cut(string(data), "\n")
	if !ok || callback != c.Callback || bearer == "" {
		return errors.New("invalid callback material")
	}
	s, err := labidentity.Enroll(ctx, c, b.token)
	if err != nil {
		return err
	}
	defer s.Close()
	for _, route := range []labidentity.Route{enrollRoute, statusRoute} {
		if err := s.Probe(ctx, route); err != nil {
			return fmt.Errorf("route %s: %w", route.Path, err)
		}
	}
	return s.Callback(ctx, bearer)
}
