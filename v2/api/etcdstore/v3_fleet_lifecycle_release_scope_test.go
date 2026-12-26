package etcdstore

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"norn/v2/api/store"
)

func TestReviewedLifecycleTerminalReadbackRejectsWorkloadSuccessEvidence(t *testing.T) {
	h := newEtcdExecutorHarness(t)
	operationID := uuid.NewString()
	now := time.Now().UTC().Truncate(time.Microsecond)
	receipt := ReviewedLifecycleTerminalReceipt{
		SchemaVersion:   "norn.reviewed-lifecycle-terminal-receipt/v1",
		OperationID:     operationID,
		TargetID:        "tgt_" + strings.Repeat("1", 64),
		PlanDigest:      strings.Repeat("2", 64),
		FenceGeneration: 3,
		AuthorityEpoch:  4,
		Evidence: ReviewedLifecycleTerminalEvidence{
			BindingSHA256:          strings.Repeat("3", 64),
			WriterGeneration:       5,
			WriterHolder:           uuid.NewString(),
			PostLineage:            uuid.NewString(),
			PostSerial:             6,
			PostBackendVersionID:   "version-6",
			PostStateSHA256:        strings.Repeat("4", 64),
			ProviderScopeSHA256:    strings.Repeat("5", 64),
			FirstProviderSHA256:    strings.Repeat("6", 64),
			SecondProviderSHA256:   strings.Repeat("7", 64),
			TerminalEvidenceSHA256: strings.Repeat("8", 64),
			JournalCompletedAt:     now,
			ObservedAt:             now,
		},
		RecordedAt:        now,
		WorkloadReadiness: "not_checked",
	}

	put := func(t *testing.T, keyOperationID string, material ReviewedLifecycleTerminalReceipt, signature *store.AcceptanceSignature) {
		t.Helper()
		raw, err := json.Marshal(material)
		if err != nil {
			t.Fatal(err)
		}
		if signature == nil {
			signed, err := h.s.signer.Sign(h.ctx(), raw)
			if err != nil {
				t.Fatal(err)
			}
			signature = &signed
		}
		proof, err := json.Marshal(reviewedLifecycleTerminalProof{Material: material, Signature: *signature})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = h.s.kv.Put(h.ctx(), h.s.reviewedLifecycleTerminalKey(keyOperationID), string(proof)); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("preserves scoped terminal observation", func(t *testing.T) {
		put(t, operationID, receipt, nil)
		got, err := h.s.ReadReviewedLifecycleTerminal(h.ctx(), operationID)
		if err != nil {
			t.Fatalf("read valid scoped terminal observation: %v", err)
		}
		if got != receipt || got.WorkloadReadiness != "not_checked" || got.AuthorizesApply || got.ReleasesFence {
			t.Fatalf("scoped terminal observation changed authority: %+v", got)
		}
	})

	t.Run("rejects unauthenticated success mutation", func(t *testing.T) {
		originalRaw, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		originalSignature, err := h.s.signer.Sign(h.ctx(), originalRaw)
		if err != nil {
			t.Fatal(err)
		}
		mutated := receipt
		// TerminalEvidenceSHA256 is the authenticated commitment to the
		// separately gathered observation. A supplemental success result
		// cannot replace that commitment without a new valid signature.
		mutated.Evidence.TerminalEvidenceSHA256 = strings.Repeat("9", 64)
		put(t, operationID, mutated, &originalSignature)
		_, err = h.s.ReadReviewedLifecycleTerminal(h.ctx(), operationID)
		var signatureError *store.AcceptanceSignatureError
		if !errors.As(err, &signatureError) {
			t.Fatalf("unauthenticated supplemental success mutation: got %v, want signature error", err)
		}
	})

	t.Run("rejects signed success outside terminal scope", func(t *testing.T) {
		mutated := receipt
		mutated.WorkloadReadiness = "healthy"
		put(t, operationID, mutated, nil)
		if _, err := h.s.ReadReviewedLifecycleTerminal(h.ctx(), operationID); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("workload success in provider and state terminal scope: got %v, want conflict", err)
		}
	})

	t.Run("rejects signed terminal from another operation", func(t *testing.T) {
		otherOperationID := uuid.NewString()
		crossScope := receipt
		crossScope.OperationID = otherOperationID
		crossScope.TargetID = "tgt_" + strings.Repeat("3", 64)
		put(t, operationID, crossScope, nil)
		if _, err := h.s.ReadReviewedLifecycleTerminal(h.ctx(), operationID); !errors.Is(err, ErrLifecycleReservationConflict) {
			t.Fatalf("cross-operation terminal evidence: got %v, want conflict", err)
		}
	})
}
