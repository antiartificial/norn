package etcdstore

import (
	"errors"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

func verifyWorkloadEvidence(t *testing.T, h *etcdExecutorHarness, terminal ReviewedLifecycleTerminalReceipt, otherOperation string) {
	t.Helper()
	id := terminal.OperationID
	e := LifecycleWorkloadEvidence{OperationID: id, TargetID: terminal.TargetID, PlanDigest: terminal.PlanDigest,
		PostStateSHA256: terminal.Evidence.PostStateSHA256, TerminalEvidenceSHA256: terminal.Evidence.TerminalEvidenceSHA256,
		ContractSHA256: strings.Repeat("a", 64), ObservationSHA256: strings.Repeat("b", 64), NonceSHA256: strings.Repeat("c", 64), ResponseSHA256: strings.Repeat("d", 64), ObservedAt: time.Now().UTC()}
	for name, change := range map[string]func(*LifecycleWorkloadEvidence){
		"stale":         func(p *LifecycleWorkloadEvidence) { p.ObservedAt = p.ObservedAt.Add(-3 * time.Minute) },
		"future":        func(p *LifecycleWorkloadEvidence) { p.ObservedAt = p.ObservedAt.Add(time.Minute) },
		"wrong state":   func(p *LifecycleWorkloadEvidence) { p.PostStateSHA256 = strings.Repeat("9", 64) },
		"wrong receipt": func(p *LifecycleWorkloadEvidence) { p.TerminalEvidenceSHA256 = strings.Repeat("9", 64) },
		"no response":   func(p *LifecycleWorkloadEvidence) { p.ResponseSHA256 = "" },
	} {
		wrong := e
		change(&wrong)
		if _, err := h.s.RecordLifecycleWorkloadObservation(h.ctx(), id, wrong); !errors.Is(err, operator.ErrInvalid) {
			t.Fatalf("%s returned %v", name, err)
		}
	}
	if _, err := h.s.ReadLifecycleWorkloadObservation(h.ctx(), id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unexpected record before valid submission: %v", err)
	}
	removePrerequisite := func(key string, check func()) {
		t.Helper()
		rows, err := h.s.kv.Get(h.ctx(), key)
		if err != nil || len(rows.Kvs) != 1 {
			t.Fatal("missing prerequisite")
		}
		if _, err = h.s.kv.Delete(h.ctx(), key); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := h.s.kv.Put(h.ctx(), key, string(rows.Kvs[0].Value)); err != nil {
				t.Fatal(err)
			}
		}()
		check()
	}
	prerequisites := []string{h.s.reviewedLifecycleAdmissionKey(id), h.s.reviewedLifecycleEffectStartKey(id)}
	for _, key := range prerequisites {
		removePrerequisite(key, func() {
			if _, err := h.s.RecordLifecycleWorkloadObservation(h.ctx(), id, e); !errors.Is(err, ErrLifecycleReservationConflict) {
				t.Fatalf("published with missing prerequisite: %v", err)
			}
		})
	}
	// A nonce consumed by a different operation must block the first publication here.
	used := e
	used.NonceSHA256 = strings.Repeat("e", 64)
	nonceKey := h.s.lifecycleWorkloadNonceKey(used.NonceSHA256)
	if _, err := h.s.kv.Put(h.ctx(), nonceKey, otherOperation); err != nil {
		t.Fatal(err)
	}
	if _, err := h.s.RecordLifecycleWorkloadObservation(h.ctx(), id, used); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("reused nonce: %v", err)
	}
	if rows, err := h.s.kv.Get(h.ctx(), nonceKey); err != nil || len(rows.Kvs) != 1 || string(rows.Kvs[0].Value) != otherOperation {
		t.Fatal("replaced another operation's nonce")
	}
	o, err := h.s.RecordLifecycleWorkloadObservation(h.ctx(), id, e)
	if err != nil || !o.MatchesTerminal(terminal) {
		t.Fatalf("record: %+v %v", o, err)
	}
	if _, err := h.s.RecordLifecycleWorkloadObservation(h.ctx(), id, e); !errors.Is(err, ErrLifecycleReservationConflict) {
		t.Fatalf("replay: %v", err)
	}
	if read, err := h.s.ReadLifecycleWorkloadObservation(h.ctx(), id); err != nil || read != o {
		t.Fatalf("readback: %+v %v", read, err)
	}
	if read, err := h.s.ReadReviewedLifecycleTerminal(h.ctx(), id); err != nil || read != terminal {
		t.Fatal("workload publication changed infrastructure receipt")
	}
	for _, key := range prerequisites {
		removePrerequisite(key, func() {
			if _, err := h.s.ReadLifecycleWorkloadObservation(h.ctx(), id); !errors.Is(err, ErrLifecycleReservationConflict) {
				t.Fatalf("read with missing prerequisite: %v", err)
			}
		})
	}
	key := h.s.lifecycleWorkloadKey(id)
	rows, err := h.s.kv.Get(h.ctx(), key)
	if err != nil || len(rows.Kvs) != 1 {
		t.Fatal("workload record missing")
	}
	raw := string(rows.Kvs[0].Value)
	claim := h.s.lifecycleWorkloadNonceKey(e.NonceSHA256)
	// Rebuild only this test's synthetic rows together. Every corruption must
	// start with a readable pair, independent of the preceding subtest.
	resetPair := func(t *testing.T) {
		t.Helper()
		if _, err := h.s.kv.Txn(h.ctx()).Then(clientv3.OpDelete(key), clientv3.OpDelete(claim)).Commit(); err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.kv.Txn(h.ctx()).Then(clientv3.OpPut(key, raw), clientv3.OpPut(claim, id)).Commit(); err != nil {
			t.Fatal(err)
		}
		if _, err := h.s.ReadLifecycleWorkloadObservation(h.ctx(), id); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, record, value string
		remove              bool
	}{
		{"same-value proof rewrite", key, raw, false},
		{"same-value nonce rewrite", claim, id, false},
		{"reassigned nonce", claim, otherOperation, false},
		{"missing nonce", claim, "", true},
		{"recreated nonce", claim, id, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetPair(t)
			if tc.remove {
				if _, err := h.s.kv.Delete(h.ctx(), tc.record); err != nil {
					t.Fatal(err)
				}
			}
			if tc.value != "" {
				if _, err := h.s.kv.Put(h.ctx(), tc.record, tc.value); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := h.s.ReadLifecycleWorkloadObservation(h.ctx(), id); !errors.Is(err, ErrLifecycleReservationConflict) || got != (LifecycleWorkloadObservation{}) {
				t.Fatalf("reopened changed workload pair: %v", err)
			}
		})
	}
	resetPair(t)
	tampered := strings.Replace(raw, e.ResponseSHA256, strings.Repeat("f", 64), 1)
	if _, err = h.s.kv.Put(h.ctx(), key, tampered); err != nil {
		t.Fatal(err)
	}
	var invalid *store.AcceptanceSignatureError
	if _, err = h.s.ReadLifecycleWorkloadObservation(h.ctx(), id); !errors.As(err, &invalid) {
		t.Fatalf("tamper: %v", err)
	}
	if _, err = h.s.kv.Put(h.ctx(), key, raw); err != nil {
		t.Fatal(err)
	}
}
