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
	Dir, App string
	Runtime  Runtime
	Route    Route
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
	return nil
}

func (r Runner) save(ctx context.Context, a, p cp.Target, stage, reason string) error {
	return cp.Update(ctx, r.Dir, r.App, func(s *cp.State) error {
		*s = cp.State{Active: a, Pending: p, Stage: stage, Reason: reason, UpdatedAt: time.Now().UTC()}
		return nil
	})
}

// Run holds the lease through rollback verification. A lost response after a
// verified write can be replayed without creating another container.
func (r Runner) Run(ctx context.Context, p cp.Target, fault string) error {
	if p.OperationID == "" || (p.Worker == "" && p.Endpoint == "") || (fault != "" && fault != "canary" && fault != "route") {
		return errors.New("invalid candidate")
	}
	return cp.WithLease(ctx, r.Dir, r.App, func() error {
		s, e := cp.Read(r.Dir, r.App)
		if e != nil {
			return e
		}
		a := s.Active
		if s.Pending != (cp.Target{}) || s.Stage == "attention" {
			return errors.New("resolve interrupted attempt first")
		}
		if a == p && fault != "" {
			return errors.New("fault injection requires a distinct candidate")
		}
		if a == p {
			return r.verify(ctx, a)
		}
		if a != (cp.Target{}) && ((a.Endpoint == "") != (p.Endpoint == "") || (a.Worker == "") != (p.Worker == "") || a.Endpoint != "" && (a.Endpoint == p.Endpoint || a.Port == p.Port) || a.Worker != "" && a.Worker == p.Worker) {
			return errors.New("candidate collides with active workload or changes roles")
		}
		if e = r.save(ctx, a, p, "starting", ""); e != nil {
			return e
		}
		if p.Endpoint != "" {
			e = r.Runtime.Start(ctx, p.Endpoint, p.Revision, "endpoint", fault, p.Port)
		}
		if e == nil && p.Worker != "" {
			e = r.Runtime.Start(ctx, p.Worker, p.Revision, "worker", fault, 0)
		}
		if e != nil {
			return errors.Join(e, r.rollback(ctx, a, p, errors.New("candidate startup failed")))
		}
		if e = r.save(ctx, a, p, "verifying", ""); e != nil {
			return e
		}
		if p.Worker != "" {
			rev, err := r.Runtime.ProbeWorker(ctx, p.Worker)
			if err != nil || rev != p.Revision {
				return r.rollback(ctx, a, p, errors.New("worker canary failed"))
			}
		}
		if e = r.save(ctx, a, p, "promoting", ""); e != nil {
			return e
		}
		if p.Endpoint != "" {
			if e = r.Route.Promote(ctx, p.Port, p.Revision); e != nil {
				return r.rollback(ctx, a, p, errors.New("endpoint verification failed"))
			}
		}
		return r.save(ctx, p, cp.Target{}, "verified", "")
	})
}
func (r Runner) rollback(ctx context.Context, a, p cp.Target, cause error) error {
	if (p.Endpoint != "" && (p.Endpoint == a.Endpoint || p.Endpoint == a.Worker)) || (p.Worker != "" && (p.Worker == a.Worker || p.Worker == a.Endpoint)) {
		return errors.New("unsafe rollback checkpoint")
	}
	recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	stage := "blocked"
	if a != (cp.Target{}) {
		if e := r.verify(recovery, a); e != nil {
			return errors.Join(cause, fmt.Errorf("rollback: %w", e), r.save(recovery, a, p, "attention", "rollback verification failed"))
		}
		stage = "rolled-back"
	}
	for _, name := range []string{p.Endpoint, p.Worker} {
		if name != "" {
			if e := r.Runtime.Remove(recovery, name); e != nil {
				return errors.Join(cause, e, r.save(recovery, a, p, "attention", "candidate cleanup failed"))
			}
		}
	}
	return errors.Join(cause, r.save(recovery, a, cp.Target{}, stage, cause.Error()))
}

// Recover restores the verified route before new work can be accepted.
func (r Runner) Recover(ctx context.Context) error {
	return cp.WithLease(ctx, r.Dir, r.App, func() error {
		s, e := cp.Read(r.Dir, r.App)
		if e != nil {
			return e
		}
		if s.Pending != (cp.Target{}) {
			return r.rollback(ctx, s.Active, s.Pending, errors.New("interrupted attempt"))
		}
		if s.Active == (cp.Target{}) {
			return errors.New("verified checkpoint unavailable")
		}
		return r.verify(ctx, s.Active)
	})
}
