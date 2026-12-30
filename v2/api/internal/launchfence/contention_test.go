package launchfence

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestQueuedOwnerGetsTurnBetweenWriters(t *testing.T) {
	dir := initializedFence(t)
	if err := Set(context.Background(), dir, ownerA); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fenceDirectory, lockFilename)
	synctest.Test(t, func(t *testing.T) {
		result := make(chan error, 1)
		// Model successive slow fsyncs. No writer holds the lock for a
		// second, but together they cover more than one Owner deadline.
		for i := 0; i < 12; i++ {
			lock, err := acquire(context.Background(), path, syscall.LOCK_EX)
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				go func() {
					got, err := Owner(dir)
					if err == nil && got != ownerA {
						t.Errorf("got owner %q, want %q", got, ownerA)
					}
					result <- err
				}()
				synctest.Wait()
				// Place each handoff halfway between polling attempts.
				time.Sleep(lockRetry / 2)
			}
			time.Sleep(20 * lockRetry)
			release(lock)
		}
		if err := <-result; err != nil {
			t.Fatalf("waiting reader missed every handoff: %v", err)
		}
	})
}

func TestWaitingWriterDoesNotBlockOwnerUnderWorkerLock(t *testing.T) {
	dir := initializedFence(t)
	if err := Set(context.Background(), dir, ownerA); err != nil {
		t.Fatal(err)
	}
	// The guest worker uses flock directly, outside the local queue.
	file, err := os.Open(filepath.Join(dir, fenceDirectory, lockFilename))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		done := make(chan error, 1)
		go func() { done <- Set(ctx, dir, ownerB) }()
		synctest.Wait()
		if got, err := Owner(dir); err != nil || got != ownerA {
			t.Fatalf("Owner under worker lock = %q, %v", got, err)
		}
		if err := syscall.Flock(int(file.Fd()), syscall.LOCK_UN); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatalf("writer after worker unlock: %v", err)
		}
		if got, err := Owner(dir); err != nil || got != ownerB {
			t.Fatalf("Owner after update = %q, %v", got, err)
		}
	})
}

func TestStuckLocalWriterStillBoundsOwner(t *testing.T) {
	dir := initializedFence(t)
	path := filepath.Join(dir, fenceDirectory, lockFilename)
	synctest.Test(t, func(t *testing.T) {
		lock, err := acquire(context.Background(), path, syscall.LOCK_EX)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		got, err := Owner(dir)
		elapsed := time.Since(start)
		release(lock)
		if !errors.Is(err, context.DeadlineExceeded) || got != "" || elapsed != time.Second {
			t.Fatalf("Owner under stuck writer = %q, %v after %v", got, err, elapsed)
		}
	})
	queues.Lock()
	defer queues.Unlock()
	if queues.byPath[path] != nil {
		t.Fatal("queue remained after release and timeout")
	}
}
