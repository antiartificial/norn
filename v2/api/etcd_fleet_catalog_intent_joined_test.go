package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/handler"
	"norn/v2/api/internal/integrationtest"
	"norn/v2/api/store"
)

func TestExternalRemovalCatalogIntentPinnedTLSJoined(t *testing.T) {
	python, scripts := os.Getenv("NORN_TEST_STAGE_CONTROLLER_PYTHON"), os.Getenv("NORN_TEST_STAGE_CONTROLLER_SCRIPTS")
	if python == "" || scripts == "" {
		t.Skip("qualification Python and scripts paths required")
	}
	client, prefix := integrationtest.Etcd(t)
	signer, err := store.NewHMACAcceptanceSigner("norn-catalog-intent-qualification-signing-key-000")
	if err != nil {
		t.Fatal(err)
	}
	state, err := etcdstore.NewV3OperationStore(client, prefix, uuid.NewString(), signer)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	path := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-catalog-intent"
	router.Post(path, handler.ExternalRemovalCatalogIntent(state))
	router.Get(path, handler.ExternalRemovalCatalogIntent(state))
	principal := handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: "fleet-external-removal-inspector:work-staging", TokenID: "inspector", Scopes: []string{handler.ScopeFleetExternalRemovalInspect}, ExpiresAt: time.Now().Add(time.Hour)}
	var posts atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer qualification-token" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		r = handler.WithAccessPrincipal(r, &principal)
		if r.Method == http.MethodPost {
			posts.Add(1)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, r)
			if rec.Code != http.StatusCreated {
				http.Error(w, rec.Body.String(), rec.Code)
				return
			}
			conn, _, e := w.(http.Hijacker).Hijack()
			if e != nil {
				t.Error(e)
				return
			}
			conn.Close()
			return
		}
		router.ServeHTTP(w, r)
	}))
	defer server.Close()
	root := t.TempDir()
	initial := filepath.Join(root, "initial")
	replacement := filepath.Join(root, "replacement")
	for _, dir := range []string{initial, replacement} {
		if err = os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	ca := filepath.Join(root, "ca.pem")
	token := filepath.Join(root, "token")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	sum := sha256.Sum256(cert)
	if err = os.WriteFile(ca, cert, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(token, []byte("qualification-token"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "testdata/qualify_catalog_intent_client.py", server.URL, ca, hex.EncodeToString(sum[:]), token, initial, replacement, uuid.NewString())
	cmd.Env = append(os.Environ(), "PYTHONPATH="+scripts)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pinned TLS qualification: %v\n%s", err, output)
	}
	if posts.Load() != 2 {
		t.Fatalf("POST attempts=%d", posts.Load())
	}
	if os.Getenv("NORN_TEST_QUALIFY_TLS_PG") == "1" {
		cmd = exec.Command(python, "testdata/qualify_handoff_installer_tls.py", server.URL, ca, hex.EncodeToString(sum[:]), token)
		cmd.Env = append(os.Environ(), "PYTHONPATH="+scripts)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("joined TLS PostgreSQL installation: %v\n%s", err, output)
		}
		if posts.Load() != 3 {
			t.Fatalf("joined POST attempts=%d", posts.Load())
		}
	}
}
