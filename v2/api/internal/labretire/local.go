package labretire

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"norn/v2/api/internal/launchfence"
)

// Only the lab driver can supply these operations. Each effect is idempotent
// across a crash before checkpoint publication. A skipped job is not success.
type localExecutor interface {
	fence(context.Context) error
	remove(context.Context, string) (completed bool, err error)
	proofs() (Proof, Proof, error)
	observe() (BackendObservation, error)
}

type localLab struct {
	dir      string
	schedule Schedule
}

// RunLocal rehearses the owner-independent cutoff and restart path entirely
// inside a fresh private directory. The run label is never used as a path.
func RunLocal(ctx context.Context, run string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !label.MatchString(run) {
		return errors.New("invalid lab run")
	}
	dir, err := os.MkdirTemp("", "norn-retire-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()

	now := time.Now().UTC()
	l := localLab{dir, Schedule{
		Run: run, Region: "local", Cutoff: now.Add(time.Minute),
		CleanupReserve: time.Minute - 100*time.Millisecond, ApprovalExpires: now.Add(time.Hour),
	}}
	if err := l.prepare(ctx); err != nil {
		return err
	}
	// Let the reserve timer fire without a request from the owner. Drop
	// controller state after the root checkpoint and restart without an owner.
	if err := l.drive(ctx, l, nil, Cleaning); err != nil {
		return err
	}
	gone := make(chan struct{})
	close(gone)
	return l.drive(ctx, l, gone, Retired)
}

func (l localLab) prepare(ctx context.Context) error {
	s, err := NewSupervisor(l.schedule)
	if err != nil {
		return err
	}
	if err := launchfence.Init(l.dir); err != nil {
		return err
	}
	if err := launchfence.Set(ctx, l.dir, "norn-lab-shared-0000000000000001-w"); err != nil {
		return err
	}
	if err := os.Mkdir(filepath.Join(l.dir, "inventory"), 0700); err != nil {
		return err
	}
	for _, name := range []string{"workload", "management", "backend"} {
		if err := os.WriteFile(filepath.Join(l.dir, "inventory", name), []byte(l.schedule.Run), 0600); err != nil {
			return err
		}
	}
	if err := syncDir(filepath.Join(l.dir, "inventory")); err != nil {
		return err
	}
	return l.save(s.Snapshot())
}

// drive is a single-writer loop. Its context belongs to the supervisor,
// not to the workload. A missed deadline remains a failure even after cleanup.
func (l localLab) drive(ctx context.Context, executor localExecutor, ownerGone <-chan struct{}, until Phase) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(l.dir, "checkpoint"))
	if err != nil {
		return err
	}
	var state SupervisorState
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	// Re-encode with the expected binding to catch missing, duplicate,
	// unknown and cross-run fields before issuing any effects.
	state.Schedule = l.schedule
	canonical, err := json.Marshal(state)
	if err != nil || !bytes.Equal(raw, canonical) {
		return errors.New("invalid lab checkpoint binding")
	}
	s, err := RestoreSupervisor(state)
	if err != nil {
		return err
	}
	for s.state.Phase != Retired && s.state.Phase != until {
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Now().Before(s.state.LastTick) {
			return errors.New("lab clock regressed")
		}
		var fleet, management Proof
		var observation BackendObservation
		ownerPresent := true
		switch s.state.Phase {
		case Running:
			wake := l.schedule.Cutoff.Add(-l.schedule.CleanupReserve)
			if l.schedule.ApprovalExpires.Before(wake) {
				wake = l.schedule.ApprovalExpires
			}
			timer := time.NewTimer(time.Until(wake))
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-ownerGone:
				timer.Stop()
				ownerPresent = false
			case <-timer.C:
			}
		case Retiring:
			if err := executor.fence(ctx); err != nil {
				return err
			}
			for _, role := range []string{"workload", "management"} {
				if err := removeVerified(ctx, executor, role); err != nil {
					return err
				}
			}
			fleet, management, err = executor.proofs()
			if err != nil {
				return err
			}
		case Cleaning:
			// A lost acknowledgement can leave an empty inventory before
			// the first zero checkpoint. Never reissue cleanup on that path.
			observation, err = executor.observe()
			if err != nil {
				return err
			}
			if s.state.FirstZeroRead == "" && !observation.zero() {
				// This lab stores both retained roots in one backend marker.
				expected := BackendObservation{ID: observation.ID, Complete: true, Resources: 1}
				if observation.ID == "" || observation != expected {
					return errors.New("unexpected local inventory before backend cleanup")
				}
				// The root checkpoint alone is insufficient after a restart.
				fleet, management, err = executor.proofs()
				if err != nil {
					return err
				}
				if err := Check(l.schedule.Run, l.schedule.Region, fleet, management); err != nil {
					return err
				}
				if err := removeVerified(ctx, executor, "backend"); err != nil {
					return err
				}
				observation, err = executor.observe()
				if err != nil {
					return err
				}
			}
		}
		prev := s.Snapshot()
		if err := s.Tick(time.Now().UTC(), ownerPresent, fleet, management, observation); err != nil {
			return err
		}
		if err := l.save(s.Snapshot()); err != nil {
			return err
		}
		if prev.Phase == Cleaning && (!observation.zero() || observation.ID == prev.FirstZeroRead) {
			return errors.New("incomplete, repeated or nonzero local inventory")
		}
	}
	if state.Phase == Retired {
		// A completion record cannot conceal a subsequently visible residual.
		check, err := executor.observe()
		if err != nil || !check.zero() {
			return errors.New("retired inventory changed")
		}
	}
	if s.state.Breached {
		return errors.New("local retirement missed cutoff")
	}
	return nil
}

func removeVerified(ctx context.Context, e localExecutor, name string) error {
	ok, err := e.remove(ctx, name)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("local %s retirement skipped", name)
	}
	return nil
}

func (l localLab) save(state SupervisorState) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(l.dir, ".checkpoint-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(l.dir, "checkpoint")); err != nil {
		return err
	}
	return syncDir(l.dir)
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (l localLab) fence(ctx context.Context) error { return launchfence.Set(ctx, l.dir, "") }

func (l localLab) remove(ctx context.Context, name string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	owner, err := launchfence.Owner(l.dir)
	if err != nil || owner != "" {
		return false, errors.New("local writer is not fenced")
	}
	for _, role := range []string{"workload", "management", "backend"} {
		path := filepath.Join(l.dir, "inventory", role)
		value, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			if role == name {
				return true, nil
			}
			continue
		}
		if err != nil {
			return false, err
		}
		if role != name || string(value) != l.schedule.Run {
			return false, errors.New("local root order or identity mismatch")
		}
		if err := os.Remove(path); err != nil {
			return false, err
		}
		if err := syncDir(filepath.Dir(path)); err != nil {
			return false, err
		}
		_, err = os.Lstat(path)
		return errors.Is(err, os.ErrNotExist), nil
	}
	return false, errors.New("unknown local resource")
}

func (l localLab) proofs() (Proof, Proof, error) {
	entries, err := os.ReadDir(filepath.Join(l.dir, "inventory"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "backend" {
		return Proof{}, Proof{}, errors.New("unexpected retained inventory")
	}
	f, m := Fixture(l.schedule.Run, l.schedule.Region)
	return f, m, nil
}

func (l localLab) observe() (BackendObservation, error) {
	// Recheck revocation even after an effect succeeded and on terminal replay.
	if owner, err := launchfence.Owner(l.dir); err != nil || owner != "" {
		return BackendObservation{}, errors.New("cannot certify inventory without a fence")
	}
	entries, err := os.ReadDir(filepath.Join(l.dir, "inventory"))
	if err != nil {
		return BackendObservation{}, err
	}
	return BackendObservation{Complete: true, ID: rand.Text(), Resources: len(entries)}, nil
}
