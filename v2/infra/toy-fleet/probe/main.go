package main

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

const operationTimeout = 3 * time.Second

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
var validToken = regexp.MustCompile(`^[A-Za-z0-9_-]{32,256}$`)

type identity struct {
	NodeID   string `json:"node_id"`
	AllocID  string `json:"alloc_id"`
	Hostname string `json:"hostname"`
}

type record struct {
	ID          string    `json:"id"`
	CreatedAt   time.Time `json:"created_at"`
	WriterNode  string    `json:"writer_node"`
	WriterAlloc string    `json:"writer_alloc"`
}

type response struct {
	identity
	OK        bool    `json:"ok"`
	Duplicate bool    `json:"duplicate,omitempty"`
	Record    *record `json:"record,omitempty"`
	Error     string  `json:"error,omitempty"`
}

type store interface {
	Ping(context.Context) error
	Write(context.Context, string, identity) (record, bool, error)
	Read(context.Context, string) (record, error)
}

type postgresStore struct{ db *sql.DB }

func (s postgresStore) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s postgresStore) initialize(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `CREATE SCHEMA IF NOT EXISTS toy_fleet`)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS toy_fleet.toy_writes (
		id text PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 128),
		created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
		writer_node text NOT NULL,
		writer_alloc text NOT NULL
	)`)
	return err
}

func (s postgresStore) Write(ctx context.Context, id string, who identity) (record, bool, error) {
	var row record
	err := s.db.QueryRowContext(ctx, `INSERT INTO toy_fleet.toy_writes (id, writer_node, writer_alloc)
		VALUES ($1, $2, $3) ON CONFLICT (id) DO NOTHING
		RETURNING id, created_at, writer_node, writer_alloc`, id, who.NodeID, who.AllocID).
		Scan(&row.ID, &row.CreatedAt, &row.WriterNode, &row.WriterAlloc)
	if errors.Is(err, sql.ErrNoRows) {
		row, err = s.Read(ctx, id)
		return row, true, err
	}
	return row, false, err
}

func (s postgresStore) Read(ctx context.Context, id string) (record, error) {
	var row record
	err := s.db.QueryRowContext(ctx, `SELECT id, created_at, writer_node, writer_alloc
		FROM toy_fleet.toy_writes WHERE id = $1`, id).
		Scan(&row.ID, &row.CreatedAt, &row.WriterNode, &row.WriterAlloc)
	return row, err
}

func newHandler(db store, who identity) http.Handler {
	mux := http.NewServeMux()
	respond := func(w http.ResponseWriter, status int, result response) {
		result.identity = who
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(result)
	}
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			respond(w, http.StatusServiceUnavailable, response{Error: "database unavailable"})
			return
		}
		respond(w, http.StatusOK, response{OK: true})
	})
	mux.HandleFunc("POST /write", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			ID string `json:"id"`
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		decoder := json.NewDecoder(r.Body)
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&input); err != nil || !validID.MatchString(input.ID) {
			respond(w, http.StatusBadRequest, response{Error: "expected JSON with a valid id (1-128 letters, digits, . _ : -)"})
			return
		}
		if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
			respond(w, http.StatusBadRequest, response{Error: "expected one JSON object"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
		defer cancel()
		row, duplicate, err := db.Write(ctx, input.ID, who)
		if err != nil {
			respond(w, http.StatusServiceUnavailable, response{Error: "write unconfirmed; retry the same id"})
			return
		}
		status := http.StatusCreated
		if duplicate {
			status = http.StatusOK
		}
		respond(w, status, response{OK: true, Duplicate: duplicate, Record: &row})
	})
	mux.HandleFunc("GET /read", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if !validID.MatchString(id) {
			respond(w, http.StatusBadRequest, response{Error: "valid id required"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), operationTimeout)
		defer cancel()
		row, err := db.Read(ctx, id)
		if errors.Is(err, sql.ErrNoRows) {
			respond(w, http.StatusNotFound, response{Error: "id not found"})
			return
		}
		if err != nil {
			respond(w, http.StatusServiceUnavailable, response{Error: "database unavailable"})
			return
		}
		respond(w, http.StatusOK, response{OK: true, Record: &row})
	})
	return mux
}

func databaseURL() (string, error) {
	value, path := os.Getenv("DATABASE_URL"), os.Getenv("DATABASE_URL_FILE")
	if (value == "") == (path == "") {
		return "", errors.New("set exactly one of DATABASE_URL or DATABASE_URL_FILE")
	}
	if path == "" {
		return value, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("database URL file is unavailable")
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(raw) == 0 || len(raw) > 4096 {
		return "", errors.New("database URL file is invalid")
	}
	url := string(raw)
	if url[len(url)-1] == '\n' {
		url = url[:len(url)-1]
	}
	if url == "" || strings.ContainsAny(url, "\r\n\x00") {
		return "", errors.New("database URL file is invalid")
	}
	return url, nil
}

// The optional token is for controlled lab probes; it does not secure HTTP
// against an untrusted network. Keep production-facing traffic behind TLS.
func probeToken() (string, error) {
	path := os.Getenv("TOY_PROBE_TOKEN_FILE")
	if path == "" {
		return "", nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 256 {
		return "", errors.New("probe token file is unavailable or not private")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("probe token file is unavailable or not private")
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Mode().Perm()&0077 != 0 {
		return "", errors.New("probe token file is unavailable or not private")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 257))
	if err != nil || !validToken.Match(raw) {
		return "", errors.New("probe token file is invalid")
	}
	return string(raw), nil
}

func withProbeToken(next http.Handler, token string) http.Handler {
	if token == "" {
		return next
	}
	expected := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := r.Header.Values("Authorization")
		if len(values) != 1 || subtle.ConstantTimeCompare([]byte(values[0]), expected) != 1 {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func serve(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := flags.String("listen", ":18080", "HTTP listen address")
	tlsCert := flags.String("tls-cert-file", "", "TLS server certificate file")
	tlsKey := flags.String("tls-key-file", "", "TLS server private key file")
	initialize := flags.Bool("init-db", true, "create only toy_fleet schema and toy_writes table in DATABASE_URL")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if (*tlsCert == "") != (*tlsKey == "") {
		return errors.New("both TLS certificate and key are required")
	}
	if *tlsCert != "" {
		if _, err := tls.LoadX509KeyPair(*tlsCert, *tlsKey); err != nil {
			return errors.New("TLS certificate or key is invalid")
		}
	}
	token, err := probeToken()
	if err != nil {
		return err
	}
	if token != "" && *tlsCert == "" {
		host, _, err := net.SplitHostPort(*listen)
		ip := net.ParseIP(host)
		if err != nil || ip == nil || !ip.IsLoopback() {
			return errors.New("probe token requires TLS or a loopback IP listener")
		}
	}
	dsn, err := databaseURL()
	if err != nil {
		return err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return errors.New("invalid DATABASE_URL")
	}
	defer db.Close()
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(5 * time.Minute)
	db.SetConnMaxIdleTime(time.Minute)
	dbStore := postgresStore{db}
	if *initialize {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err := dbStore.initialize(ctx)
		cancel()
		if err != nil {
			return errors.New("lab schema initialization failed; check dedicated database permissions and connectivity")
		}
	}
	hostname, _ := os.Hostname()
	who := identity{NodeID: os.Getenv("NODE_ID"), AllocID: os.Getenv("NOMAD_ALLOC_ID"), Hostname: hostname}
	if who.NodeID == "" {
		who.NodeID = os.Getenv("NOMAD_NODE_ID")
	}
	if who.NodeID == "" {
		who.NodeID = hostname
	}
	server := &http.Server{Addr: *listen, Handler: withProbeToken(newHandler(dbStore, who), token), ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192}
	if *tlsCert != "" {
		server.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = server.Shutdown(shutdownCtx)
		case <-done:
		}
	}()
	log.Printf("toy probe listening on %s node=%s alloc=%s", *listen, who.NodeID, who.AllocID)
	if *tlsCert == "" {
		err = server.ListenAndServe()
	} else {
		err = server.ListenAndServeTLS(*tlsCert, *tlsKey)
	}
	close(done)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func main() {
	var err error
	if len(os.Args) > 1 && os.Args[1] == "observe" {
		err = observe(os.Args[2:])
	} else {
		err = serve(os.Args[1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
