package launchrun

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"norn/v2/api/internal/launchjournal"
)

// Pages are immutable snapshots of already-committed state. They are written
// before moving the head, so a crash can only leave an unreferenced snapshot.
func pageID(scope string, s launchjournal.State) (string, error) {
	data, err := json.Marshal(s)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("page-%x", sha256.Sum256(append([]byte(scope+"\x00"), data...)))[:61], nil
}

func (l Lab) lookup(ctx context.Context, s launchjournal.State, key string) (Result, bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return Result{}, false, err
		}
		k := key
		if k == "" {
			k = s.Latest[l.Operation]
		}
		if _, ok := s.Results[k]; ok || k != "" && key == "" {
			result, err := l.result(s, k)
			return result, true, err
		}
		if s.Previous == "" {
			return Result{}, false, nil
		}
		prev := s.Previous
		if !strings.HasPrefix(prev, "page-") || len(prev) != 61 {
			return Result{}, false, launchjournal.ErrCorrupt
		}
		page, err := launchjournal.Read(l.Dir, prev)
		if err != nil {
			return Result{}, false, fmt.Errorf("cannot verify prior rehearsal page: %w", err)
		}
		id, err := pageID(l.scope(), page)
		if err != nil || id != prev {
			return Result{}, false, launchjournal.ErrCorrupt
		}
		s = page
	}
}

func (l Lab) rotate(ctx context.Context, s *launchjournal.State) error {
	size := 0
	for _, data := range s.Results {
		size += len(data)
	}
	if len(s.Results) < 128 && size < 512<<10 {
		return nil
	}
	id, err := pageID(l.scope(), *s)
	if err != nil {
		return err
	}
	if err = launchjournal.Update(ctx, l.Dir, id, func(page *launchjournal.State) error {
		*page = *s
		return nil
	}); err != nil {
		return err
	}
	retained := make(map[string]json.RawMessage)
	// Retain exactly one verified checkpoint for recovery. Older operation
	// lookups must still follow Previous instead of shadowing their latest run.
	if s.ActiveOperation != "" {
		for key, b := range s.Results {
			var r Result
			if json.Unmarshal(b, &r) != nil {
				return launchjournal.ErrCorrupt
			}
			if r.Status == "verified" && r.OperationID == s.ActiveOperation && r.ActiveRevision == s.ActiveRevision && r.Revision == s.ActiveRevision {
				retained[key] = b
				break
			}
		}
		if len(retained) == 0 {
			return errors.New("cannot rotate without a verified recovery checkpoint")
		}
	}
	s.Previous = id
	s.Results = retained
	s.Latest = make(map[string]string)
	return nil
}
