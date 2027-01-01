package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDatabaseURLFile(t *testing.T) {
	path := t.TempDir() + "/database-url"
	if err := os.WriteFile(path, []byte("postgres://toy@private-db/toy\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_URL", "")
	t.Setenv("DATABASE_URL_FILE", path)
	value, err := databaseURL()
	if err != nil || value != "postgres://toy@private-db/toy" {
		t.Fatalf("private file was not read: %v", err)
	}
	t.Setenv("DATABASE_URL", "postgres://other@private-db/toy")
	if _, err := databaseURL(); err == nil {
		t.Fatal("ambiguous database URL sources were accepted")
	}
	t.Setenv("DATABASE_URL", "")
	if err := os.WriteFile(path, []byte("postgres://toy@private-db/toy\n\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := databaseURL(); err == nil {
		t.Fatal("multiline database URL file was accepted")
	}
}

type memoryStore struct {
	mu   sync.Mutex
	rows map[string]record
	err  error
}

func (s *memoryStore) Ping(context.Context) error { return s.err }
func (s *memoryStore) Write(_ context.Context, id string, who identity) (record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return record{}, false, s.err
	}
	if row, ok := s.rows[id]; ok {
		return row, true, nil
	}
	row := record{ID: id, CreatedAt: time.Now().UTC(), WriterNode: who.NodeID, WriterAlloc: who.AllocID}
	s.rows[id] = row
	return row, false, nil
}
func (s *memoryStore) Read(_ context.Context, id string) (record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return record{}, s.err
	}
	row, ok := s.rows[id]
	if !ok {
		return record{}, sql.ErrNoRows
	}
	return row, nil
}

func call(t *testing.T, handler http.Handler, method, path, body string) (int, response) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var result response
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	return w.Code, result
}

func TestHTTPRetryPreservesOriginalWriteAcrossNodes(t *testing.T) {
	db := &memoryStore{rows: map[string]record{}}
	first := newHandler(db, identity{NodeID: "node-1", AllocID: "alloc-1"})
	second := newHandler(db, identity{NodeID: "node-2", AllocID: "alloc-2"})
	status, created := call(t, first, "POST", "/write", `{"id":"run-1:0001"}`)
	if status != http.StatusCreated || !created.OK || created.Record == nil || created.Record.WriterNode != "node-1" {
		t.Fatalf("create: status=%d response=%+v", status, created)
	}
	status, retried := call(t, second, "POST", "/write", `{"id":"run-1:0001"}`)
	if status != http.StatusOK || !retried.OK || !retried.Duplicate || retried.NodeID != "node-2" || !sameRecord(*created.Record, *retried.Record) {
		t.Fatalf("retry: status=%d response=%+v", status, retried)
	}
	status, read := call(t, second, "GET", "/read?id=run-1:0001", "")
	if status != http.StatusOK || !sameRecord(*created.Record, *read.Record) || read.AllocID != "alloc-2" {
		t.Fatalf("read: status=%d response=%+v", status, read)
	}
	status, _ = call(t, second, "GET", "/read?id=absent", "")
	if status != http.StatusNotFound {
		t.Fatalf("missing id: status=%d", status)
	}
}

func TestHTTPRejectsMalformedInputAndRedactsDatabaseErrors(t *testing.T) {
	db := &memoryStore{rows: map[string]record{}}
	handler := newHandler(db, identity{NodeID: "node-1"})
	for _, body := range []string{`{}`, `{"id":""}`, `{"id":"a b"}`, `{"id":"x","unexpected":1}`, `{"id":"x"} {}`, strings.Repeat("x", 2048)} {
		status, _ := call(t, handler, "POST", "/write", body)
		if status != http.StatusBadRequest {
			t.Errorf("malformed input accepted: status=%d", status)
		}
	}
	db.err = errors.New("postgres://secret-user:secret-password@private-db")
	for _, item := range []struct{ method, path, body string }{{"GET", "/health", ""}, {"POST", "/write", `{"id":"valid"}`}, {"GET", "/read?id=valid", ""}} {
		status, result := call(t, handler, item.method, item.path, item.body)
		encoded, _ := json.Marshal(result)
		if status != http.StatusServiceUnavailable || result.OK || strings.Contains(string(encoded), "secret") {
			t.Fatalf("database failure response: status=%d response=%s", status, encoded)
		}
	}
}

func TestPostgresIdempotentWriteAndRead(t *testing.T) {
	dsn := os.Getenv("TOY_PROBE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TOY_PROBE_TEST_DATABASE_URL to the dedicated lab database to exercise PostgreSQL")
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal("invalid test database URL")
	}
	defer db.Close()
	db.SetMaxOpenConns(2)
	s := postgresStore{db}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.initialize(ctx); err != nil {
		t.Fatal("test database initialization failed")
	}
	id := fmt.Sprintf("integration:%d", time.Now().UnixNano())
	defer db.ExecContext(context.Background(), `DELETE FROM toy_fleet.toy_writes WHERE id = $1`, id)
	first := newHandler(s, identity{NodeID: "integration-node-1", AllocID: "integration-alloc-1"})
	second := newHandler(s, identity{NodeID: "integration-node-2", AllocID: "integration-alloc-2"})
	status, created := call(t, first, "POST", "/write", fmt.Sprintf(`{"id":%q}`, id))
	if status != http.StatusCreated || created.Record == nil {
		t.Fatalf("PostgreSQL write not acknowledged: status=%d", status)
	}
	status, retried := call(t, second, "POST", "/write", fmt.Sprintf(`{"id":%q}`, id))
	if status != http.StatusOK || !retried.Duplicate || retried.Record == nil || !sameRecord(*created.Record, *retried.Record) {
		t.Fatal("PostgreSQL retry changed original record")
	}
	status, read := call(t, second, "GET", "/read?id="+id, "")
	if status != http.StatusOK || read.Record == nil || !sameRecord(*created.Record, *read.Record) {
		t.Fatal("PostgreSQL read differs from acknowledged record")
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM toy_fleet.toy_writes WHERE id = $1`, id).Scan(&count); err != nil || count != 1 {
		t.Fatal("expected exactly one persisted write")
	}
}

func testObserver(server *httptest.Server, output *bytes.Buffer) *observer {
	return &observer{base: server.URL, runID: "test-run", client: server.Client(), output: json.NewEncoder(output), nodes: map[string]bool{}, allocs: map[string]bool{}}
}

func summaryFrom(t *testing.T, output *bytes.Buffer) observerSummary {
	t.Helper()
	lines := bytes.Split(bytes.TrimSpace(output.Bytes()), []byte("\n"))
	var summary observerSummary
	if err := json.Unmarshal(lines[len(lines)-1], &summary); err != nil || summary.Type != "summary" {
		t.Fatalf("missing final summary: %v", err)
	}
	return summary
}

func TestObserverRetriesCommittedWriteAfterLostAcknowledgment(t *testing.T) {
	db := &memoryStore{rows: map[string]record{}}
	handler := newHandler(db, identity{NodeID: "node-1", AllocID: "alloc-1"})
	first := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/write" && first {
			first = false
			handler.ServeHTTP(httptest.NewRecorder(), r)
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	var output bytes.Buffer
	o := testObserver(server, &output)
	if err := o.run(context.Background(), 30*time.Millisecond, 3*time.Millisecond, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	summary := summaryFrom(t, &output)
	if !summary.Passed || summary.RequestFailures != 1 || summary.VerifiedIDs == 0 || summary.VerifiedIDs != summary.WriteAcknowledgments {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if !strings.Contains(output.String(), `"duplicate":true`) || len(db.rows) != summary.WriteAcknowledgments {
		t.Fatal("uncertain write was not retried with the original id")
	}
}

func TestObserverFailsWhenAcknowledgedWritesCannotBeRead(t *testing.T) {
	db := &memoryStore{rows: map[string]record{}}
	handler := newHandler(db, identity{NodeID: "node-1", AllocID: "alloc-1"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/read" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"ok":false}`))
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	var output bytes.Buffer
	o := testObserver(server, &output)
	if err := o.run(context.Background(), 15*time.Millisecond, 3*time.Millisecond, 15*time.Millisecond); err == nil {
		t.Fatal("observer accepted unreadable acknowledged writes")
	}
	summary := summaryFrom(t, &output)
	if summary.Passed || summary.WriteAcknowledgments == 0 || len(summary.UnverifiedIDs) != summary.WriteAcknowledgments {
		t.Fatalf("unreadable writes absent from summary: %+v", summary)
	}
}

func TestObserverSendsIngressHostForWritesAndAudit(t *testing.T) {
	db := &memoryStore{rows: map[string]record{}}
	handler := newHandler(db, identity{NodeID: "node-1", AllocID: "alloc-1"})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "toy.norn.local" {
			http.NotFound(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	var output bytes.Buffer
	o := testObserver(server, &output)
	o.host = "toy.norn.local"
	if err := o.run(context.Background(), 20*time.Millisecond, 3*time.Millisecond, 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	summary := summaryFrom(t, &output)
	if !summary.Passed || summary.VerifiedIDs == 0 {
		t.Fatal("routed writes and audit must retain the ingress Host")
	}
}
