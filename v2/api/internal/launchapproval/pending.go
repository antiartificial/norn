package launchapproval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

const (
	maxPendingReceipts = 100
	maxApprovalBytes   = 1 << 20
)

// ListPending returns at most 100 newest pending receipts belonging to a
// configured owner other than exclude. Invalid records are not exposed.
func ListPending(ctx context.Context, dir string, owners map[string]struct{}, exclude string) ([]Receipt, error) {
	if strings.TrimSpace(dir) == "" || len(owners) == 0 || exclude == "" {
		return nil, ErrInvalid
	}
	directory, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return []Receipt{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer directory.Close()
	info, err := directory.Stat()
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid launch approval directory")
	}
	receipts := make([]Receipt, 0, maxPendingReceipts)
	// Bound working memory, not the lifetime number of approvals.
	for {
		entries, err := directory.ReadDir(128)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			name := entry.Name()
			if filepath.Ext(name) != ".json" || len(strings.TrimSuffix(name, ".json")) != 64 {
				continue
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			receipt, err := readListedReceipt(filepath.Join(dir, name), name)
			if err != nil {
				continue
			}
			if receipt.Status != statusPending || receipt.Requester == exclude {
				continue
			}
			if _, ok := owners[receipt.Requester]; !ok {
				continue
			}
			receipts = append(receipts, receipt)
		}
		sort.Slice(receipts, func(i, j int) bool {
			left, _ := time.Parse(time.RFC3339Nano, receipts[i].UpdatedAt)
			right, _ := time.Parse(time.RFC3339Nano, receipts[j].UpdatedAt)
			if left.Equal(right) {
				return receipts[i].ReviewID < receipts[j].ReviewID
			}
			return left.After(right)
		})
		if len(receipts) > maxPendingReceipts {
			receipts = receipts[:maxPendingReceipts]
		}
	}
	return receipts, nil
}

func readListedReceipt(path, name string) (Receipt, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Receipt{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxApprovalBytes {
		return Receipt{}, errors.New("invalid launch approval file")
	}
	decoder := json.NewDecoder(io.LimitReader(file, maxApprovalBytes+1))
	decoder.DisallowUnknownFields()
	var state storedState
	if err := decoder.Decode(&state); err != nil {
		return Receipt{}, err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Receipt{}, errors.New("invalid launch approval trailing data")
	}
	if !validStoredState(state.Receipt.ReviewID, state) || name != storageName(state.Receipt.ReviewID)+".json" {
		return Receipt{}, fmt.Errorf("%w: listed approval failed validation", ErrCorrupt)
	}
	return state.Receipt, nil
}
