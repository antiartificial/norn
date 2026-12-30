package labprovider

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// GuestCommand must return a fresh local command that calls ServeGuest. The
// cluster supplies its directory and an inherited loopback listener on fd 3.
type GuestCommand func() *exec.Cmd

type guest struct {
	cmd *exec.Cmd
	url string
}

// Cluster is a disposable process lab, not a database or consensus emulator.
// Its API serializes lifecycle changes; every guest has a separate OS process.
type Cluster struct {
	mu      sync.Mutex
	dir     string
	factory GuestCommand
	guests  map[string]guest
	client  *http.Client
	closed  bool
}

var clusterRoles = []string{"management", "runner", "control-1", "control-2", "control-3", "ingress-1", "ingress-2"}

func NewCluster(factory GuestCommand) (*Cluster, error) {
	if factory == nil {
		return nil, errors.New("missing guest command")
	}
	dir, err := os.MkdirTemp("", "norn-local-lab-")
	if err != nil {
		return nil, err
	}
	c := &Cluster{dir: dir, factory: factory, guests: make(map[string]guest)}
	cert, err := labCertificate(dir)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	c.client = &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	for _, role := range clusterRoles {
		if err := c.start(role); err != nil {
			c.Close()
			return nil, err
		}
	}
	return c, nil
}

func (c *Cluster) start(role string) error {
	ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	defer ln.Close()
	f, err := ln.File()
	if err != nil {
		return err
	}
	defer f.Close()
	cmd := c.factory()
	if cmd == nil {
		return errors.New("nil guest command")
	}
	cmd.Env = []string{"NORN_LAB_DIR=" + c.dir, "NORN_LAB_ROLE=" + role}
	cmd.ExtraFiles = []*os.File{f}
	if err := cmd.Start(); err != nil {
		return err
	}
	c.guests[role] = guest{cmd: cmd, url: "https://" + ln.Addr().String()}
	return nil
}

// SetDatabaseReady persists a synthetic database readiness flag across restarts.
func (c *Cluster) SetDatabaseReady(ready bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("cluster closed")
	}
	path := filepath.Join(c.dir, "database-ready")
	if !ready {
		err := os.Remove(path)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return err
	}
	err = f.Sync()
	return errors.Join(err, f.Close())
}

// Ready verifies TLS and database readiness on all seven guest processes.
func (c *Cluster) Ready(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("cluster closed")
	}
	for _, role := range clusterRoles {
		g, ok := c.guests[role]
		if !ok {
			return fmt.Errorf("%s stopped", role)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.url+"/ready", nil)
		if err != nil {
			return err
		}
		resp, err := c.client.Do(req)
		if err != nil {
			return fmt.Errorf("%s: %w", role, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s not ready", role)
		}
	}
	return nil
}

// Fail kills and reaps a guest, preserving its durable files for Restart.
func (c *Cluster) Fail(role string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stop(role)
}
func (c *Cluster) stop(role string) error {
	g, ok := c.guests[role]
	if !ok {
		return ErrMissing
	}
	err := g.cmd.Process.Kill()
	if errors.Is(err, os.ErrProcessDone) {
		err = nil
	}
	_ = g.cmd.Wait()
	delete(c.guests, role)
	return err
}
func (c *Cluster) Restart(role string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errors.New("cluster closed")
	}
	valid := false
	for _, r := range clusterRoles {
		if r == role {
			valid = true
		}
	}
	if !valid {
		return ErrDenied
	}
	if _, ok := c.guests[role]; ok {
		if err := c.stop(role); err != nil {
			return err
		}
	}
	return c.start(role)
}
func (c *Cluster) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	var err error
	for role := range c.guests {
		err = errors.Join(err, c.stop(role))
	}
	c.client.CloseIdleConnections()
	return errors.Join(err, os.RemoveAll(c.dir))
}

// ServeGuest runs only when explicitly invoked by a local helper executable.
// It accepts the inherited listener, never creates a public listener, and uses
// only the synthetic files owned by its parent cluster.
func ServeGuest() error {
	dir, role := os.Getenv("NORN_LAB_DIR"), os.Getenv("NORN_LAB_ROLE")
	valid := false
	for _, r := range clusterRoles {
		if role == r {
			valid = true
		}
	}
	if dir == "" || !valid {
		return ErrDenied
	}
	f := os.NewFile(3, "lab-listener")
	if f == nil {
		return ErrDenied
	}
	defer f.Close()
	ln, err := net.FileListener(f)
	if err != nil {
		return err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		return ErrDenied
	}
	// Each process maintains a durable boot count in its own synthetic state.
	statePath := filepath.Join(dir, role+".boots")
	count := 0
	raw, err := os.ReadFile(statePath)
	if err == nil {
		count, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	state, err := os.OpenFile(statePath+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := fmt.Fprintln(state, count+1)
	syncErr := state.Sync()
	if err := errors.Join(writeErr, syncErr, state.Close()); err != nil {
		return err
	}
	if err := os.Rename(statePath+".tmp", statePath); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ready", func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(filepath.Join(dir, "database-ready")); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, role)
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12}}
	return server.ServeTLS(ln, filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
}

func labCertificate(dir string) (*x509.Certificate, error) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "disposable local lab"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		return nil, err
	}
	rawKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	for name, block := range map[string]*pem.Block{"cert.pem": {Type: "CERTIFICATE", Bytes: der}, "key.pem": {Type: "PRIVATE KEY", Bytes: rawKey}} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(block), 0600); err != nil {
			return nil, err
		}
	}
	return x509.ParseCertificate(der)
}
