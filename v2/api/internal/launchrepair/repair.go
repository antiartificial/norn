// Package launchrepair provides an operator-invoked repair loop.
package launchrepair

import (
	"context"
	"errors"
	"fmt"
	"time"
)

const maxConsecutiveErrors = 3

// Run invokes repair immediately and then at the requested interval until ctx
// is canceled. Each invocation receives a context bounded by timeLimit, and
// invocations never overlap. Run does not start or retry any repair unless the
// caller explicitly invokes it.
func Run(ctx context.Context, interval, timeLimit time.Duration, repair func(context.Context) error) error {
	if ctx == nil {
		return errors.New("launch repair context is nil")
	}
	if interval <= 0 {
		return errors.New("launch repair interval must be positive")
	}
	if timeLimit <= 0 {
		return errors.New("launch repair time limit must be positive")
	}
	if repair == nil {
		return errors.New("launch repair function is nil")
	}

	consecutiveErrors := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		attemptCtx, cancel := context.WithTimeout(ctx, timeLimit)
		err := repair(attemptCtx)
		cancel()

		if parentErr := ctx.Err(); parentErr != nil {
			return parentErr
		}
		if err != nil {
			consecutiveErrors++
			if consecutiveErrors == maxConsecutiveErrors {
				return fmt.Errorf("launch repair failed after %d consecutive errors: %w", maxConsecutiveErrors, err)
			}
		} else {
			consecutiveErrors = 0
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}
