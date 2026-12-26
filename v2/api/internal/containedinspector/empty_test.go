package containedinspector

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSnapshotValidBoundaries(t *testing.T) {
	observed := time.Date(2026, time.December, 26, 12, 0, 0, 0, time.UTC)
	grant := Grant{
		TargetID:    "target-1",
		OperationID: "11111111-1111-1111-1111-111111111111",
		Generation:  1,
		Holder:      "holder-1",
		SHA256:      "binding-1",
	}
	pre := Snapshot{
		Grant:      grant,
		AdmittedAt: observed.Add(-time.Second),
		ExpiresAt:  observed.Add(3 * time.Second),
		ObservedAt: observed,
	}

	t.Run("pre-start", func(t *testing.T) {
		if !pre.Valid(grant, false, observed.Add(2*time.Second)) {
			t.Fatal("snapshot at the freshness boundary is invalid")
		}
		if pre.Valid(grant, false, observed.Add(2*time.Second+time.Nanosecond)) {
			t.Fatal("snapshot beyond the freshness boundary is valid")
		}
	})

	t.Run("post-start", func(t *testing.T) {
		post := pre
		post.StartedAt = observed
		if !post.Valid(grant, true, observed.Add(2*time.Second)) {
			t.Fatal("started snapshot at the freshness boundary is invalid")
		}
		if post.Valid(grant, false, observed.Add(time.Second)) {
			t.Fatal("started snapshot is valid as a pre-start snapshot")
		}
		if pre.Valid(grant, true, observed.Add(time.Second)) {
			t.Fatal("pre-start snapshot is valid as a started snapshot")
		}
	})

	t.Run("expiry", func(t *testing.T) {
		atExpiry := pre
		atExpiry.ExpiresAt = observed.Add(time.Second)
		if !atExpiry.Valid(grant, false, atExpiry.ExpiresAt.Add(-time.Nanosecond)) {
			t.Fatal("snapshot immediately before expiry is invalid")
		}
		if atExpiry.Valid(grant, false, atExpiry.ExpiresAt) {
			t.Fatal("snapshot at expiry is valid")
		}
	})

	t.Run("different identity", func(t *testing.T) {
		other := grant
		other.Holder = "holder-2"
		if pre.Valid(other, false, observed) {
			t.Fatal("snapshot is valid for a different grant identity")
		}
	})
}

func TestReadRejectsNilConnection(t *testing.T) {
	got, err := Read(context.Background(), nil, Grant{}, false)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Read() error = %v, want %v", err, ErrUnavailable)
	}
	if got != (Snapshot{}) {
		t.Fatalf("Read() snapshot = %#v, want zero value", got)
	}
}
