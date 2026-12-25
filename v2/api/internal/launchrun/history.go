package launchrun

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"norn/v2/api/internal/launchjournal"
)

const maxHistoryResults = 100

// History returns saved local rehearsal results for this operation. Archived
// pages are bound to the lab scope, and only the pinned review and revision are
// eligible for return.
func (l Lab) History(ctx context.Context, limit int) ([]Result, error) {
	if ctx == nil {
		return nil, errors.New("history context required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	intent := l.Review.Scenario.Plan.Intent
	if l.Owner == "" || l.Operation == "" || l.Review.ID == "" || intent.Revision == "" || intent.Environment != "local" {
		return nil, errors.New("local rehearsal inputs required")
	}
	if limit <= 0 || limit > maxHistoryResults {
		limit = maxHistoryResults
	}

	state, err := launchjournal.Read(l.Dir, l.scope())
	if errors.Is(err, launchjournal.ErrNotFound) {
		return []Result{}, nil
	}
	if err != nil {
		return nil, err
	}

	type entry struct {
		result Result
		at     time.Time
		key    string
	}
	entries := make([]entry, 0)
	seenResults := make(map[[32]byte]struct{})
	seenPages := make(map[string]struct{})

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, data := range state.Results {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			var result Result
			if err := json.Unmarshal(data, &result); err != nil {
				return nil, launchjournal.ErrCorrupt
			}
			if result.OperationID != l.Operation || result.ReviewID != l.Review.ID || result.Revision != intent.Revision {
				continue
			}
			canonical, err := json.Marshal(result)
			if err != nil {
				return nil, err
			}
			identity := sha256.Sum256(canonical)
			if _, ok := seenResults[identity]; ok {
				continue
			}
			observedAt, err := time.Parse(time.RFC3339Nano, result.UpdatedAt)
			if err != nil {
				return nil, fmt.Errorf("%w: invalid rehearsal timestamp", launchjournal.ErrCorrupt)
			}
			seenResults[identity] = struct{}{}
			entries = append(entries, entry{result: result, at: observedAt, key: string(canonical)})
		}

		if state.Previous == "" {
			break
		}
		previous := state.Previous
		if !strings.HasPrefix(previous, "page-") || len(previous) != 61 {
			return nil, launchjournal.ErrCorrupt
		}
		if _, ok := seenPages[previous]; ok {
			return nil, launchjournal.ErrCorrupt
		}
		seenPages[previous] = struct{}{}
		page, err := launchjournal.Read(l.Dir, previous)
		if err != nil {
			return nil, fmt.Errorf("cannot verify prior rehearsal page: %w", err)
		}
		id, err := pageID(l.scope(), page)
		if err != nil || id != previous {
			return nil, launchjournal.ErrCorrupt
		}
		state = page
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].at.Equal(entries[j].at) {
			return entries[i].key < entries[j].key
		}
		return entries[i].at.After(entries[j].at)
	})
	if len(entries) > limit {
		entries = entries[:limit]
	}
	results := make([]Result, len(entries))
	for i := range entries {
		results[i] = entries[i].result
	}
	return results, nil
}
