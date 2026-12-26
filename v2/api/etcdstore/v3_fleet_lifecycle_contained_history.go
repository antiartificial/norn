package etcdstore

import (
	"context"
	"errors"
)

const containedHistorySchema = "norn.contained-lifecycle-start-history/v1"

// ContainedHistory is read-only historical evidence that a contained attempt
// reached a contiguous prefix of admission, start, and observation. It says
// nothing about terminal or workload state and grants no execution authority.
type ContainedHistory struct {
	SchemaVersion   string          `json:"schemaVersion"`
	OperationID     string          `json:"operationId"`
	Admission       ContainedPhase  `json:"admission"`
	Start           *ContainedPhase `json:"start,omitempty"`
	Observed        *ContainedPhase `json:"observed,omitempty"`
	AuthorizesApply bool            `json:"authorizesApply"`
	ReleasesFence   bool            `json:"releasesFence"`
}

func composeContainedHistory(id string, admission ContainedPhase, start, observed *ContainedPhase) (ContainedHistory, error) {
	var zero ContainedHistory
	if !canonicalContainedID(id) || admission.SchemaVersion != containedAdmissionSchema ||
		admission.Attempt.Binding.OperationID != id || admission.AuthorizesApply || admission.ReleasesFence {
		return zero, ErrLifecycleReservationConflict
	}
	if observed != nil && start == nil {
		return zero, ErrLifecycleReservationConflict
	}
	if start != nil && (start.SchemaVersion != containedStartSchema || start.Attempt != admission.Attempt ||
		start.Gateway.AdmittedAt != admission.Gateway.AdmittedAt || start.Gateway.ExpiresAt != admission.Gateway.ExpiresAt ||
		!start.Gateway.ObservedAt.After(admission.RecordedAt) || !start.RecordedAt.After(admission.RecordedAt) || start.AuthorizesApply || start.ReleasesFence) {
		return zero, ErrLifecycleReservationConflict
	}
	if observed != nil && (observed.SchemaVersion != containedObservedSchema || observed.Attempt != admission.Attempt ||
		observed.Gateway.AdmittedAt != admission.Gateway.AdmittedAt || observed.Gateway.ExpiresAt != admission.Gateway.ExpiresAt ||
		observed.Gateway.StartedAt.Before(start.RecordedAt) || !observed.RecordedAt.After(start.RecordedAt) || observed.AuthorizesApply || observed.ReleasesFence) {
		return zero, ErrLifecycleReservationConflict
	}
	return ContainedHistory{
		SchemaVersion: containedHistorySchema,
		OperationID:   id,
		Admission:     admission,
		Start:         start,
		Observed:      observed,
	}, nil
}

// ReadContainedHistory verifies signed historical phases independently, then
// requires one exact attempt and a contiguous, time-ordered prefix. A partial
// prefix is evidence only; this method never authorizes or releases anything.
func (s *V3OperationStore) ReadContainedHistory(ctx context.Context, id string) (ContainedHistory, error) {
	var zero ContainedHistory
	admission, err := s.readContainedPhase(ctx, id, containedAdmissionSchema)
	if err != nil {
		return zero, err
	}

	start, startErr := s.readContainedPhase(ctx, id, containedStartSchema)
	if startErr != nil && !errors.Is(startErr, ErrNotFound) {
		return zero, startErr
	}
	observed, observedErr := s.readContainedPhase(ctx, id, containedObservedSchema)
	if observedErr != nil && !errors.Is(observedErr, ErrNotFound) {
		return zero, observedErr
	}

	var startPhase, observedPhase *ContainedPhase
	if startErr == nil {
		startPhase = &start
	}
	if observedErr == nil {
		observedPhase = &observed
	}
	return composeContainedHistory(id, admission, startPhase, observedPhase)
}
