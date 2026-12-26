package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"norn/v2/api/etcdstore"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// Run only on a test-owned loopback authority. Each client must reopen the
// specific operation with a read credential. Never pass the verifier identity.
func checkHistoricalClients(t *testing.T, routes http.Handler, readToken string, observation etcdstore.LifecycleWorkloadObservation) {
	t.Helper()
	runner := os.Getenv("NORN_TEST_APPLICATION_CLIENT_RUNNER")
	if runner == "" {
		t.Run("application_clients", func(t *testing.T) { t.Skip("set NORN_TEST_APPLICATION_CLIENT_RUNNER for the web and macOS checks") })
		return
	}
	if !filepath.IsAbs(runner) || readToken == "" || !observation.ApplicationRequestVerified || observation.CurrentReadinessEstablished || observation.AuthorizesApply || observation.ReleasesFence {
		t.Fatal("invalid historical test configuration")
	}
	for _, kind := range []string{"web", "mac"} {
		t.Run(kind+"_reopens_application", func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "read-token")
			if err := os.WriteFile(path, []byte(readToken), 0600); err != nil {
				t.Fatal(err)
			}
			var reads, unexpected atomic.Int32
			host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Norn-Fixture-Client") != kind || r.Method != http.MethodGet || r.URL.RequestURI() != "/api/v1/fleet/lifecycle/operations/"+observation.OperationID || r.Header.Get("Authorization") != "Bearer "+readToken {
					unexpected.Add(1)
					w.WriteHeader(http.StatusForbidden)
					return
				}
				result := httptest.NewRecorder()
				routes.ServeHTTP(result, r)
				if result.Code == 200 {
					reads.Add(1)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(result.Code)
				w.Write(result.Body.Bytes())
			}))
			defer host.Close()
			u, err := url.Parse(host.URL)
			if err != nil || u.Hostname() != "127.0.0.1" {
				t.Fatal("requires IPv4 loopback")
			}
			cmd := exec.CommandContext(t.Context(), runner, kind)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + home, "NORN_TEST_APP_PORT=" + u.Port(), "NORN_TEST_APP_TOKEN_FILE=" + path, "NORN_TEST_APP_OPERATION=" + observation.OperationID, "NORN_TEST_APP_TARGET=" + observation.TargetID, "NORN_TEST_APP_RESPONSE=" + observation.ResponseSHA256, "NORN_TEST_APP_OBSERVED=" + observation.ObservedAt.UTC().Format(time.RFC3339Nano)}
			if err := cmd.Run(); err != nil || reads.Load() != 1 || unexpected.Load() != 0 {
				t.Fatalf("application client failed: %v, reads=%d unexpected=%d", err, reads.Load(), unexpected.Load())
			}
		})
	}
}
