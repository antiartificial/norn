package main

import (
	"context"
	"strings"
	"time"

	"norn/v2/api/internal/launchnotice"
)

type guestHealth struct {
	Health, CheckedAt, Repair, Revision string
}

// A missing or mismatched observation does not erase the durable outcome.
// Never use a probe of the previous revision as evidence for a new one.
func (x *localExecutor) diagnose(ctx context.Context, status, active string) *deploymentDiagnostics {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var sample guestHealth
	if err := x.call(ctx, "/diagnostics", nil, &sample); err != nil {
		sample = guestHealth{}
	}
	return sample.forRevision(status, active, time.Now().UTC())
}

func (v guestHealth) forRevision(status, active string, now time.Time) *deploymentDiagnostics {
	d := &deploymentDiagnostics{Health: "unknown", Repair: "unknown", CheckedAt: now.UTC().Format(time.RFC3339Nano)}
	at, err := time.Parse(time.RFC3339Nano, v.CheckedAt)
	if err == nil && strings.HasSuffix(v.CheckedAt, "Z") && now.Sub(at) <= 15*time.Second && at.Sub(now) <= 5*time.Second && v.Revision == active {
		d.CheckedAt = v.CheckedAt
		switch v.Repair {
		case "enabled", "manual", "paused":
			d.Repair = v.Repair
		}
		if (active == "" && v.Health == "idle") || (active != "" && (v.Health == "healthy" || v.Health == "unhealthy")) {
			d.Health = v.Health
		}
	}
	d.Alert = launchnotice.Classify(status, d.Health, d.Repair)
	return d
}

func (d *deploymentDiagnostics) allowsDeploy() bool {
	return (d.Health == "healthy" || d.Health == "idle") && (d.Repair == "manual" || d.Repair == "enabled")
}
