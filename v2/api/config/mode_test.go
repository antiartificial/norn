package config

import (
	"strings"
	"testing"
)

func TestRuntimeModeExplicitAndAutoDetection(t *testing.T) {
	tests := []struct {
		name               string
		rawMode            string
		backend            string
		fleetAuthorityOnly bool
		want               RuntimeMode
	}{
		{
			name:    "explicit local with postgres",
			rawMode: "local",
			backend: "postgres",
			want:    ModeLocal,
		},
		{
			name:    "explicit local with empty backend defaults to postgres",
			rawMode: "LOCAL",
			backend: "",
			want:    ModeLocal,
		},
		{
			name:    "explicit fleet with etcd",
			rawMode: "fleet",
			backend: "etcd",
			want:    ModeFleet,
		},
		{
			name:               "explicit fleet with etcd and fleet authority only",
			rawMode:            "FLEET",
			backend:            "etcd",
			fleetAuthorityOnly: true,
			want:               ModeFleet,
		},
		{
			name:    "auto-detects local when unset on postgres",
			rawMode: "",
			backend: "postgres",
			want:    ModeLocal,
		},
		{
			name:    "auto-detects fleet when unset on etcd",
			rawMode: "",
			backend: "etcd",
			want:    ModeFleet,
		},
		{
			name:               "auto-detects fleet when unset with fleet authority only",
			rawMode:            "",
			backend:            "postgres",
			fleetAuthorityOnly: true,
			want:               ModeFleet,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveRuntimeMode(tt.rawMode, tt.backend, tt.fleetAuthorityOnly)
			if err != nil {
				t.Fatalf("ResolveRuntimeMode(%q, %q, %v) unexpected error: %v", tt.rawMode, tt.backend, tt.fleetAuthorityOnly, err)
			}
			if got != tt.want {
				t.Fatalf("ResolveRuntimeMode(%q, %q, %v) = %q, want %q", tt.rawMode, tt.backend, tt.fleetAuthorityOnly, got, tt.want)
			}
		})
	}
}

func TestRuntimeModeFailClosedInvalidCombinations(t *testing.T) {
	tests := []struct {
		name               string
		rawMode            string
		backend            string
		fleetAuthorityOnly bool
		wantErrSubstr      string
	}{
		{
			name:          "rejects invalid mode value",
			rawMode:       "hybrid",
			backend:       "postgres",
			wantErrSubstr: "must be \"local\" or \"fleet\"",
		},
		{
			name:          "rejects local mode with etcd backend",
			rawMode:       "local",
			backend:       "etcd",
			wantErrSubstr: "NORN_MODE=local cannot be combined with NORN_CONTROL_BACKEND=etcd",
		},
		{
			name:               "rejects local mode with fleet authority only",
			rawMode:            "local",
			backend:            "postgres",
			fleetAuthorityOnly: true,
			wantErrSubstr:      "NORN_MODE=local cannot be combined with NORN_FLEET_AUTHORITY_ONLY=true",
		},
		{
			name:          "rejects fleet mode without etcd backend",
			rawMode:       "fleet",
			backend:       "postgres",
			wantErrSubstr: "NORN_MODE=fleet requires NORN_CONTROL_BACKEND=etcd",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ResolveRuntimeMode(tt.rawMode, tt.backend, tt.fleetAuthorityOnly)
			if err == nil {
				t.Fatalf("expected error for (%q, %q, %v), got mode=%q", tt.rawMode, tt.backend, tt.fleetAuthorityOnly, got)
			}
			if !strings.Contains(err.Error(), tt.wantErrSubstr) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tt.wantErrSubstr)
			}
		})
	}
}

func TestRuntimeModeLoadFromEnv(t *testing.T) {
	t.Setenv(RuntimeModeEnv, "fleet")
	cfg := Load()
	if cfg.Mode != ModeFleet {
		t.Fatalf("Load().Mode = %q, want %q", cfg.Mode, ModeFleet)
	}
	if got, err := cfg.ResolveRuntimeMode("etcd"); err != nil || got != ModeFleet {
		t.Fatalf("ResolveRuntimeMode(etcd) = %q, %v", got, err)
	}
	if _, err := cfg.ResolveRuntimeMode("postgres"); err == nil {
		t.Fatal("expected ResolveRuntimeMode(postgres) to reject fleet mode")
	}
}
