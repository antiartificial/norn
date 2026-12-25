//go:build linux && arm64 && launchlab

package launchexec

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cp "norn/v2/api/internal/launchcheckpoint"
	"norn/v2/api/internal/launchcontainer"
	"norn/v2/api/internal/launchhealth"
	"norn/v2/api/internal/launchroute"
)

func TestDisposableRollout(t *testing.T) {
	if os.Getenv("NORN_LAB_AUTHORIZE") != "disposable-guest" {
		t.Skip("explicit guest authorization required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	dir, e := os.Getwd()
	must(e)
	var id [6]byte
	_, e = rand.Read(id[:])
	must(e)
	ns := "norn-lab-" + hex.EncodeToString(id[:])
	rt := launchcontainer.Runtime{Namespace: ns}
	t.Log("namespace", ns)
	for _, shape := range []string{"combined", "endpoint", "worker"} {
		route, e := launchroute.Start(ctx)
		must(e)
		runner := Runner{App: "orders", Dir: filepath.Join(dir, ns, shape), Runtime: rt, Route: route}
		must(os.MkdirAll(runner.Dir, 0700))
		count := 0
		load := func(name string) cp.Target {
			var target cp.Target
			b, e := os.ReadFile(name + ".json")
			must(e)
			must(json.Unmarshal(b, &target))
			must(rt.Import(ctx, filepath.Join(dir, name+".tar"), target.Revision, target.Digest))
			return target
		}
		attempt := func(target cp.Target, fault, expected string) cp.Target {
			t.Helper()
			count++
			prefix := fmt.Sprintf("%s-%s%d", ns, shape, count)
			if shape != "worker" {
				target.Endpoint = prefix + "e"
				target.Port = 23000 + count
			}
			if shape != "endpoint" {
				target.Worker = prefix + "w"
			}
			before, e := cp.Read(runner.Dir, runner.App)
			must(e)
			err := runner.Run(ctx, target, fault)
			state, e := cp.Read(runner.Dir, runner.App)
			must(e)
			if state.Stage != expected || state.Pending != (cp.Target{}) || (err != nil) != (fault != "") {
				t.Fatalf("%s %s: %+v err=%v", shape, fault, state, err)
			}
			health := launchhealth.Assess(state, time.Now().UTC())
			if health.Status != expected || health.Next == "" {
				t.Fatalf("invalid guidance %+v", health)
			}
			trail, trailErr := Events(runner.Dir, runner.App)
			must(trailErr)
			if len(trail) == 0 || trail[0].Stage != expected {
				t.Fatalf("missing audit for %s", expected)
			}
			t.Logf("recorded %d events, next action %s", len(trail), health.Next)
			want := target
			if fault != "" {
				want = before.Active
			}
			if state.Active != want {
				t.Fatal("wrong active checkpoint")
			}
			if want.Endpoint != "" {
				req, e := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(route.URL(), "/healthz")+"/healthz", nil)
				must(e)
				resp, e := http.DefaultClient.Do(req)
				must(e)
				body, e := io.ReadAll(io.LimitReader(resp.Body, 128))
				must(e)
				resp.Body.Close()
				if resp.StatusCode != 200 || strings.TrimSpace(string(body)) != want.Revision {
					t.Fatalf("route %d %.100s", resp.StatusCode, body)
				}
			}
			if want.Worker != "" {
				rev, e := rt.ProbeWorker(ctx, want.Worker)
				must(e)
				if rev != want.Revision {
					t.Fatal("wrong worker")
				}
			}
			t.Logf("%s fault=%q stage=%s active=%s reason=%q", shape, fault, state.Stage, state.Active.Revision, state.Reason)
			return target
		}
		base := attempt(load(shape), "", "verified")
		must(runner.Run(ctx, base, ""))
		if shape == "combined" {
			candidate := load("candidate")
			attempt(candidate, "canary", "rolled-back")
			must(route.Close())
			// Crash the process after the route switched but before the new
			// checkpoint was committed. The previous worker keeps running.
			interrupted := candidate
			interrupted.Endpoint = ns + "-crash-e"
			interrupted.Worker = ns + "-crash-w"
			interrupted.Port = 23999
			payload, e := json.Marshal(crashInput{runner.Dir, ns, interrupted})
			must(e)
			self, e := os.Executable()
			must(e)
			child := exec.CommandContext(ctx, self, "-test.run=^TestGuestCrash$")
			child.Env = append(os.Environ(), "NORN_LAB_CHILD="+string(payload))
			output, e := child.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(e, &exit) || exit.ExitCode() != 73 {
				t.Fatalf("unexpected crash injection: %v %.500s", e, output)
			}
			lost, e := cp.Read(runner.Dir, runner.App)
			must(e)
			if lost.Stage != "promoting" || lost.Pending != interrupted || lost.Active != base {
				t.Fatalf("lost state %+v", lost)
			}
			if launchhealth.Assess(lost, lost.UpdatedAt.Add(3*time.Minute)).Status != "stalled" {
				t.Fatal("stalled promotion was missed")
			}
			route, e = launchroute.Start(ctx)
			must(e)
			runner.Route = route
			recoveryErr := runner.Recover(ctx)
			recovered, e := cp.Read(runner.Dir, runner.App)
			must(e)
			if recovered.Stage != "rolled-back" || recovered.Active != base || recovered.Pending != (cp.Target{}) {
				t.Fatalf("failed restart: %+v %v", recovered, recoveryErr)
			}
			must(runner.Recover(ctx))
			t.Logf("process exit during promotion: recovered %s and cleared pending state", base.Revision)
			attempt(candidate, "route", "rolled-back")
			latest := attempt(candidate, "", "verified")
			for _, n := range []string{latest.Endpoint, latest.Worker} {
				must(rt.Remove(ctx, n))
			}
		}
		for _, n := range []string{base.Endpoint, base.Worker} {
			if n != "" {
				must(rt.Remove(ctx, n))
			}
		}
		must(route.Close())
	}
}

type crashInput struct {
	Dir, Namespace string
	Target         cp.Target
}
type crashRoute struct{ *launchroute.Router }

func (c crashRoute) Promote(ctx context.Context, port int, rev string) error {
	if e := c.Router.Promote(ctx, port, rev); e != nil {
		return e
	}
	os.Exit(73)
	return nil
}
func TestGuestCrash(t *testing.T) {
	if os.Getenv("NORN_LAB_AUTHORIZE") != "disposable-guest" || os.Getenv("NORN_LAB_CHILD") == "" {
		t.Skip("isolated child process only")
	}
	var data crashInput
	if e := json.Unmarshal([]byte(os.Getenv("NORN_LAB_CHILD")), &data); e != nil {
		t.Fatal(e)
	}
	dir, e := os.Getwd()
	if e != nil || filepath.Join(dir, data.Namespace, "combined") != data.Dir || filepath.Base(data.Namespace) != data.Namespace || !strings.HasPrefix(data.Namespace, "norn-lab-") {
		t.Fatal("invalid crash directory")
	}
	route, e := launchroute.Start(t.Context())
	if e != nil {
		t.Fatal(e)
	}
	defer route.Close()
	r := Runner{Dir: data.Dir, App: "orders", Runtime: launchcontainer.Runtime{Namespace: data.Namespace}, Route: crashRoute{route}}
	t.Fatal(r.Run(t.Context(), data.Target, ""))
}
