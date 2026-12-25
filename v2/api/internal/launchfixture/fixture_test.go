package launchfixture

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"norn/v2/api/internal/launchdiscovery"
)

const fixtureRevision = "0123456789abcdef0123456789abcdef01234567"

func TestFilesDiscoverRequestedShape(t *testing.T) {
	tests := map[string][]string{
		"endpoint": {"endpoint"},
		"worker":   {"worker"},
		"combined": {"endpoint", "worker"},
	}
	for shape, wantKinds := range tests {
		t.Run(shape, func(t *testing.T) {
			files, err := Files(shape)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			for name, data := range files {
				if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
					t.Fatal(err)
				}
			}

			discovery, err := launchdiscovery.Discover(root)
			if err != nil {
				t.Fatal(err)
			}
			gotKinds := make([]string, 0, len(discovery.Workloads))
			for _, workload := range discovery.Workloads {
				gotKinds = append(gotKinds, workload.Kind)
				if workload.Dockerfile != "Dockerfile" {
					t.Fatalf("%s Dockerfile: %q", workload.Name, workload.Dockerfile)
				}
				if workload.Kind == "endpoint" && workload.Port != 8080 {
					t.Fatalf("endpoint port: %d", workload.Port)
				}
			}
			if !reflect.DeepEqual(gotKinds, wantKinds) {
				t.Fatalf("workload kinds: got %v want %v", gotKinds, wantKinds)
			}
		})
	}
}

func TestFilesRejectUnknownShapeAndReturnCopies(t *testing.T) {
	if _, err := Files("other"); err == nil {
		t.Fatal("unknown shape accepted")
	}
	first, err := Files("endpoint")
	if err != nil {
		t.Fatal(err)
	}
	first["main.go"][0] = 'X'
	second, err := Files("endpoint")
	if err != nil {
		t.Fatal(err)
	}
	if second["main.go"][0] == 'X' {
		t.Fatal("embedded file storage was returned directly")
	}
}

func TestFixtureEndpoint(t *testing.T) {
	files, err := Files("endpoint")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), files["main.go"], 0600); err != nil {
		t.Fatal(err)
	}
	const handlerTest = `package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestEndpointHandler(t *testing.T) {
	revision = "` + fixtureRevision + `"
	for _, test := range []struct {
		name string
		fault string
		status int
		body string
	}{
		{name: "healthy", status: http.StatusOK, body: revision},
		{name: "route fault", fault: "route", status: http.StatusServiceUnavailable, body: "route fault\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.Setenv("NORN_TEST_FAULT", test.fault); err != nil { t.Fatal(err) }
			t.Cleanup(func() { _ = os.Unsetenv("NORN_TEST_FAULT") })
			request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
			response := httptest.NewRecorder()
			endpointHandler().ServeHTTP(response, request)
			if response.Code != test.status || response.Body.String() != test.body {
				t.Fatalf("response: status=%d body=%q", response.Code, response.Body.String())
			}
		})
	}
}
`
	if err := os.WriteFile(filepath.Join(root, "main_test.go"), []byte(handlerTest), 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("go", "test", "main.go", "main_test.go")
	command.Dir = root
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("test endpoint handler: %v: %s", err, stderr.String())
	}
}

func TestFixtureWorkerProbeUsesFreshChallenge(t *testing.T) {
	binary := buildFixture(t)
	runtimeDir := t.TempDir()
	environment := append(os.Environ(), "NORN_TEST_TMPDIR="+runtimeDir)

	worker := exec.Command(binary, "worker")
	worker.Env = environment
	worker.Stdout = io.Discard
	worker.Stderr = io.Discard
	if err := worker.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = worker.Process.Kill()
		_ = worker.Wait()
	})

	probe := exec.Command(binary, "probe")
	probe.Env = environment
	output, err := probe.Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(output) != fixtureRevision+"\n" {
		t.Fatalf("probe output: %q", output)
	}
	challenge, err := os.ReadFile(filepath.Join(runtimeDir, "challenge"))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := os.ReadFile(filepath.Join(runtimeDir, "answer"))
	if err != nil {
		t.Fatal(err)
	}
	if len(challenge) != 32 || string(answer) != fixtureRevision+":"+string(challenge) {
		t.Fatalf("challenge=%q answer=%q", challenge, answer)
	}

	failingProbe := exec.Command(binary, "probe")
	failingProbe.Env = append(environment, "NORN_TEST_FAULT=canary")
	if output, err := failingProbe.Output(); err == nil || len(output) != 0 {
		t.Fatalf("canary fault: output=%q err=%v", output, err)
	}
}

func TestFixtureWorkRequiresExclusiveEntitlementAndHoldsSharedLock(t *testing.T) {
	files, err := Files("endpoint")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), files["main.go"], 0600); err != nil {
		t.Fatal(err)
	}
	const workTest = `package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

const validWorkerID = "norn-lab-shared-0123456789abcdef-w"

type lockCheckingWriter struct {
	t *testing.T
	lockPath string
	output bytes.Buffer
}

func (w *lockCheckingWriter) Write(value []byte) (int, error) {
	lock, err := os.Open(w.lockPath)
	if err != nil { w.t.Fatal(err) }
	defer lock.Close()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if !errors.Is(err, syscall.EWOULDBLOCK) { w.t.Fatalf("exclusive lock while printing: %v", err) }
	return w.output.Write(value)
}

func TestWork(t *testing.T) {
	revision = "` + fixtureRevision + `"
	root := t.TempDir()
	lockPath := filepath.Join(root, "lock")
	ownerPath := filepath.Join(root, "owner")
	if err := os.WriteFile(lockPath, nil, 0600); err != nil { t.Fatal(err) }

	tests := []struct {
		name string
		workerID string
		owner []byte
		writeOwner bool
		wantSuccess bool
	}{
		{name: "matching entitlement", workerID: validWorkerID, owner: []byte(validWorkerID), writeOwner: true, wantSuccess: true},
		{name: "missing worker id", owner: []byte(validWorkerID), writeOwner: true},
		{name: "different worker id", workerID: "norn-lab-shared-fedcba9876543210-w", owner: []byte(validWorkerID), writeOwner: true},
		{name: "owner newline", workerID: validWorkerID, owner: []byte(validWorkerID + "\n"), writeOwner: true},
		{name: "uppercase hex", workerID: "norn-lab-shared-0123456789abcdeF-w", owner: []byte("norn-lab-shared-0123456789abcdeF-w"), writeOwner: true},
		{name: "wrong suffix", workerID: "norn-lab-shared-0123456789abcdef-r", owner: []byte("norn-lab-shared-0123456789abcdef-r"), writeOwner: true},
		{name: "missing owner", workerID: validWorkerID},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.writeOwner {
				if err := os.WriteFile(ownerPath, test.owner, 0600); err != nil { t.Fatal(err) }
			} else if err := os.Remove(ownerPath); err != nil && !errors.Is(err, os.ErrNotExist) { t.Fatal(err) }
			writer := &lockCheckingWriter{t: t, lockPath: lockPath}
			err := runWorkAt(lockPath, ownerPath, test.workerID, writer)
			if test.wantSuccess {
				if err != nil { t.Fatal(err) }
				if got := writer.output.String(); got != revision + "\n" { t.Fatalf("output: %q", got) }
			} else if err == nil || writer.output.Len() != 0 {
				t.Fatalf("denied work: err=%v output=%q", err, writer.output.String())
			}
		})
	}
}
`
	if err := os.WriteFile(filepath.Join(root, "main_test.go"), []byte(workTest), 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.Command("go", "test", "main.go", "main_test.go")
	command.Dir = root
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("test work entitlement: %v: %s", err, stderr.String())
	}
}

func buildFixture(t *testing.T) string {
	t.Helper()
	files, err := Files("combined")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, name := range []string{"main.go", "worker.go"} {
		if err := os.WriteFile(filepath.Join(root, name), files[name], 0600); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(root, "workload")
	command := exec.Command("go", "build", "-o", binary, "-ldflags", fmt.Sprintf("-X main.revision=%s", fixtureRevision), "main.go", "worker.go")
	command.Dir = root
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("build fixture: %v: %s", err, stderr.String())
	}
	return binary
}
