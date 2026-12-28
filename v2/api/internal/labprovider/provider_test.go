package labprovider

import (
	"slices"
	"sync"
	"testing"
)

func TestPartialCreateAndRetry(t *testing.T) {
	p, err := New("lab", 1)
	if err != nil {
		t.Fatal(err)
	}
	a := Request{"lab", "1", "a", false}
	b := Request{"lab", "2", "b", false}
	if p.Apply(a, Fault{LoseReply: true}) != ErrLost || p.Apply(b, Fault{Denied: true}) != ErrDenied {
		t.Fatal("faults ignored")
	}
	if _, e := p.List("other"); e != ErrDenied {
		t.Fatal("scope")
	}
	if ids, e := p.List("lab"); e != nil || len(ids) != 0 {
		t.Fatal(ids, e)
	}
	if ids, e := p.List("lab"); e != nil || !slices.Equal(ids, []string{"a"}) {
		t.Fatal(ids, e)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			if e := p.Apply(a, Fault{}); e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	if p.Effects() != 1 || p.Apply(b, Fault{}) != nil || p.Effects() != 2 {
		t.Fatal("incorrect effect count")
	}
	a.ID = "b"
	if p.Apply(a, Fault{}) != ErrConflict {
		t.Fatal("changed replay")
	}
	a.Scope = "other"
	if p.Apply(a, Fault{}) != ErrDenied {
		t.Fatal("cross scope")
	}
}

func TestOldDeleteReplayPreservesReplacement(t *testing.T) {
	p, err := New("lab", 0)
	if err != nil {
		t.Fatal(err)
	}
	del := Request{"lab", "delete", "a", true}
	for _, r := range []Request{{"lab", "first", "a", false}, del, {"lab", "second", "a", false}, del} {
		if err := p.Apply(r, Fault{}); err != nil {
			t.Fatal(err)
		}
	}
	if ids, err := p.List("lab"); err != nil || !slices.Equal(ids, []string{"a"}) || p.Effects() != 3 {
		t.Fatal(ids, err)
	}
}
