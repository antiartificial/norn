package main

import (
	"testing"
	"time"
)

func TestDeployEligibleGuestObservation(t *testing.T) {
	now := time.Now().UTC()
	for name, test := range map[string]struct {
		sample guestHealth
		active string
	}{
		"healthy enabled": {guestHealth{"healthy", now.Format(time.RFC3339Nano), "enabled", "active"}, "active"},
		"healthy manual":  {guestHealth{"healthy", now.Format(time.RFC3339Nano), "manual", "active"}, "active"},
		"idle enabled":    {guestHealth{"idle", now.Format(time.RFC3339Nano), "enabled", ""}, ""},
		"idle manual":     {guestHealth{"idle", now.Format(time.RFC3339Nano), "manual", ""}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := test.sample.forRevision("ready", test.active, now); !got.allowsDeploy() {
				t.Fatalf("eligible diagnostics held deploy: %+v", got)
			}
		})
	}
}

func TestGuestObservationHoldsDeploy(t *testing.T) {
	now := time.Now().UTC()
	v := guestHealth{"healthy", now.Format(time.RFC3339Nano), "enabled", "active"}
	for name, change := range map[string]func(*guestHealth){
		"wrong revision": func(s *guestHealth) { s.Revision = "stale" },
		"stale sample":   func(s *guestHealth) { s.CheckedAt = now.Add(-time.Minute).Format(time.RFC3339Nano) },
		"invalid time":   func(s *guestHealth) { s.CheckedAt = "invalid" },
		"idle active":    func(s *guestHealth) { s.Health = "idle" },
		"unhealthy":      func(s *guestHealth) { s.Health = "unhealthy" },
		"paused repair":  func(s *guestHealth) { s.Repair = "paused" },
		"unknown repair": func(s *guestHealth) { s.Repair = "unknown" },
		"unknown health": func(s *guestHealth) { s.Health = "unknown" },
	} {
		sample := v
		change(&sample)
		t.Run(name, func(t *testing.T) {
			d := sample.forRevision("verified", "active", now)
			if d.allowsDeploy() || d.Alert == "verified" {
				t.Fatalf("held diagnostics allowed deploy: %+v", d)
			}
		})
	}
}

func TestMissingDeploymentDiagnosticsRemainCompatible(t *testing.T) {
	if err := validateDeploymentDiagnostics(nil); err != nil {
		t.Fatalf("missing legacy diagnostics rejected: %v", err)
	}
}
