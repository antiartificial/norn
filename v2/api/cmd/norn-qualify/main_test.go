package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func jsonResp(status int, body any) *http.Response {
	raw, _ := json.Marshal(body)
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(string(raw))),
	}
}

func writeQualSpecFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "infraspec.yaml")
	spec := `schemaVersion: norn.app/v2
name: demo-web
deploy: true
migrations: "./bin/migrate up"
regions:
  nyc3:
    nomadRegion: global
databases:
  - name: primary
    purpose: application
    capabilities: [runtime, migration]
    runtime:
      env: DATABASE_URL
processes:
  web:
    port: 8080
    scaling:
      min: 2
      max: 3
    health:
      path: /health
`
	if err := os.WriteFile(path, []byte(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

type fakeLocalFleetTransport struct {
	mu               sync.Mutex
	downController   map[string]bool
	opSeq            int
	ops              map[string]string
	dropNextAppProbe atomic.Bool
	restarted        []int
	killedLeader     int
}

func newFakeLocalFleetTransport(dropDuringRestart bool) (*fakeLocalFleetTransport, *http.Client) {
	f := &fakeLocalFleetTransport{
		downController: make(map[string]bool),
		ops:            make(map[string]string),
		killedLeader:   -1,
	}
	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			host := r.URL.Scheme + "://" + r.URL.Host
			path := r.URL.Path

			if host == "http://ingress.local" {
				if path == "/__norn_fleet/ingress-ready" {
					return jsonResp(http.StatusOK, map[string]any{"ok": true}), nil
				}
				if path == "/health" {
					if f.dropNextAppProbe.CompareAndSwap(true, false) {
						return jsonResp(http.StatusBadGateway, map[string]any{"error": "upstream reset"}), nil
					}
					return jsonResp(http.StatusOK, map[string]any{"ok": true}), nil
				}
			}

			f.mu.Lock()
			defer f.mu.Unlock()
			if f.downController[host] {
				return nil, fmt.Errorf("connect %s: connection refused", host)
			}
			switch {
			case path == "/api/health":
				return jsonResp(http.StatusOK, map[string]any{"ok": true}), nil
			case path == "/api/v1/database/catalog/activations":
				return jsonResp(http.StatusCreated, map[string]any{"revision": 1}), nil
			case strings.HasPrefix(path, "/api/v1/apps/demo-web/"):
				f.opSeq++
				opID := fmt.Sprintf("op-%d", f.opSeq)
				f.ops[opID] = "succeeded"
				return jsonResp(http.StatusAccepted, map[string]any{"id": opID, "operationId": opID, "status": "queued"}), nil
			case strings.HasPrefix(path, "/api/v1/operations/"):
				opID := strings.TrimPrefix(path, "/api/v1/operations/")
				status := f.ops[opID]
				if status == "" {
					return jsonResp(http.StatusNotFound, map[string]any{"error": "not found"}), nil
				}
				return jsonResp(http.StatusOK, map[string]any{"id": opID, "status": status}), nil
			default:
				return jsonResp(http.StatusNotFound, map[string]any{"path": path}), nil
			}
		}),
	}
	_ = dropDuringRestart
	return f, client
}

func TestRunQualificationEndToEndZeroDroppedProbes(t *testing.T) {
	specPath := writeQualSpecFixture(t)
	apis := []string{"http://api-1.local", "http://api-2.local", "http://api-3.local"}
	fake, client := newFakeLocalFleetTransport(false)

	report, err := RunQualification(context.Background(), Config{
		APIURLs:          apis,
		IngressURL:       "http://ingress.local",
		APIToken:         "test-token",
		AppID:            "demo-web",
		InfraSpecPath:    specPath,
		ProbeInterval:    5 * time.Millisecond,
		PollInterval:     5 * time.Millisecond,
		OperationTimeout: 5 * time.Second,
		HTTPClient:       client,
		KillActiveLeader: func(_ context.Context, index int) error {
			fake.mu.Lock()
			fake.killedLeader = index
			fake.downController[apis[index]] = true
			fake.mu.Unlock()
			return nil
		},
		RestartController: func(_ context.Context, index int) error {
			fake.mu.Lock()
			fake.restarted = append(fake.restarted, index)
			fake.downController[apis[index]] = false
			fake.mu.Unlock()
			time.Sleep(8 * time.Millisecond)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("expected qualification pass, got error: %v", err)
	}
	if fake.killedLeader != 0 || len(fake.restarted) != 3 {
		t.Fatalf("expected leader 0 killed and all 3 controllers restarted, got killed=%d restarted=%v", fake.killedLeader, fake.restarted)
	}
	if report.TotalProbes < 1 || report.FailedProbes != 0 {
		t.Fatalf("expected >0 probes with 0 failures, got %+v", report)
	}
	if report.DeployOperationID == "" || report.ScaleOperationID == "" || report.RollbackOpID == "" {
		t.Fatalf("missing operation IDs in report: %+v", report)
	}
}

func TestRunQualificationFailsClosedWhenSingleProbeDrops(t *testing.T) {
	specPath := writeQualSpecFixture(t)
	apis := []string{"http://api-1.local", "http://api-2.local", "http://api-3.local"}
	fake, client := newFakeLocalFleetTransport(true)

	report, err := RunQualification(context.Background(), Config{
		APIURLs:          apis,
		IngressURL:       "http://ingress.local",
		APIToken:         "test-token",
		AppID:            "demo-web",
		InfraSpecPath:    specPath,
		ProbeInterval:    5 * time.Millisecond,
		PollInterval:     5 * time.Millisecond,
		OperationTimeout: 5 * time.Second,
		HTTPClient:       client,
		RestartController: func(_ context.Context, index int) error {
			if index == 1 {
				// Inject exactly one HTTP 502 probe drop during controller-2 rolling restart.
				fake.dropNextAppProbe.Store(true)
			}
			time.Sleep(15 * time.Millisecond)
			return nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "dropped HTTP probe") {
		t.Fatalf("expected fail-closed error on single dropped HTTP probe, got report=%+v err=%v", report, err)
	}
	if report == nil || report.FailedProbes != 1 {
		t.Fatalf("expected FailedProbes == 1, got report=%+v", report)
	}
}
