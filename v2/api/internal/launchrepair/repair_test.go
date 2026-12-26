package launchrepair

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunCallsImmediatelyAndStopsAfterThreeConsecutiveErrors(t *testing.T) {
	want := errors.New("repair failed")
	var calls atomic.Int32
	started := time.Now()
	err := Run(context.Background(), time.Millisecond, time.Second, func(context.Context) error {
		calls.Add(1)
		return want
	})

	if !errors.Is(err, want) {
		t.Fatalf("Run() error = %v, want wrapped repair error", err)
	}
	if !strings.Contains(err.Error(), "3 consecutive errors") {
		t.Fatalf("Run() error = %v, want consecutive-error count", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("repair calls = %d, want 3", got)
	}
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("first repair was not immediate; three calls took %v", elapsed)
	}
}

func TestRunResetsErrorCounterAfterSuccess(t *testing.T) {
	want := errors.New("repair failed")
	results := []error{want, want, nil, want, want, want}
	var calls atomic.Int32
	err := Run(context.Background(), time.Millisecond, time.Second, func(context.Context) error {
		index := int(calls.Add(1)) - 1
		return results[index]
	})

	if !errors.Is(err, want) {
		t.Fatalf("Run() error = %v, want wrapped repair error", err)
	}
	if got := calls.Load(); got != int32(len(results)) {
		t.Fatalf("repair calls = %d, want %d", got, len(results))
	}
}

func TestRunBoundsAttemptsAndDoesNotOverlap(t *testing.T) {
	var calls atomic.Int32
	var active atomic.Int32
	var overlapped atomic.Bool
	err := Run(context.Background(), time.Millisecond, 10*time.Millisecond, func(ctx context.Context) error {
		calls.Add(1)
		if active.Add(1) != 1 {
			overlapped.Store(true)
		}
		defer active.Add(-1)
		<-ctx.Done()
		return ctx.Err()
	})

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Run() error = %v, want wrapped deadline error", err)
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("repair calls = %d, want 3", got)
	}
	if overlapped.Load() {
		t.Fatal("repair calls overlapped")
	}
}

func TestRunCancellationIsPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, time.Hour, time.Hour, func(ctx context.Context) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
	}()

	<-started
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v, want context cancellation", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Run() did not return promptly after cancellation")
	}
}

func TestRunCancellationWhileWaitingIsPrompt(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	called := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, time.Hour, time.Hour, func(context.Context) error {
			close(called)
			return nil
		})
	}()

	<-called
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v, want context cancellation", err)
		}
	case <-time.After(250 * time.Millisecond):
		t.Fatal("Run() did not stop its interval wait after cancellation")
	}
}

func TestRunRejectsInvalidInputsWithoutCallingRepair(t *testing.T) {
	validRepair := func(context.Context) error {
		t.Fatal("repair called for invalid input")
		return nil
	}
	tests := []struct {
		name      string
		ctx       context.Context
		interval  time.Duration
		timeLimit time.Duration
		repair    func(context.Context) error
	}{
		{name: "nil context", ctx: nil, interval: time.Second, timeLimit: time.Second, repair: validRepair},
		{name: "zero interval", ctx: context.Background(), interval: 0, timeLimit: time.Second, repair: validRepair},
		{name: "negative interval", ctx: context.Background(), interval: -1, timeLimit: time.Second, repair: validRepair},
		{name: "zero time limit", ctx: context.Background(), interval: time.Second, timeLimit: 0, repair: validRepair},
		{name: "negative time limit", ctx: context.Background(), interval: time.Second, timeLimit: -1, repair: validRepair},
		{name: "nil repair", ctx: context.Background(), interval: time.Second, timeLimit: time.Second, repair: nil},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := Run(test.ctx, test.interval, test.timeLimit, test.repair); err == nil {
				t.Fatal("Run() error = nil, want invalid-input error")
			}
		})
	}
}
