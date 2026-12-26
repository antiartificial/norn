package etcdstore

import (
	"context"
	"norn/v2/api/internal/containedreview"
	"sync"
	"time"
)

// ContainedHeldReader is local to one installed store and one signer.
// Every call requires a linearizable read. Any change anywhere in this
// registry invalidates the previous proof. This never grants permission.
type ContainedHeldReader struct {
	store  *V3OperationStore
	boot   time.Time
	mu     sync.Mutex
	last   heldCheckpoint
	window readerWindow
}
type heldCheckpoint struct {
	cluster  uint64
	revision int64
	expires  time.Time
	deadline time.Time
	binding  ContainedLifecycleBinding
	receipt  ReviewedLifecycleReservation
}

type readerWindow struct {
	id       string
	cluster  uint64
	revision int64
	before   time.Time
}

// ObservePending verifies a reserved, not-yet-admitted operation. This
// one-slot clock sample grants nothing. Losing it (including on restart)
// disables held reads for the attempt. History remains readable.
func (r *ContainedHeldReader) ObservePending(ctx context.Context, id string) error {
	if r == nil || r.store == nil || !canonicalContainedID(id) || !containedreview.ValidPin(r.store.containedReviewPin) {
		return ErrLifecycleReservationConflict
	}
	s := r.store
	if s.CheckContainedReviewScope(ctx, id) != nil {
		return ErrLifecycleReservationConflict
	}
	if _, err := s.readContainedLifecycleBinding(ctx, id); err != nil {
		return ErrLifecycleReservationConflict
	}
	before := time.Now()
	// A backward wall correction must not move the initial anchor backward.
	if r.boot.IsZero() || before.UTC().Before(r.boot.UTC().Add(before.Sub(r.boot)-time.Second)) {
		return ErrLifecycleReservationConflict
	}
	row, err := s.kv.Get(ctx, s.containedPhaseKey(id, containedAdmissionSchema))
	if err != nil || row == nil || row.Header == nil || row.Header.ClusterId == 0 || row.Header.Revision <= 0 || len(row.Kvs) != 0 || ctx.Err() != nil {
		return ErrLifecycleReservationConflict
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.window.id != "" && r.window.before.Add(time.Minute).After(before) {
		return ErrLifecycleReservationConflict
	}
	r.window = readerWindow{id, row.Header.ClusterId, row.Header.Revision, before}
	r.last = heldCheckpoint{}
	return nil
}

// Establish the elapsed-time limit from the API sample taken BEFORE
// admission, independent of later database clocks. A signed PG observation
// may shorten it, never extend it. Reject reversed or unbounded intervals.
func (w readerWindow) cutoff(observed, expires time.Time) time.Time {
	budget := expires.Sub(w.before.UTC())
	if w.before.IsZero() || budget <= 0 || budget > time.Minute || observed.Before(w.before.UTC()) || !observed.Before(expires) {
		return time.Time{}
	}
	return w.before.Add(min(budget, expires.Sub(observed)))
}
func (p heldCheckpoint) current(now time.Time) bool {
	return now.Before(p.deadline) && now.UTC().Before(p.expires)
}

func (s *V3OperationStore) NewContainedHeldReader() *ContainedHeldReader {
	return &ContainedHeldReader{store: s, boot: time.Now()}
}
func (r *ContainedHeldReader) Read(ctx context.Context, id string) (ContainedLifecycleBinding, ReviewedLifecycleReservation, error) {
	var empty ContainedLifecycleBinding
	var zero ReviewedLifecycleReservation
	fail := ErrLifecycleReservationConflict
	if r == nil || r.store == nil || !canonicalContainedID(id) || !containedreview.ValidPin(r.store.containedReviewPin) {
		return empty, zero, fail
	}
	s := r.store
	head := func() (uint64, int64, error) {
		resp, err := s.kv.Get(ctx, s.reviewedLifecycleReservationKey(id))
		if err != nil || resp == nil || resp.Header == nil || resp.Header.ClusterId == 0 || resp.Header.Revision <= 0 || len(resp.Kvs) != 1 {
			return 0, 0, fail
		}
		return resp.Header.ClusterId, resp.Header.Revision, nil
	}
	cluster, rev, err := head()
	if err != nil {
		return empty, zero, fail
	}
	r.mu.Lock()
	prior, window := r.last, r.window
	r.mu.Unlock()
	if window.id != id || window.cluster != cluster || rev <= window.revision {
		return empty, zero, fail
	}
	if prior.cluster == cluster && prior.revision == rev && prior.binding.OperationID == id && prior.current(time.Now()) && ctx.Err() == nil {
		return prior.binding, prior.receipt, nil
	}
	if s.CheckContainedReviewScope(ctx, id) != nil {
		return empty, zero, fail
	}
	b, err := s.readContainedLifecycleBinding(ctx, id)
	if err != nil {
		return empty, zero, fail
	}
	receipt, err := s.ReadReviewedLifecycleReservation(ctx, id)
	if err != nil || receipt.AuthorizesApply {
		return empty, zero, fail
	}
	h, err := s.ReadContainedHistory(ctx, id)
	if err != nil || h.Observed == nil || h.Observed.Attempt.Binding != b || h.AuthorizesApply || h.ReleasesFence {
		return empty, zero, fail
	}
	expires := h.Observed.Attempt.ExpiresAt
	admission, err := s.kv.Get(ctx, s.containedPhaseKey(id, containedAdmissionSchema))
	if err != nil || admission == nil || len(admission.Kvs) != 1 || admission.Kvs[0].CreateRevision <= window.revision {
		return empty, zero, fail
	}
	deadline := window.cutoff(h.Observed.Gateway.ObservedAt, expires)
	checked := heldCheckpoint{cluster, rev, expires, deadline, b, receipt}
	c, v, err := head()
	if err != nil || c != cluster || v != rev || !checked.current(time.Now()) || ctx.Err() != nil {
		return empty, zero, fail
	}
	r.mu.Lock()
	if r.window != window || !checked.current(time.Now()) {
		r.mu.Unlock()
		return empty, zero, fail
	}
	r.last = checked
	r.mu.Unlock()
	return b, receipt, nil
}
