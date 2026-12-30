// Package labtopology models a disposable two-to-three-node worker pool.
// Capacity is fungible. A successful drain models complete evacuation,
// not a provider-side action or an observation of a real scheduler.
package labtopology

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
)

// Node identifies one worker and its failure domain.
type Node struct {
	ID, Domain      string
	Capacity        int
	Ready, Draining bool
}

// Pool is a single-writer local simulation. Only one new worker may join at once.
type Pool struct {
	nodes   map[string]Node
	demand  int
	joining string
}

func (n Node) valid() bool {
	return n.ID != "" && n.Domain != "" && strings.TrimSpace(n.ID) == n.ID && strings.TrimSpace(n.Domain) == n.Domain && n.Capacity > 0
}

// New starts from two or three healthy nodes. Work and reservations consume
// the same integer capacity units and must both fit throughout a drain.
func New(nodes []Node, work, reserved int) (*Pool, error) {
	if len(nodes) < 2 || len(nodes) > 3 || work < 0 || reserved < 0 || work > math.MaxInt-reserved {
		return nil, errors.New("invalid initial pool size or demand")
	}
	p := &Pool{nodes: make(map[string]Node), demand: work + reserved}
	for _, n := range nodes {
		if _, exists := p.nodes[n.ID]; exists || !n.valid() || !n.Ready || n.Draining {
			return nil, errors.New("expected unique healthy initial workers")
		}
		p.nodes[n.ID] = n
	}
	if err := p.checkSurvivors(""); err != nil {
		return nil, err
	}
	return p, nil
}

// Nodes returns a detached snapshot in stable identity order.
func (p *Pool) Nodes() []Node {
	out := make([]Node, 0, len(p.nodes))
	for _, n := range p.nodes {
		out = append(out, n)
	}
	slices.SortFunc(out, func(a, b Node) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// Add admits an unready candidate. Readiness must be observed separately.
func (p *Pool) Add(n Node) error {
	if len(p.nodes) >= 3 {
		return errors.New("three-worker limit reached")
	}
	if _, exists := p.nodes[n.ID]; exists || !n.valid() || n.Ready || n.Draining {
		return errors.New("expected a new unready worker")
	}
	p.nodes[n.ID] = n
	p.joining = n.ID
	return nil
}

// SetReady records a probe result, including outages that violate capacity.
func (p *Pool) SetReady(id string, ready bool) error {
	n, ok := p.nodes[id]
	if !ok {
		return fmt.Errorf("unknown worker %q", id)
	}
	n.Ready = ready
	p.nodes[id] = n
	return nil
}

func (p *Pool) checkSurvivors(exclude string) error {
	remaining := p.demand
	domains := map[string]bool{}
	for id, n := range p.nodes {
		if id == exclude || !n.Ready || n.Draining {
			continue
		}
		domains[n.Domain] = true
		remaining -= min(remaining, n.Capacity)
	}
	if len(domains) < 2 {
		return errors.New("need ready workers in two failure domains")
	}
	if remaining > 0 {
		return errors.New("insufficient capacity for work and reservations")
	}
	return nil
}

// Drain excludes a reachable worker only after proving survivor headroom.
func (p *Pool) Drain(id string) error {
	n, ok := p.nodes[id]
	if !ok || !n.Ready {
		return fmt.Errorf("cannot evacuate worker %q without readiness", id)
	}
	if err := p.checkSurvivors(id); err != nil {
		return err
	}
	n.Draining = true
	p.nodes[id] = n
	return nil
}

// Remove checks the survivors again in case a worker failed during drain.
func (p *Pool) Remove(id string) error {
	if !p.nodes[id].Draining {
		return fmt.Errorf("worker %q has no completed drain", id)
	}
	if err := p.checkSurvivors(id); err != nil {
		return err
	}
	delete(p.nodes, id)
	p.joining = ""
	return nil
}

// Replace drains and removes the old worker only if the new candidate is
// ready. Call Drain and Remove separately to inject faults between phases.
func (p *Pool) Replace(old, candidate string) error {
	n := p.nodes[candidate]
	if old == candidate || candidate != p.joining || !n.Ready || n.Draining {
		return errors.New("replacement requires a distinct ready candidate")
	}
	if err := p.Drain(old); err != nil {
		return err
	}
	return p.Remove(old)
}

// CheckDrift rejects ambiguous or changed observations without adopting them.
func (p *Pool) CheckDrift(observed []Node) error {
	if len(observed) != len(p.nodes) {
		return errors.New("worker count changed")
	}
	seen := map[string]bool{}
	for _, n := range observed {
		if expected, ok := p.nodes[n.ID]; !ok || seen[n.ID] || n != expected {
			return fmt.Errorf("unexpected, duplicate or changed worker %q", n.ID)
		}
		seen[n.ID] = true
	}
	return nil
}

// CheckContinuity checks modeled capacity and failure-domain coverage for all
// work and reservations. It does not establish real scheduler or workload health.
func (p *Pool) CheckContinuity() error {
	return p.checkSurvivors("")
}
