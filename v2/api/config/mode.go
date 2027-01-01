package config

import (
	"fmt"
	"strings"
)

const RuntimeModeEnv = "NORN_MODE"

// RuntimeMode defines the explicit mission split between a Linux Fleet
// control plane (etcd-backed) and a local/macOS single-host control plane.
type RuntimeMode string

const (
	ModeLocal RuntimeMode = "local"
	ModeFleet RuntimeMode = "fleet"
)

// ResolveRuntimeMode parses and validates NORN_MODE against the configured
// control backend ("etcd" vs "postgres") and fleet-authority-only setting.
//
// When rawMode is empty, it auto-detects ModeFleet for etcd or
// fleet-authority-only deployments and ModeLocal otherwise. Explicit invalid
// values or contradictory combinations fail closed.
func ResolveRuntimeMode(rawMode string, controlBackend string, fleetAuthorityOnly bool) (RuntimeMode, error) {
	backend := strings.ToLower(strings.TrimSpace(controlBackend))
	if backend == "" {
		backend = "postgres"
	}
	normalized := strings.ToLower(strings.TrimSpace(rawMode))
	if normalized == "" {
		if backend == "etcd" || fleetAuthorityOnly {
			return ModeFleet, nil
		}
		return ModeLocal, nil
	}
	switch RuntimeMode(normalized) {
	case ModeLocal:
		if backend == "etcd" {
			return "", fmt.Errorf("%s=local cannot be combined with NORN_CONTROL_BACKEND=etcd", RuntimeModeEnv)
		}
		if fleetAuthorityOnly {
			return "", fmt.Errorf("%s=local cannot be combined with NORN_FLEET_AUTHORITY_ONLY=true", RuntimeModeEnv)
		}
		return ModeLocal, nil
	case ModeFleet:
		if backend != "etcd" {
			return "", fmt.Errorf("%s=fleet requires NORN_CONTROL_BACKEND=etcd (got %q)", RuntimeModeEnv, backend)
		}
		return ModeFleet, nil
	default:
		return "", fmt.Errorf("%s must be %q or %q (got %q)", RuntimeModeEnv, ModeLocal, ModeFleet, normalized)
	}
}

// ResolveRuntimeMode resolves and validates the runtime mode for this Config.
func (c *Config) ResolveRuntimeMode(controlBackend string) (RuntimeMode, error) {
	if c == nil {
		return ResolveRuntimeMode("", controlBackend, false)
	}
	return ResolveRuntimeMode(string(c.Mode), controlBackend, c.FleetAuthorityOnly)
}
