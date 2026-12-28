// Package labprovider models a single disposable scope in memory. Reads advance
// the visibility clock, so a test can repeat a failure without sleeps or I/O.
package labprovider

import (
	"errors"
	"sort"
	"strings"
	"sync"
)

var (
	ErrDenied   = errors.New("provider denied request")
	ErrConflict = errors.New("request identity conflict")
	ErrLost     = errors.New("response lost after commit")
	ErrMissing  = errors.New("resource absent")
)

type Request struct {
	Scope, Key, ID string
	Delete         bool
}
type Fault struct{ Denied, LoseReply bool }
type change struct {
	req Request
	at  int
}
type Provider struct {
	mu              sync.Mutex
	scope           string
	lag, tick       int
	committed       map[string]Request
	actual, visible map[string]bool
	queue           []change
}

func New(scope string, lag int) (*Provider, error) {
	if strings.TrimSpace(scope) == "" || lag < 0 {
		return nil, ErrDenied
	}
	return &Provider{scope: scope, lag: lag, committed: map[string]Request{}, actual: map[string]bool{}, visible: map[string]bool{}}, nil
}

// Apply commits one mutation. Retry with the same identity after ErrLost.
// A denied request does not consume the key.
func (p *Provider) Apply(r Request, f Fault) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.Scope != p.scope || f.Denied || strings.TrimSpace(r.Key) == "" || strings.TrimSpace(r.ID) == "" {
		return ErrDenied
	}
	if prev, ok := p.committed[r.Key]; ok {
		if prev != r {
			return ErrConflict
		}
		return nil
	}
	if r.Delete {
		if !p.actual[r.ID] {
			return ErrMissing
		}
		delete(p.actual, r.ID)
	} else {
		if p.actual[r.ID] {
			return ErrConflict
		}
		p.actual[r.ID] = true
	}
	p.committed[r.Key] = r
	p.queue = append(p.queue, change{r, p.tick + p.lag})
	if f.LoseReply {
		return ErrLost
	}
	return nil
}

// List returns a sorted copy. Exactly lag reads after a write remain stale.
func (p *Provider) List(scope string) ([]string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if scope != p.scope {
		return nil, ErrDenied
	}
	for len(p.queue) > 0 && p.queue[0].at <= p.tick {
		r := p.queue[0].req
		p.queue = p.queue[1:]
		if r.Delete {
			delete(p.visible, r.ID)
		} else {
			p.visible[r.ID] = true
		}
	}
	p.tick++
	ids := make([]string, 0, len(p.visible))
	for id := range p.visible {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}
func (p *Provider) Effects() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.committed) }
