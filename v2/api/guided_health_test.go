package main

import (
	"testing"
	"time"
)

func TestFreshGuestObservation(t *testing.T) {
	now := time.Now().UTC()
	v := guestHealth{"healthy", now.Format(time.RFC3339Nano), "enabled", "active"}
	if got := v.forRevision("verified", "active", now); got.Alert != "verified" || !got.allowsDeploy() {
		t.Fatal(got)
	}
	for _, change := range []func(*guestHealth){
		func(s *guestHealth) { s.Revision = "stale" }, func(s *guestHealth) { s.CheckedAt = now.Add(-time.Minute).Format(time.RFC3339Nano) }, func(s *guestHealth) { s.CheckedAt = "invalid" }, func(s *guestHealth) { s.Health = "idle" }, func(s *guestHealth) { s.Health = "unhealthy" }, func(s *guestHealth) { s.Repair = "paused" },
	} {
		s := v
		change(&s)
		d := s.forRevision("verified", "active", now)
		if d.allowsDeploy() || d.Alert == "verified" {
			t.Fatal(d)
		}
	}
}
