package launchapproval

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestListPendingSeparatesActorsAndConfiguredOwners(t *testing.T) {
	dir := t.TempDir()
	request := func(id, actor string) Receipt {
		receipt, err := Apply(context.Background(), dir, Input{ReviewID: id, Digest: "digest-" + id, Action: "request", Actor: actor, Key: "request"}, func(context.Context) error { return nil }, nil)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	own := request("own", "admin")
	wanted := request("wanted", "requester")
	request("unconfigured", "stranger")
	if _, err := Apply(context.Background(), dir, Input{ReviewID: wanted.ReviewID, Digest: wanted.Digest, Action: "reject", Actor: "decider", Key: "reject", Admin: true}, nil, nil); err != nil {
		t.Fatal(err)
	}
	pending := request("pending", "requester")

	got, err := ListPending(t.Context(), dir, map[string]struct{}{"admin": {}, "requester": {}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ReviewID != pending.ReviewID || got[0].Requester != "requester" {
		t.Fatalf("unexpected pending receipts: %#v (own %#v)", got, own)
	}
}

func TestListPendingIsNewestFirstAndBounded(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < maxPendingReceipts+2; i++ {
		id := fmt.Sprintf("review-%03d", i)
		if _, err := Apply(context.Background(), dir, Input{ReviewID: id, Digest: "digest", Action: "request", Actor: "requester", Key: "request"}, func(context.Context) error { return nil }, nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ListPending(t.Context(), dir, map[string]struct{}{"requester": {}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != maxPendingReceipts || got[0].ReviewID != "review-101" || got[len(got)-1].ReviewID != "review-002" {
		t.Fatalf("unexpected bounded order: first=%q last=%q count=%d", got[0].ReviewID, got[len(got)-1].ReviewID, len(got))
	}
}

func TestListPendingSkipsUnsafeAndCorruptRecords(t *testing.T) {
	dir := t.TempDir()
	receipt, err := Apply(context.Background(), dir, Input{ReviewID: "safe", Digest: "digest", Action: "request", Actor: "requester", Key: "request"}, func(context.Context) error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "not-an-approval.json"), []byte(`{"receipt":`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, storageName(receipt.ReviewID)+".json"), filepath.Join(dir, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.json")); err != nil {
		t.Fatal(err)
	}

	got, err := ListPending(t.Context(), dir, map[string]struct{}{"requester": {}}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ReviewID != receipt.ReviewID {
		t.Fatalf("unexpected pending receipts: %#v", got)
	}
}
