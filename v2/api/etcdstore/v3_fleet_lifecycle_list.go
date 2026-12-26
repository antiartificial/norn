package etcdstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
)

// LifecycleDirectoryEntry is an immutable locator, not a current execution state.
// Callers must reopen the operation for verified progress and evidence.
type LifecycleDirectoryEntry struct {
	ID        string          `json:"id"`
	TargetID  string          `json:"targetId"`
	Action    operator.Action `json:"action"`
	CreatedAt time.Time       `json:"createdAt"`
}

// ListFleetLifecycleIntents walks the immutable acceptance-time index and
// verifies each referenced signed intent. A cursor names the last result;
// callers can continue after concurrent insertions without skipping old rows.
func (s *V3OperationStore) ListFleetLifecycleIntents(ctx context.Context, cursor string) ([]LifecycleDirectoryEntry, string, error) {
	const kind = "fleet.lifecycle.intent"
	const limit = 50
	if s == nil || (cursor != "" && (uuid.Validate(cursor) != nil || strings.ToLower(cursor) != cursor)) {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.operationKindIndexPrefix(kind)
	start := prefix
	if cursor != "" {
		if _, err := s.GetFleetLifecycleIntent(ctx, cursor); err != nil {
			if errors.Is(err, ErrNotFound) || errors.Is(err, operator.ErrInvalid) {
				return nil, "", operator.ErrInvalid
			}
			return nil, "", err
		}
		row, _, err := s.load(ctx, cursor)
		if err != nil || row.Operation.Kind != kind || row.Operation.ID != cursor || row.Operation.StartedAt.IsZero() {
			return nil, "", operator.ErrInvalid
		}
		key := s.operationKindIndexKey(kind, row.Operation.StartedAt, cursor)
		index, err := s.kv.Get(ctx, key)
		if err != nil {
			return nil, "", err
		}
		if len(index.Kvs) != 1 || string(index.Kvs[0].Value) != cursor {
			return nil, "", operator.ErrInvalid
		}
		start = key + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(limit+1), clientv3.WithSort(clientv3.SortByKey, clientv3.SortAscend))
	if err != nil {
		return nil, "", err
	}
	more := len(rows.Kvs) > limit
	if more {
		rows.Kvs = rows.Kvs[:limit]
	}
	result := make([]LifecycleDirectoryEntry, 0, len(rows.Kvs))
	for _, item := range rows.Kvs {
		id := string(item.Value)
		op, err := s.GetFleetLifecycleIntent(ctx, id)
		if err != nil {
			return nil, "", fmt.Errorf("verify lifecycle directory entry: %w", err)
		}
		if op.CreatedAt.IsZero() || string(item.Key) != s.operationKindIndexKey(kind, op.CreatedAt, op.ID) {
			return nil, "", ErrLifecycleIntentConflict
		}
		result = append(result, LifecycleDirectoryEntry{ID: op.ID, TargetID: op.TargetID, Action: op.Action, CreatedAt: op.CreatedAt})
	}
	next := ""
	if more {
		next = result[len(result)-1].ID
	}
	return result, next, nil
}
