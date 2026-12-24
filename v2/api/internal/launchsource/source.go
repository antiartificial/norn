// Package launchsource resolves authorized Git sources into isolated snapshots.
package launchsource

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

const (
	maxEntries       = 4096
	maxFileBytes     = 32 << 20
	maxSnapshotBytes = 128 << 20
	maxTreeBytes     = 4 << 20
	maxArchiveBytes  = maxSnapshotBytes + maxEntries*2048
)

var (
	githubOwnerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,37}[A-Za-z0-9])?$`)
	githubRepoPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	fullSHAPattern     = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

type treeEntry struct {
	size int64
}

// Checkout resolves ref in an explicitly authorized repository and returns a
// read-only source snapshot pinned to a full commit SHA. allowed maps the exact
// canonical GitHub HTTPS source URL to either a trusted absolute local bare
// mirror path or that same HTTPS URL.
func Checkout(ctx context.Context, source, ref string, allowed map[string]string) (dir, revision string, cleanup func(), err error) {
	if err := validateSource(source); err != nil {
		return "", "", nil, err
	}
	target, ok := allowed[source]
	if !ok || target == "" {
		return "", "", nil, errors.New("launch source is not authorized")
	}
	if err := validateRef(ctx, ref); err != nil {
		return "", "", nil, err
	}

	root, err := os.MkdirTemp("", "norn-launch-source-")
	if err != nil {
		return "", "", nil, errors.New("create launch source workspace")
	}
	var once sync.Once
	remove := func() {
		once.Do(func() {
			_ = filepath.WalkDir(root, func(name string, entry os.DirEntry, walkErr error) error {
				if walkErr == nil && entry.IsDir() {
					_ = os.Chmod(name, 0700)
				}
				return nil
			})
			_ = os.RemoveAll(root)
		})
	}
	fail := func(err error) (string, string, func(), error) {
		remove()
		return "", "", nil, err
	}

	gitDir := target
	if target == source {
		gitDir = filepath.Join(root, "repository.git")
		if err := runGit(ctx, "", "init", "--bare", gitDir); err != nil {
			return fail(errors.New("initialize launch source repository"))
		}
		if fullSHAPattern.MatchString(ref) {
			if err := runGit(ctx, gitDir, "fetch", "--no-tags", "--no-recurse-submodules", "--depth=1", source, strings.ToLower(ref)); err != nil {
				return fail(errors.New("fetch authorized launch source revision"))
			}
			revision, err = resolveCommit(ctx, gitDir, "FETCH_HEAD")
		} else {
			refspec := "+refs/heads/" + ref + ":refs/norn/source"
			if err := runGit(ctx, gitDir, "fetch", "--no-tags", "--no-recurse-submodules", "--depth=1", source, refspec); err != nil {
				return fail(errors.New("fetch authorized launch source branch"))
			}
			revision, err = resolveCommit(ctx, gitDir, "refs/norn/source")
		}
		if err != nil {
			return fail(err)
		}
	} else {
		gitDir, err = trustedMirrorPath(target)
		if err != nil {
			return fail(err)
		}
		bare, gitErr := gitOutput(ctx, gitDir, "rev-parse", "--is-bare-repository")
		if gitErr != nil || strings.TrimSpace(string(bare)) != "true" {
			return fail(errors.New("authorized launch source mirror is not a bare Git repository"))
		}
		name := "refs/heads/" + ref
		if fullSHAPattern.MatchString(ref) {
			name = strings.ToLower(ref)
		}
		revision, err = resolveCommit(ctx, gitDir, name)
		if err != nil {
			return fail(err)
		}
		if fullSHAPattern.MatchString(ref) {
			reachable, reachErr := gitOutput(ctx, gitDir, "for-each-ref", "--contains="+revision, "--format=%(refname)")
			if reachErr != nil || len(bytes.TrimSpace(reachable)) == 0 {
				return fail(errors.New("launch source revision is not reachable from the authorized mirror refs"))
			}
		}
	}

	entries, err := inspectTree(ctx, gitDir, revision)
	if err != nil {
		return fail(err)
	}
	dir = filepath.Join(root, "snapshot")
	if err := os.Mkdir(dir, 0700); err != nil {
		return fail(errors.New("create launch source snapshot"))
	}
	if err := exportTree(ctx, gitDir, revision, dir, entries); err != nil {
		return fail(err)
	}
	if err := sealSnapshot(dir); err != nil {
		return fail(err)
	}
	return dir, revision, remove, nil
}

func validateSource(source string) error {
	if source == "" || strings.TrimSpace(source) != source || !strings.HasPrefix(source, "https://github.com/") {
		return errors.New("launch source must be a canonical GitHub HTTPS URL")
	}
	parsed, err := url.Parse(source)
	if err != nil || parsed.Scheme != "https" || parsed.Host != "github.com" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" || parsed.ForceQuery || parsed.EscapedPath() != parsed.Path {
		return errors.New("launch source must be a canonical GitHub HTTPS URL")
	}
	parts := strings.Split(strings.TrimPrefix(parsed.Path, "/"), "/")
	if len(parts) != 2 || !strings.HasSuffix(parts[1], ".git") {
		return errors.New("launch source must be a canonical GitHub HTTPS URL")
	}
	repository := strings.TrimSuffix(parts[1], ".git")
	if !githubOwnerPattern.MatchString(parts[0]) || repository == "" || repository == "." || repository == ".." || !githubRepoPattern.MatchString(repository) {
		return errors.New("launch source must be a canonical GitHub HTTPS URL")
	}
	return nil
}

func validateRef(ctx context.Context, ref string) error {
	if fullSHAPattern.MatchString(ref) {
		return nil
	}
	if ref == "" || strings.TrimSpace(ref) != ref || strings.HasPrefix(ref, "-") || len(ref) > 255 {
		return errors.New("launch source ref must be a branch name or full commit SHA")
	}
	if err := runGit(ctx, "", "check-ref-format", "--branch", ref); err != nil {
		return errors.New("launch source ref must be a branch name or full commit SHA")
	}
	return nil
}

func trustedMirrorPath(target string) (string, error) {
	if strings.TrimSpace(target) != target || !filepath.IsAbs(target) {
		return "", errors.New("authorized launch source mirror must be an absolute local path")
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", errors.New("authorized launch source mirror is unavailable")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", errors.New("authorized launch source mirror is unavailable")
	}
	return resolved, nil
}

func resolveCommit(ctx context.Context, gitDir, name string) (string, error) {
	output, err := gitOutput(ctx, gitDir, "rev-parse", "--verify", name+"^{commit}")
	if err != nil {
		return "", errors.New("resolve authorized launch source revision")
	}
	revision := strings.TrimSpace(string(output))
	if !fullSHAPattern.MatchString(revision) {
		return "", errors.New("authorized launch source did not resolve to a full commit SHA")
	}
	return strings.ToLower(revision), nil
}

func inspectTree(ctx context.Context, gitDir, revision string) (map[string]treeEntry, error) {
	output, err := gitOutputLimit(ctx, gitDir, maxTreeBytes, "ls-tree", "-rz", "-l", "--full-tree", revision)
	if err != nil {
		return nil, errors.New("inspect authorized launch source tree")
	}
	return parseTree(output)
}

func parseTree(output []byte) (map[string]treeEntry, error) {
	entries := make(map[string]treeEntry)
	var total int64
	for len(output) > 0 {
		end := bytes.IndexByte(output, 0)
		if end < 0 {
			return nil, errors.New("invalid launch source tree listing")
		}
		record := output[:end]
		output = output[end+1:]
		if len(record) == 0 {
			continue
		}
		if len(entries) >= maxEntries {
			return nil, errors.New("launch source exceeds the snapshot entry limit")
		}
		tab := bytes.IndexByte(record, '\t')
		if tab < 0 {
			return nil, errors.New("invalid launch source tree entry")
		}
		metadata := strings.Fields(string(record[:tab]))
		name := string(record[tab+1:])
		if len(metadata) != 4 || (metadata[0] != "100644" && metadata[0] != "100755") {
			return nil, errors.New("launch source tree contains a link or unsupported entry")
		}
		if !safeArchivePath(name) {
			return nil, errors.New("launch source tree contains an unsafe path")
		}
		size, err := strconv.ParseInt(metadata[3], 10, 64)
		if err != nil || size < 0 || size > maxFileBytes {
			return nil, errors.New("launch source file exceeds the snapshot size limit")
		}
		total += size
		if total > maxSnapshotBytes {
			return nil, errors.New("launch source exceeds the snapshot size limit")
		}
		if _, exists := entries[name]; exists {
			return nil, errors.New("launch source tree contains a duplicate path")
		}
		entries[name] = treeEntry{size: size}
	}
	return entries, nil
}

func exportTree(ctx context.Context, gitDir, revision, destination string, entries map[string]treeEntry) error {
	cmd := gitCommand(ctx, gitDir, "archive", "--format=tar", revision)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return errors.New("prepare authorized launch source export")
	}
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return errors.New("start authorized launch source export")
	}
	reader := tar.NewReader(io.LimitReader(stdout, maxArchiveBytes+1))
	seen := make(map[string]bool, len(entries))
	extractErr := extractArchive(reader, destination, entries, seen)
	waitErr := cmd.Wait()
	if extractErr != nil {
		return extractErr
	}
	if waitErr != nil {
		return errors.New("export authorized launch source tree")
	}
	if len(seen) != len(entries) {
		return errors.New("launch source export did not match the inspected tree")
	}
	return nil
}

func extractArchive(reader *tar.Reader, destination string, entries map[string]treeEntry, seen map[string]bool) error {
	count := 0
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return errors.New("read authorized launch source export")
		}
		count++
		name := strings.TrimSuffix(header.Name, "/")
		if count > maxEntries*2+1 || !safeArchivePath(name) {
			return errors.New("launch source export exceeds its bounds or contains an unsafe path")
		}
		destinationPath := filepath.Join(destination, filepath.FromSlash(name))
		switch header.Typeflag {
		case tar.TypeXGlobalHeader, tar.TypeXHeader:
			// Git archives carry commit metadata in bounded PAX headers. The
			// tar reader applies path attributes before the next header, which
			// is validated against the inspected Git tree below.
		case tar.TypeDir:
			if err := os.MkdirAll(destinationPath, 0700); err != nil {
				return errors.New("create launch source directory")
			}
		case tar.TypeReg, tar.TypeRegA:
			entry, ok := entries[name]
			if !ok || seen[name] || header.Size != entry.size {
				return errors.New("launch source export did not match the inspected tree")
			}
			if err := os.MkdirAll(filepath.Dir(destinationPath), 0700); err != nil {
				return errors.New("create launch source directory")
			}
			file, err := os.OpenFile(destinationPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return errors.New("create launch source file")
			}
			written, copyErr := io.Copy(file, reader)
			closeErr := file.Close()
			if copyErr != nil || closeErr != nil || written != entry.size {
				return errors.New("write launch source file")
			}
			seen[name] = true
		default:
			return errors.New("launch source export contains a link or unsupported entry")
		}
	}
}

func safeArchivePath(name string) bool {
	if name == "" || strings.ContainsRune(name, 0) || path.IsAbs(name) || path.Clean(name) != name {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

func sealSnapshot(root string) error {
	var directories []string
	err := filepath.WalkDir(root, func(name string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return errors.New("launch source snapshot contains a link")
		}
		if entry.IsDir() {
			directories = append(directories, name)
			return nil
		}
		return os.Chmod(name, 0400)
	})
	if err != nil {
		return errors.New("seal launch source snapshot")
	}
	for index := len(directories) - 1; index >= 0; index-- {
		if os.Chmod(directories[index], 0500) != nil {
			return errors.New("seal launch source snapshot")
		}
	}
	return nil
}

func runGit(ctx context.Context, gitDir string, args ...string) error {
	cmd := gitCommand(ctx, gitDir, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

func gitOutput(ctx context.Context, gitDir string, args ...string) ([]byte, error) {
	return gitOutputLimit(ctx, gitDir, 1<<20, args...)
}

func gitOutputLimit(ctx context.Context, gitDir string, limit int64, args ...string) ([]byte, error) {
	cmd := gitCommand(ctx, gitDir, args...)
	var output bytes.Buffer
	cmd.Stdout = &limitedWriter{writer: &output, remaining: limit}
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return output.Bytes(), nil
}

func gitCommand(ctx context.Context, gitDir string, args ...string) *exec.Cmd {
	base := []string{
		"-c", "core.hooksPath=/dev/null",
		"-c", "credential.helper=",
		"-c", "protocol.allow=never",
		"-c", "protocol.https.allow=always",
		"-c", "http.followRedirects=false",
	}
	if gitDir != "" {
		base = append(base, "--git-dir="+gitDir)
	}
	base = append(base, args...)
	cmd := exec.CommandContext(ctx, "git", base...)
	cmd.Env = []string{
		"HOME=" + os.DevNull,
		"LANG=C",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_LFS_SKIP_SMUDGE=1",
	}
	return cmd
}

type limitedWriter struct {
	writer    io.Writer
	remaining int64
}

func (writer *limitedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > writer.remaining {
		return 0, errors.New("Git output exceeds limit")
	}
	written, err := writer.writer.Write(data)
	writer.remaining -= int64(written)
	return written, err
}
