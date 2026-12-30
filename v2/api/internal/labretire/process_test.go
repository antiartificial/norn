package labretire

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"norn/v2/api/internal/launchfence"
)

type crashAfterWorkload struct{ localLab }

func (c crashAfterWorkload) remove(ctx context.Context, role string) (bool, error) {
	ok, err := c.localLab.remove(ctx, role)
	if role == "workload" && ok && err == nil {
		// Simulate loss of the supervisor without running deferred cleanup.
		os.Exit(77)
	}
	return ok, err
}

func TestRetirementRestartsAfterWorkloadEffect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if os.Getenv("NORN_LAB_RETIRE_CHILD") == "1" {
		dir, err := os.MkdirTemp(".", "lab-")
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		l := localLab{dir, Schedule{Run: "restart", Region: "local", Cutoff: now.Add(time.Minute), CleanupReserve: time.Minute - time.Millisecond, ApprovalExpires: now.Add(time.Hour)}}
		if err := l.prepare(ctx); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("expected interruption during workload removal, got %v", l.drive(ctx, crashAfterWorkload{l}, nil, Retired))
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRetirementRestartsAfterWorkloadEffect$")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "NORN_LAB_RETIRE_CHILD=1")
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 77 {
		t.Fatalf("supervisor did not reach interruption: %v %s", err, output)
	}
	dirs, err := filepath.Glob(filepath.Join(cmd.Dir, "lab-*"))
	if err != nil || len(dirs) != 1 {
		t.Fatalf("unexpected labs: %v %v", dirs, err)
	}
	dir := dirs[0]
	raw, err := os.ReadFile(filepath.Join(dir, "checkpoint"))
	if err != nil {
		t.Fatal(err)
	}
	var state SupervisorState
	if err := json.Unmarshal(raw, &state); err != nil || state.Phase != Retiring || state.Trigger != "cleanup-reserve" || state.Schedule.Run != "restart" {
		t.Fatalf("unexpected checkpoint: %v %v", state, err)
	}
	if owner, err := launchfence.Owner(dir); err != nil || owner != "" {
		t.Fatalf("writer not fenced: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "inventory", "workload")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("workload removal not observed")
	}
	for _, role := range []string{"management", "backend"} {
		if _, err := os.Stat(filepath.Join(dir, "inventory", role)); err != nil {
			t.Fatal(err)
		}
	}
	l := localLab{dir, state.Schedule}
	for range 2 {
		if err := l.drive(ctx, l, nil, Retired); err != nil {
			t.Fatal(err)
		}
		if o, err := l.observe(); err != nil || !o.zero() {
			t.Fatalf("residual resources: %v %v", o, err)
		}
	}
}
