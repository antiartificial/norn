// Package launchexec coordinates fixture rollouts inside the disposable guest.
// It has no registration on the API server or the shared worker.
package launchexec

import (
	"context"
	"errors"
	"fmt"
	"time"

	cp "norn/v2/api/internal/launchcheckpoint"
)

type Runtime interface {
	Start(context.Context, string, string, string, string, int) error
	ProbeWorker(context.Context, string) (string, error)
	Remove(context.Context, string) error
}
type Route interface {
	Promote(context.Context, int, string) error
}
type Runner struct {
	// Authorize transfers work permission only after the durable promotion.
	// Probing a candidate never grants it permission to process work.
	Authorize      func(context.Context, cp.Target) error
	RetirePrevious bool
	Dir, App       string
	Runtime        Runtime
	Route          Route
}

func (r Runner) authorize(ctx context.Context, t cp.Target) error {
	if r.Authorize != nil {
		return r.Authorize(ctx, t)
	}
	return nil
}

func (r Runner) verify(ctx context.Context, t cp.Target) error {
	if t.Worker != "" {
		rev, e := r.Runtime.ProbeWorker(ctx, t.Worker)
		if e != nil || rev != t.Revision {
			return errors.New("worker canary failed")
		}
	}
	if t.Endpoint != "" {
		if e := r.Route.Promote(ctx, t.Port, t.Revision); e != nil {
			return errors.New("endpoint verification failed")
		}
	}
	return r.authorize(ctx, t)
}

func (r Runner) save(ctx context.Context, a, p cp.Target, stage, reason string) error {
	return cp.Update(ctx, r.Dir, r.App, func(s *cp.State) error {
		*s = cp.State{Retiring: s.Retiring, Active: a, Pending: p, Stage: stage, Reason: reason, UpdatedAt: time.Now().UTC()}
		return nil
	})
}

func (r Runner) transition(ctx context.Context, active, checkpointPending, previous, eventPending cp.Target, stage, reason string, attempts int) error {
	if err := cp.Update(ctx, r.Dir, r.App, func(s *cp.State) error {
		*s = cp.State{Retiring: s.Retiring, Active: active, Pending: checkpointPending, Stage: stage, Reason: reason, UpdatedAt: time.Now().UTC(), AttemptID: eventPending.OperationID, AttemptRevision: eventPending.Revision}
		if r.RetirePrevious && stage == "verified" && previous != active {
			s.Retiring = previous
		}
		return nil
	}); err != nil {
		return err
	}
	if err := appendEvent(r.Dir, r.App, eventFor(previous, eventPending, active, stage, reason, attempts)); err != nil {
		// The checkpoint/event mismatch is itself a durable fail-closed marker
		// when storage still permits it. A later Run also detects the mismatch.
		_ = r.save(context.WithoutCancel(ctx), active, checkpointPending, "attention", "audit_recovered")
		return fmt.Errorf("record checkpoint event: %w", err)
	}
	return nil
}

func (r Runner) auditCurrent(state cp.State) error {
	events, err := readEvents(r.Dir, r.App)
	if err != nil {
		return err
	}
	if state == (cp.State{}) {
		if len(events) == 0 {
			return nil
		}
		return errors.New("checkpoint does not match event trail")
	}
	if len(events) == 0 || !eventMatchesState(events[len(events)-1], state) {
		return errors.New("checkpoint does not match event trail")
	}
	return nil
}

func (r Runner) reconcileAudit(ctx context.Context, state cp.State) (int, error) {
	events, err := readEvents(r.Dir, r.App)
	if err != nil {
		return 0, err
	}
	operation := state.Pending.OperationID
	if operation == "" {
		operation = state.Active.OperationID
	}
	attempts := recoveryAttempts(events, operation) + 1
	if len(events) == 0 || !eventMatchesState(events[len(events)-1], state) {
		event := eventFor(state.Active, state.Pending, state.Active, state.Stage, "audit_recovered", attempts)
		if err := appendEvent(r.Dir, r.App, event); err != nil {
			return 0, fmt.Errorf("recover checkpoint event: %w", err)
		}
	}
	return attempts, nil
}

// Run holds the lease through rollback verification. A lost response after a
// verified write can be replayed without creating another container.
func (r Runner) Run(ctx context.Context, p cp.Target, fault string) error {
	if !eventOperationPattern.MatchString(p.OperationID) || (p.Worker == "" && p.Endpoint == "") || (p.Worker != "" && p.Worker == p.Endpoint) || (fault != "" && fault != "canary" && fault != "route") {
		return errors.New("invalid candidate")
	}
	return cp.WithLease(ctx, r.Dir, r.App, func() error {
		s, e := cp.Read(r.Dir, r.App)
		if e != nil {
			return e
		}
		if e = r.auditCurrent(s); e != nil {
			return e
		}
		a := s.Active
		if s.Retiring != (cp.Target{}) {
			return errors.New("previous target cleanup requires recovery")
		}
		if s.Pending != (cp.Target{}) || s.Stage == "attention" {
			return errors.New("resolve interrupted attempt first")
		}
		if a == p && fault != "" {
			return errors.New("fault injection requires a distinct candidate")
		}
		if a == p {
			return r.verify(ctx, a)
		}
		if a != (cp.Target{}) && ((a.Endpoint == "") != (p.Endpoint == "") || (a.Worker == "") != (p.Worker == "") || a.Endpoint != "" && (a.Endpoint == p.Endpoint || a.Endpoint == p.Worker || a.Port == p.Port) || a.Worker != "" && (a.Worker == p.Worker || a.Worker == p.Endpoint)) {
			return errors.New("candidate collides with active workload or changes roles")
		}
		if e = r.transition(ctx, a, p, a, p, "starting", "", 0); e != nil {
			return e
		}
		if p.Endpoint != "" {
			e = r.Runtime.Start(ctx, p.Endpoint, p.Revision, "endpoint", fault, p.Port)
		}
		if e == nil && p.Worker != "" {
			e = r.Runtime.Start(ctx, p.Worker, p.Revision, "worker", fault, 0)
		}
		if e != nil {
			return errors.Join(e, r.rollback(ctx, a, p, errors.New("candidate startup failed"), "candidate_start_failed", 1))
		}
		if e = r.transition(ctx, a, p, a, p, "verifying", "", 0); e != nil {
			return e
		}
		if p.Worker != "" {
			rev, err := r.Runtime.ProbeWorker(ctx, p.Worker)
			if err != nil || rev != p.Revision {
				return r.rollback(ctx, a, p, errors.New("worker canary failed"), "worker_canary_failed", 1)
			}
		}
		if e = r.transition(ctx, a, p, a, p, "promoting", "", 0); e != nil {
			return e
		}
		if p.Endpoint != "" {
			if e = r.Route.Promote(ctx, p.Port, p.Revision); e != nil {
				return r.rollback(ctx, a, p, errors.New("endpoint verification failed"), "endpoint_verification_failed", 1)
			}
		}
		if e = r.transition(ctx, p, cp.Target{}, a, p, "verified", "", 0); e != nil {
			return e
		}
		if e = r.authorize(ctx, p); e != nil {
			return e
		}
		if r.RetirePrevious {
			return r.retire(ctx, p, a)
		}
		return nil
	})
}
func (r Runner) rollback(ctx context.Context, a, p cp.Target, cause error, reason string, attempts int) error {
	if (p.Endpoint != "" && (p.Endpoint == a.Endpoint || p.Endpoint == a.Worker)) || (p.Worker != "" && (p.Worker == a.Worker || p.Worker == a.Endpoint)) {
		return errors.New("unsafe rollback checkpoint")
	}
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	stage := "blocked"
	if a != (cp.Target{}) {
		if e := r.verify(recovery, a); e != nil {
			return errors.Join(cause, fmt.Errorf("rollback: %w", e), r.transition(recovery, a, p, a, p, "attention", "rollback_verification_failed", attempts))
		}
		stage = "rolled-back"
	}
	for _, name := range []string{p.Endpoint, p.Worker} {
		if name != "" {
			if e := r.Runtime.Remove(recovery, name); e != nil {
				return errors.Join(cause, e, r.transition(recovery, a, p, a, p, "attention", "candidate_cleanup_failed", attempts))
			}
		}
	}
	return errors.Join(cause, r.transition(recovery, a, cp.Target{}, a, p, stage, reason, attempts))
}

// Recover restores the verified route before new work can be accepted.
func (r Runner) Recover(ctx context.Context) error {
	return cp.WithLease(ctx, r.Dir, r.App, func() error {
		s, e := cp.Read(r.Dir, r.App)
		if e != nil {
			return e
		}
		if s.Active == (cp.Target{}) && s.Pending == (cp.Target{}) {
			return errors.New("verified checkpoint unavailable")
		}
		attempts, e := r.reconcileAudit(ctx, s)
		if e != nil {
			return e
		}
		if s.Pending != (cp.Target{}) {
			return r.rollback(ctx, s.Active, s.Pending, errors.New("interrupted attempt"), "interrupted_attempt", attempts)
		}
		if s.Active == (cp.Target{}) {
			return errors.New("verified checkpoint unavailable")
		}
		if e = r.verify(ctx, s.Active); e != nil {
			return e
		}
		if e = r.retire(ctx, s.Active, s.Retiring); e != nil {
			return e
		}
		if s.Stage == "attention" {
			return r.transition(ctx, s.Active, cp.Target{}, s.Active, cp.Target{}, "verified", "audit_recovered", attempts)
		}
		return nil
	})
}

// The verified checkpoint owns cleanup until both old roles are gone.
// Recover can safely repeat forced removal after a process interruption.
func (r Runner) retire(ctx context.Context, active, old cp.Target) error {
	if old == (cp.Target{}) {
		return nil
	}
	for _, name := range []string{old.Worker, old.Endpoint} {
		if name == "" {
			continue
		}
		if name == active.Worker || name == active.Endpoint {
			return errors.New("cannot retire active role")
		}
		if err := r.Runtime.Remove(ctx, name); err != nil {
			return err
		}
	}
	return cp.Update(ctx, r.Dir, r.App, func(s *cp.State) error {
		if s.Active != active || s.Retiring != old {
			return errors.New("cleanup checkpoint changed")
		}
		s.Retiring = cp.Target{}
		return nil
	})
}
