package launchexec

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"
	"time"

	"norn/v2/api/internal/labprovider"
	"norn/v2/api/internal/labretire"
)

func TestScenarioGuest(t *testing.T) {
	if os.Getenv("NORN_LAB_DIR") == "" {
		return
	}
	if err := labprovider.ServeGuest(); err != nil {
		t.Fatal(err)
	}
}

func TestOfflineScenarios(t *testing.T) {
	for _, mode := range []string{"normal", "interrupted", "unattended"} {
		t.Run(mode, func(t *testing.T) {
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			exe, err := os.Executable()
			must(err)
			var guests []*exec.Cmd
			cluster, err := labprovider.NewCluster(func() *exec.Cmd {
				cmd := exec.Command(exe, "-test.run=^TestScenarioGuest$")
				guests = append(guests, cmd)
				return cmd
			})
			must(err)
			t.Cleanup(func() { must(cluster.Close()) })
			ready := func() {
				deadline := time.Now().Add(10 * time.Second)
				for {
					err := cluster.Ready(t.Context())
					if err == nil {
						return
					}
					if time.Now().After(deadline) {
						t.Fatal(err)
					}
					time.Sleep(20 * time.Millisecond)
				}
			}
			must(cluster.SetDatabaseReady(true))
			ready()
			if mode == "interrupted" {
				must(cluster.Fail("runner"))
				if cluster.Ready(t.Context()) == nil {
					t.Fatal("missing runner accepted")
				}
				must(cluster.Restart("runner"))
				ready()
				must(cluster.SetDatabaseReady(false))
				if cluster.Ready(t.Context()) == nil {
					t.Fatal("lost db accepted")
				}
				must(cluster.SetDatabaseReady(true))
				ready()
				if !t.Run("recover", TestQualifiedRecoveryDuringScale) {
					t.FailNow()
				}
			}
			if mode != "unattended" && !t.Run("lifecycle", TestLocalLifecycleLab) {
				t.FailNow()
			}
			ready()
			// Advance a synthetic clock. Zero requires reaped children and two distinct
			// backend observations. No provider or external storage is contacted.
			now := time.Unix(1800000000, 0).UTC()
			schedule := labretire.Schedule{Run: "local", Region: "lab", Cutoff: now.Add(9 * time.Hour), ApprovalExpires: now.Add(8 * time.Hour), CleanupReserve: time.Hour}
			supervisor, err := labretire.NewSupervisor(schedule)
			must(err)
			f, m := labretire.Fixture(schedule.Run, schedule.Region)
			tick := func(obs labretire.BackendObservation) {
				must(supervisor.Tick(now, mode != "unattended", f, m, obs))
				now = now.Add(time.Second)
			}
			if mode != "unattended" {
				now = now.Add(8 * time.Hour)
			}
			tick(labretire.BackendObservation{})
			if supervisor.Snapshot().Phase != labretire.Retiring {
				t.Fatal("cleanup did not start")
			}
			// Reap workload roles before retiring the management pair.
			for _, role := range []string{"ingress-1", "ingress-2", "control-1", "control-2", "control-3"} {
				must(cluster.Fail(role))
			}
			m.Reads[0].Resources = []string{"management", "runner"}
			if supervisor.Tick(now, false, f, m, labretire.BackendObservation{}) == nil {
				t.Fatal("live management accepted")
			}
			must(cluster.Close())
			_, m = labretire.Fixture(schedule.Run, schedule.Region)
			for _, cmd := range guests {
				if cmd.ProcessState == nil {
					t.Fatal("unreaped process")
				}
			}
			tick(labretire.BackendObservation{})
			tick(labretire.BackendObservation{ID: "pending", Complete: true, Buckets: 2})
			tick(labretire.BackendObservation{ID: "one", Complete: true})
			if mode != "normal" {
				raw, err := json.Marshal(supervisor.Snapshot())
				must(err)
				var state labretire.SupervisorState
				must(json.Unmarshal(raw, &state))
				supervisor, err = labretire.RestoreSupervisor(state)
				must(err)
			}
			tick(labretire.BackendObservation{ID: "one", Complete: true})
			if supervisor.Snapshot().Phase != labretire.Cleaning {
				t.Fatal("duplicate observation accepted")
			}
			tick(labretire.BackendObservation{ID: "two", Complete: true})
			if state := supervisor.Snapshot(); state.Phase != labretire.Retired || state.Breached || !now.Before(schedule.Cutoff) {
				t.Fatalf("unexpected retirement: %+v", state)
			}
		})
	}
}
