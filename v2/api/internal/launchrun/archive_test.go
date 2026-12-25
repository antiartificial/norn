package launchrun

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"norn/v2/api/internal/launchjournal"
	"norn/v2/api/internal/launchreview"
)

func TestRolloverRetainsLatestReplayAndRollback(t *testing.T) {
	dir := t.TempDir()
	a, b := testReview("a", firstRevision), testReview("b", secondRevision)
	plans := map[string]launchreview.Review{"first": a, "second": b}
	first, second := testLab(dir, "first", a, plans), testLab(dir, "second", b, plans)
	original := run(t, first, "one", "healthy")
	if err := launchjournal.Update(context.Background(), dir, first.scope(), func(s *launchjournal.State) error {
		data := s.Results[s.Latest["first"]]
		for i := 0; i < 256; i++ {
			s.Results[string(rune(1000+i))] = data
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := run(t, second, "two", "failed-canary"); got.Status != "rolled-back" || got.ActiveRevision != firstRevision {
		t.Fatal(got)
	}
	if got, err := first.Latest(); err != nil || got.UpdatedAt != original.UpdatedAt {
		t.Fatal(got, err)
	}
	if got := run(t, first, "one", "healthy"); got.UpdatedAt != original.UpdatedAt {
		t.Fatal("duplicate execution")
	}
	if _, err := first.Run(context.Background(), "one", "interrupted"); err == nil {
		t.Fatal("reused key accepted another mode")
	}
	s, err := launchjournal.Read(dir, first.scope())
	if err != nil || s.Previous == "" || len(s.Results) > 2 {
		t.Fatal("missing rollover", err)
	}
	if err := os.Remove(filepath.Join(dir, s.Previous+".json")); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Run(context.Background(), "new", "healthy"); err == nil {
		t.Fatal("advanced with missing history")
	}
}
