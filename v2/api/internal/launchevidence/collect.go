// Package launchevidence collects offline, revision-bound launch readiness
// evidence. It only inspects a local source snapshot and a trusted operator
// evidence directory; it does not contact a runtime or expose secret values.
package launchevidence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	c "norn/v2/api/internal/launchcontract"
)

const (
	EvidenceVersion = "norn.launch-readiness-evidence/v1"
	MaxEvidenceAge  = 5 * time.Minute
	maxEvidenceSize = 64 << 10
)

var (
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	scopePattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	keyPattern      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// OperatorEvidence is the non-secret record written by a trusted offline-lab
// operator. Its path and contents are both bound to the app, environment and
// exact source revision.
type OperatorEvidence struct {
	Version       string    `json:"version"`
	App           string    `json:"app"`
	Environment   string    `json:"environment"`
	Revision      string    `json:"revision"`
	ObservedAt    time.Time `json:"observedAt"`
	Capacity      string    `json:"targetCapacity"`
	Dependencies  string    `json:"dependencies"`
	Admission     string    `json:"admission"`
	AvailableKeys []string  `json:"availableKeys"`
}

// Collect returns readiness checks for an immutable local snapshot. Missing or
// stale operator evidence is an ordinary closed result, not an operational
// error. Invalid arguments, unsafe paths and malformed evidence return errors.
func Collect(ctx context.Context, root string, plan c.Plan, evidenceDir string, now time.Time) (c.Checks, error) {
	return collect(ctx, root, plan, evidenceDir, now, "")
}

// CollectSnapshot accepts only the revision returned by the server's Checkout.
// Exported snapshots intentionally have no .git directory.
func CollectSnapshot(ctx context.Context, root string, plan c.Plan, evidenceDir string, now time.Time, resolvedRevision string) (c.Checks, error) {
	if resolvedRevision == "" || resolvedRevision != plan.Intent.Revision {
		return c.Checks{}, errors.New("checkout and plan disagree")
	}
	return collect(ctx, root, plan, evidenceDir, now, resolvedRevision)
}

func collect(ctx context.Context, root string, plan c.Plan, evidenceDir string, now time.Time, snapshot string) (c.Checks, error) {
	checks := c.Checks{
		Revision: plan.Intent.Revision,
		Results: map[string]string{
			"source": "fail", "build": "fail", "capacity": "fail",
			"dependencies": "fail", "admission": "fail",
		},
		AvailableKeys: []string{},
	}
	if err := ctx.Err(); err != nil {
		return checks, err
	}
	if !revisionPattern.MatchString(plan.Intent.Revision) {
		return checks, errors.New("launch evidence requires a lowercase full Git revision")
	}
	if !scopePattern.MatchString(plan.Intent.Name) || !scopePattern.MatchString(plan.Intent.Environment) {
		return checks, errors.New("launch evidence requires safe app and environment names")
	}
	if now.IsZero() {
		return checks, errors.New("launch evidence requires a current time")
	}

	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return checks, fmt.Errorf("resolve source snapshot: %w", err)
	}
	rootAbs, err = filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return checks, fmt.Errorf("resolve source snapshot: %w", err)
	}
	evidenceAbs, err := filepath.Abs(evidenceDir)
	if err != nil {
		return checks, fmt.Errorf("resolve evidence directory: %w", err)
	}
	evidenceAbs, err = filepath.EvalSymlinks(evidenceAbs)
	if err != nil {
		return checks, fmt.Errorf("resolve evidence directory: %w", err)
	}
	if overlaps(rootAbs, evidenceAbs) {
		return checks, errors.New("operator evidence directory must be outside the source snapshot")
	}

	if snapshot != "" || inspectSource(ctx, rootAbs, plan.Intent.Revision) {
		checks.Results["source"] = "pass"
	}
	if inspectBuild(rootAbs, plan.Intent.Workloads) {
		checks.Results["build"] = "pass"
	}

	recordPath := filepath.Join(evidenceAbs, plan.Intent.Name, plan.Intent.Environment, plan.Intent.Revision+".json")
	record, found, err := readOperatorEvidence(evidenceAbs, recordPath)
	if err != nil {
		return checks, err
	}
	if !found {
		return checks, nil
	}
	if record.Version != EvidenceVersion || record.App != plan.Intent.Name ||
		record.Environment != plan.Intent.Environment || record.Revision != plan.Intent.Revision {
		return checks, nil
	}
	age := now.Sub(record.ObservedAt)
	if record.ObservedAt.IsZero() || age < 0 || age > MaxEvidenceAge {
		return checks, nil
	}
	for name, result := range map[string]string{
		"capacity": record.Capacity, "dependencies": record.Dependencies, "admission": record.Admission,
	} {
		if result != "pass" && result != "fail" {
			return checks, fmt.Errorf("operator evidence %s must be pass or fail", name)
		}
		checks.Results[name] = result
	}
	keys := slices.Clone(record.AvailableKeys)
	for _, key := range keys {
		if !keyPattern.MatchString(key) {
			return checks, errors.New("operator evidence contains an invalid available key name")
		}
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	checks.AvailableKeys = keys
	return checks, nil
}

func inspectSource(ctx context.Context, root, revision string) bool {
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return false
	}
	top, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return false
	}
	topPath, err := filepath.EvalSymlinks(strings.TrimSpace(string(top)))
	if err != nil || topPath != root {
		return false
	}
	head, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--verify", "HEAD^{commit}").Output()
	if err != nil || strings.TrimSpace(string(head)) != revision {
		return false
	}
	status, err := exec.CommandContext(ctx, "git", "-C", root, "status", "--porcelain=v1", "--untracked-files=all").Output()
	return err == nil && len(bytes.TrimSpace(status)) == 0
}

func inspectBuild(root string, workloads []c.Workload) bool {
	if len(workloads) == 0 {
		return false
	}
	for _, workload := range workloads {
		path := workload.Dockerfile
		if path == "" || filepath.IsAbs(path) || filepath.Clean(path) != path || path == "." || strings.HasPrefix(path, ".."+string(filepath.Separator)) {
			return false
		}
		candidate := filepath.Join(root, path)
		if !within(root, candidate) {
			return false
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil || !within(root, resolved) {
			return false
		}
		info, err := os.Lstat(candidate)
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	return true
}

func readOperatorEvidence(root, path string) (OperatorEvidence, bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return OperatorEvidence{}, false, nil
	}
	if err != nil {
		return OperatorEvidence{}, false, fmt.Errorf("inspect operator evidence: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxEvidenceSize {
		return OperatorEvidence{}, false, errors.New("operator evidence must be a regular file no larger than 64 KiB")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path || !within(root, resolved) {
		return OperatorEvidence{}, false, errors.New("operator evidence path must not contain symbolic links")
	}
	file, err := os.Open(path)
	if err != nil {
		return OperatorEvidence{}, false, fmt.Errorf("open operator evidence: %w", err)
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, maxEvidenceSize+1))
	decoder.DisallowUnknownFields()
	var record OperatorEvidence
	if err := decoder.Decode(&record); err != nil {
		return OperatorEvidence{}, false, fmt.Errorf("decode operator evidence: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return OperatorEvidence{}, false, errors.New("operator evidence must contain exactly one JSON value")
	}
	return record, true, nil
}

func overlaps(left, right string) bool { return within(left, right) || within(right, left) }

func within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
