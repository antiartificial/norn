package etcdstore

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func containedHistoryFixture() (string, ContainedPhase, ContainedPhase, ContainedPhase) {
	id := uuid.NewString()
	attempt := ContainedAttempt{
		Binding:      ContainedLifecycleBinding{OperationID: id},
		InvocationID: uuid.NewString(),
		ExecutorID:   uuid.NewString(),
	}
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	admission := ContainedPhase{SchemaVersion: containedAdmissionSchema, Attempt: attempt, RecordedAt: base}
	start := ContainedPhase{SchemaVersion: containedStartSchema, Attempt: attempt, RecordedAt: base.Add(time.Second)}
	observed := ContainedPhase{SchemaVersion: containedObservedSchema, Attempt: attempt, RecordedAt: base.Add(2 * time.Second)}
	start.Gateway.ObservedAt = base.Add(time.Millisecond)
	observed.Gateway.StartedAt = base.Add(time.Second)
	return id, admission, start, observed
}

func TestComposeContainedHistoryAllowsOnlyContiguousPrefixes(t *testing.T) {
	id, admission, start, observed := containedHistoryFixture()
	for _, test := range []struct {
		name     string
		start    *ContainedPhase
		observed *ContainedPhase
	}{
		{name: "admission"},
		{name: "start", start: &start},
		{name: "observed", start: &start, observed: &observed},
	} {
		t.Run(test.name, func(t *testing.T) {
			history, err := composeContainedHistory(id, admission, test.start, test.observed)
			if err != nil {
				t.Fatal(err)
			}
			if history.AuthorizesApply || history.ReleasesFence {
				t.Fatal("historical prefix granted authority")
			}
		})
	}
}

func TestComposeContainedHistoryRejectsStructuralNegatives(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(string, *ContainedPhase, *ContainedPhase, *ContainedPhase) (*ContainedPhase, *ContainedPhase)
	}{
		{
			name: "absent admission",
			mutate: func(_ string, admission, _, _ *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				*admission = ContainedPhase{}
				return nil, nil
			},
		},
		{
			name: "observed hole",
			mutate: func(_ string, _, _, observed *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				return nil, observed
			},
		},
		{
			name: "start attempt substitution",
			mutate: func(_ string, _, start, _ *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				start.Attempt.ExecutorID = uuid.NewString()
				return start, nil
			},
		},
		{
			name: "observed attempt substitution",
			mutate: func(_ string, _, start, observed *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				observed.Attempt.InvocationID = uuid.NewString()
				return start, observed
			},
		},
		{
			name: "unordered start",
			mutate: func(_ string, admission, start, _ *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				start.RecordedAt = admission.RecordedAt
				return start, nil
			},
		},
		{
			name: "unordered observation",
			mutate: func(_ string, _, start, observed *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				observed.RecordedAt = start.RecordedAt
				return start, observed
			},
		},
		{
			name: "gateway expiry changed",
			mutate: func(_ string, _, start, observed *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				observed.Gateway.ExpiresAt = observed.RecordedAt
				return start, observed
			},
		},
		{
			name: "start authority",
			mutate: func(_ string, _, start, _ *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				start.AuthorizesApply = true
				return start, nil
			},
		},
		{
			name: "observed release",
			mutate: func(_ string, _, start, observed *ContainedPhase) (*ContainedPhase, *ContainedPhase) {
				observed.ReleasesFence = true
				return start, observed
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			id, admission, start, observed := containedHistoryFixture()
			startPhase, observedPhase := test.mutate(id, &admission, &start, &observed)
			if _, err := composeContainedHistory(id, admission, startPhase, observedPhase); err == nil {
				t.Fatal("structurally invalid history accepted")
			}
		})
	}
}
