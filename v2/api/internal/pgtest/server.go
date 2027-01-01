// Package pgtest starts disposable PostgreSQL servers for tests. Packages that
// install RunMain in TestMain share one postmaster across the package binary,
// isolating each Start(t) call in its own scratch database namespace via
// CREATE DATABASE instead of running initdb per test. Tests that explicitly
// verify multi-server isolation call StartDedicated(t).
package pgtest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	SkipStoresEnv         = "NORN_TEST_SKIP_STORES"
	RequireIntegrationEnv = "NORN_TEST_REQUIRE_INTEGRATION"
)

type Server struct {
	SocketDir string
	Port      int
	User      string
	dataDir   string
	dbPrefix  string
	// CAPEM is set by StartTLS: the CA that signed the server certificate
	// (DNS name localhost, IP 127.0.0.1).
	CAPEM []byte
}

var (
	sharedMu      sync.Mutex
	sharedActive  bool
	sharedServer  *Server
	sharedStop    func()
	sharedDBIndex atomic.Uint64
)

// RunMain enables lazy package-scoped PostgreSQL reuse for all Start(t) calls
// in the calling test binary, and auto-provisions NORN_TEST_DATABASE_URL on
// demand when NORN_TEST_SKIP_STORES is not set and initdb/pg_ctl are present.
func RunMain(m *testing.M) int {
	sharedMu.Lock()
	sharedActive = true
	sharedMu.Unlock()

	restoreEnv := maybeProvisionEnvDatabaseURL()
	code := m.Run()
	if restoreEnv != nil {
		restoreEnv()
	}

	sharedMu.Lock()
	stop := sharedStop
	sharedStop = nil
	sharedServer = nil
	sharedActive = false
	sharedMu.Unlock()
	if stop != nil {
		stop()
	}
	return code
}

func maybeProvisionEnvDatabaseURL() func() {
	if os.Getenv("NORN_TEST_DATABASE_URL") != "" || (os.Getenv(SkipStoresEnv) != "" && os.Getenv(RequireIntegrationEnv) == "") {
		return nil
	}
	if os.Getenv(RequireIntegrationEnv) == "" {
		return nil
	}
	srv, stop, err := bootServer(false)
	if err != nil {
		return nil
	}
	sharedMu.Lock()
	sharedServer = srv
	sharedStop = stop
	sharedMu.Unlock()

	const envDB = "norn_pkg_control"
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, srv.rawURL("postgres"))
	if err != nil {
		return nil
	}
	_, err = conn.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{envDB}.Sanitize())
	conn.Close(ctx)
	if err != nil {
		return nil
	}
	_ = os.Setenv("NORN_TEST_DATABASE_URL", srv.rawURL(envDB))
	return func() {
		_ = os.Unsetenv("NORN_TEST_DATABASE_URL")
	}
}

// AttachExternal describes a disposable server started by a test harness.
// The caller owns its lifecycle.
func AttachExternal(socketDir string, port int, user, dataDir string) *Server {
	return &Server{SocketDir: socketDir, Port: port, User: user, dataDir: dataDir}
}

func checkSkipOrRequire(t testing.TB, reason string) {
	t.Helper()
	if os.Getenv(RequireIntegrationEnv) != "" {
		t.Fatal(reason)
	}
	t.Skip(reason)
}

// Start returns an isolated database namespace on the package's shared
// PostgreSQL server when RunMain is active, or boots a dedicated server
// otherwise.
func Start(t testing.TB) *Server {
	t.Helper()
	if os.Getenv(SkipStoresEnv) != "" && os.Getenv(RequireIntegrationEnv) == "" {
		t.Skip("skipping PostgreSQL store test when NORN_TEST_SKIP_STORES is set")
	}
	sharedMu.Lock()
	useShared := sharedActive
	srv := sharedServer
	if useShared && srv == nil {
		booted, stop, err := bootServer(false)
		if err != nil {
			sharedMu.Unlock()
			checkSkipOrRequire(t, err.Error())
			return nil
		}
		srv = booted
		sharedServer = booted
		sharedStop = stop
	}
	sharedMu.Unlock()

	if useShared && srv != nil {
		clone := *srv
		clone.dbPrefix = fmt.Sprintf("s%d_", sharedDBIndex.Add(1))
		return &clone
	}
	return startDedicated(t, false)
}

// StartDedicated always boots a separate PostgreSQL postmaster for tests that
// explicitly assert cross-server isolation or cluster-global pg_hba edits.
func StartDedicated(t testing.TB) *Server {
	t.Helper()
	if os.Getenv(SkipStoresEnv) != "" && os.Getenv(RequireIntegrationEnv) == "" {
		t.Skip("skipping PostgreSQL store test when NORN_TEST_SKIP_STORES is set")
	}
	return startDedicated(t, false)
}

// StartTLS additionally listens on 127.0.0.1 only, with TLS required for
// every TCP connection (pg_hba rejects non-TLS TCP).
func StartTLS(t testing.TB) *Server {
	t.Helper()
	if os.Getenv(SkipStoresEnv) != "" && os.Getenv(RequireIntegrationEnv) == "" {
		t.Skip("skipping PostgreSQL store test when NORN_TEST_SKIP_STORES is set")
	}
	return startDedicated(t, true)
}

func startDedicated(t testing.TB, withTLS bool) *Server {
	t.Helper()
	server, stop, err := bootServerWithCert(t, withTLS)
	if err != nil {
		checkSkipOrRequire(t, err.Error())
		return nil
	}
	t.Cleanup(stop)
	return server
}

func bootServer(withTLS bool) (*Server, func(), error) {
	return bootServerWithCert(nil, withTLS)
}

func bootServerWithCert(t testing.TB, withTLS bool) (*Server, func(), error) {
	initdb, err := exec.LookPath("initdb")
	if err != nil {
		return nil, nil, fmt.Errorf("initdb is not installed; a scoped PostgreSQL server is unavailable")
	}
	pgCtl, err := exec.LookPath("pg_ctl")
	if err != nil {
		return nil, nil, fmt.Errorf("pg_ctl is not installed; a scoped PostgreSQL server is unavailable")
	}
	current, err := user.Current()
	if err != nil {
		return nil, nil, err
	}
	root, err := os.MkdirTemp("/tmp", "norn-pg-")
	if err != nil {
		return nil, nil, err
	}
	server := &Server{SocketDir: root, User: current.Username, dataDir: filepath.Join(root, "data")}
	stop := func() {
		_ = command(pgCtl, "-D", server.dataDir, "-m", "immediate", "-w", "stop").Run()
		_ = os.RemoveAll(root)
	}
	if output, err := command(initdb, "--no-sync", "-D", server.dataDir, "-U", server.User, "-A", "trust", "-E", "UTF8").CombinedOutput(); err != nil {
		_ = os.RemoveAll(root)
		if t != nil {
			t.Fatalf("initdb: %v\n%s", err, output)
		}
		return nil, nil, fmt.Errorf("initdb: %v\n%s", err, output)
	}
	listen := "''"
	if withTLS {
		listen = "'127.0.0.1'"
		caPEM, certErr := writeServerCertificateBytes(server.dataDir)
		if certErr != nil {
			_ = os.RemoveAll(root)
			return nil, nil, certErr
		}
		server.CAPEM = caPEM
		hba := filepath.Join(server.dataDir, "pg_hba.conf")
		existing, readErr := os.ReadFile(hba)
		if readErr != nil {
			_ = os.RemoveAll(root)
			return nil, nil, readErr
		}
		if writeErr := os.WriteFile(hba, append([]byte("hostnossl all all 127.0.0.1/32 reject\n"), existing...), 0o600); writeErr != nil {
			_ = os.RemoveAll(root)
			return nil, nil, writeErr
		}
	}
	var lastOutput []byte
	for attempt := 0; attempt < 5; attempt++ {
		server.Port = 56000 + rand.IntN(3000)
		options := fmt.Sprintf("-c listen_addresses=%s -k %s -p %d -c fsync=off -c synchronous_commit=off -c full_page_writes=off", listen, root, server.Port)
		if withTLS {
			options += " -c ssl=on -c ssl_cert_file=server.crt -c ssl_key_file=server.key"
		}
		output, startErr := command(pgCtl, "-D", server.dataDir, "-o", options, "-l", filepath.Join(root, "server.log"), "-w", "-t", "30", "start").CombinedOutput()
		if startErr == nil {
			return server, stop, nil
		}
		lastOutput = output
	}
	logBytes, _ := os.ReadFile(filepath.Join(root, "server.log"))
	_ = os.RemoveAll(root)
	if t != nil {
		t.Fatalf("pg_ctl start failed:\n%s\n%s", lastOutput, logBytes)
	}
	return nil, nil, fmt.Errorf("pg_ctl start failed:\n%s\n%s", lastOutput, logBytes)
}

func (s *Server) physicalDatabase(database string) string {
	if s.dbPrefix == "" || database == "postgres" || database == "template0" || database == "template1" {
		return database
	}
	phys := s.dbPrefix + database
	if len(phys) > 62 {
		phys = phys[:62]
	}
	return phys
}

func (s *Server) rawURL(database string) string {
	query := url.Values{"host": {s.SocketDir}, "port": {strconv.Itoa(s.Port)}}
	return "postgresql://" + url.PathEscape(s.User) + "@/" + url.PathEscape(database) + "?" + query.Encode()
}

// URL is a password-free libpq URL for a database on this server.
func (s *Server) URL(database string) string {
	return s.rawURL(s.physicalDatabase(database))
}

// CreateDatabase creates an isolated database on this server via pgx (no psql
// fork needed) and drops it automatically on test cleanup when sharing a
// package-level postmaster.
func (s *Server) CreateDatabase(t testing.TB, name string) {
	t.Helper()
	phys := s.physicalDatabase(name)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, s.rawURL("postgres"))
	if err != nil {
		t.Fatalf("connect admin postgres: %v", err)
	}
	defer conn.Close(ctx)
	ident := pgx.Identifier{phys}.Sanitize()
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		t.Fatalf("create database %s: %v", phys, err)
	}
	if s.dbPrefix != "" {
		t.Cleanup(func() {
			cleanCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			adminConn, connErr := pgx.Connect(cleanCtx, s.rawURL("postgres"))
			if connErr != nil {
				return
			}
			defer adminConn.Close(cleanCtx)
			_, _ = adminConn.Exec(cleanCtx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()", phys)
			_, _ = adminConn.Exec(cleanCtx, "DROP DATABASE IF EXISTS "+ident)
		})
	}
}

// Exec runs SQL in-process on a database of this server as the bootstrap
// superuser (trust).
func (s *Server) Exec(t testing.TB, database, sql string) {
	t.Helper()
	connection, err := pgx.Connect(context.Background(), s.URL(database))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(context.Background())
	if _, err := connection.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

// CreatePasswordRole creates a login role that must authenticate with
// SCRAM-SHA-256 over the socket, owning the given database.
func (s *Server) CreatePasswordRole(t testing.TB, role, password, ownedDatabase string) {
	t.Helper()
	physDB := s.physicalDatabase(ownedDatabase)
	literal := "'" + strings.ReplaceAll(password, "'", "''") + "'"
	s.Exec(t, "postgres", "SET password_encryption = 'scram-sha-256'; DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize()+"; CREATE ROLE "+pgx.Identifier{role}.Sanitize()+" LOGIN PASSWORD "+literal)
	s.Exec(t, "postgres", "ALTER DATABASE "+pgx.Identifier{physDB}.Sanitize()+" OWNER TO "+pgx.Identifier{role}.Sanitize())
	hba := filepath.Join(s.dataDir, "pg_hba.conf")
	existing, err := os.ReadFile(hba)
	if err != nil {
		t.Fatal(err)
	}
	rule := "local all " + role + " scram-sha-256\nhostssl all " + role + " 127.0.0.1/32 scram-sha-256\n"
	if !strings.Contains(string(existing), rule) {
		if err := os.WriteFile(hba, append([]byte(rule), existing...), 0o600); err != nil {
			t.Fatal(err)
		}
		s.Exec(t, "postgres", "SELECT pg_reload_conf()")
	}
	for attempt := 0; attempt < 50; attempt++ {
		var active bool
		connection, err := pgx.Connect(context.Background(), s.rawURL("postgres"))
		if err == nil {
			err = connection.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_hba_file_rules WHERE $1 = ANY(user_name) AND auth_method = 'scram-sha-256')`, role).Scan(&active)
			connection.Close(context.Background())
		}
		if err == nil && active {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("pg_hba reload did not take effect")
}

func writeServerCertificate(t testing.TB, dataDir string) []byte {
	t.Helper()
	caPEM, err := writeServerCertificateBytes(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	return caPEM
}

func writeServerCertificateBytes(dataDir string) ([]byte, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "norn-pgtest-ca"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	caDER, err := x509.CreateCertificate(cryptorand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return nil, err
	}
	serverKey, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		return nil, err
	}
	serverTemplate := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "localhost"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		DNSNames: []string{"localhost"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	serverDER, err := x509.CreateCertificate(cryptorand.Reader, serverTemplate, caCert, &serverKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(serverKey)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dataDir, "server.crt"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serverDER}), 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dataDir, "server.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), nil
}

// OtherCAPEM is a CA that signed nothing on any server, for negative tests.
func OtherCAPEM(t testing.TB) []byte {
	t.Helper()
	return writeServerCertificate(t, t.TempDir())
}

// NodeClientScript is the dependency-free Node PostgreSQL client used to
// prove delivered connection values work for an ordinary Node process.
func NodeClientScript(t testing.TB) (node, script string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		checkSkipOrRequire(t, "node is not installed")
	}
	_, source, _, _ := runtime.Caller(0)
	return node, filepath.Join(filepath.Dir(source), "nodeclient", "client.mjs")
}

func command(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LANG=C", "LC_ALL=C"}
	return cmd
}
