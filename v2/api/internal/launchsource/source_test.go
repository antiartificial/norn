package launchsource

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const fixtureSource = "https://github.com/example/guided-launch.git"

func TestCheckoutPinsMovingBranchAndReturnsReadOnlySnapshot(t *testing.T) {
	mirror, work := newFixture(t)
	first := commitFixture(t, work, "first\n")
	pushFixture(t, work, mirror, "main")

	dir, revision, cleanup, err := Checkout(context.Background(), fixtureSource, "main", map[string]string{fixtureSource: mirror})
	if err != nil {
		t.Fatalf("Checkout first revision: %v", err)
	}
	defer cleanup()
	if revision != first {
		t.Fatalf("revision = %q, want %q", revision, first)
	}
	assertSnapshot(t, dir, "first\n")

	second := commitFixture(t, work, "second\n")
	pushFixture(t, work, mirror, "main")
	assertSnapshot(t, dir, "first\n")

	secondDir, secondRevision, secondCleanup, err := Checkout(context.Background(), fixtureSource, "main", map[string]string{fixtureSource: mirror})
	if err != nil {
		t.Fatalf("Checkout moved revision: %v", err)
	}
	defer secondCleanup()
	if secondRevision != second || secondRevision == revision {
		t.Fatalf("second revision = %q, want new revision %q", secondRevision, second)
	}
	assertSnapshot(t, secondDir, "second\n")

	secondCleanup()
	if _, err := os.Stat(secondDir); !os.IsNotExist(err) {
		t.Fatalf("snapshot still exists after cleanup: %v", err)
	}
	cleanup()
	cleanup()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("snapshot still exists after idempotent cleanup: %v", err)
	}
}

func TestCheckoutAcceptsReachableFullSHA(t *testing.T) {
	mirror, work := newFixture(t)
	revision := commitFixture(t, work, "pinned\n")
	pushFixture(t, work, mirror, "main")

	dir, got, cleanup, err := Checkout(context.Background(), fixtureSource, strings.ToUpper(revision), map[string]string{fixtureSource: mirror})
	if err != nil {
		t.Fatalf("Checkout full SHA: %v", err)
	}
	defer cleanup()
	if got != revision {
		t.Fatalf("revision = %q, want %q", got, revision)
	}
	assertSnapshot(t, dir, "pinned\n")
}

func TestCheckoutRejectsUnreachableFullSHA(t *testing.T) {
	mirror, work := newFixture(t)
	commitFixture(t, work, "reachable\n")
	pushFixture(t, work, mirror, "main")
	unreachable := commitFixture(t, work, "not pushed\n")
	runFixtureGit(t, mirror, "fetch", work, unreachable)

	if _, _, _, err := Checkout(context.Background(), fixtureSource, unreachable, map[string]string{fixtureSource: mirror}); err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("Checkout unreachable SHA error = %v, want reachability rejection", err)
	}
}

func TestCheckoutRejectsUnauthorizedAndNonCanonicalSources(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		allowed map[string]string
	}{
		{name: "not allowed", source: fixtureSource, allowed: map[string]string{}},
		{name: "wrong scheme", source: "http://github.com/example/guided-launch.git", allowed: map[string]string{"http://github.com/example/guided-launch.git": "/tmp/nope"}},
		{name: "credentials", source: "https://token@github.com/example/guided-launch.git", allowed: map[string]string{"https://token@github.com/example/guided-launch.git": "/tmp/nope"}},
		{name: "query", source: fixtureSource + "?token=nope", allowed: map[string]string{fixtureSource + "?token=nope": "/tmp/nope"}},
		{name: "not dot git", source: "https://github.com/example/guided-launch", allowed: map[string]string{"https://github.com/example/guided-launch": "/tmp/nope"}},
		{name: "invalid repository", source: "https://github.com/example/..git", allowed: map[string]string{"https://github.com/example/..git": "/tmp/nope"}},
		{name: "lookalike host", source: "https://github.com.example.test/example/guided-launch.git", allowed: map[string]string{"https://github.com.example.test/example/guided-launch.git": "/tmp/nope"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, _, cleanup, err := Checkout(context.Background(), test.source, "main", test.allowed); err == nil || cleanup != nil {
				t.Fatalf("Checkout() error = %v, cleanup = %v; want rejection", err, cleanup != nil)
			}
		})
	}
}

func TestCheckoutRejectsInvalidRefAndNonBareTarget(t *testing.T) {
	_, work := newFixture(t)
	for _, ref := range []string{"", "-main", "refs/heads/main", "main..other", " main"} {
		t.Run(ref, func(t *testing.T) {
			if _, _, _, err := Checkout(context.Background(), fixtureSource, ref, map[string]string{fixtureSource: work}); err == nil {
				t.Fatal("Checkout accepted invalid ref")
			}
		})
	}
	if _, _, _, err := Checkout(context.Background(), fixtureSource, "main", map[string]string{fixtureSource: work}); err == nil {
		t.Fatal("Checkout accepted a non-bare target")
	}
}

func TestCheckoutRejectsSymlinkTreeEntry(t *testing.T) {
	mirror, work := newFixture(t)
	if err := os.Symlink("README.md", filepath.Join(work, "linked")); err != nil {
		t.Fatal(err)
	}
	runFixtureGit(t, work, "add", "linked")
	runFixtureGit(t, work, "commit", "-m", "add link")
	pushFixture(t, work, mirror, "main")

	if _, _, _, err := Checkout(context.Background(), fixtureSource, "main", map[string]string{fixtureSource: mirror}); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("Checkout symlink error = %v, want link rejection", err)
	}
}

func TestParseTreeEnforcesBoundsAndSafeEntries(t *testing.T) {
	oversize := fmt.Sprintf("100644 blob %s %d\tlarge.bin\x00", strings.Repeat("a", 40), maxFileBytes+1)
	if _, err := parseTree([]byte(oversize)); err == nil {
		t.Fatal("parseTree accepted oversized file")
	}
	link := fmt.Sprintf("120000 blob %s 9\tlinked\x00", strings.Repeat("a", 40))
	if _, err := parseTree([]byte(link)); err == nil {
		t.Fatal("parseTree accepted symlink")
	}
	gitPath := fmt.Sprintf("100644 blob %s 1\t.git/config\x00", strings.Repeat("a", 40))
	if _, err := parseTree([]byte(gitPath)); err == nil {
		t.Fatal("parseTree accepted .git path")
	}
	var tooMany strings.Builder
	for index := 0; index <= maxEntries; index++ {
		fmt.Fprintf(&tooMany, "100644 blob %s 0\tfile-%d\x00", strings.Repeat("a", 40), index)
	}
	if _, err := parseTree([]byte(tooMany.String())); err == nil {
		t.Fatal("parseTree accepted too many entries")
	}
}

func TestCheckoutHonorsCanceledContext(t *testing.T) {
	mirror, work := newFixture(t)
	commitFixture(t, work, "content\n")
	pushFixture(t, work, mirror, "main")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, cleanup, err := Checkout(ctx, fixtureSource, "main", map[string]string{fixtureSource: mirror}); err == nil || cleanup != nil {
		t.Fatalf("Checkout canceled context error = %v, cleanup = %v", err, cleanup != nil)
	}
}

func assertSnapshot(t *testing.T, dir, content string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != content {
		t.Fatalf("snapshot content = %q, want %q", data, content)
	}
	for _, name := range []string{dir, filepath.Join(dir, "README.md")} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0222 != 0 {
			t.Fatalf("%s mode = %o, want read-only", name, info.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); !os.IsNotExist(err) {
		t.Fatalf("snapshot contains Git metadata: %v", err)
	}
}

func newFixture(t *testing.T) (mirror, work string) {
	t.Helper()
	root := t.TempDir()
	mirror = filepath.Join(root, "mirror.git")
	work = filepath.Join(root, "work")
	runFixtureGit(t, root, "init", "--bare", mirror)
	runFixtureGit(t, root, "init", "-b", "main", work)
	runFixtureGit(t, work, "config", "user.name", "Launch Source Test")
	runFixtureGit(t, work, "config", "user.email", "launch-source@example.invalid")
	return mirror, work
}

func commitFixture(t *testing.T, work, content string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	runFixtureGit(t, work, "add", "README.md")
	runFixtureGit(t, work, "commit", "-m", strings.TrimSpace(content))
	return strings.TrimSpace(runFixtureGit(t, work, "rev-parse", "HEAD"))
}

func pushFixture(t *testing.T, work, mirror, branch string) {
	t.Helper()
	runFixtureGit(t, work, "push", "--force", mirror, "HEAD:refs/heads/"+branch)
}

func runFixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "commit.gpgSign=false", "-c", "tag.gpgSign=false"}, args...)...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
	return string(output)
}
