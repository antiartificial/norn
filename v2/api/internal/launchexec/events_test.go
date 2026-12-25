package launchexec

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEventsNewestFirstAndRedacted(t *testing.T) {
	f := &rig{live: map[string]string{}}
	r := Runner{Dir: t.TempDir(), App: "orders", Runtime: f}
	if err := r.Run(t.Context(), target("a"), ""); err != nil {
		t.Fatal(err)
	}
	events, err := Events(r.Dir, r.App)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 4 || events[0].Stage != "verified" || events[len(events)-1].Stage != "starting" {
		t.Fatalf("unexpected events: %+v", events)
	}
	if events[0].ResultingRevision != target("a").Revision || events[0].Operation != "op-a" || events[0].RecoveryAttempts != 0 {
		t.Fatalf("unexpected final event: %+v", events[0])
	}
	data, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{"worker", "endpoint", "command", "url", "missing heartbeat"} {
		if strings.Contains(strings.ToLower(string(data)), forbidden) {
			t.Fatalf("event JSON leaks %q: %s", forbidden, data)
		}
	}
}

func TestAuditRotationAllowsContinuedRecovery(t *testing.T) {
	f := &rig{live: map[string]string{}}
	r := Runner{Dir: t.TempDir(), App: "orders", Runtime: f}
	if err := r.Run(t.Context(), target("a"), ""); err != nil {
		t.Fatal(err)
	}
	eventPath := filepath.Join(r.Dir, r.App+".events.jsonl")
	data, err := os.ReadFile(eventPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
	for len(lines) < maxEventCount {
		lines = append(lines, append([]byte(nil), lines[len(lines)-1]...))
	}
	if err := os.WriteFile(eventPath, append(bytes.Join(lines, []byte{'\n'}), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(t.Context(), target("b"), ""); err != nil {
		t.Fatal(err)
	}
	trail, err := Events(r.Dir, r.App)
	if err != nil || len(trail) != maxEventCount || trail[0].Operation != "op-b" || trail[0].Stage != "verified" {
		t.Fatalf("rotation failed: %d %v", len(trail), err)
	}
	if err := os.WriteFile(eventPath, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(t.Context(), target("a"), ""); err == nil || f.starts != 2 {
		t.Fatal("corrupt evidence allowed another start")
	}
}

func TestAuditDiskFailureRequiresRecovery(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write a read-only audit fixture")
	}
	f := &rig{live: map[string]string{}}
	r := Runner{Dir: t.TempDir(), App: "orders", Runtime: f}
	if err := r.Run(t.Context(), target("a"), ""); err != nil {
		t.Fatal(err)
	}
	eventPath := filepath.Join(r.Dir, r.App+".events.jsonl")
	if err := os.Chmod(eventPath, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(t.Context(), target("b"), ""); err == nil {
		t.Fatal("audit disk failure reported success")
	}
	if f.starts != 1 {
		t.Fatal("candidate started after audit disk failure")
	}
	if err := os.Chmod(eventPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Recover(t.Context()); err == nil {
		t.Fatal("recovery omitted interrupted-attempt result")
	}
	events, err := Events(r.Dir, r.App)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) < 2 || events[0].Stage != "rolled-back" || events[0].ReasonCode != "interrupted_attempt" || events[0].RecoveryAttempts != 1 {
		t.Fatalf("unexpected recovery event: %+v", events)
	}
}

func TestEventsRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "orders.events.jsonl")
	data := `{"operation":"op-a","stage":"verified","timestamp":"2026-12-24T12:00:00Z","recoveryAttempts":0,"runtimeName":"secret"}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Events(dir, "orders"); err == nil {
		t.Fatal("accepted unknown event field")
	}
}
