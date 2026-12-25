package etcdstore

// The queue contains controller-reported returns, not terminal or readiness proof.
import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/operator"
)

func (s *V3OperationStore) ListLifecycleTerminalCandidates(ctx context.Context, cursor string) ([]LifecycleExecutionReturned, string, error) {
	if s == nil {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-lifecycle/execution-returned/"
	start := prefix
	if cursor != "" {
		if uuid.Validate(cursor) != nil {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + cursor + "\x00"
	}
	rows, err := s.kv.Get(ctx, start, clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(128))
	if err != nil {
		return nil, "", err
	}
	items := make([]LifecycleExecutionReturned, 0, len(rows.Kvs))
	last := ""
	for _, row := range rows.Kvs {
		id := strings.TrimPrefix(string(row.Key), prefix)
		if uuid.Validate(id) != nil {
			return nil, "", ErrLifecycleIntentConflict
		}
		last = id
		report, e := s.ReadLifecycleExecutionReturned(ctx, id)
		if e != nil {
			return nil, "", e
		}
		terminal, e := s.ReadReviewedLifecycleTerminal(ctx, id)
		if e == nil {
			if terminal.OperationID != id || terminal.TargetID != report.TargetID || terminal.PlanDigest != report.PlanDigest || terminal.Evidence.BindingSHA256 != report.BindingSHA256 || terminal.Evidence.WriterGeneration != report.WriterGeneration {
				return nil, "", ErrLifecycleIntentConflict
			}
			continue
		}
		if !errors.Is(e, ErrNotFound) {
			return nil, "", e
		}
		items = append(items, report)
	}
	if !rows.More {
		last = ""
	}
	return items, last, nil
}
