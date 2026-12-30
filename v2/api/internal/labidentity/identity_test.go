package labidentity

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T) (Config, *atomic.Int32) {
	t.Helper()
	hits := new(atomic.Int32)
	listener := &memoryListener{connections: make(chan net.Conn), done: make(chan struct{})}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(http.StatusNoContent) })}}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	now := time.Now()
	routes := []Route{{"POST", "/runner/enroll"}, {"GET", "/runner/status"}, {"POST", "/runner/callback"}}
	c := Config{Dial: listener.dial, Endpoint: server.URL, HostID: "synthetic-host", Callback: server.URL + "/runner/callback", Roots: roots, Routes: routes,
		Resolve: func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("127.0.0.1")}, nil }, Now: func() time.Time { return now }}
	c.Verify = func(context.Context, string) (Claims, error) {
		return Claims{HostID: c.HostID, Callback: c.Callback, ExpiresAt: now.Add(time.Minute), Routes: routes}, nil
	}
	return c, hits
}

func TestEnrollmentFailClosed(t *testing.T) {
	for _, mode := range []string{"dns", "empty-dns", "external", "tls-host", "tls-trust", "oidc", "host", "expiry", "callback", "routes", "duplicate"} {
		t.Run(mode, func(t *testing.T) {
			c, hits := fixture(t)
			verify := c.Verify
			calls := 0
			c.Verify = func(ctx context.Context, token string) (Claims, error) {
				calls++
				claims, err := verify(ctx, token)
				switch mode {
				case "oidc":
					return Claims{}, errors.New("rejected")
				case "host":
					claims.HostID = "other"
				case "expiry":
					claims.ExpiresAt = c.Now()
				case "callback":
					claims.Callback += "/"
				case "routes":
					claims.Routes = []Route{{"GET", "/runner"}}
				case "duplicate":
					claims.Routes = []Route{c.Routes[0], c.Routes[0], c.Routes[2]}
				}
				return claims, err
			}
			switch mode {
			case "dns":
				c.Resolve = func(context.Context, string) ([]net.IP, error) { return nil, errors.New("synthetic NXDOMAIN") }
			case "empty-dns":
				c.Resolve = func(context.Context, string) ([]net.IP, error) { return nil, nil }
			case "external":
				c.Resolve = func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("192.0.2.1")}, nil }
			case "tls-host":
				c.Endpoint = strings.Replace(c.Endpoint, "127.0.0.1", "wrong.invalid", 1)
				c.Callback = c.Endpoint + "/runner/callback"
			case "tls-trust":
				c.Roots = x509.NewCertPool()
			}
			session, err := Enroll(context.Background(), c, "synthetic-token")
			if err == nil || session != nil {
				t.Fatal("failed open")
			}
			if hits.Load() != 0 {
				t.Fatal("HTTP request before enrollment")
			}
			if (mode == "dns" || mode == "empty-dns" || mode == "external" || strings.HasPrefix(mode, "tls-")) && calls != 0 {
				t.Fatal("OIDC called before DNS/TLS succeeded")
			}
		})
	}
}

func TestExactRoutesExpiryAndClosure(t *testing.T) {
	c, hits := fixture(t)
	s, err := Enroll(context.Background(), c, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, route := range c.Routes {
		if err := s.Probe(context.Background(), route); err != nil {
			t.Fatal(err)
		}
	}
	for _, route := range []Route{{"GET", "/runner"}, {"GET", "/runner/status/"}, {"POST", "/runner/status"}, {"GET", "/runner/status?extra=1"}, {"POST", "/runner/callback/"}} {
		if s.Probe(context.Background(), route) == nil {
			t.Fatalf("accepted %+v", route)
		}
	}
	if hits.Load() != 3 {
		t.Fatalf("requests = %d", hits.Load())
	}
	s.now = func() time.Time { return s.expires }
	if s.Probe(context.Background(), c.Routes[0]) == nil {
		t.Fatal("accepted expired session")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s.now = c.Now
	if s.Probe(context.Background(), c.Routes[0]) == nil {
		t.Fatal("accepted closed session")
	}
	if hits.Load() != 3 {
		t.Fatal("denied request reached server")
	}
}

// memoryListener carries real TLS records over net.Pipe without opening sockets.
type memoryListener struct {
	connections chan net.Conn
	done        chan struct{}
	once        sync.Once
}

func (l *memoryListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.connections:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *memoryListener) Close() error { l.once.Do(func() { close(l.done) }); return nil }
func (l *memoryListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 443}
}
func (l *memoryListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	a, b := net.Pipe()
	select {
	case l.connections <- b:
		return a, nil
	case <-ctx.Done():
		a.Close()
		b.Close()
		return nil, ctx.Err()
	case <-l.done:
		a.Close()
		b.Close()
		return nil, net.ErrClosed
	}
}

func TestCloseCancelsInFlightProbe(t *testing.T) {
	c, _ := fixture(t)
	dial := c.Dial
	started := make(chan struct{})
	var calls atomic.Int32
	c.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if calls.Add(1) == 1 {
			return dial(ctx, network, address)
		}
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s, err := Enroll(context.Background(), c, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	done := make(chan error, 1)
	go func() { done <- s.Probe(context.Background(), c.Routes[0]) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("probe did not start")
	}
	s.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("closed probe succeeded")
		}
	case <-time.After(time.Second):
		t.Fatal("closure did not cancel probe")
	}
}
