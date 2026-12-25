// Package launchroute provides a loopback-only HTTP front door for a
// disposable guided-launch fixture.
package launchroute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"regexp"
	"sync"
	"time"
)

const requestTimeout = 2 * time.Second

var revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

type target struct {
	port     int
	revision string
}

// Router is a loopback HTTP front door whose active fixture can be promoted
// atomically.
type Router struct {
	server *http.Server
	url    string
	port   int
	done   chan struct{}

	mu     sync.RWMutex
	active target

	promoteMu sync.Mutex
	closeOnce sync.Once
	closeErr  error
}

// Start binds a new, initially unconfigured router to an ephemeral IPv4
// loopback port.
func Start(ctx context.Context) (*Router, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen on loopback: %w", err)
	}

	tcpAddress, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		return nil, fmt.Errorf("unexpected listener address %T", listener.Addr())
	}
	router := &Router{
		url:  "http://" + listener.Addr().String(),
		port: tcpAddress.Port,
		done: make(chan struct{}),
	}
	router.server = &http.Server{
		Handler:           http.HandlerFunc(router.serveHTTP),
		ReadHeaderTimeout: requestTimeout,
		IdleTimeout:       requestTimeout,
	}

	go func() {
		defer close(router.done)
		_ = router.server.Serve(listener)
	}()
	go func() {
		select {
		case <-ctx.Done():
			_ = router.Close()
		case <-router.done:
		}
	}()

	return router, nil
}

// URL returns the router's loopback base URL.
func (r *Router) URL() string {
	return r.url
}

// Close stops the router. It is safe to call more than once.
func (r *Router) Close() error {
	r.closeOnce.Do(func() {
		r.closeErr = r.server.Close()
		<-r.done
	})
	return r.closeErr
}

// Active returns the currently promoted fixture port and revision. An
// unconfigured router returns zero values.
func (r *Router) Active() (int, string) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.active.port, r.active.revision
}

// Promote verifies a fixture directly, switches the front door atomically,
// and verifies the front door through a separate HTTP request. A failed front
// door verification restores the previous target.
func (r *Router) Promote(ctx context.Context, port int, revision string) error {
	r.promoteMu.Lock()
	defer r.promoteMu.Unlock()

	if err := Check(ctx, port, revision); err != nil {
		return fmt.Errorf("check promotion target: %w", err)
	}

	r.mu.Lock()
	previous := r.active
	r.active = target{port: port, revision: revision}
	r.mu.Unlock()

	if err := Check(ctx, r.port, revision); err != nil {
		r.mu.Lock()
		r.active = previous
		r.mu.Unlock()
		return fmt.Errorf("check promoted front door: %w", err)
	}
	return nil
}

// Check verifies that the exact loopback fixture port serves the expected
// plain-text revision at GET /healthz.
func Check(ctx context.Context, port int, revision string) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("invalid loopback port %d", port)
	}
	if !revisionPattern.MatchString(revision) {
		return errors.New("revision must be 40 lowercase hexadecimal characters")
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), nil)
	if err != nil {
		return fmt.Errorf("create health request: %w", err)
	}
	request.Close = true

	transport := &http.Transport{
		Proxy:                 nil,
		DisableCompression:    true,
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: requestTimeout,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not allowed")
		},
	}

	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("request loopback health: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("loopback health returned %s", response.Status)
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "text/plain" {
		return fmt.Errorf("loopback health content type is not text/plain")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, int64(len(revision)+2)))
	if err != nil {
		return fmt.Errorf("read loopback health: %w", err)
	}
	if string(body) != revision && string(body) != revision+"\n" {
		return errors.New("loopback health revision does not match")
	}
	return nil
}

func (r *Router) serveHTTP(w http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet || request.URL.Path != "/healthz" || request.URL.RawQuery != "" {
		http.NotFound(w, request)
		return
	}

	r.mu.RLock()
	current := r.active
	r.mu.RUnlock()
	if current.port == 0 {
		http.Error(w, "router is not configured", http.StatusServiceUnavailable)
		return
	}
	if err := Check(request.Context(), current.port, current.revision); err != nil {
		http.Error(w, "active fixture is unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, current.revision)
}
