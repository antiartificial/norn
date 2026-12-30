// Package launchfence stores the single local guest owner permitted to run a
// guided-launch worker. It provides synchronization and durable storage only;
// activation policy belongs to its callers.
package launchfence

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"syscall"
	"time"
)

const (
	fenceDirectory = "fence"
	lockFilename   = "lock"
	ownerFilename  = "owner"
	lockRetry      = 5 * time.Millisecond
)

var ownerPattern = regexp.MustCompile(`^norn-lab-shared-[0-9a-f]{16}-w$`)

// Init creates the durable fence below private directory dir. Repeated calls
// preserve both the lock inode and the current owner.
func Init(dir string) error {
	if !validDir(dir) {
		return errors.New("initialize launch fence: invalid directory")
	}
	if err := ensurePrivateDirectory(dir); err != nil {
		return fmt.Errorf("initialize launch fence: %w", err)
	}

	fence := filepath.Join(dir, fenceDirectory)
	createdFence, err := ensureDirectory(fence, 0o755)
	if err != nil {
		return fmt.Errorf("initialize launch fence: %w", err)
	}
	if createdFence {
		if err := syncDirectory(dir); err != nil {
			return fmt.Errorf("initialize launch fence: %w", err)
		}
	}

	lockPath := filepath.Join(fence, lockFilename)
	lock, createdLock, err := openOrCreateRegular(lockPath, 0o444)
	if err != nil {
		return fmt.Errorf("initialize launch fence: %w", err)
	}
	if err := lock.Sync(); err != nil {
		_ = lock.Close()
		return fmt.Errorf("initialize launch fence: sync lock: %w", err)
	}
	if err := lock.Close(); err != nil {
		return fmt.Errorf("initialize launch fence: close lock: %w", err)
	}
	if createdLock {
		if err := syncDirectory(fence); err != nil {
			return fmt.Errorf("initialize launch fence: %w", err)
		}
	}

	ownerPath := filepath.Join(fence, ownerFilename)
	if _, err := inspectRegular(ownerPath, 0o444); errors.Is(err, fs.ErrNotExist) {
		if err := publishOwner(fence, ""); err != nil {
			return fmt.Errorf("initialize launch fence: %w", err)
		}
	} else if err != nil {
		return fmt.Errorf("initialize launch fence: %w", err)
	} else if _, err := readOwner(ownerPath); err != nil {
		return fmt.Errorf("initialize launch fence: %w", err)
	}
	return nil
}

// Set atomically assigns owner. An empty owner revokes the current assignment.
// Updates wait for the stable lock only until ctx is canceled.
func Set(ctx context.Context, dir, owner string) error {
	if ctx == nil || !validDir(dir) || !validOwner(owner) {
		return errors.New("set launch fence owner: invalid input")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	fence, err := inspectLayout(dir)
	if err != nil {
		return fmt.Errorf("set launch fence owner: %w", err)
	}
	lock, err := acquire(ctx, filepath.Join(fence, lockFilename), syscall.LOCK_EX)
	if err != nil {
		return fmt.Errorf("set launch fence owner: %w", err)
	}
	defer release(lock)

	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := inspectRegular(filepath.Join(fence, ownerFilename), 0o444); err != nil {
		return fmt.Errorf("set launch fence owner: %w", err)
	}
	if err := publishOwner(fence, owner); err != nil {
		return fmt.Errorf("set launch fence owner: %w", err)
	}
	return nil
}

// Owner returns the exact currently assigned owner. An empty result means the
// fence is revoked.
func Owner(dir string) (string, error) {
	if !validDir(dir) {
		return "", errors.New("read launch fence owner: invalid directory")
	}
	fence, err := inspectLayout(dir)
	if err != nil {
		return "", fmt.Errorf("read launch fence owner: %w", err)
	}
	// A stuck writer must not hold status inspection indefinitely.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	lock, err := acquire(ctx, filepath.Join(fence, lockFilename), syscall.LOCK_SH)
	if err != nil {
		return "", fmt.Errorf("read launch fence owner: %w", err)
	}
	defer release(lock)

	owner, err := readOwner(filepath.Join(fence, ownerFilename))
	if err != nil {
		return "", fmt.Errorf("read launch fence owner: %w", err)
	}
	return owner, nil
}

func ensurePrivateDirectory(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("create private parent: %w", err)
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return fmt.Errorf("inspect private parent: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("private parent is not a real directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("protect private parent: %w", err)
	}
	return nil
}

func ensureDirectory(path string, mode fs.FileMode) (bool, error) {
	info, err := os.Lstat(path)
	created := false
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(path, mode); err != nil {
			if !errors.Is(err, fs.ErrExist) {
				return false, fmt.Errorf("create %s: %w", filepath.Base(path), err)
			}
		} else {
			created = true
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", filepath.Base(path), err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("%s is not a real directory", filepath.Base(path))
	}
	if err := os.Chmod(path, mode); err != nil {
		return false, fmt.Errorf("set %s permissions: %w", filepath.Base(path), err)
	}
	return created, nil
}

func openOrCreateRegular(path string, mode fs.FileMode) (*os.File, bool, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, mode)
	created := err == nil
	if errors.Is(err, fs.ErrExist) {
		file, err = os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	}
	if err != nil {
		return nil, false, fmt.Errorf("open %s: %w", filepath.Base(path), err)
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, false, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return nil, false, fmt.Errorf("set %s permissions: %w", filepath.Base(path), err)
	}
	return file, created, nil
}

func inspectLayout(dir string) (string, error) {
	parent, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("inspect private parent: %w", err)
	}
	if parent.Mode()&os.ModeSymlink != 0 || !parent.IsDir() || parent.Mode().Perm()&0o077 != 0 {
		return "", errors.New("private parent is unsafe")
	}
	fence := filepath.Join(dir, fenceDirectory)
	info, err := os.Lstat(fence)
	if err != nil {
		return "", fmt.Errorf("inspect fence directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() || info.Mode().Perm() != 0o755 {
		return "", errors.New("fence directory is unsafe")
	}
	if _, err := inspectRegular(filepath.Join(fence, lockFilename), 0o444); err != nil {
		return "", err
	}
	if _, err := inspectRegular(filepath.Join(fence, ownerFilename), 0o444); err != nil {
		return "", err
	}
	return fence, nil
}

func inspectRegular(path string, mode fs.FileMode) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	if info.Mode().Perm() != mode {
		return nil, fmt.Errorf("%s has unsafe permissions", filepath.Base(path))
	}
	return info, nil
}

// A writer publishing successive updates can reacquire flock between every
// polling attempt by an already waiting reader. Queue local callers by fence
// so a release hands off directly to a waiter. Flock remains authoritative
// across processes; a failed nonblocking attempt gives up its turn so a
// writer waiting on an external shared lock cannot block compatible readers.
type localQueue struct {
	turn  chan struct{}
	users int
}

var queues = struct {
	sync.Mutex
	byPath map[string]*localQueue
}{byPath: make(map[string]*localQueue)}

func joinQueue(path string) *localQueue {
	queues.Lock()
	defer queues.Unlock()
	q := queues.byPath[path]
	if q == nil {
		q = &localQueue{turn: make(chan struct{}, 1)}
		queues.byPath[path] = q
	}
	q.users++
	return q
}

func (q *localQueue) leave(path string) {
	queues.Lock()
	defer queues.Unlock()
	q.users--
	if q.users == 0 {
		delete(queues.byPath, path)
	}
}

type heldLock struct {
	file  *os.File
	queue *localQueue
}

func acquire(ctx context.Context, path string, mode int) (*heldLock, error) {
	lock, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("open lock: %w", err)
	}
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o444 {
		_ = lock.Close()
		return nil, errors.New("lock is unsafe")
	}
	q := joinQueue(path)
	for {
		select {
		case <-ctx.Done():
			q.leave(path)
			_ = lock.Close()
			return nil, ctx.Err()
		case q.turn <- struct{}{}:
		}
		err = syscall.Flock(int(lock.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			held := &heldLock{file: lock, queue: q}
			if err := ctx.Err(); err != nil {
				release(held)
				return nil, err
			}
			return held, nil
		}
		<-q.turn
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			q.leave(path)
			_ = lock.Close()
			return nil, fmt.Errorf("lock fence: %w", err)
		}
		select {
		case <-ctx.Done():
			q.leave(path)
			_ = lock.Close()
			return nil, ctx.Err()
		case <-time.After(lockRetry):
		}
	}
}

func release(lock *heldLock) {
	_ = syscall.Flock(int(lock.file.Fd()), syscall.LOCK_UN)
	_ = lock.file.Close()
	<-lock.queue.turn
	lock.queue.leave(lock.file.Name())
}

func readOwner(path string) (string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("open owner: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o444 || info.Size() > 43 {
		return "", errors.New("owner is unsafe")
	}
	data, err := io.ReadAll(io.LimitReader(file, 44))
	if err != nil {
		return "", fmt.Errorf("read owner: %w", err)
	}
	owner := string(data)
	if !validOwner(owner) {
		return "", errors.New("owner is invalid")
	}
	return owner, nil
}

func publishOwner(fence, owner string) error {
	temporary, err := os.CreateTemp(fence, ".owner-*.tmp")
	if err != nil {
		return fmt.Errorf("create owner temporary file: %w", err)
	}
	temporaryPath := temporary.Name()
	removeTemporary := true
	defer func() {
		_ = temporary.Close()
		if removeTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if _, err := io.WriteString(temporary, owner); err != nil {
		return fmt.Errorf("write owner: %w", err)
	}
	if err := temporary.Chmod(0o444); err != nil {
		return fmt.Errorf("protect owner: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		return fmt.Errorf("sync owner: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close owner: %w", err)
	}
	if err := os.Rename(temporaryPath, filepath.Join(fence, ownerFilename)); err != nil {
		return fmt.Errorf("publish owner: %w", err)
	}
	removeTemporary = false
	if err := syncDirectory(fence); err != nil {
		return err
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open directory for sync: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync directory: %w", err)
	}
	return nil
}

func validDir(dir string) bool {
	return dir != "" && filepath.Clean(dir) != "."
}

func validOwner(owner string) bool {
	return owner == "" || ownerPattern.MatchString(owner)
}
