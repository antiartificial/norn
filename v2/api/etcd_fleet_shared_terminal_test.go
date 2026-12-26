package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func runEtcdFleetSharedTerminalReadback(t *testing.T, router http.Handler, operationID, targetID, readToken string, interrupted bool) {
	t.Helper()

	require := func(name string) string {
		t.Helper()
		value := strings.TrimSpace(os.Getenv(name))
		if value == "" {
			t.Fatalf("%s is required when NORN_TEST_SHARED_TERMINAL=1", name)
		}
		return value
	}
	cliBinary := require("NORN_TEST_CLI_BIN")
	node := require("NORN_TEST_WEB_NODE")
	nativeProject := require("NORN_TEST_NATIVE_PROJECT")
	if !filepath.IsAbs(nativeProject) {
		t.Fatal("NORN_TEST_NATIVE_PROJECT must be absolute")
	}
	nativeDerived := strings.TrimSpace(os.Getenv("NORN_TEST_NATIVE_DERIVED"))
	if nativeDerived == "" {
		nativeDerived = filepath.Join(t.TempDir(), "native-derived")
	}
	if !filepath.IsAbs(nativeDerived) {
		t.Fatal("NORN_TEST_NATIVE_DERIVED must be absolute")
	}

	var reads, writes atomic.Int32
	loopback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writes.Add(1)
			http.Error(w, "read-only fixture", http.StatusMethodNotAllowed)
			return
		}
		reads.Add(1)
		router.ServeHTTP(w, r)
	}))
	defer loopback.Close()
	defer func() {
		if count := writes.Load(); count != 0 {
			t.Errorf("shared terminal clients attempted %d write request(s)", count)
		}
	}()

	request, err := http.NewRequest(http.MethodGet, loopback.URL+"/api/v1/fleet/lifecycle/operations/"+operationID, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+readToken)
	response, err := loopback.Client().Do(request)
	if err != nil {
		t.Fatal("shared terminal authority read failed")
	}
	defer response.Body.Close()
	var proof struct {
		ID          string `json:"id"`
		TargetID    string `json:"targetId"`
		EffectStart *struct {
			Status string `json:"status"`
		} `json:"effectStart"`
		ScopedTerminalObservation *struct {
			WorkloadReadiness string `json:"workloadReadiness"`
			AuthorizesApply   bool   `json:"authorizesApply"`
			ReleasesFence     bool   `json:"releasesFence"`
		} `json:"scopedTerminalObservation"`
	}
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&proof) != nil {
		t.Fatal("shared terminal authority response was unavailable")
	}
	if interrupted {
		if proof.ID != operationID || proof.TargetID != targetID || proof.EffectStart == nil || proof.EffectStart.Status != "outcome_unknown" || proof.ScopedTerminalObservation != nil {
			t.Fatal("missing interrupted effect")
		}
		t.Logf("interrupted operation=%s", operationID)
	} else if proof.ID != operationID || proof.TargetID != targetID || proof.EffectStart == nil || proof.EffectStart.Status != "scope_verified" || proof.ScopedTerminalObservation == nil || proof.ScopedTerminalObservation.WorkloadReadiness != "not_checked" || proof.ScopedTerminalObservation.AuthorizesApply || proof.ScopedTerminalObservation.ReleasesFence {
		t.Fatal("shared terminal authority receipt asserted unexpected scope, workload, or release authority")
	}

	cleanEnv := func(prefixes ...string) []string {
		environment := make([]string, 0, len(os.Environ()))
		for _, item := range os.Environ() {
			keep := true
			for _, prefix := range prefixes {
				if strings.HasPrefix(item, prefix) {
					keep = false
					break
				}
			}
			if keep {
				environment = append(environment, item)
			}
		}
		return environment
	}
	sharedEnv := []string{
		"NORN_TEST_SHARED_ORIGIN=" + loopback.URL,
		"NORN_TEST_SHARED_OPERATION=" + operationID,
		"NORN_TEST_SHARED_TOKEN=" + readToken,
		"NORN_TEST_SHARED_TARGET=" + targetID,
	}

	if interrupted {
		sharedEnv = append(sharedEnv, "NORN_TEST_SHARED_INTERRUPTION=1")
	}
	before := reads.Load()
	cli := exec.Command(cliBinary, "--api", loopback.URL, "fleet", "lifecycle", operationID)
	cli.Env = append(cleanEnv("NORN_TOKEN=", "NORN_API_TOKEN=", "NORN_URL="), "NORN_TOKEN="+readToken)
	output, err := cli.CombinedOutput()
	if err != nil || reads.Load() == before {
		t.Fatal("shared terminal CLI did not execute its authority read")
	}
	text := string(output)
	if interrupted {
		if !strings.Contains(text, operationID) || !strings.Contains(strings.ToLower(text), "effect outcome is unknown") || !strings.Contains(text, "before any retry") {
			t.Fatal("missing CLI interruption warning")
		}
	} else if !strings.Contains(text, operationID) || !strings.Contains(text, "Reviewed state and provider scope verified") || !strings.Contains(text, "Workload readiness has not been checked") || !strings.Contains(text, "does not release either fence") {
		t.Fatal("shared terminal CLI omitted the terminal authority boundaries")
	}

	before = reads.Load()
	web := exec.Command(node, "node_modules/vitest/vitest.mjs", "run", "src/components/FleetSharedTerminalIntegration.test.tsx")
	web.Dir = filepath.Join("..", "ui")
	web.Env = append(cleanEnv("NORN_TEST_SHARED_", "TEST_RUNNER_NORN_TEST_SHARED_"), sharedEnv...)
	if result, err := web.CombinedOutput(); err != nil || reads.Load() == before {
		for _, line := range strings.Split(string(result), "\n") {
			if strings.Contains(line, "Error:") || strings.Contains(line, "error:") || strings.Contains(line, "failed:") {
				t.Log(strings.ReplaceAll(line, readToken, "[redacted]"))
			}
		}
		t.Fatalf("shared terminal web test failed (read=%v, exit=%v)", reads.Load() != before, err)
	}

	before = reads.Load()
	native := exec.Command("xcodebuild", "-project", filepath.Join(nativeProject, "NornUI.xcodeproj"), "-scheme", "NornUI", "-configuration", "Debug", "-destination", "platform=macOS,arch=arm64", "-derivedDataPath", nativeDerived, "-only-testing:NornUITests/FleetSharedTerminalTests/testSharedTerminal", "test", "CODE_SIGNING_ALLOWED=NO", "-quiet")
	native.Env = cleanEnv("NORN_TEST_SHARED_", "TEST_RUNNER_NORN_TEST_SHARED_")
	for _, value := range sharedEnv {
		native.Env = append(native.Env, value, "TEST_RUNNER_"+value)
	}
	if result, err := native.CombinedOutput(); err != nil || reads.Load() == before {
		for _, line := range strings.Split(string(result), "\n") {
			if strings.Contains(line, "Error:") || strings.Contains(line, "error:") || strings.Contains(line, "failed:") {
				t.Log(strings.ReplaceAll(line, readToken, "[redacted]"))
			}
		}
		t.Fatalf("shared terminal native test failed (read=%v, exit=%v)", reads.Load() != before, err)
	}
}
