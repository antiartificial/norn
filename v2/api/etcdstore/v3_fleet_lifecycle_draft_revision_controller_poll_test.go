package etcdstore

import (
	"errors"
	"strings"
	"testing"

	"norn/v2/api/fleet/operator"
)

func TestLifecycleDraftRevisionControllerPollSignedReadbackAndTamper(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	if _, err := h.s.ReadLifecycleDraftRevisionControllerPoll(h.ctx()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty: %v", err)
	}
	for _, code := range []string{"ready", "", "apply"} {
		if _, err := h.s.RecordLifecycleDraftRevisionControllerPoll(h.ctx(), "controller", code); !errors.Is(err, operator.ErrInvalid) {
			t.Fatalf("code %q: %v", code, err)
		}
	}
	first, err := h.s.RecordLifecycleDraftRevisionControllerPoll(h.ctx(), "controller", "poll_failed")
	if err != nil || first.AuthorizesApply || first.RecordedAt.IsZero() {
		t.Fatalf("first: %+v %v", first, err)
	}
	got, err := h.s.ReadLifecycleDraftRevisionControllerPoll(h.ctx())
	if err != nil || got != first {
		t.Fatalf("readback: %+v %v", got, err)
	}
	middle, err := h.s.RecordLifecycleDraftRevisionControllerPoll(h.ctx(), "controller", "poll_incomplete")
	if err != nil || middle.Status != "poll_incomplete" || middle.AuthorizesPlan || middle.AuthorizesApply || middle.ReleasesFence {
		t.Fatalf("partial: %+v %v", middle, err)
	}
	last, err := h.s.RecordLifecycleDraftRevisionControllerPoll(h.ctx(), "replacement", "poll_completed")
	if err != nil || last.RecordedAt.Before(first.RecordedAt) || last.ReportedBy != "replacement" {
		t.Fatalf("replacement: %+v %v", last, err)
	}
	key := h.s.lifecycleDraftRevisionControllerPollKey()
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil || len(rows.Kvs) != 1 {
		t.Fatalf("read raw: %v", err)
	}
	tampered := strings.Replace(string(rows.Kvs[0].Value), `"poll_completed"`, `"poll_failed"`, 1)
	if _, err := h.s.kv.Put(h.ctx(), key, tampered); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.ReadLifecycleDraftRevisionControllerPoll(h.ctx()); err == nil {
		t.Fatal("tampered report accepted")
	}
	if _, err := h.s.RecordLifecycleDraftRevisionControllerPoll(h.ctx(), "controller", "poll_completed"); err == nil {
		t.Fatal("tampered report overwritten")
	}
}
