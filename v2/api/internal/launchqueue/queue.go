// Package launchqueue accepts one narrowly-scoped guided launch into a
// dedicated local operation store. It records durable intent only; no worker
// is connected and this package never executes the accepted operation.
package launchqueue

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/model"
	"norn/v2/api/pipeline"
	"norn/v2/api/saga"
	"norn/v2/api/store"
)

const (
	localAuthority = "norn-guided-launch-local-lab/v1"
	demoApp        = "orders"
	demoSource     = "https://github.com/example/norn-demo.git"
	maxKeyBytes    = 200
)

var (
	artifactPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// Queue validates the deliberately small offline demo contract and records an
// app.deploy through the existing pipeline acceptance boundary. Calling Queue
// is the separate execution authorization: a rehearsed approval receipt alone
// is never consumed by a worker or converted into an accepted operation.
func Queue(ctx context.Context, dir string, review launchreview.Review, receipt launchapproval.Receipt, artifact, key string) (store.AcceptedOperation, error) {
	if err := ctx.Err(); err != nil {
		return store.AcceptedOperation{}, err
	}
	spec, err := validate(review, receipt, artifact, key)
	if err != nil {
		return store.AcceptedOperation{}, err
	}
	operationStore, err := newDiskStore(dir)
	if err != nil {
		return store.AcceptedOperation{}, fmt.Errorf("open guided launch operation store: %w", err)
	}
	request := pipeline.EnqueueRequest{
		Authority: localAuthority,
		Actor: store.OperationActor{
			Issuer:  localAuthority + "/requester",
			Subject: receipt.Requester,
		},
		Key: key,
		Audit: store.AcceptanceAuditContext{
			RequestReceiptID: receipt.OperationID,
			RequestID:        review.ID,
			Source:           "guided-launch-explicit-execution",
		},
		Semantics: map[string]interface{}{
			"action":               "guided-launch.execute",
			"reviewId":             review.ID,
			"reviewDigest":         review.Digest,
			"rehearsalOperationId": receipt.OperationID,
			"requester":            receipt.Requester,
			"decider":              receipt.Decider,
			"source":               review.Scenario.Plan.Intent.Source,
			"revision":             review.Scenario.Plan.Intent.Revision,
			"artifact":             artifact,
		},
	}
	p := pipeline.Pipeline{
		AppsDir:        dir,
		DB:             &store.DB{},
		SagaStore:      saga.DiscardStore{},
		OperationStore: operationStore,
	}
	return p.QueueReleaseDeployment(ctx, spec, review.Scenario.Plan.Intent.Revision, artifact, "local", nil, request)
}

// Load returns a previously accepted operation after checking the complete
// record, request fingerprint, acceptance envelope, and local signature.
func Load(dir, id string) (store.AcceptedOperation, error) {
	operationStore, err := newDiskStore(dir)
	if err != nil {
		return store.AcceptedOperation{}, fmt.Errorf("open guided launch operation store: %w", err)
	}
	return operationStore.load(context.Background(), id)
}

func validate(review launchreview.Review, receipt launchapproval.Receipt, artifact, key string) (*model.InfraSpec, error) {
	if review.ID == "" || receipt.ReviewID != review.ID || receipt.Digest != review.Digest {
		return nil, errors.New("guided launch receipt does not match the reviewed plan")
	}
	wantDigest, err := digestReview(review)
	if err != nil || subtle.ConstantTimeCompare([]byte(wantDigest), []byte(review.Digest)) != 1 {
		return nil, errors.New("guided launch review digest is invalid")
	}
	if receipt.Status != "rehearsed" || strings.TrimSpace(receipt.OperationID) == "" {
		return nil, errors.New("guided launch receipt is not rehearsed")
	}
	if strings.TrimSpace(receipt.Requester) == "" || strings.TrimSpace(receipt.Decider) == "" || receipt.Requester == receipt.Decider {
		return nil, errors.New("guided launch receipt requires an independent decider")
	}
	if len(key) == 0 || len(key) > maxKeyBytes || strings.TrimSpace(key) != key {
		return nil, errors.New("guided launch execution key is invalid")
	}
	if !artifactPattern.MatchString(artifact) {
		return nil, errors.New("guided launch artifact must be a lowercase sha256 digest")
	}
	plan := review.Scenario.Plan
	if review.Scenario.Version != launchcontract.Version || plan.Intent.Name != demoApp || plan.Intent.Source != demoSource || plan.Intent.Environment != "local" || !revisionPattern.MatchString(plan.Intent.Revision) {
		return nil, errors.New("guided launch review is outside the controlled local demo")
	}
	if err := validateWorkloads(plan.Intent.Workloads); err != nil {
		return nil, err
	}
	if len(plan.SecretKeys) != 0 || len(review.Scenario.Discovery.SecretKeys) != 0 || len(review.Scenario.Checks.AvailableKeys) != 0 {
		return nil, errors.New("guided launch demo must not contain secret keys or values")
	}
	spec, err := model.ParseInfraSpecDocument([]byte(plan.SpecYAML))
	if err != nil {
		return nil, fmt.Errorf("parse guided launch spec: %w", err)
	}
	if spec.Deploy || spec.App != demoApp || spec.Repo == nil || spec.Repo.URL != demoSource || spec.Repo.Branch != plan.Intent.Revision || spec.Repo.AutoDeploy {
		return nil, errors.New("guided launch spec must be disabled and pinned to the reviewed source")
	}
	if len(spec.Secrets) != 0 || len(spec.Env) != 0 {
		return nil, errors.New("guided launch spec must not contain secret keys or values")
	}
	if len(spec.Processes) != len(plan.Intent.Workloads) {
		return nil, errors.New("guided launch spec does not match the reviewed workloads")
	}
	for _, workload := range plan.Intent.Workloads {
		process, ok := spec.Processes[workload.Name]
		if !ok || process.Port != workload.Port || len(process.Env) != 0 || process.NomadVariables != nil {
			return nil, errors.New("guided launch spec does not match the reviewed workloads or contains secret values")
		}
	}
	if result := model.ValidateSpec(spec); !result.Valid {
		return nil, errors.New("guided launch spec is invalid")
	}
	return spec, nil
}

func validateWorkloads(workloads []launchcontract.Workload) error {
	if len(workloads) < 1 || len(workloads) > 2 {
		return errors.New("guided launch demo permits one endpoint, one worker or both")
	}
	roles := make([]string, 0, len(workloads))
	names := make(map[string]struct{}, len(workloads))
	for _, workload := range workloads {
		if strings.TrimSpace(workload.Name) == "" {
			return errors.New("guided launch workload name is empty")
		}
		if _, exists := names[workload.Name]; exists {
			return errors.New("guided launch workload names must be unique")
		}
		names[workload.Name] = struct{}{}
		if workload.Kind != "endpoint" && workload.Kind != "worker" {
			return errors.New("guided launch demo permits one endpoint, one worker or both")
		}
		if (workload.Kind == "endpoint" && workload.Port <= 0) || (workload.Kind == "worker" && workload.Port != 0) {
			return errors.New("guided launch workload role is invalid")
		}
		roles = append(roles, workload.Kind)
	}
	slices.Sort(roles)
	if len(roles) == 2 && !slices.Equal(roles, []string{"endpoint", "worker"}) {
		return errors.New("guided launch demo permits one endpoint, one worker or both")
	}
	return nil
}

func digestReview(review launchreview.Review) (string, error) {
	payload := struct {
		Scenario   launchcontract.Scenario `json:"scenario"`
		Candidates []string                `json:"candidates"`
	}{review.Scenario, review.Candidates}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

func cleanDir(dir string) (string, error) {
	if dir == "" || strings.TrimSpace(dir) != dir {
		return "", errors.New("guided launch operation directory is invalid")
	}
	clean := filepath.Clean(dir)
	if clean == "." {
		return "", errors.New("guided launch operation directory is invalid")
	}
	info, err := os.Lstat(clean)
	if err == nil && !info.IsDir() {
		return "", errors.New("guided launch operation path is not a directory")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return clean, nil
}
