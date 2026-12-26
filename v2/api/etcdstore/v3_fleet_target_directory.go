package etcdstore

import (
	"context"
	"encoding/base64"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
)

// FleetTargetDirectoryEntry is a registered identity, not an inventory or a
// current fence observation. Open the target to inspect its current state.
type FleetTargetDirectoryEntry struct {
	TargetID        string    `json:"targetId"`
	Provider        string    `json:"provider"`
	ProviderAccount string    `json:"providerAccount"`
	StateBackend    string    `json:"stateBackend"`
	Aliases         []string  `json:"aliases"`
	CreatedAt       time.Time `json:"createdAt"`
}

var fleetTargetDirectoryID = regexp.MustCompile(`^tgt_[0-9a-f]{64}$`)

func fleetTargetDirectoryCursor(revision int64, targetID string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d:%s", revision, targetID)))
}

// ListFleetTargets reads each page at the same etcd revision. The cursor is
// opaque; if that revision has been compacted the caller must restart listing.
// Canonical identities and alias ownership are checked at that revision.
func (s *V3OperationStore) ListFleetTargets(ctx context.Context, cursor string) ([]FleetTargetDirectoryEntry, string, error) {
	const limit = 50
	if s == nil || len(cursor) > 256 {
		return nil, "", operator.ErrInvalid
	}
	prefix := s.prefix + "/v3/fleet-targets/"
	start, revision := prefix, int64(0)
	if cursor != "" {
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		parts := strings.Split(string(decoded), ":")
		if err != nil || len(parts) != 2 || !fleetTargetDirectoryID.MatchString(parts[1]) {
			return nil, "", operator.ErrInvalid
		}
		revision, err = strconv.ParseInt(parts[0], 10, 64)
		if err != nil || revision <= 0 || cursor != fleetTargetDirectoryCursor(revision, parts[1]) {
			return nil, "", operator.ErrInvalid
		}
		previous, err := s.kv.Get(ctx, prefix+parts[1], clientv3.WithRev(revision))
		if err != nil {
			return nil, "", err
		}
		if len(previous.Kvs) != 1 {
			return nil, "", operator.ErrInvalid
		}
		start = prefix + parts[1] + "\x00"
	}
	options := []clientv3.OpOption{clientv3.WithRange(clientv3.GetPrefixRangeEnd(prefix)), clientv3.WithLimit(limit + 1), clientv3.WithSort(clientv3.SortByKey, clientv3.SortAscend)}
	if revision != 0 {
		options = append(options, clientv3.WithRev(revision))
	}
	rows, err := s.kv.Get(ctx, start, options...)
	if err != nil {
		return nil, "", err
	}
	if revision == 0 {
		revision = rows.Header.Revision
	}
	registry, err := s.kv.Get(ctx, s.fleetTargetRegistryKey(), clientv3.WithRev(revision))
	if err != nil {
		return nil, "", err
	}
	if len(registry.Kvs) == 0 {
		if cursor != "" || len(rows.Kvs) != 0 {
			return nil, "", fmt.Errorf("fleet target registry is missing")
		}
	} else {
		var value v3FleetTargetRegistry
		if len(registry.Kvs) != 1 || decodeV3Record(registry.Kvs[0].Value, &value) != nil || value.Generation < 1 {
			return nil, "", fmt.Errorf("fleet target registry differs")
		}
	}
	more := len(rows.Kvs) > limit
	if more {
		rows.Kvs = rows.Kvs[:limit]
	}
	result := make([]FleetTargetDirectoryEntry, 0, len(rows.Kvs))
	for _, row := range rows.Kvs {
		var target FleetTarget
		if err := decodeV3Record(row.Value, &target); err != nil {
			return nil, "", fmt.Errorf("fleet target directory record: %w", err)
		}
		identity, id, err := lifecycle.CanonicalTarget(lifecycle.TargetIdentity{Provider: target.Provider, ProviderAccount: target.ProviderAccount, StateBackend: target.StateBackend})
		if err != nil || !fleetTargetDirectoryID.MatchString(target.TargetID) || id != target.TargetID || string(row.Key) != prefix+target.TargetID ||
			identity.Provider != target.Provider || identity.ProviderAccount != target.ProviderAccount || identity.StateBackend != target.StateBackend ||
			target.CreatedAt.IsZero() || len(target.Aliases) > 128 {
			return nil, "", fmt.Errorf("fleet target directory identity differs")
		}
		seen := map[string]bool{}
		for _, alias := range target.Aliases {
			if _, _, ok := lifecycle.ParseAlias(alias); !ok || seen[alias] {
				return nil, "", fmt.Errorf("fleet target directory alias differs")
			}
			seen[alias] = true
			owner, err := s.kv.Get(ctx, s.fleetTargetAliasKey(alias), clientv3.WithRev(revision))
			if err != nil {
				return nil, "", err
			}
			if len(owner.Kvs) != 1 || string(owner.Kvs[0].Value) != target.TargetID {
				return nil, "", fmt.Errorf("fleet target directory alias owner differs")
			}
		}
		aliases := append([]string{}, target.Aliases...)
		result = append(result, FleetTargetDirectoryEntry{TargetID: target.TargetID, Provider: target.Provider, ProviderAccount: target.ProviderAccount, StateBackend: target.StateBackend, Aliases: aliases, CreatedAt: target.CreatedAt})
	}
	next := ""
	if more {
		next = fleetTargetDirectoryCursor(revision, result[len(result)-1].TargetID)
	}
	return result, next, nil
}
