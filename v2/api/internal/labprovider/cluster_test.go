package labprovider

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLabGuestProcess(t *testing.T) {
	if os.Getenv("NORN_LAB_DIR") == "" {
		return
	}
	if err := ServeGuest(); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func newTestCluster(t *testing.T) *Cluster {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewCluster(func() *exec.Cmd { return exec.Command(exe, "-test.run=^TestLabGuestProcess$") })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	return c
}
func awaitReady(t *testing.T, c *Cluster) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		err := c.Ready(ctx)
		if err == nil {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(err)
		case <-time.After(10 * time.Millisecond):
		}
	}
}
func TestClusterFailureRestartCleanup(t *testing.T) {
	c := newTestCluster(t)
	if len(c.guests) != 7 {
		t.Fatal("missing roles")
	}
	if c.Ready(context.Background()) == nil {
		t.Fatal("database unexpectedly ready")
	}
	if err := c.SetDatabaseReady(true); err != nil {
		t.Fatal(err)
	}
	awaitReady(t, c)
	for _, role := range clusterRoles {
		old := c.guests[role]
		if err := c.Fail(role); err != nil {
			t.Fatal(err)
		}
		if old.cmd.ProcessState == nil {
			t.Fatal("child not reaped")
		}
		if c.Ready(context.Background()) == nil {
			t.Fatal("dead guest ready")
		}
		if err := c.Restart(role); err != nil {
			t.Fatal(err)
		}
		awaitReady(t, c)
		raw, err := os.ReadFile(filepath.Join(c.dir, role+".boots"))
		if err != nil || string(raw) != "2\n" {
			t.Fatalf("%s durable restart: %q, %v", role, raw, err)
		}
	}
	// A generic client must reject the private, per-cluster TLS certificate.
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	if resp, err := client.Get(c.guests["management"].url + "/ready"); err == nil {
		resp.Body.Close()
		t.Fatal("untrusted TLS accepted")
	}
	other := newTestCluster(t)
	if other.dir == c.dir {
		t.Fatal("shared storage")
	}
	if other.Ready(context.Background()) == nil {
		t.Fatal("readiness leaked between clusters")
	}
	if err := c.SetDatabaseReady(false); err != nil {
		t.Fatal(err)
	}
	if c.Ready(context.Background()) == nil {
		t.Fatal("database failure ignored")
	}
	dir := c.dir
	children := make([]guest, 0, 7)
	for _, g := range c.guests {
		children = append(children, g)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	for _, g := range children {
		if g.cmd.ProcessState == nil {
			t.Fatal("cleanup did not reap child")
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("storage survived cleanup", err)
	}
	if err := c.Restart("runner"); err == nil {
		t.Fatal("closed cluster restarted")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestClusterFailedStartCleansChildren(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var commands []*exec.Cmd
	_, err = NewCluster(func() *exec.Cmd {
		if len(commands) == 2 {
			return exec.Command("/nonexistent/norn-lab-guest")
		}
		cmd := exec.Command(exe, "-test.run=^TestLabGuestProcess$")
		commands = append(commands, cmd)
		return cmd
	})
	if err == nil {
		t.Fatal("start failure ignored")
	}
	if len(commands) != 2 {
		t.Fatalf("expected two started children, got %d: %v", len(commands), err)
	}
	for _, cmd := range commands {
		if cmd.ProcessState == nil {
			t.Fatal("partial start leaked child")
		}
	}
}

func TestLabCertificate(t *testing.T) {
	dir := t.TempDir()
	cert, err := labCertificate(dir)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: "127.0.0.1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, DNSName: "example.invalid"}); err == nil {
		t.Fatal("non-loopback certificate accepted")
	}
	if _, err := tls.LoadX509KeyPair(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")); err != nil {
		t.Fatal(err)
	}
	other, err := labCertificate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Verify(x509.VerifyOptions{Roots: roots, DNSName: "127.0.0.1"}); err == nil {
		t.Fatal("cluster trust leaked")
	}
	for _, name := range []string{"cert.pem", "key.pem"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatal("unexpected certificate permissions")
		}
	}
}
