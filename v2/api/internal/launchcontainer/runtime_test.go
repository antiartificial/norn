package launchcontainer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	testNamespace = "norn-lab-demo"
	testRevision  = "0123456789abcdef0123456789abcdef01234567"
	testDigest    = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

type recordedCommand struct {
	name string
	args []string
}

type fakeCommandRunner struct {
	commands []recordedCommand
	outputs  [][]byte
	errors   []error
}

func (runner *fakeCommandRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	runner.commands = append(runner.commands, recordedCommand{name: name, args: append([]string(nil), args...)})
	index := len(runner.commands) - 1
	var output []byte
	if index < len(runner.outputs) {
		output = runner.outputs[index]
	}
	if index < len(runner.errors) {
		return output, runner.errors[index]
	}
	return output, nil
}

func useFakeRunner(t *testing.T, runner commandRunner) {
	t.Helper()
	previous := command
	command = runner
	t.Cleanup(func() { command = previous })
}

func TestImportLoadsAndVerifiesNativeManifest(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(archive, []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	runner := &fakeCommandRunner{outputs: [][]byte{nil, []byte(`[{"target":{"digest":"` + testDigest + `"}}]`)}}
	useFakeRunner(t, runner)

	err := (Runtime{Namespace: testNamespace}).Import(context.Background(), archive, testRevision, testDigest)
	if err != nil {
		t.Fatal(err)
	}
	want := []recordedCommand{
		{name: "sudo", args: []string{"-n", "nerdctl", "--namespace", testNamespace, "load", "-i", archive}},
		{name: "sudo", args: []string{"-n", "nerdctl", "--namespace", testNamespace, "image", "inspect", "--mode=native", imageReference(testRevision)}},
	}
	if !reflect.DeepEqual(runner.commands, want) {
		t.Fatalf("commands = %#v, want %#v", runner.commands, want)
	}
}

func TestImportRejectsDigestMismatch(t *testing.T) {
	archive := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(archive, nil, 0600); err != nil {
		t.Fatal(err)
	}
	other := "sha256:" + strings.Repeat("f", 64)
	runner := &fakeCommandRunner{outputs: [][]byte{nil, []byte(`{"target":{"digest":"` + other + `"}}`)}}
	useFakeRunner(t, runner)

	err := (Runtime{Namespace: testNamespace}).Import(context.Background(), archive, testRevision, testDigest)
	if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("error = %v", err)
	}
}

func TestStartEndpointIsHardenedAndLoopbackBound(t *testing.T) {
	runner := &fakeCommandRunner{}
	useFakeRunner(t, runner)
	runtime := Runtime{Namespace: testNamespace}

	if err := runtime.Start(context.Background(), testNamespace+"-orders-endpoint", testRevision, "endpoint", "route", 23456); err != nil {
		t.Fatal(err)
	}
	want := recordedCommand{name: "sudo", args: []string{
		"-n", "nerdctl", "--namespace", testNamespace,
		"run", "--detach", "--pull", "never", "--name", testNamespace + "-orders-endpoint",
		"--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec", "--user", "65532",
		"--cap-drop", "ALL", "--env", "NORN_TEST_FAULT=route",
		"--publish", "127.0.0.1:23456:8080", imageReference(testRevision), "endpoint",
	}}
	if len(runner.commands) != 1 || !reflect.DeepEqual(runner.commands[0], want) {
		t.Fatalf("command = %#v, want %#v", runner.commands, want)
	}
}

func TestStartWorkerHasNoNetwork(t *testing.T) {
	runner := &fakeCommandRunner{}
	useFakeRunner(t, runner)

	err := (Runtime{Namespace: testNamespace}).Start(context.Background(), testNamespace+"-orders-worker", testRevision, "worker", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	args := runner.commands[0].args
	if !containsSequence(args, "--net", "none") || contains(args, "--publish") || contains(args, "--mount") || containsPrefix(args, "NORN_WORKER_ID=") {
		t.Fatalf("worker arguments = %q", args)
	}
}

func TestStartWorkerMountsConfiguredFenceAndSetsValidatedID(t *testing.T) {
	runner := &fakeCommandRunner{}
	useFakeRunner(t, runner)
	fenceDir := mountedFence(t)
	name := testNamespace + "-orders-worker"

	err := (Runtime{Namespace: testNamespace, FenceDir: fenceDir}).Start(context.Background(), name, testRevision, "worker", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	args := runner.commands[0].args
	if !containsSequence(args, "--mount", "type=bind,src="+fenceDir+",dst=/fence,ro") {
		t.Fatalf("worker arguments do not contain read-only fence mount: %q", args)
	}
	if !containsSequence(args, "--env", "NORN_WORKER_ID="+name) {
		t.Fatalf("worker arguments do not contain worker ID: %q", args)
	}
}

func TestConfiguredFenceDoesNotChangeEndpointArguments(t *testing.T) {
	runner := &fakeCommandRunner{}
	useFakeRunner(t, runner)
	runtime := Runtime{Namespace: testNamespace, FenceDir: mountedFence(t)}

	if err := runtime.Start(context.Background(), testNamespace+"-orders-endpoint", testRevision, "endpoint", "", 23456); err != nil {
		t.Fatal(err)
	}
	args := runner.commands[0].args
	if contains(args, "--mount") || containsPrefix(args, "NORN_WORKER_ID=") {
		t.Fatalf("endpoint arguments = %q", args)
	}
}

func TestProbeWorkRequiresConfiguredFenceAndOwnedName(t *testing.T) {
	tests := []struct {
		name    string
		runtime Runtime
		worker  string
	}{
		{name: "unconfigured", runtime: Runtime{Namespace: testNamespace}, worker: testNamespace + "-orders-worker"},
		{name: "unowned", runtime: Runtime{Namespace: testNamespace, FenceDir: mountedFence(t)}, worker: "norn-lab-other-orders-worker"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &fakeCommandRunner{}
			useFakeRunner(t, runner)
			if _, err := test.runtime.ProbeWork(context.Background(), test.worker); err == nil {
				t.Fatal("expected validation error")
			}
			if len(runner.commands) != 0 {
				t.Fatalf("ran commands: %#v", runner.commands)
			}
		})
	}
}

func TestProbeWorkUsesFixedCommand(t *testing.T) {
	runner := &fakeCommandRunner{outputs: [][]byte{[]byte("completed\n")}}
	useFakeRunner(t, runner)
	name := testNamespace + "-orders-worker"
	runtime := Runtime{Namespace: testNamespace, FenceDir: mountedFence(t)}

	result, err := runtime.ProbeWork(context.Background(), name)
	if err != nil || result != "completed" {
		t.Fatalf("result = %q, error = %v", result, err)
	}
	want := recordedCommand{name: "sudo", args: []string{
		"-n", "nerdctl", "--namespace", testNamespace, "exec", name, "/workload", "work",
	}}
	if len(runner.commands) != 1 || !reflect.DeepEqual(runner.commands[0], want) {
		t.Fatalf("command = %#v, want %#v", runner.commands, want)
	}
}

func TestUnsafeFenceDirectoriesNeverRunCommand(t *testing.T) {
	privateDir := t.TempDir()
	publicDir := filepath.Join(privateDir, "public")
	if err := os.Mkdir(publicDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(publicDir, 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(privateDir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	tests := []string{"relative", privateDir + string(os.PathSeparator) + ".." + string(os.PathSeparator) + filepath.Base(privateDir), privateDir + ",readonly", publicDir, file}
	for _, fenceDir := range tests {
		runner := &fakeCommandRunner{}
		useFakeRunner(t, runner)
		runtime := Runtime{Namespace: testNamespace, FenceDir: fenceDir}
		if err := runtime.Start(context.Background(), testNamespace+"-orders-worker", testRevision, "worker", "", 0); err == nil {
			t.Fatalf("FenceDir %q: expected validation error", fenceDir)
		}
		if len(runner.commands) != 0 {
			t.Fatalf("FenceDir %q ran commands: %#v", fenceDir, runner.commands)
		}
	}
}

func TestProbeAndRemoveOwnedContainer(t *testing.T) {
	runner := &fakeCommandRunner{outputs: [][]byte{[]byte("ready\n"), nil}}
	useFakeRunner(t, runner)
	runtime := Runtime{Namespace: testNamespace}
	name := testNamespace + "-orders-worker"

	probe, err := runtime.ProbeWorker(context.Background(), name)
	if err != nil || probe != "ready" {
		t.Fatalf("probe = %q, error = %v", probe, err)
	}
	if err := runtime.Remove(context.Background(), name); err != nil {
		t.Fatal(err)
	}
	want := []recordedCommand{
		{name: "sudo", args: []string{"-n", "nerdctl", "--namespace", testNamespace, "exec", name, "/workload", "probe"}},
		{name: "sudo", args: []string{"-n", "nerdctl", "--namespace", testNamespace, "rm", "--force", name}},
	}
	if !reflect.DeepEqual(runner.commands, want) {
		t.Fatalf("commands = %#v, want %#v", runner.commands, want)
	}
}

func TestInvalidInputsNeverRunCommand(t *testing.T) {
	tests := []struct {
		name string
		run  func(Runtime) error
	}{
		{name: "namespace", run: func(runtime Runtime) error { return runtime.Remove(context.Background(), "norn-lab-demo-orders") }},
		{name: "unowned name", run: func(runtime Runtime) error { return runtime.Remove(context.Background(), "norn-lab-other-orders") }},
		{name: "name traversal", run: func(runtime Runtime) error { return runtime.Remove(context.Background(), testNamespace+"-../orders") }},
		{name: "revision", run: func(runtime Runtime) error {
			return runtime.Start(context.Background(), testNamespace+"-orders", strings.ToUpper(testRevision), "worker", "", 0)
		}},
		{name: "role", run: func(runtime Runtime) error {
			return runtime.Start(context.Background(), testNamespace+"-orders", testRevision, "shell", "", 0)
		}},
		{name: "fault", run: func(runtime Runtime) error {
			return runtime.Start(context.Background(), testNamespace+"-orders", testRevision, "worker", "exec", 0)
		}},
		{name: "endpoint port", run: func(runtime Runtime) error {
			return runtime.Start(context.Background(), testNamespace+"-orders", testRevision, "endpoint", "", 19999)
		}},
		{name: "worker port", run: func(runtime Runtime) error {
			return runtime.Start(context.Background(), testNamespace+"-orders", testRevision, "worker", "", 20000)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := &fakeCommandRunner{}
			useFakeRunner(t, runner)
			runtime := Runtime{Namespace: testNamespace}
			if test.name == "namespace" {
				runtime.Namespace = "default"
			}
			if err := test.run(runtime); err == nil {
				t.Fatal("expected validation error")
			}
			if len(runner.commands) != 0 {
				t.Fatalf("ran commands: %#v", runner.commands)
			}
		})
	}
}

func TestCommandErrorsAreWrapped(t *testing.T) {
	runner := &fakeCommandRunner{errors: []error{errors.New("exit status 1")}}
	useFakeRunner(t, runner)
	err := (Runtime{Namespace: testNamespace}).Remove(context.Background(), testNamespace+"-orders")
	if err == nil || !strings.Contains(err.Error(), "remove launch container") {
		t.Fatalf("error = %v", err)
	}
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func containsSequence(items []string, first, second string) bool {
	for index := 0; index+1 < len(items); index++ {
		if items[index] == first && items[index+1] == second {
			return true
		}
	}
	return false
}

func containsPrefix(items []string, want string) bool {
	for _, item := range items {
		if strings.HasPrefix(item, want) {
			return true
		}
	}
	return false
}

func TestNativeImageEnvelope(t *testing.T) {
	const digest = "sha256:982f9f9e988609378c098cf99fefd5f93b1faa1dc0ee7f017ca6a60bce760c0e"
	got, err := manifestDigest([]byte(`[{"Image":{"Target":{"digest":"` + digest + `"}}}]`))
	if err != nil || got != digest {
		t.Fatalf("native inspection %s %v", got, err)
	}
}

func mountedFence(t *testing.T) string {
	t.Helper()
	parent := t.TempDir()
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(parent, "fence")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	return dir
}
