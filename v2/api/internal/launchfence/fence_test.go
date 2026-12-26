package launchfence

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	ownerA = "norn-lab-shared-0123456789abcdef-w"
	ownerB = "norn-lab-shared-fedcba9876543210-w"
)

func TestInitCreatesDurableLayoutAndPreservesOwner(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private")
	if err := Init(dir); err != nil {
		t.Fatalf("Init() error = %v", err)
	}

	assertMode(t, dir, os.ModeDir|0o700)
	fence := filepath.Join(dir, fenceDirectory)
	assertMode(t, fence, os.ModeDir|0o755)
	lockPath := filepath.Join(fence, lockFilename)
	ownerPath := filepath.Join(fence, ownerFilename)
	assertMode(t, lockPath, 0o444)
	assertMode(t, ownerPath, 0o444)
	assertContents(t, ownerPath, "")

	before, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := Set(context.Background(), dir, ownerA); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if err := Init(dir); err != nil {
		t.Fatalf("second Init() error = %v", err)
	}
	after, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("Init() replaced stable lock file")
	}
	assertContents(t, ownerPath, ownerA)
	assertMode(t, ownerPath, 0o444)
}

func TestSetOwnerAndRevoke(t *testing.T) {
	dir := initializedFence(t)
	if err := Set(context.Background(), dir, ownerA); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	got, err := Owner(dir)
	if err != nil {
		t.Fatalf("Owner() error = %v", err)
	}
	if got != ownerA {
		t.Fatalf("Owner() = %q, want %q", got, ownerA)
	}
	assertContents(t, filepath.Join(dir, fenceDirectory, ownerFilename), ownerA)

	if err := Set(context.Background(), dir, ""); err != nil {
		t.Fatalf("Set(revoke) error = %v", err)
	}
	got, err = Owner(dir)
	if err != nil {
		t.Fatalf("Owner() after revoke error = %v", err)
	}
	if got != "" {
		t.Fatalf("Owner() after revoke = %q, want empty", got)
	}
	assertContents(t, filepath.Join(dir, fenceDirectory, ownerFilename), "")
}

func TestSetRejectsInvalidOwnersWithoutChangingState(t *testing.T) {
	dir := initializedFence(t)
	if err := Set(context.Background(), dir, ownerA); err != nil {
		t.Fatal(err)
	}
	invalid := []string{
		"norn-lab-shared-0123456789ABCDEf-w",
		"norn-lab-shared-0123456789abcde-w",
		"norn-lab-shared-0123456789abcdef-x",
		ownerA + "\n",
	}
	for _, owner := range invalid {
		if err := Set(context.Background(), dir, owner); err == nil {
			t.Errorf("Set(%q) succeeded", owner)
		}
	}
	got, err := Owner(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != ownerA {
		t.Fatalf("Owner() = %q after rejected updates, want %q", got, ownerA)
	}
}

func TestSharedWorkerLockAllowsReadsAndBoundsUpdate(t *testing.T) {
	dir := initializedFence(t)
	if err := Set(context.Background(), dir, ownerA); err != nil {
		t.Fatal(err)
	}
	lock, err := os.Open(filepath.Join(dir, fenceDirectory, lockFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatalf("take worker shared lock: %v", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	if got, err := Owner(dir); err != nil || got != ownerA {
		t.Fatalf("Owner() under shared lock = %q, %v", got, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err = Set(ctx, dir, ownerB)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Set() error = %v, want context deadline", err)
	}
	if got, err := Owner(dir); err != nil || got != ownerA {
		t.Fatalf("Owner() after bounded update = %q, %v", got, err)
	}
}

func TestConcurrentSetsAndReadsNeverExposePartialOwner(t *testing.T) {
	dir := initializedFence(t)
	const iterations = 80
	errCh := make(chan error, 4)
	start := make(chan struct{})
	var wg sync.WaitGroup

	for worker := 0; worker < 2; worker++ {
		owner := ownerA
		if worker == 1 {
			owner = ownerB
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				if err := Set(context.Background(), dir, owner); err != nil {
					errCh <- err
					return
				}
			}
		}()
	}
	for worker := 0; worker < 2; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < iterations; i++ {
				owner, err := Owner(dir)
				if err != nil {
					errCh <- err
					return
				}
				if owner != "" && owner != ownerA && owner != ownerB {
					errCh <- errors.New("partial owner observed: " + owner)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

func TestRejectsSymlinksAndUnsafeFiles(t *testing.T) {
	t.Run("parent", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "link")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if err := Init(link); err == nil {
			t.Fatal("Init() accepted symlink parent")
		}
	})

	for _, name := range []string{fenceDirectory, lockFilename, ownerFilename} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "outside")
			if name == fenceDirectory {
				if err := os.Mkdir(outside, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(dir, fenceDirectory)); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := Init(dir); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, fenceDirectory, name)
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(outside, nil, 0o444); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
			}
			if err := Init(dir); err == nil {
				t.Fatalf("Init() accepted %s symlink", name)
			}
		})
	}

	t.Run("corrupt owner", func(t *testing.T) {
		dir := initializedFence(t)
		ownerPath := filepath.Join(dir, fenceDirectory, ownerFilename)
		if err := os.Chmod(ownerPath, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := Set(context.Background(), dir, ownerA); err == nil {
			t.Fatal("Set() accepted writable owner file")
		}
	})
}

func TestFailuresDoNotReplacePublishedOwner(t *testing.T) {
	dir := initializedFence(t)
	if err := Set(context.Background(), dir, ownerA); err != nil {
		t.Fatal(err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Set(canceled, dir, ownerB); !errors.Is(err, context.Canceled) {
		t.Fatalf("Set(canceled) error = %v", err)
	}
	if got, err := Owner(dir); err != nil || got != ownerA {
		t.Fatalf("Owner() after canceled set = %q, %v", got, err)
	}

	if err := os.Chmod(filepath.Join(dir, fenceDirectory), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, fenceDirectory), 0o755) })
	if err := Set(context.Background(), dir, ownerB); err == nil {
		t.Fatal("Set() succeeded in nonconforming fence directory")
	}
	if err := os.Chmod(filepath.Join(dir, fenceDirectory), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := Owner(dir); err != nil || got != ownerA {
		t.Fatalf("Owner() after failed set = %q, %v", got, err)
	}
}

func initializedFence(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := Init(dir); err != nil {
		t.Fatalf("Init() error = %v", err)
	}
	return dir
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	got := info.Mode() & (os.ModeType | os.ModePerm)
	if got != want {
		t.Fatalf("mode %s = %v, want %v", path, got, want)
	}
}

func assertContents(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatalf("contents %s = %q, want %q", path, data, want)
	}
}
