package labretire

import (
	"fmt"
	"strings"
	"time"
)

// Schedule is synthetic policy. Cleanup begins at Cutoff minus CleanupReserve.
// Approval expiry stops continued operation; it never blocks retirement.
type Schedule struct {
	Run, Region             string
	Cutoff, ApprovalExpires time.Time
	CleanupReserve          time.Duration
}

type Phase string

const (
	Running  Phase = "running"
	Retiring Phase = "retiring"
	Cleaning Phase = "cleaning"
	Retired  Phase = "retired"
)

// SupervisorState is a JSON-serializable checkpoint, including sticky breach evidence.
// It is a local simulation record, never an authorization token.
type SupervisorState struct {
	Schedule      Schedule
	Phase         Phase
	LastTick      time.Time
	Trigger       string
	Breached      bool
	FirstZeroRead string
}

// BackendObservation explicitly covers resources, buckets, all object versions
// and markers, and unfinished uploads. Incomplete observations cannot prove zero.
type BackendObservation struct {
	ID                                   string
	Complete                             bool
	Resources, Buckets, Objects, Uploads int
}

func (o BackendObservation) zero() bool {
	return o.ID != "" && strings.TrimSpace(o.ID) == o.ID && o.Complete && o.Resources == 0 && o.Buckets == 0 && o.Objects == 0 && o.Uploads == 0
}

// Supervisor has no I/O, goroutines, timers, callbacks or provider clients.
// The independent caller advances it even when the workload owner is absent.
type Supervisor struct{ state SupervisorState }

func NewSupervisor(schedule Schedule) (*Supervisor, error) {
	return RestoreSupervisor(SupervisorState{Schedule: schedule, Phase: Running})
}

func RestoreSupervisor(state SupervisorState) (*Supervisor, error) {
	p := state.Schedule
	if !label.MatchString(p.Run) || !label.MatchString(p.Region) || p.Cutoff.IsZero() || p.ApprovalExpires.IsZero() || p.CleanupReserve <= 0 {
		return nil, fmt.Errorf("invalid synthetic schedule")
	}
	switch state.Phase {
	case Running, Retiring, Cleaning, Retired:
	default:
		return nil, fmt.Errorf("invalid supervisor phase")
	}
	return &Supervisor{state: state}, nil
}
func (s *Supervisor) Snapshot() SupervisorState { return s.state }

// Tick advances at most one retirement phase. Proofs are used only for the
// Retiring -> Cleaning transition; strict backend zero is a separate observation.
// Restart from Snapshot resumes progress without requiring owner participation.
func (s *Supervisor) Tick(now time.Time, ownerPresent bool, fleet, management Proof, backend BackendObservation) error {
	if now.IsZero() || now.Before(s.state.LastTick) {
		return fmt.Errorf("nonmonotonic simulation clock")
	}
	if s.state.Phase == Retired {
		return nil
	}
	s.state.LastTick = now
	p := s.state.Schedule
	if !now.Before(p.Cutoff) {
		s.state.Breached = true
	}
	switch s.state.Phase {
	case Running:
		switch {
		case !now.Before(p.Cutoff):
			s.state.Trigger = "cutoff"
		case !now.Before(p.ApprovalExpires):
			s.state.Trigger = "approval-expired"
		case !now.Before(p.Cutoff.Add(-p.CleanupReserve)):
			s.state.Trigger = "cleanup-reserve"
		case !ownerPresent:
			s.state.Trigger = "owner-absent"
		default:
			return nil
		}
		s.state.Phase = Retiring
	case Retiring:
		if err := Check(p.Run, p.Region, fleet, management); err != nil {
			return err
		}
		s.state.Phase = Cleaning
	case Cleaning:
		if !backend.zero() {
			s.state.FirstZeroRead = ""
			return nil
		}
		if s.state.FirstZeroRead == "" {
			s.state.FirstZeroRead = backend.ID
			return nil
		}
		if s.state.FirstZeroRead != backend.ID {
			s.state.Phase = Retired
		}
	}
	return nil
}
