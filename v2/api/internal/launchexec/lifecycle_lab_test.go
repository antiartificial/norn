package launchexec

import (
	"slices"
	"testing"

	"norn/v2/api/internal/labprovider"
	"norn/v2/api/internal/labretire"
	"norn/v2/api/internal/labtopology"
)

// Exercise real checkpoint transitions between modeled provisioning and retirement.
// No provider credentials, guest processes or network clients participate.
func TestLocalLifecycleLab(t *testing.T) {
	const run, region = "lab-21", "test-1"
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	providers := map[string]*labprovider.Provider{}
	for _, role := range []string{"management", "fleet"} {
		p, err := labprovider.New(run+"/"+role, 1)
		must(err)
		providers[role] = p
	}
	change := func(role, id string, remove bool) {
		t.Helper()
		key := "add-" + id
		if remove {
			key = "remove-" + id
		}
		r := labprovider.Request{Scope: run + "/" + role, Key: key, ID: id, Delete: remove}
		p := providers[role]
		before := p.Effects()
		if p.Apply(r, labprovider.Fault{Denied: true}) != labprovider.ErrDenied || p.Effects() != before {
			t.Fatal("denial changed inventory")
		}
		if p.Apply(r, labprovider.Fault{LoseReply: true}) != labprovider.ErrLost {
			t.Fatal("expected lost reply")
		}
		must(p.Apply(r, labprovider.Fault{}))
		if p.Effects() != before+1 {
			t.Fatal("duplicate mutation")
		}
	}
	list := func(role string) []string { ids, err := providers[role].List(run + "/" + role); must(err); return ids }
	change("management", "controller", false)
	change("fleet", "a", false)
	change("fleet", "b", false)
	list("management")
	list("fleet")
	if !slices.Equal(list("management"), []string{"controller"}) || !slices.Equal(list("fleet"), []string{"a", "b"}) {
		t.Fatal("incomplete bootstrap")
	}
	pool, err := labtopology.New([]labtopology.Node{{ID: "a", Domain: "east", Capacity: 4, Ready: true}, {ID: "b", Domain: "west", Capacity: 4, Ready: true}}, 4, 1)
	must(err)
	if !t.Run("canary", qualifyCanaryToRetry) {
		t.FailNow()
	}
	change("fleet", "c", false)
	must(pool.Add(labtopology.Node{ID: "c", Domain: "east", Capacity: 4}))
	if pool.Replace("a", "c") == nil {
		t.Fatal("unready replacement")
	}
	must(pool.SetReady("c", true))
	must(pool.SetReady("b", false))
	if pool.Drain("a") == nil {
		t.Fatal("unsafe drain")
	}
	must(pool.SetReady("b", true))
	must(pool.Replace("a", "c"))
	list("fleet")
	change("fleet", "a", true)
	observed := func() []labtopology.Node {
		var nodes []labtopology.Node
		for _, id := range list("fleet") {
			domain := "east"
			if id == "b" {
				domain = "west"
			}
			nodes = append(nodes, labtopology.Node{ID: id, Domain: domain, Capacity: 4, Ready: true})
		}
		return nodes
	}
	if pool.CheckDrift(observed()) == nil {
		t.Fatal("stale replacement accepted")
	}
	must(pool.CheckDrift(observed()))
	change("fleet", "b", true)
	change("fleet", "c", true)
	f, m := labretire.Fixture(run, region)
	refresh := func(role string, proof *labretire.Proof) {
		for i := range proof.Reads {
			proof.Reads[i].Resources = list(role)
		}
	}
	refresh("fleet", &f)
	refresh("management", &m)
	if labretire.Check(run, region, f, m) == nil {
		t.Fatal("live management accepted")
	}
	refresh("fleet", &f)
	change("management", "controller", true)
	refresh("management", &m)
	if labretire.Check(run, region, f, m) == nil {
		t.Fatal("stale controller observation accepted")
	}
	refresh("management", &m)
	must(labretire.Check(run, region, f, m))
}
