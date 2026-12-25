// Package launchpreflight persists local guided-launch rehearsals without
// submitting work to the deployment pipeline.
package launchpreflight

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreadiness"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/model"
	"norn/v2/api/pipeline"
	"norn/v2/api/store"
)

const (
	recordVersion = "norn.launch-rehearsal/v1"
	maxRecordSize = 2 << 20
)

var (
	reviewIDPattern    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	digestPattern      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	revisionPattern    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	operationIDPattern = regexp.MustCompile(`^launch-rehearsal-[0-9a-f]{32}$`)
)

type operationRecord struct {
	Version      string                  `json:"version"`
	OperationID  string                  `json:"operationId"`
	ReviewID     string                  `json:"reviewId"`
	ReviewDigest string                  `json:"reviewDigest"`
	Revision     string                  `json:"revision"`
	Actor        string                  `json:"actor"`
	UpdatedAt    string                  `json:"updatedAt"`
	Review       launchreview.Review     `json:"review"`
	SpecDigest   string                  `json:"specDigest"`
	Preflight    pipeline.EnqueueRequest `json:"preflight"`
}

// Rehearse validates and durably records a local dry-run. It never submits an
// operation to Pipeline or performs any build, runner, deployment, or network
// effect.
func Rehearse(ctx context.Context, dir string, review launchreview.Review, actor string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if actor == "" || strings.TrimSpace(actor) != actor || len(actor) > 512 || containsControl(actor) {
		return "", errors.New("launch rehearsal actor is invalid")
	}

	_, specDigest, err := validateReview(review)
	if err != nil {
		return "", err
	}
	operationID := operationID(review.ID, review.Digest)
	record := operationRecord{
		Version:      recordVersion,
		OperationID:  operationID,
		ReviewID:     review.ID,
		ReviewDigest: review.Digest,
		Revision:     review.Scenario.Plan.Intent.Revision,
		Actor:        actor,
		UpdatedAt:    time.Now().UTC().Format(time.RFC3339Nano),
		Review:       review,
		SpecDigest:   specDigest,
		Preflight:    preflightRequest(review, actor, specDigest),
	}

	if err := persist(ctx, dir, record); err != nil {
		return "", err
	}
	return operationID, nil
}

// Load returns the immutable review bound to a previously recorded local
// rehearsal. The complete receipt is integrity-checked before it is returned.
func Load(dir, operationID string) (launchreview.Review, error) {
	if !operationIDPattern.MatchString(operationID) {
		return launchreview.Review{}, errors.New("invalid launch rehearsal operation ID")
	}
	record, err := readRecord(filepath.Join(dir, "operations", operationID+".json"))
	if err != nil {
		return launchreview.Review{}, err
	}
	if err := validateRecord(record); err != nil {
		return launchreview.Review{}, err
	}
	reviewRecord, err := readRecord(filepath.Join(dir, "reviews", record.ReviewID+".json"))
	if err != nil {
		return launchreview.Review{}, fmt.Errorf("read launch rehearsal review receipt: %w", err)
	}
	if err := validateRecord(reviewRecord); err != nil {
		return launchreview.Review{}, fmt.Errorf("stored launch rehearsal review receipt is invalid: %w", err)
	}
	if !recordsEqual(record, reviewRecord) {
		return launchreview.Review{}, errors.New("launch rehearsal receipts are inconsistent")
	}
	return record.Review, nil
}

func validateReview(review launchreview.Review) (*model.InfraSpec, string, error) {
	if !reviewIDPattern.MatchString(review.ID) || !digestPattern.MatchString(review.Digest) {
		return nil, "", errors.New("launch review identity is invalid")
	}
	digest, err := reviewDigest(review)
	if err != nil || digest != review.Digest {
		return nil, "", errors.New("launch review digest does not match its contents")
	}
	scenario := review.Scenario
	if scenario.Version != launchcontract.Version {
		return nil, "", errors.New("launch review contract version is invalid")
	}
	if scenario.Plan.Intent.Environment != "local" {
		return nil, "", errors.New("launch rehearsal requires the local environment")
	}
	revision := scenario.Plan.Intent.Revision
	if !revisionPattern.MatchString(revision) || scenario.Checks.Revision != revision {
		return nil, "", errors.New("launch rehearsal requires one exact lowercase revision")
	}
	readiness := launchreadiness.Evaluate(scenario.Plan, scenario.Checks)
	if scenario.Readiness.Status != "ready" || readiness.Status != "ready" {
		return nil, "", errors.New("launch review is not ready for local rehearsal")
	}

	spec, err := model.ParseInfraSpecDocument([]byte(scenario.Plan.SpecYAML))
	if err != nil {
		return nil, "", fmt.Errorf("parse launch rehearsal InfraSpec: %w", err)
	}
	if err := validateSpec(spec, scenario.Plan); err != nil {
		return nil, "", err
	}
	specDigest, err := model.InfraSpecDigest(spec)
	if err != nil {
		return nil, "", fmt.Errorf("digest launch rehearsal InfraSpec: %w", err)
	}
	return spec, specDigest, nil
}

func validateSpec(spec *model.InfraSpec, plan launchcontract.Plan) error {
	if spec.Deploy {
		return errors.New("launch rehearsal InfraSpec must remain deployment-disabled")
	}
	if spec.App != plan.Intent.Name || spec.Repo == nil || spec.Repo.URL != plan.Intent.Source || spec.Repo.Branch != plan.Intent.Revision || spec.Repo.AutoDeploy {
		return errors.New("launch rehearsal InfraSpec does not match the reviewed source")
	}
	if len(spec.Processes) != len(plan.Intent.Workloads) || !slices.Equal(sortedUnique(spec.Secrets), sortedUnique(plan.SecretKeys)) {
		return errors.New("launch rehearsal InfraSpec does not match the reviewed plan")
	}
	dockerfiles := map[string]struct{}{}
	for _, workload := range plan.Intent.Workloads {
		process, ok := spec.Processes[workload.Name]
		if !ok || process.Port != workload.Port {
			return errors.New("launch rehearsal InfraSpec does not match the reviewed workloads")
		}
		if workload.Dockerfile != "" {
			dockerfiles[workload.Dockerfile] = struct{}{}
		}
	}
	if len(dockerfiles) > 1 {
		return errors.New("launch rehearsal plan has mismatched Dockerfiles")
	}
	for dockerfile := range dockerfiles {
		if spec.Build == nil || spec.Build.Dockerfile != dockerfile {
			return errors.New("launch rehearsal InfraSpec does not match the reviewed build")
		}
	}
	if len(dockerfiles) == 0 && spec.Build != nil && spec.Build.Dockerfile != "" {
		return errors.New("launch rehearsal InfraSpec contains an unreviewed build")
	}
	if validation := model.ValidateSpecWithOptions(spec, model.ValidationOptions{NetworkMode: "local"}); !validation.Valid {
		return errors.New("launch rehearsal InfraSpec is invalid for local preflight")
	}
	return nil
}

func preflightRequest(review launchreview.Review, actor, specDigest string) pipeline.EnqueueRequest {
	return pipeline.EnqueueRequest{
		Authority: "local-launch-rehearsal",
		Actor:     store.OperationActor{Issuer: "local-launch-rehearsal", Subject: actor},
		Key:       review.ID + ":" + review.Digest,
		Audit:     store.AcceptanceAuditContext{Source: "guided-launch-local-rehearsal"},
		Semantics: map[string]interface{}{
			"mode":          "dry-run",
			"environment":   "local",
			"reviewId":      review.ID,
			"reviewDigest":  review.Digest,
			"revision":      review.Scenario.Plan.Intent.Revision,
			"specDigest":    specDigest,
			"deployEnabled": false,
		},
	}
}

func persist(ctx context.Context, dir string, record operationRecord) error {
	root, reviewsDir, operationsDir, err := ensureDirectories(dir)
	if err != nil {
		return err
	}
	indexPath := filepath.Join(reviewsDir, record.ReviewID+".json")
	operationPath := filepath.Join(operationsDir, record.OperationID+".json")
	reviewRecord, reviewExists, err := readExistingRecord(indexPath)
	if err != nil {
		return err
	}
	storedOperation, operationExists, err := readExistingRecord(operationPath)
	if err != nil {
		return err
	}
	if reviewExists {
		if err := sameRequest(reviewRecord, record); err != nil {
			return err
		}
	}
	if operationExists {
		if err := sameRequest(storedOperation, record); err != nil {
			return err
		}
	}
	if reviewExists && operationExists {
		if !recordsEqual(reviewRecord, storedOperation) {
			return errors.New("launch rehearsal receipts are inconsistent")
		}
		if err := syncDir(reviewsDir); err != nil {
			return err
		}
		return syncDir(operationsDir)
	}
	if reviewExists {
		return ensureRecordLink(operationsDir, operationPath, indexPath, reviewRecord)
	}
	if operationExists {
		return ensureRecordLink(reviewsDir, indexPath, operationPath, storedOperation)
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	encoded, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("marshal launch rehearsal: %w", err)
	}
	if len(encoded) > maxRecordSize {
		return errors.New("launch rehearsal exceeds storage limit")
	}
	temp, err := os.CreateTemp(root, ".launch-rehearsal-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if _, err := temp.Write(encoded); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Link(tempPath, indexPath); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		existing, readErr := readRecord(indexPath)
		if readErr != nil {
			return readErr
		}
		if err := sameRequest(existing, record); err != nil {
			return err
		}
		return ensureRecordLink(operationsDir, operationPath, indexPath, existing)
	}
	if err := syncDir(reviewsDir); err != nil {
		return err
	}
	if err := ensureRecordLink(operationsDir, operationPath, indexPath, record); err != nil {
		return err
	}
	return nil
}

func readExistingRecord(path string) (operationRecord, bool, error) {
	record, err := readRecord(path)
	if err == nil {
		return record, true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return operationRecord{}, false, nil
	}
	return operationRecord{}, false, err
}

func sameRequest(existing, requested operationRecord) error {
	if err := validateRecord(existing); err != nil {
		return fmt.Errorf("stored launch rehearsal is invalid: %w", err)
	}
	if existing.ReviewID != requested.ReviewID || existing.ReviewDigest != requested.ReviewDigest || existing.Actor != requested.Actor || existing.OperationID != requested.OperationID {
		return errors.New("launch rehearsal conflict for review ID")
	}
	return nil
}

func ensureRecordLink(dir, path, source string, sourceRecord operationRecord) error {
	if err := os.Link(source, path); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		existing, readErr := readRecord(path)
		if readErr != nil {
			return readErr
		}
		if !recordsEqual(existing, sourceRecord) {
			return errors.New("launch rehearsal receipts are inconsistent")
		}
	}
	return syncDir(dir)
}

func recordsEqual(left, right operationRecord) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && string(leftJSON) == string(rightJSON)
}

func validateRecord(record operationRecord) error {
	if record.Version != recordVersion || record.ReviewID != record.Review.ID || record.ReviewDigest != record.Review.Digest || record.OperationID != operationID(record.ReviewID, record.ReviewDigest) {
		return errors.New("invalid launch rehearsal record identity")
	}
	if record.Actor == "" || strings.TrimSpace(record.Actor) != record.Actor || containsControl(record.Actor) {
		return errors.New("invalid launch rehearsal actor")
	}
	if _, err := time.Parse(time.RFC3339Nano, record.UpdatedAt); err != nil {
		return errors.New("invalid launch rehearsal timestamp")
	}
	_, specDigest, err := validateReview(record.Review)
	if err != nil {
		return err
	}
	if record.Revision != record.Review.Scenario.Plan.Intent.Revision || record.SpecDigest != specDigest {
		return errors.New("launch rehearsal plan snapshot does not match its review")
	}
	expected := preflightRequest(record.Review, record.Actor, specDigest)
	if !enqueueRequestsEqual(record.Preflight, expected) {
		return errors.New("launch rehearsal preflight semantics do not match its review")
	}
	return nil
}

func enqueueRequestsEqual(left, right pipeline.EnqueueRequest) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && string(leftJSON) == string(rightJSON)
}

func readRecord(path string) (operationRecord, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return operationRecord{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxRecordSize {
		return operationRecord{}, errors.New("invalid launch rehearsal file")
	}
	file, err := os.Open(path)
	if err != nil {
		return operationRecord{}, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, maxRecordSize+1))
	decoder.DisallowUnknownFields()
	var record operationRecord
	if err := decoder.Decode(&record); err != nil {
		return operationRecord{}, err
	}
	var extra interface{}
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return operationRecord{}, errors.New("invalid launch rehearsal JSON")
	}
	return record, nil
}

func ensureDirectories(dir string) (string, string, string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", "", "", errors.New("launch rehearsal directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", "", err
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return "", "", "", err
	}
	if err := requireDirectory(root); err != nil {
		return "", "", "", err
	}
	reviewsDir := filepath.Join(root, "reviews")
	operationsDir := filepath.Join(root, "operations")
	for _, child := range []string{reviewsDir, operationsDir} {
		if err := os.Mkdir(child, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", "", "", err
		}
		if err := requireDirectory(child); err != nil {
			return "", "", "", err
		}
	}
	if err := syncDir(root); err != nil {
		return "", "", "", err
	}
	return root, reviewsDir, operationsDir, nil
}

func requireDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid launch rehearsal directory")
	}
	return nil
}

func reviewDigest(review launchreview.Review) (string, error) {
	payload := struct {
		Scenario   launchcontract.Scenario `json:"scenario"`
		Candidates []string                `json:"candidates"`
	}{review.Scenario, review.Candidates}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func operationID(reviewID, digest string) string {
	sum := sha256.Sum256([]byte(recordVersion + "\x00" + reviewID + "\x00" + digest))
	return "launch-rehearsal-" + hex.EncodeToString(sum[:16])
}

func sortedUnique(values []string) []string {
	result := slices.Clone(values)
	slices.Sort(result)
	return slices.Compact(result)
}

func containsControl(value string) bool {
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return true
		}
	}
	return false
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
