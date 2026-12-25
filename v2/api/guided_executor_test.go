package main

import (
	"norn/v2/api/config"
	"norn/v2/api/internal/launchexec"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalExecutorIsolation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("NORN_LOCAL_EXECUTOR_DIR", root)
	local := config.Config{Profile: "development", Environment: "development", BindAddr: "127.0.0.1"}
	if localExecutorRoot(&local) != root {
		t.Fatal("expected loopback development")
	}
	for _, change := range []func(*config.Config){
		func(c *config.Config) { c.FleetAuthorityOnly = true },
		func(c *config.Config) { c.AppCatalogReadOnly = true },
		func(c *config.Config) { c.Environment = "staging" },
		func(c *config.Config) { c.BindAddr = "0.0.0.0" },
		func(c *config.Config) { c.Profile = "production" },
	} {
		c := local
		change(&c)
		if localExecutorRoot(&c) != "" {
			t.Fatal("enabled outside disposable development")
		}
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	if _, err := newLocalExecutor(link); err == nil {
		t.Fatal("accepted symlink")
	}
	if err := os.Chmod(root, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := newLocalExecutor(root); err == nil {
		t.Fatal("accepted shared directory")
	}
}

func TestDeploymentTimelineScope(t *testing.T) {
	now := time.Now().UTC()
	events := []launchexec.Event{
		{PendingRevision: "other", ResultingRevision: "a", Stage: "rolled-back"},
		{PendingRevision: "a", ResultingRevision: "other", Stage: "rolled-back", Operation: "attempt", ReasonCode: "interrupted_attempt", Timestamp: now},
	}
	for i := 0; i < 40; i++ {
		events = append(events, launchexec.Event{PendingRevision: "a", Stage: "starting", Timestamp: now})
	}
	got := deploymentTimeline(events, "a")
	if len(got) != 32 || got[0].OperationID != "attempt" || got[0].Reason != "interrupted_attempt" || got[0].ObservedAt != now.Format(time.RFC3339Nano) {
		t.Fatalf("invalid revision history %+v", got)
	}
}
