//go:build linux && arm64 && launchlab

package launchexec

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cp "norn/v2/api/internal/launchcheckpoint"
	"norn/v2/api/internal/launchcontainer"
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
			route, e = launchroute.Start(ctx)
			must(e)
			runner.Route = route
			must(runner.Recover(ctx))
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
