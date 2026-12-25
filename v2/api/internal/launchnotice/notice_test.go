package launchnotice

import "testing"

func TestClassify(t *testing.T) {
	tests := []struct {
		name   string
		status string
		health string
		repair string
		want   string
	}{
		{name: "unhealthy", status: "ready", health: "unhealthy", repair: "manual", want: "unhealthy"},
		{name: "repair paused", status: "ready", health: "healthy", repair: "paused", want: "repair-paused"},
		{name: "attention", status: "attention", health: "healthy", repair: "manual", want: "attention"},
		{name: "interrupted", status: "interrupted", health: "healthy", repair: "manual", want: "attention"},
		{name: "blocked", status: "blocked", health: "healthy", repair: "manual", want: "blocked"},
		{name: "rolled back", status: "rolled-back", health: "healthy", repair: "manual", want: "rollback"},
		{name: "unknown health", status: "ready", health: "unknown", repair: "manual", want: "unavailable"},
		{name: "verified healthy", status: "verified", health: "healthy", repair: "manual", want: "verified"},
		{name: "verified with unknown repair", status: "verified", health: "healthy", repair: "unknown", want: "unavailable"},
		{name: "ready healthy", status: "ready", health: "healthy", repair: "enabled", want: "none"},
		{name: "running idle", status: "running", health: "idle", repair: "unknown", want: "unavailable"},
		{name: "verified idle", status: "verified", health: "idle", repair: "manual", want: "none"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Classify(test.status, test.health, test.repair); got != test.want {
				t.Fatalf("Classify(%q, %q, %q) = %q, want %q", test.status, test.health, test.repair, got, test.want)
			}
		})
	}
}

func TestClassifyPriority(t *testing.T) {
	tests := []struct {
		name   string
		status string
		health string
		repair string
		want   string
	}{
		{name: "unhealthy over paused and attention", status: "attention", health: "unhealthy", repair: "paused", want: "unhealthy"},
		{name: "paused over blocked", status: "blocked", health: "healthy", repair: "paused", want: "repair-paused"},
		{name: "attention over unavailable", status: "interrupted", health: "unknown", repair: "enabled", want: "attention"},
		{name: "blocked over unavailable", status: "blocked", health: "unknown", repair: "manual", want: "blocked"},
		{name: "rollback over unavailable", status: "rolled-back", health: "unknown", repair: "unknown", want: "rollback"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Classify(test.status, test.health, test.repair); got != test.want {
				t.Fatalf("Classify(%q, %q, %q) = %q, want %q", test.status, test.health, test.repair, got, test.want)
			}
		})
	}
}

func TestClassifyFailsClosed(t *testing.T) {
	tests := []struct {
		name   string
		status string
		health string
		repair string
	}{
		{name: "empty status", status: "", health: "healthy", repair: "manual"},
		{name: "unknown status", status: "deployed", health: "healthy", repair: "manual"},
		{name: "empty health", status: "ready", health: "", repair: "manual"},
		{name: "unknown health", status: "ready", health: "degraded", repair: "manual"},
		{name: "empty repair", status: "ready", health: "healthy", repair: ""},
		{name: "unknown repair", status: "ready", health: "healthy", repair: "automatic"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Classify(test.status, test.health, test.repair); got != "attention" {
				t.Fatalf("Classify(%q, %q, %q) = %q, want attention", test.status, test.health, test.repair, got)
			}
		})
	}
}
