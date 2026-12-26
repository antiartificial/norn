// Package launchcontainer runs a narrowly constrained launch workload in the
// disposable Norn lab guest.
package launchcontainer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"
	"time"
)

const (
	commandTimeout = 2 * time.Minute
	maxOutputBytes = 64 << 10
)

var (
	namespacePattern                = regexp.MustCompile(`^norn-lab-[a-z0-9]+$`)
	identifierPattern               = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)
	revisionPattern                 = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestPattern                   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	command           commandRunner = realCommandRunner{}
)

// Runtime addresses one isolated nerdctl namespace in the disposable lab.
type Runtime struct {
	Namespace string
	FenceDir  string
}

type commandRunner interface {
	Run(context.Context, string, ...string) ([]byte, error)
}

type realCommandRunner struct{}

func (realCommandRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if goruntime.GOOS != "linux" || goruntime.GOARCH != "arm64" {
		return nil, errors.New("launch container execution requires linux/arm64")
	}
	commandCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()

	cmd := exec.CommandContext(commandCtx, name, args...)
	var output bytes.Buffer
	capture := &limitedWriter{writer: &output, remaining: maxOutputBytes}
	cmd.Stdout = capture
	cmd.Stderr = capture
	if err := cmd.Run(); err != nil {
		if commandCtx.Err() != nil {
			return output.Bytes(), commandCtx.Err()
		}
		return output.Bytes(), err
	}
	return output.Bytes(), nil
}

type limitedWriter struct {
	writer    io.Writer
	remaining int64
}

func (w *limitedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.remaining {
		return 0, errors.New("command output exceeds limit")
	}
	written, err := w.writer.Write(data)
	w.remaining -= int64(written)
	return written, err
}

// Import loads an image archive and verifies the native manifest digest of the
// revision-scoped image reference before it can be started.
func (runtime Runtime) Import(ctx context.Context, archive, revision, digest string) error {
	if err := runtime.validate(); err != nil {
		return err
	}
	if err := validateArchive(archive); err != nil {
		return err
	}
	if !revisionPattern.MatchString(revision) {
		return errors.New("invalid launch image revision")
	}
	if !digestPattern.MatchString(digest) {
		return errors.New("invalid launch image digest")
	}

	if _, err := runtime.nerdctl(ctx, "load", "-i", archive); err != nil {
		return fmt.Errorf("load launch image: %w", err)
	}
	ref := imageReference(revision)
	output, err := runtime.nerdctl(ctx, "image", "inspect", "--mode=native", ref)
	if err != nil {
		return fmt.Errorf("inspect imported launch image: %w", err)
	}
	actual, err := manifestDigest(output)
	if err != nil {
		return err
	}
	if actual != digest {
		return fmt.Errorf("imported launch image digest mismatch: got %s", actual)
	}
	return nil
}

// Start runs one endpoint or worker container with a read-only, unprivileged
// filesystem and role-specific network access.
func (runtime Runtime) Start(ctx context.Context, name, revision, role, fault string, port int) error {
	if err := runtime.validate(); err != nil {
		return err
	}
	if err := runtime.validateOwnedName(name); err != nil {
		return err
	}
	if !revisionPattern.MatchString(revision) {
		return errors.New("invalid launch image revision")
	}
	if role != "endpoint" && role != "worker" {
		return errors.New("invalid launch workload role")
	}
	if fault != "" && fault != "route" && fault != "canary" {
		return errors.New("invalid launch test fault")
	}
	if role == "endpoint" {
		if port < 20000 || port > 49999 {
			return errors.New("endpoint port must be between 20000 and 49999")
		}
	} else if port != 0 {
		return errors.New("worker port must be zero")
	} else if runtime.FenceDir != "" {
		if err := validateFenceDir(runtime.FenceDir); err != nil {
			return err
		}
	}

	args := []string{
		"run", "--detach", "--pull", "never", "--name", name,
		"--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev,noexec",
		"--user", "65532", "--cap-drop", "ALL",
		"--env", "NORN_TEST_FAULT=" + fault,
	}
	if role == "endpoint" {
		args = append(args, "--publish", fmt.Sprintf("127.0.0.1:%d:8080", port))
	} else {
		if runtime.FenceDir != "" {
			args = append(args,
				"--mount", "type=bind,src="+runtime.FenceDir+",dst=/fence,ro",
				"--env", "NORN_WORKER_ID="+name,
			)
		}
		args = append(args, "--net", "none")
	}
	args = append(args, imageReference(revision), role)
	if _, err := runtime.nerdctl(ctx, args...); err != nil {
		return fmt.Errorf("start launch container: %w", err)
	}
	return nil
}

// ProbeWork invokes the fixed work command in an owned, fenced worker
// container. An unconfigured runtime cannot run work.
func (runtime Runtime) ProbeWork(ctx context.Context, name string) (string, error) {
	if err := runtime.validate(); err != nil {
		return "", err
	}
	if err := runtime.validateOwnedName(name); err != nil {
		return "", err
	}
	if runtime.FenceDir == "" {
		return "", errors.New("launch worker fence is not configured")
	}
	if err := validateFenceDir(runtime.FenceDir); err != nil {
		return "", err
	}
	output, err := runtime.nerdctl(ctx, "exec", name, "/workload", "work")
	if err != nil {
		return "", fmt.Errorf("probe launch work: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

// ProbeWorker invokes the fixed probe command in an owned worker container.
func (runtime Runtime) ProbeWorker(ctx context.Context, name string) (string, error) {
	if err := runtime.validate(); err != nil {
		return "", err
	}
	if err := runtime.validateOwnedName(name); err != nil {
		return "", err
	}
	output, err := runtime.nerdctl(ctx, "exec", name, "/workload", "probe")
	if err != nil {
		return "", fmt.Errorf("probe launch worker: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

// Remove force-removes exactly one validated container owned by this runtime.
func (runtime Runtime) Remove(ctx context.Context, name string) error {
	if err := runtime.validate(); err != nil {
		return err
	}
	if err := runtime.validateOwnedName(name); err != nil {
		return err
	}
	if _, err := runtime.nerdctl(ctx, "rm", "--force", name); err != nil {
		return fmt.Errorf("remove launch container: %w", err)
	}
	return nil
}

func (runtime Runtime) nerdctl(ctx context.Context, args ...string) ([]byte, error) {
	base := []string{"-n", "nerdctl", "--namespace", runtime.Namespace}
	output, err := command.Run(ctx, "sudo", append(base, args...)...)
	if err == nil {
		return output, nil
	}
	message := strings.TrimSpace(string(output))
	if message == "" {
		return nil, err
	}
	return nil, fmt.Errorf("%w: %s", err, message)
}

func (runtime Runtime) validate() error {
	if !namespacePattern.MatchString(runtime.Namespace) {
		return errors.New("invalid launch container namespace")
	}
	return nil
}

func (runtime Runtime) validateOwnedName(name string) error {
	prefix := runtime.Namespace + "-"
	if !strings.HasPrefix(name, prefix) {
		return errors.New("launch container name is outside runtime namespace")
	}
	suffix := strings.TrimPrefix(name, prefix)
	if !identifierPattern.MatchString(suffix) {
		return errors.New("invalid launch container name")
	}
	return nil
}

func validateArchive(archive string) error {
	if archive == "" || !filepath.IsAbs(archive) || filepath.Clean(archive) != archive {
		return errors.New("launch image archive must be a clean absolute path")
	}
	info, err := os.Stat(archive)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("launch image archive must be a regular file")
	}
	return nil
}

func validateFenceDir(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.Contains(path, ",") {
		return errors.New("launch worker fence must be a safe clean absolute path")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("launch worker fence must be a directory")
	}
	if info.Mode().Perm()&0077 != 0 {
		// The rootless worker traverses the mounted subdirectory only. The
		// parent remains private and is never exposed inside the container.
		parent, err := os.Lstat(filepath.Dir(path))
		if filepath.Base(path) == "fence" && info.Mode().Perm() == 0755 && err == nil && parent.IsDir() && parent.Mode().Perm() == 0700 {
			return nil
		}
		return errors.New("launch worker fence must be private")
	}
	return nil
}

func imageReference(revision string) string {
	return "docker.io/library/norn-local:" + revision
}

func manifestDigest(output []byte) (string, error) {
	type metadata struct {
		Target struct {
			Digest string `json:"digest"`
		} `json:"target"`
	}
	type image struct {
		metadata
		Image *metadata
	}
	var images []image
	if err := json.Unmarshal(output, &images); err != nil {
		var single image
		if singleErr := json.Unmarshal(output, &single); singleErr != nil {
			return "", errors.New("inspect imported launch image manifest")
		}
		images = []image{single}
	}
	if len(images) == 1 && images[0].Image != nil {
		if images[0].Target.Digest != "" && images[0].Target.Digest != images[0].Image.Target.Digest {
			return "", errors.New("conflicting image metadata")
		}
		images[0].metadata = *images[0].Image
	}
	if len(images) != 1 || !digestPattern.MatchString(images[0].Target.Digest) {
		return "", errors.New("inspect imported launch image manifest")
	}
	return images[0].Target.Digest, nil
}
