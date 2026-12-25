// Package launchadmission checks whether a reviewed local rehearsal is safe to
// hand to the separately authorized disposable-lab executor. It performs no
// execution or external I/O.
package launchadmission

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/model"
)

const (
	demoApp             = "orders"
	demoSource          = "https://github.com/example/norn-demo.git"
	minimumFreeBytes    = 256 << 20
	minimumFreeMemory   = 128 << 20
	maximumInventoryAge = 2 * time.Minute
)

var (
	digestPattern   = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	keyPattern      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Input contains only the immutable review bindings, explicit execution gate,
// and current disposable-guest inventory needed for admission.
type Input struct {
	Review          launchreview.Review
	Receipt         launchapproval.Receipt
	Revision        string
	Source          string
	App             string
	Actor           string
	Digest          string
	LocalExecution  bool
	AvailableKeys   []string
	FreeBytes       uint64
	FreeMemoryBytes uint64
	ObservedAt      time.Time
}

// Check fails closed unless in is exactly bound to a rehearsed, reviewed demo
// and has a separate authorization for execution in the disposable local lab.
func Check(in Input, now time.Time) error {
	if !in.LocalExecution {
		return errors.New("local lab execution is not explicitly authorized")
	}
	if err := checkReviewBinding(in); err != nil {
		return err
	}
	if err := checkReviewedSpec(in.Review.Scenario.Plan); err != nil {
		return err
	}
	if hasHold(in.Review.Scenario) {
		return errors.New("launch review contains a hold")
	}
	if in.ObservedAt.IsZero() || now.IsZero() || in.ObservedAt.After(now) || now.Sub(in.ObservedAt) >= maximumInventoryAge {
		return errors.New("disposable guest inventory is missing or stale")
	}
	if in.FreeBytes < minimumFreeBytes {
		return errors.New("disposable guest has insufficient free storage")
	}
	if in.FreeMemoryBytes < minimumFreeMemory {
		return errors.New("disposable guest has insufficient free memory")
	}
	if !keysAvailable(in.Review.Scenario.Plan.SecretKeys, in.AvailableKeys) {
		return errors.New("required secret key names are unavailable")
	}
	return nil
}

func checkReviewBinding(in Input) error {
	plan := in.Review.Scenario.Plan
	if in.Review.ID == "" || !digestPattern.MatchString(in.Review.Digest) || reviewDigest(in.Review) != in.Review.Digest {
		return errors.New("launch review digest is invalid")
	}
	if in.Receipt.Status != "rehearsed" || in.Receipt.ReviewID != in.Review.ID || in.Receipt.Digest != in.Review.Digest ||
		in.Receipt.Requester != in.Actor || in.Receipt.Decider == "" || in.Receipt.Decider == in.Actor || strings.TrimSpace(in.Receipt.OperationID) == "" {
		return errors.New("independent rehearsed approval does not match the launch review")
	}
	if in.Review.Scenario.Version != launchcontract.Version || plan.Intent.Environment != "local" {
		return errors.New("launch review is not for the local lab")
	}
	if !revisionPattern.MatchString(in.Revision) || in.Revision != plan.Intent.Revision || in.Review.Scenario.Checks.Revision != in.Revision {
		return errors.New("launch revision does not match the exact reviewed revision")
	}
	if in.App != demoApp || in.App != plan.Intent.Name {
		return errors.New("launch app does not match the controlled demo")
	}
	if in.Source != demoSource || in.Source != plan.Intent.Source {
		return errors.New("launch source does not match the controlled demo")
	}
	if in.Actor == "" || len(in.Actor) > 512 || strings.TrimSpace(in.Actor) != in.Actor || containsControl(in.Actor) {
		return errors.New("launch actor is invalid")
	}
	if !digestPattern.MatchString(in.Digest) {
		return errors.New("launch artifact digest is invalid")
	}
	return nil
}

func containsControl(value string) bool {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func checkReviewedSpec(plan launchcontract.Plan) error {
	if len(plan.Intent.Workloads) < 1 || len(plan.Intent.Workloads) > 2 {
		return errors.New("launch review must contain the expected endpoint and worker workloads")
	}
	spec, err := model.ParseInfraSpecDocument([]byte(plan.SpecYAML))
	if err != nil || spec.Deploy || spec.App != plan.Intent.Name || spec.Repo == nil || spec.Repo.AutoDeploy ||
		spec.Repo.URL != plan.Intent.Source || spec.Repo.Branch != plan.Intent.Revision || len(spec.Processes) != len(plan.Intent.Workloads) {
		return errors.New("reviewed launch specification is invalid or execution-enabled")
	}

	kinds := map[string]int{}
	seen := map[string]bool{}
	dockerfiles := map[string]bool{}
	for _, workload := range plan.Intent.Workloads {
		if workload.Name == "" || seen[workload.Name] {
			return errors.New("reviewed launch workloads are invalid")
		}
		seen[workload.Name] = true
		process, ok := spec.Processes[workload.Name]
		if !ok || process.Port != workload.Port {
			return errors.New("reviewed launch specification does not match its workloads")
		}
		switch workload.Kind {
		case "endpoint":
			if workload.Port < 1 || workload.Port > 65535 {
				return errors.New("reviewed launch endpoint is invalid")
			}
		case "worker":
			if workload.Port != 0 {
				return errors.New("reviewed launch worker is invalid")
			}
		default:
			return errors.New("reviewed launch workload role is invalid")
		}
		kinds[workload.Kind]++
		if workload.Dockerfile != "" {
			dockerfiles[workload.Dockerfile] = true
		}
	}
	if kinds["endpoint"] > 1 || kinds["worker"] > 1 {
		return errors.New("launch review allows at most one endpoint and one worker")
	}
	if len(dockerfiles) > 1 {
		return errors.New("reviewed launch workloads have inconsistent builds")
	}
	for dockerfile := range dockerfiles {
		if spec.Build == nil || spec.Build.Dockerfile != dockerfile {
			return errors.New("reviewed launch build does not match its workloads")
		}
	}
	if len(dockerfiles) == 0 && spec.Build != nil && spec.Build.Dockerfile != "" {
		return errors.New("reviewed launch specification contains an unreviewed build")
	}
	if !sameKeys(spec.Secrets, plan.SecretKeys) {
		return errors.New("reviewed launch specification does not match required key names")
	}
	return nil
}

func hasHold(s launchcontract.Scenario) bool {
	for _, findings := range [][]launchcontract.Finding{s.Discovery.Findings, s.Plan.Findings, s.Readiness.Findings, s.Verification.Findings} {
		for _, finding := range findings {
			if finding.Severity == "block" {
				return true
			}
		}
	}
	// Pre-execution reviews have no runtime observations. Their verification
	// status is unknown until a candidate actually runs.
	return s.Readiness.Status != "ready" || (s.Verification.Status != "unknown" && s.Verification.Status != "verified")
}

func keysAvailable(required, available []string) bool {
	set := make(map[string]bool, len(available))
	for _, key := range available {
		if !keyPattern.MatchString(key) {
			return false
		}
		set[key] = true
	}
	for _, key := range required {
		if !keyPattern.MatchString(key) || !set[key] {
			return false
		}
	}
	return true
}

func sameKeys(a, b []string) bool {
	a = slices.Clone(a)
	b = slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

func reviewDigest(review launchreview.Review) string {
	payload := struct {
		Scenario   launchcontract.Scenario `json:"scenario"`
		Candidates []string                `json:"candidates"`
	}{review.Scenario, review.Candidates}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:])
}
