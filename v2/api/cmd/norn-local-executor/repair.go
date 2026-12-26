package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"norn/v2/api/internal/launchcheckpoint"
)

// repairOnce performs only checkpoint-bound recovery. It never starts or
// imports a candidate, and a busy daemon is left for a later scheduled pass.
func (d *daemon) repairOnce(ctx context.Context) error {
	if !d.mu.TryLock() {
		return nil
	}
	defer d.mu.Unlock()

	state, err := launchcheckpoint.Read(d.dir, checkpointApp)
	if err != nil {
		return err
	}
	if state.Pending == (launchcheckpoint.Target{}) && state.Retiring == (launchcheckpoint.Target{}) {
		return nil
	}
	if err := validRepairState(state); err != nil {
		return err
	}
	if !d.canRepairOwner(state) {
		return fmt.Errorf("%w: checkpoint is not owned by this executor", errConflict)
	}

	baseline := state.Active
	hadPending := state.Pending != (launchcheckpoint.Target{})
	recoverErr := d.runner.Recover(ctx)
	current, readErr := launchcheckpoint.Read(d.dir, checkpointApp)
	if readErr != nil {
		return errors.Join(recoverErr, readErr)
	}
	if current.Active != baseline || current.Pending != (launchcheckpoint.Target{}) || current.Retiring != (launchcheckpoint.Target{}) || !d.ownsWork(current) {
		return errors.Join(recoverErr, errors.New("repair checkpoint verification failed"))
	}
	if hadPending {
		expectedStage := "rolled-back"
		if baseline == (launchcheckpoint.Target{}) {
			expectedStage = "blocked"
		}
		if current.Stage != expectedStage {
			return errors.Join(recoverErr, errors.New("repair did not restore the expected baseline"))
		}
		// Recover deliberately reports the interrupted-attempt sentinel even
		// after a durable, verified rollback.
		return nil
	}
	if current.Stage != "verified" {
		return errors.Join(recoverErr, errors.New("repair did not preserve the verified target"))
	}
	return recoverErr
}

func validRepairState(state launchcheckpoint.State) error {
	if state.Pending != (launchcheckpoint.Target{}) && state.Retiring != (launchcheckpoint.Target{}) {
		return errors.New("repair checkpoint contains pending and retiring targets")
	}
	if state.Retiring != (launchcheckpoint.Target{}) && state.Active == (launchcheckpoint.Target{}) {
		return errors.New("repair checkpoint retires without an active target")
	}

	seen := make(map[string]struct{}, 6)
	for _, target := range []launchcheckpoint.Target{state.Active, state.Pending, state.Retiring} {
		if target == (launchcheckpoint.Target{}) {
			continue
		}
		if err := validRepairTarget(target); err != nil {
			return err
		}
		for _, name := range []string{target.Endpoint, target.Worker} {
			if _, exists := seen[name]; exists {
				return errors.New("repair checkpoint reuses a role target")
			}
			seen[name] = struct{}{}
		}
	}
	return nil
}

func validRepairTarget(target launchcheckpoint.Target) error {
	id, err := uuid.Parse(target.OperationID)
	if err != nil || id == uuid.Nil || id.String() != target.OperationID || !revisionPattern.MatchString(target.Revision) || !artifactPattern.MatchString(target.Digest) {
		return errors.New("repair checkpoint has an invalid target binding")
	}
	prefix := namespace + "-"
	if len(target.Endpoint) != len(prefix)+16+2 || len(target.Worker) != len(prefix)+16+2 ||
		target.Endpoint[:len(prefix)] != prefix || target.Worker[:len(prefix)] != prefix {
		return errors.New("repair checkpoint has an invalid role target")
	}
	attempt := target.Endpoint[len(prefix) : len(prefix)+16]
	if !attemptPattern.MatchString(attempt) || target.Endpoint != prefix+attempt+"-e" || target.Worker != prefix+attempt+"-w" || target.Endpoint == target.Worker {
		return errors.New("repair checkpoint has an invalid role target")
	}
	expected := targetFor(runRequest{OperationID: target.OperationID, Revision: target.Revision, Artifact: target.Digest, Attempt: attempt})
	if target != expected {
		return errors.New("repair checkpoint target is not exact")
	}
	return nil
}
