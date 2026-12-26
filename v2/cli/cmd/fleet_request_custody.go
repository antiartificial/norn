package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type lifecycleRequestCustody struct {
	SchemaVersion  string `json:"schemaVersion"`
	Authority      string `json:"authority"`
	TargetID       string `json:"targetId"`
	Action         string `json:"action"`
	SourceCommit   string `json:"sourceCommit"`
	IdempotencyKey string `json:"idempotencyKey"`
	ActorSHA256    string `json:"actorSha256"`
}

func (v lifecycleRequestCustody) valid() bool {
	if v.SchemaVersion != "norn.cli-lifecycle-request/v1" || v.Authority == "" || !fleetLifecycleTargetID.MatchString(v.TargetID) || !fleetLifecycleSourceCommit.MatchString(v.SourceCommit) || v.IdempotencyKey == "" || len(v.IdempotencyKey) > 200 || strings.TrimSpace(v.IdempotencyKey) != v.IdempotencyKey || len(v.ActorSHA256) != 64 || strings.Trim(v.ActorSHA256, "0123456789abcdef") != "" {
		return false
	}
	authority, err := url.Parse(v.Authority)
	if err != nil || (authority.Scheme != "https" && authority.Scheme != "http") || authority.Host == "" || authority.User != nil || authority.RawQuery != "" || authority.ForceQuery || authority.Fragment != "" {
		return false
	}
	switch v.Action {
	case "install", "change", "refresh", "teardown", "reconcile_external_removal":
		return true
	}
	return false
}

func readLifecycleRequestCustody(path string) (lifecycleRequestCustody, error) {
	var value lifecycleRequestCustody
	raw, err := readPrivateRetryFile(path)
	if err != nil {
		return value, err
	}
	if err := json.Unmarshal(raw, &value); err != nil || !value.valid() {
		return value, fmt.Errorf("retry file is invalid")
	}
	canonical, err := json.Marshal(value)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) {
		return value, fmt.Errorf("retry file is not canonical")
	}
	return value, nil
}

func readPrivateRetryFile(path string) ([]byte, error) {
	pre, err := os.Lstat(path)
	if err != nil || !pre.Mode().IsRegular() || pre.Mode().Perm() != 0o600 {
		return nil, fmt.Errorf("retry file must be a private regular mode-0600 file")
	}
	st, ok := pre.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Geteuid()) || st.Nlink != 1 || pre.Size() < 1 || pre.Size() > 4096 {
		return nil, fmt.Errorf("retry file ownership, links or size differs")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open retry file: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var opened syscall.Stat_t
	if err := syscall.Fstat(fd, &opened); err != nil || opened.Dev != st.Dev || opened.Ino != st.Ino || opened.Uid != uint32(os.Geteuid()) || opened.Nlink != 1 || opened.Mode&syscall.S_IFMT != syscall.S_IFREG || opened.Mode&0o777 != 0o600 || opened.Size != pre.Size() {
		return nil, fmt.Errorf("retry file changed during inspection")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || len(raw) != int(pre.Size()) {
		return nil, fmt.Errorf("retry file could not be read")
	}
	return raw, nil
}

func createLifecycleRequestCustody(path string, value lifecycleRequestCustody) error {
	if !value.valid() {
		return fmt.Errorf("invalid retry file binding")
	}
	return createPrivateRetryFile(path, value)
}

func createPrivateRetryFile(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create retry file: %w", err)
	}
	defer f.Close()
	if n, err := f.Write(append(raw, '\n')); err != nil || n != len(raw)+1 {
		return fmt.Errorf("retry file write was not confirmed")
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("retry file sync: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("retry file close: %w", err)
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("open retry directory: %w", err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("retry directory sync: %w", err)
	}
	return nil
}
