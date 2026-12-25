package launchexec

import (
	"context"
	"errors"
	cp "norn/v2/api/internal/launchcheckpoint"
	"strings"
	"testing"
)

type rig struct {
	live   map[string]string
	fail   string
	starts int
}

func (f *rig) Start(_ context.Context, name, revision, role, fault string, port int) error {
	f.starts++
	f.live[name] = revision
	return nil
}
func (f *rig) ProbeWorker(_ context.Context, name string) (string, error) {
	if f.fail == "all" || f.fail == name {
		return "", errors.New("missing heartbeat")
	}
	return f.live[name], nil
}
func (f *rig) Remove(_ context.Context, name string) error { delete(f.live, name); return nil }
func target(name string) cp.Target {
	return cp.Target{OperationID: "op-" + name, Revision: strings.Repeat(name, 40), Digest: "sha256:" + strings.Repeat(name, 64), Worker: name}
}
func TestRecoverAndRetry(t *testing.T) {
	ctx := t.Context()
	f := &rig{live: map[string]string{}}
	r := Runner{Dir: t.TempDir(), App: "orders", Runtime: f}
	a, b := target("a"), target("b")
	check := func(stage string, active, pending cp.Target) {
		t.Helper()
		s, e := cp.Read(r.Dir, r.App)
		if e != nil || s.Stage != stage || s.Active != active || s.Pending != pending {
			t.Fatalf("state %+v err %v", s, e)
		}
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	if r.Recover(ctx) == nil {
		t.Fatal("missing checkpoint")
	}
	must(r.Run(ctx, a, ""))
	must(r.Run(ctx, a, ""))
	if f.starts != 1 {
		t.Fatal("duplicate after lost reply")
	}
	f.fail = "all"
	if r.Run(ctx, b, "") == nil {
		t.Fatal("expected failed rollback")
	}
	check("attention", a, b)
	if r.Run(ctx, b, "") == nil || f.starts != 2 {
		t.Fatal("accepted over unresolved rollback")
	}
	f.fail = ""
	_ = r.Recover(ctx)
	check("rolled-back", a, cp.Target{})
	if len(f.live) != 1 || f.live["a"] == "" {
		t.Fatal("wrong cleanup")
	}
	must(r.save(ctx, a, b, "promoting", ""))
	_ = r.Recover(ctx)
	check("rolled-back", a, cp.Target{})
	must(r.Run(ctx, b, ""))
	check("verified", b, cp.Target{})
}

type interruptedRemoval struct {
	*rig
	failRemoval bool
}

func (f *interruptedRemoval) Remove(ctx context.Context, name string) error {
	if f.failRemoval {
		return errors.New("interrupted removal")
	}
	return f.rig.Remove(ctx, name)
}
func TestRetireAfterPromotionRestart(t *testing.T) {
	ctx := t.Context()
	f := &interruptedRemoval{rig: &rig{live: map[string]string{}}}
	r := Runner{Dir: t.TempDir(), App: "orders", Runtime: f, RetirePrevious: true}
	if err := r.Run(ctx, target("a"), ""); err != nil {
		t.Fatal(err)
	}
	f.failRemoval = true
	if r.Run(ctx, target("b"), "") == nil {
		t.Fatal("expected interrupted cleanup")
	}
	if r.Run(ctx, target("c"), "") == nil {
		t.Fatal("accepted overlapping attempt")
	}
	f.failRemoval = false
	if err := r.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.live) != 1 || f.live["b"] != target("b").Revision || f.starts != 2 {
		t.Fatalf("unexpected survivors %+v", f)
	}
}
