package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

var revision = "unversioned"

const (
	// Fixed test controls are optional and never require operator secrets.
	faultControl   = "NORN_TEST_FAULT"
	testDirectory  = "NORN_TEST_TMPDIR"
	workerIDEnv    = "NORN_WORKER_ID"
	fenceLockPath  = "/fence/lock"
	fenceOwnerPath = "/fence/owner"
	pollInterval   = 10 * time.Millisecond
	probeTimeout   = 2 * time.Second
)

var workerIDPattern = regexp.MustCompile(`^norn-lab-shared-[0-9a-f]{16}-w$`)

func main() {
	if len(os.Args) != 2 {
		fail(errors.New("expected exactly one of: endpoint, worker, probe, work"))
	}

	var err error
	switch os.Args[1] {
	case "endpoint":
		err = runEndpoint()
	case "worker":
		err = runWorker()
	case "probe":
		err = runProbe()
	case "work":
		err = runWork()
	default:
		err = fmt.Errorf("unknown mode %q", os.Args[1])
	}
	if err != nil {
		fail(err)
	}
}

func runWork() error {
	return runWorkAt(fenceLockPath, fenceOwnerPath, os.Getenv(workerIDEnv), os.Stdout)
}

func runWorkAt(lockPath, ownerPath, workerID string, output interface{ Write([]byte) (int, error) }) error {
	lock, err := os.Open(lockPath)
	if err != nil {
		return fmt.Errorf("open fence lock: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH); err != nil {
		return fmt.Errorf("lock fence: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	owner, err := os.ReadFile(ownerPath)
	if err != nil {
		return fmt.Errorf("read fence owner: %w", err)
	}
	if !workerIDPattern.Match(owner) || workerID != string(owner) {
		return errors.New("work entitlement denied")
	}
	if _, err := fmt.Fprintln(output, revision); err != nil {
		return fmt.Errorf("print revision: %w", err)
	}
	return nil
}

func fail(err error) {
	_, _ = fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func runEndpoint() error {
	listen := net.Listen
	listener, err := listen("tcp", ":8080")
	if err != nil {
		return err
	}

	server := &http.Server{Handler: endpointHandler(), ReadHeaderTimeout: time.Second}
	return server.Serve(listener)
}

func endpointHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if os.Getenv(faultControl) == "route" {
			http.Error(w, "route fault", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, revision)
	})
	return mux
}

func runWorker() error {
	challengePath := runtimePath("challenge")
	answerPath := runtimePath("answer")
	lastChallenge := ""
	for {
		challengeBytes, err := os.ReadFile(challengePath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			time.Sleep(pollInterval)
			continue
		}
		challenge := string(challengeBytes)
		if challenge == "" || challenge == lastChallenge {
			time.Sleep(pollInterval)
			continue
		}
		lastChallenge = challenge
		if os.Getenv(faultControl) != "canary" {
			if err := writeAtomic(answerPath, []byte(revision+":"+challenge)); err != nil {
				return err
			}
		}
	}
}

func runProbe() error {
	challengePath := runtimePath("challenge")
	answerPath := runtimePath("answer")
	if os.Getenv(faultControl) == "canary" {
		return errors.New("canary fault")
	}
	challenge, err := freshChallenge()
	if err != nil {
		return err
	}
	if err := os.Remove(answerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := writeAtomic(challengePath, []byte(challenge)); err != nil {
		return err
	}

	want := revision + ":" + challenge
	deadline := time.Now().Add(probeTimeout)
	for time.Now().Before(deadline) {
		answer, err := os.ReadFile(answerPath)
		if err == nil && string(answer) == want {
			_, err = fmt.Fprintln(os.Stdout, revision)
			return err
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		time.Sleep(pollInterval)
	}
	return errors.New("canary timed out")
}

func runtimePath(name string) string {
	dir := "/tmp"
	if testDir := os.Getenv(testDirectory); testDir != "" {
		dir = testDir
	}
	return filepath.Join(dir, name)
}

func freshChallenge() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return hex.EncodeToString(value), nil
}

func writeAtomic(name string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(name), ".norn-fixture-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Chmod(0644); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(temporary, name)
}
