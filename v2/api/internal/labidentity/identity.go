// Package labidentity rehearses identity-bound connectivity on loopback only.
// It does not configure networking or implement an OIDC provider.
package labidentity

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

type Route struct{ Method, Path string }
type Claims struct {
	HostID, Callback string
	ExpiresAt        time.Time
	Routes           []Route
}

// Verify must validate the synthetic OIDC token, including issuer and audience.
type Config struct {
	// Dial optionally supplies a trusted in-memory connection for socket-free tests.
	Dial                       func(context.Context, string, string) (net.Conn, error)
	Endpoint, HostID, Callback string
	Roots                      *x509.CertPool
	Routes                     []Route
	Resolve                    func(context.Context, string) ([]net.IP, error)
	Verify                     func(context.Context, string) (Claims, error)
	Now                        func() time.Time
}

type Session struct {
	mu        sync.Mutex
	closed    bool
	endpoint  string
	callback  Route
	expires   time.Time
	now       func() time.Time
	routes    map[Route]bool
	client    *http.Client
	transport *http.Transport
	cancel    context.CancelFunc
	lifetime  context.Context
}

// Enroll resolves and verifies TLS before asking the injected OIDC verifier.
// Every resolved address must be loopback; the selected address is pinned.
func Enroll(ctx context.Context, c Config, token string) (*Session, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || c.Roots == nil || c.Resolve == nil || c.Verify == nil || c.HostID == "" || token == "" {
		return nil, errors.New("invalid enrollment configuration")
	}
	cb, err := url.Parse(c.Callback)
	if err != nil || cb.Scheme != u.Scheme || cb.Host != u.Host || cb.User != nil || cb.Path == "" || c.Callback != c.Endpoint+cb.Path || cb.RawQuery != "" || cb.Fragment != "" {
		return nil, errors.New("invalid callback")
	}
	routes := make(map[Route]bool)
	for _, r := range c.Routes {
		p, e := url.ParseRequestURI(r.Path)
		if e != nil || p.Path != r.Path || p.RawQuery != "" || r.Method == "" || routes[r] {
			return nil, errors.New("invalid route")
		}
		routes[r] = true
	}
	if len(routes) == 0 {
		return nil, errors.New("no runner routes")
	}
	ips, err := c.Resolve(ctx, u.Hostname())
	if err != nil {
		return nil, fmt.Errorf("resolve: %w", err)
	}
	if len(ips) == 0 {
		return nil, errors.New("resolve: no addresses")
	}
	for _, ip := range ips {
		if !ip.IsLoopback() {
			return nil, errors.New("resolve: non-loopback address")
		}
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	address := net.JoinHostPort(ips[0].String(), port)
	dial := c.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: 2 * time.Second}).DialContext
	}
	tlsConfig := &tls.Config{RootCAs: c.Roots.Clone(), ServerName: u.Hostname(), MinVersion: tls.VersionTLS12}
	dialTLS := func(ctx context.Context) (net.Conn, error) {
		raw, err := dial(ctx, "tcp", address)
		if err != nil {
			return nil, err
		}
		conn := tls.Client(raw, tlsConfig)
		handshakeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := conn.HandshakeContext(handshakeCtx); err != nil {
			raw.Close()
			return nil, err
		}
		return conn, nil
	}
	conn, err := dialTLS(ctx)
	if err != nil {
		return nil, fmt.Errorf("tls: %w", err)
	}
	if err := conn.Close(); err != nil {
		return nil, err
	}
	claims, err := c.Verify(ctx, token)
	if err != nil {
		return nil, fmt.Errorf("oidc: %w", err)
	}
	now := c.Now
	if now == nil {
		now = time.Now
	}
	if claims.HostID != c.HostID || claims.Callback != c.Callback || !now().Before(claims.ExpiresAt) || len(claims.Routes) != len(routes) {
		return nil, errors.New("enrollment binding rejected")
	}
	seen := make(map[Route]bool)
	for _, r := range claims.Routes {
		if !routes[r] || seen[r] {
			return nil, errors.New("runner routes rejected")
		}
		seen[r] = true
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	transport := &http.Transport{DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialTLS(ctx)
	}}
	lifetime, cancel := context.WithCancel(context.Background())
	return &Session{endpoint: c.Endpoint, callback: Route{http.MethodPost, cb.Path}, expires: claims.ExpiresAt, now: now, routes: routes, transport: transport, lifetime: lifetime, cancel: cancel,
		client: &http.Client{Transport: transport, Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect denied") }}}, nil
}

// Probe permits only the exact enrolled method/path. Bodies are closed here.
func (s *Session) Probe(ctx context.Context, route Route) error {
	return s.probe(ctx, route, "")
}

// Callback sends a synthetic bearer only to the enrolled callback POST.
// Never surface a reflected credential in a redirect, URL or transport error.
func (s *Session) Callback(ctx context.Context, bearer string) error {
	if bearer == "" || s.probe(ctx, s.callback, bearer) != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errors.New("synthetic callback failed")
	}
	return nil
}

func (s *Session) probe(ctx context.Context, route Route, bearer string) error {
	s.mu.Lock()
	if s.closed || !s.now().Before(s.expires) || !s.routes[route] {
		s.mu.Unlock()
		return errors.New("probe denied")
	}
	requestCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.lifetime, cancel)
	s.mu.Unlock()
	defer cancel()
	defer stop()
	req, err := http.NewRequestWithContext(requestCtx, route.Method, s.endpoint+route.Path, nil)
	if err != nil {
		return err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("probe status: %d", response.StatusCode)
	}
	return nil
}

// Close revokes the session, cancels in-flight probes and closes idle sockets.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.cancel()
	s.transport.CloseIdleConnections()
	return nil
}
