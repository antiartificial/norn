package labretire

import (
	"encoding/json"
	"testing"
	"time"
)

func supervisorFixture(t *testing.T) (*Supervisor, time.Time) {
	t.Helper()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s, err := NewSupervisor(Schedule{Run: run, Region: region, Cutoff: start.Add(time.Hour), ApprovalExpires: start.Add(2 * time.Hour), CleanupReserve: 10 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	return s, start
}
func tick(t *testing.T, s *Supervisor, at time.Time, owner bool, b BackendObservation) {
	t.Helper()
	f, m := Fixture(run, region)
	if err := s.Tick(at, owner, f, m, b); err != nil {
		t.Fatal(err)
	}
}
func TestSupervisorTriggers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		owner   bool
		expire  bool
		phase   Phase
		trigger string
		breach  bool
	}{
		{"healthy", 49 * time.Minute, true, false, Running, "", false},
		{"owner absent", 0, false, false, Retiring, "owner-absent", false},
		{"reserve boundary", 50 * time.Minute, true, false, Retiring, "cleanup-reserve", false},
		{"cutoff boundary", time.Hour, true, false, Retiring, "cutoff", true},
		{"expired approval", 0, true, true, Retiring, "approval-expired", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, at := supervisorFixture(t)
			if tc.expire {
				s.state.Schedule.ApprovalExpires = at
			}
			tick(t, s, at.Add(tc.elapsed), tc.owner, BackendObservation{})
			got := s.Snapshot()
			if got.Phase != tc.phase || got.Trigger != tc.trigger || got.Breached != tc.breach {
				t.Fatalf("unexpected state: %+v", got)
			}
		})
	}
}
func TestSupervisorInterruptedRestartAndStickyBreach(t *testing.T) {
	s, at := supervisorFixture(t)
	tick(t, s, at, false, BackendObservation{})
	// A failed retirement leaves a checkpoint that can be retried independently.
	if err := s.Tick(at.Add(time.Minute), false, Proof{}, Proof{}, BackendObservation{}); err == nil {
		t.Fatal("accepted missing proof")
	}
	if s.Snapshot().Phase != Retiring {
		t.Fatal("advanced failed retirement")
	}
	restart := func() {
		t.Helper()
		raw, err := json.Marshal(s.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		var checkpoint SupervisorState
		if err = json.Unmarshal(raw, &checkpoint); err != nil {
			t.Fatal(err)
		}
		s, err = RestoreSupervisor(checkpoint)
		if err != nil {
			t.Fatal(err)
		}
	}
	restart()
	tick(t, s, at.Add(time.Hour), false, BackendObservation{})
	if s.Snapshot().Phase != Cleaning || !s.Snapshot().Breached {
		t.Fatal(s.Snapshot())
	}
	tick(t, s, at.Add(time.Hour), false, BackendObservation{ID: "zero-1", Complete: true})
	restart()
	tick(t, s, at.Add(time.Hour), false, BackendObservation{ID: "zero-1", Complete: true})
	if s.Snapshot().Phase != Cleaning {
		t.Fatal("replayed zero accepted")
	}
	tick(t, s, at.Add(time.Hour), false, BackendObservation{ID: "zero-2", Complete: true})
	want := s.Snapshot()
	if want.Phase != Retired || !want.Breached {
		t.Fatal(want)
	}
	restart()
	for i := 0; i < 3; i++ {
		tick(t, s, at.Add(3*time.Hour), true, BackendObservation{})
	}
	if s.Snapshot() != want {
		t.Fatal("completion is not idempotent")
	}
}
func TestSupervisorStrictBackendZero(t *testing.T) {
	for _, bad := range []BackendObservation{
		{}, {ID: "x"}, {ID: " ", Complete: true}, {ID: "x", Complete: true, Resources: 1},
		{ID: "x", Complete: true, Buckets: 1}, {ID: "x", Complete: true, Objects: 1},
		{ID: "x", Complete: true, Uploads: 1}, {ID: "x", Complete: true, Resources: -1},
	} {
		s, at := supervisorFixture(t)
		tick(t, s, at, false, BackendObservation{})
		tick(t, s, at, false, BackendObservation{})
		tick(t, s, at, false, BackendObservation{ID: "before", Complete: true})
		tick(t, s, at, false, bad)
		tick(t, s, at, false, BackendObservation{ID: "after", Complete: true})
		if s.Snapshot().Phase != Cleaning {
			t.Fatalf("nonzero/unknown observation accepted: %+v", bad)
		}
		tick(t, s, at, false, BackendObservation{ID: "fresh", Complete: true})
		if s.Snapshot().Phase != Retired {
			t.Fatal("strict zero did not finish")
		}
	}
}
func TestSupervisorClockAndSchedule(t *testing.T) {
	s, at := supervisorFixture(t)
	tick(t, s, at, true, BackendObservation{})
	before := s.Snapshot()
	if s.Tick(at.Add(-time.Second), false, Proof{}, Proof{}, BackendObservation{}) == nil || s.Snapshot() != before {
		t.Fatal("clock rollback changed state")
	}
	for _, reserve := range []time.Duration{0, -time.Second} {
		p := before.Schedule
		p.CleanupReserve = reserve
		if _, err := NewSupervisor(p); err == nil {
			t.Fatal("invalid reserve accepted")
		}
	}
}

func TestSupervisorExpiredApprovalStillRetiresDeterministically(t *testing.T) {
	simulate := func() SupervisorState {
		s, at := supervisorFixture(t)
		s.state.Schedule.ApprovalExpires = at
		tick(t, s, at, true, BackendObservation{})
		tick(t, s, at.Add(time.Second), false, BackendObservation{})
		tick(t, s, at.Add(2*time.Second), false, BackendObservation{ID: "one", Complete: true})
		tick(t, s, at.Add(3*time.Second), false, BackendObservation{ID: "two", Complete: true})
		return s.Snapshot()
	}
	a, b := simulate(), simulate()
	if a != b || a.Phase != Retired || a.Breached || a.Trigger != "approval-expired" {
		t.Fatalf("expired approval blocked cleanup or nondeterministic result: %+v / %+v", a, b)
	}
}
