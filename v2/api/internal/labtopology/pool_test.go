package labtopology

import (
	"math"
	"slices"
	"testing"
)

func pool(t *testing.T) *Pool {
	t.Helper()
	p, err := New([]Node{{ID: "a", Domain: "east", Capacity: 4, Ready: true}, {ID: "b", Domain: "west", Capacity: 4, Ready: true}}, 7, 1)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func refuse(t *testing.T, p *Pool, action func() error) {
	t.Helper()
	before := p.Nodes()
	if err := action(); err == nil {
		t.Fatal("unsafe change accepted")
	}
	if !slices.Equal(before, p.Nodes()) {
		t.Fatal("rejected change mutated pool")
	}
}

func TestScaleDrainRemove(t *testing.T) {
	p := pool(t)
	refuse(t, p, func() error { return p.Drain("a") })
	c := Node{ID: "c", Domain: "east", Capacity: 4}
	check(t, p.Add(c))
	refuse(t, p, func() error { return p.Add(Node{ID: "d", Domain: "north", Capacity: 4}) })
	refuse(t, p, func() error { return p.Drain("a") })
	check(t, p.SetReady("c", true))
	refuse(t, p, func() error { return p.Remove("a") })
	refuse(t, p, func() error { return p.Drain("b") }) // both remaining replicas would share a domain
	check(t, p.Drain("a"))
	if !p.Nodes()[0].Draining {
		t.Fatal("drain was not recorded")
	}
	check(t, p.SetReady("b", false))
	refuse(t, p, func() error { return p.Remove("a") }) // new outage between drain and removal
	check(t, p.SetReady("b", true))
	check(t, p.Remove("a"))
	want := []Node{{ID: "b", Domain: "west", Capacity: 4, Ready: true}, {ID: "c", Domain: "east", Capacity: 4, Ready: true}}
	if !slices.Equal(p.Nodes(), want) {
		t.Fatalf("unexpected survivors %v", p.Nodes())
	}
}

func TestReplaceRequiresReadyNewIdentity(t *testing.T) {
	p := pool(t)
	refuse(t, p, func() error { return p.Add(Node{ID: "c", Domain: "east", Capacity: 4, Ready: true}) })
	check(t, p.Add(Node{ID: "c", Domain: "east", Capacity: 4}))
	refuse(t, p, func() error { return p.Replace("a", "c") })
	check(t, p.SetReady("c", true))
	refuse(t, p, func() error { return p.Replace("a", "b") })
	refuse(t, p, func() error { return p.Replace("c", "c") })
	check(t, p.Replace("a", "c"))
	if got := p.Nodes(); len(got) != 2 || got[0].ID != "b" || got[1].ID != "c" {
		t.Fatal(got)
	}
}

func TestReservedCapacityAndUnavailableNode(t *testing.T) {
	p := pool(t)
	check(t, p.Add(Node{ID: "c", Domain: "north", Capacity: 3}))
	check(t, p.SetReady("c", true))
	refuse(t, p, func() error { return p.Replace("a", "c") }) // enough for work, no reserve
	check(t, p.SetReady("c", false))
	refuse(t, p, func() error { return p.Drain("c") }) // cannot prove an offline node drained
}

func TestDriftIsReadOnly(t *testing.T) {
	p := pool(t)
	actual := p.Nodes()
	slices.Reverse(actual)
	check(t, p.CheckDrift(actual))
	for _, bad := range [][]Node{actual[:1], {actual[0], actual[0]}, append(slices.Clone(actual), Node{ID: "unknown"})} {
		refuse(t, p, func() error { return p.CheckDrift(bad) })
	}
	actual[0].Ready = false
	refuse(t, p, func() error { return p.CheckDrift(actual) })
	check(t, p.CheckDrift(p.Nodes()))
}

func TestInvalidInventoryAndDemand(t *testing.T) {
	nodes := pool(t).Nodes()
	for _, bad := range [][]int{{-1, 0}, {0, -1}, {8, 1}, {math.MaxInt, 1}} {
		if _, err := New(nodes, bad[0], bad[1]); err == nil {
			t.Fatal(bad)
		}
	}
	for _, n := range []Node{{ID: "a", Domain: "west", Capacity: 4, Ready: true}, {ID: "b", Domain: "east", Capacity: 4, Ready: true}, {ID: " ", Domain: "west", Capacity: 4, Ready: true}, {ID: "b", Domain: "west", Capacity: 0, Ready: true}} {
		if _, err := New([]Node{nodes[0], n}, 0, 0); err == nil {
			t.Fatal(n)
		}
	}
}

func TestContinuityDuringScaleFailureAndRecovery(t *testing.T) {
	p := pool(t)
	check(t, p.CheckContinuity())
	check(t, p.Add(Node{ID: "c", Domain: "east", Capacity: 4}))
	check(t, p.CheckContinuity()) // an unready addition cannot consume baseline capacity
	check(t, p.SetReady("c", true))
	check(t, p.SetReady("a", false))
	check(t, p.CheckContinuity()) // the ready replacement covers the failed worker
	refuse(t, p, func() error { return p.Drain("a") })
	check(t, p.SetReady("b", false))
	if p.CheckContinuity() == nil {
		t.Fatal("capacity/domain outage reported continuity")
	}
	check(t, p.SetReady("b", true))
	check(t, p.SetReady("a", true))
	check(t, p.Drain("a"))
	check(t, p.CheckContinuity())
	check(t, p.Remove("a"))
	check(t, p.CheckContinuity())
	if len(p.Nodes()) != 2 {
		t.Fatal("scale did not return to two workers")
	}
}
