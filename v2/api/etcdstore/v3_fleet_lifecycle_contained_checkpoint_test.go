package etcdstore

import (
	"testing"
	"time"
)

func TestContainedClockWindow(t *testing.T) {
	base := time.Now()
	w := readerWindow{before: base}
	observed := base.UTC().Add(4 * time.Second)
	expires := observed.Add(20 * time.Second)
	checked := heldCheckpoint{expires: expires, deadline: w.cutoff(observed, expires)}
	if !checked.current(base.Add(19*time.Second)) || checked.current(base.Add(20*time.Second)) {
		t.Fatal("monotonic limit")
	}
	checked.expires = base.UTC().Add(time.Hour)
	if checked.current(base.Add(21 * time.Second)) {
		t.Fatal("wall clock extended monotonic deadline")
	}
	checked.expires = base.UTC().Add(time.Second)
	if checked.current(base.Add(time.Second)) {
		t.Fatal("missed earlier wall expiry")
	}
	// A 20s backward PG step cannot turn a 30s lease into a 50s window.
	end := base.UTC().Add(30 * time.Second)
	if !w.cutoff(base.UTC().Add(-20*time.Second), end).IsZero() {
		t.Fatal("accepted clock reversal")
	}
	for delta := time.Duration(0); delta < 30*time.Second; delta += time.Second {
		if w.cutoff(base.UTC().Add(delta), end).After(base.Add(30 * time.Second)) {
			t.Fatal("PG extended API elapsed limit")
		}
	}
	for _, d := range []time.Duration{-1, 0, time.Minute + 1} {
		if !w.cutoff(observed, observed.Add(d)).IsZero() {
			t.Fatal("invalid duration")
		}
	}
}
