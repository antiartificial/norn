// Package launchrun exercises only local test doubles. A verified revision is
// a lab checkpoint, never proof of an application deployed on infrastructure.
package launchrun

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/internal/launchjournal"
	"norn/v2/api/internal/launchprobe"
	"norn/v2/api/internal/launchrecovery"
	"norn/v2/api/internal/launchreview"
)

type Result struct {
	ReviewID       string          `json:"reviewId"`
	OperationID    string          `json:"operationId"`
	Revision       string          `json:"revision"`
	Mode           string          `json:"mode"`
	Status         string          `json:"status"`
	ActiveRevision string          `json:"activeRevision"`
	Observations   []c.Observation `json:"observations"`
	Verification   c.Report        `json:"verification"`
	Events         []string        `json:"events"`
	UpdatedAt      string          `json:"updatedAt"`
}
type Lab struct {
	Dir       string
	Owner     string
	Operation string
	Review    launchreview.Review
	Load      func(string) (launchreview.Review, error)
}

func (l Lab) scope() string {
	i := l.Review.Scenario.Plan.Intent
	return fmt.Sprintf("lab-%x", sha256.Sum256([]byte(l.Owner+"\x00"+i.Name+"\x00"+i.Source)))[:44]
}
func (l Lab) result(s launchjournal.State, key string) (Result, error) {
	var r Result
	if key == "" || json.Unmarshal(s.Results[key], &r) != nil || r.ReviewID != l.Review.ID || r.OperationID != l.Operation || r.Revision != l.Review.Scenario.Plan.Intent.Revision {
		return Result{}, errors.New("no matching rehearsal")
	}
	return r, nil
}

var ErrNoRehearsal = errors.New("no saved rehearsal")

func (l Lab) Latest() (Result, error) {
	s, err := launchjournal.Read(l.Dir, l.scope())
	if errors.Is(err, launchjournal.ErrNotFound) {
		return Result{}, ErrNoRehearsal
	}
	if err != nil {
		return Result{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, found, err := l.lookup(ctx, s, "")
	if !found && err == nil {
		return Result{}, ErrNoRehearsal
	}
	return result, err
}
func (l Lab) Run(ctx context.Context, key, mode string) (Result, error) {
	var out Result
	plan := l.Review.Scenario.Plan
	if ctx == nil || l.Owner == "" || l.Operation == "" || l.Review.ID == "" || plan.Intent.Environment != "local" || l.Review.Scenario.Readiness.Status != "ready" || len(key) == 0 || len(key) > 200 {
		return out, errors.New("local rehearsal inputs required")
	}
	switch mode {
	case "healthy", "stale", "failed-canary", "failed-route", "interrupted":
	default:
		return out, errors.New("unknown mode")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(l.Operation+"\x00"+key)))
	err := launchjournal.Update(ctx, l.Dir, l.scope(), func(s *launchjournal.State) error {
		r, found, err := l.lookup(ctx, *s, hash)
		if err != nil {
			return err
		}
		if found {
			if r.Mode != mode {
				return errors.New("rehearsal key conflict")
			}
			out = r
			return nil
		}
		out = Result{ReviewID: l.Review.ID, OperationID: l.Operation, Revision: plan.Intent.Revision, Mode: mode, ActiveRevision: s.ActiveRevision, Observations: []c.Observation{}, Verification: c.Report{Status: "unknown", Findings: []c.Finding{}}, Events: []string{"Opened a local rehearsal of the pinned plan."}}

		if s.Pending != "" {
			events, err := l.verifyPending(ctx, *s)
			if err != nil {
				return err
			}
			out.Events = append(out.Events, events...)
		}
		if err := l.rotate(ctx, s); err != nil {
			return err
		}

		s.Pending = ""
		if mode == "interrupted" {
			s.Pending = l.Operation
			out.Status = "interrupted"
			out.Events = append(out.Events, "Stopped before verification. The previous checkpoint was preserved.")
		} else {
			observations, err := launchprobe.Observe(ctx, plan, mode)
			if err != nil {
				return err
			}
			decision := launchrecovery.Decide(s.ActiveRevision, plan, observations, time.Now().UTC())
			out.Observations = observations
			out.Verification = decision.Verification
			out.Status = decision.Status
			out.Events = append(out.Events, decision.Events...)
			switch decision.Status {
			case "verified":
				if decision.ActiveRevision != plan.Intent.Revision {
					return errors.New("unexpected verified revision")
				}
				s.ActiveRevision = plan.Intent.Revision
				s.ActiveOperation = l.Operation
			case "rolled-back":
				restored, e := l.verifyActive(ctx, *s)
				if e != nil {
					return e
				}
				out.Observations = append(out.Observations, restored...)
				out.Events = append(out.Events, "Rechecked the previous local workload with fresh probes.")
			case "blocked":
			default:
				return errors.New("unknown recovery decision")
			}
			out.ActiveRevision = s.ActiveRevision
		}
		if out.Verification.Findings == nil {
			out.Verification.Findings = []c.Finding{}
		}
		out.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		data, err := json.Marshal(out)
		if err != nil {
			return err
		}
		s.Results[hash] = data
		s.Latest[l.Operation] = hash
		return ctx.Err()
	})
	return out, err
}

func (l Lab) verifyPending(ctx context.Context, s launchjournal.State) ([]string, error) {
	key, ok := s.Latest[s.Pending]
	if !ok || key == "" {
		return nil, errors.New("interrupted checkpoint unavailable")
	}
	var interrupted Result
	if err := json.Unmarshal(s.Results[key], &interrupted); err != nil || interrupted.OperationID != s.Pending || interrupted.ReviewID == "" || interrupted.Revision == "" || interrupted.Mode != "interrupted" || interrupted.Status != "interrupted" {
		return nil, errors.New("interrupted checkpoint mismatch")
	}
	if interrupted.ActiveRevision != s.ActiveRevision || (s.ActiveRevision == "") != (s.ActiveOperation == "") {
		return nil, errors.New("interrupted checkpoint state mismatch")
	}
	pendingReview := l.Review
	if s.Pending != l.Operation {
		if l.Load == nil {
			return nil, errors.New("interrupted checkpoint review unavailable")
		}
		var err error
		pendingReview, err = l.load(ctx, s.Pending)
		if err != nil {
			return nil, err
		}
	}
	pendingPlan := pendingReview.Scenario.Plan
	currentPlan := l.Review.Scenario.Plan
	if pendingReview.ID != interrupted.ReviewID || pendingPlan.Intent.Revision != interrupted.Revision || pendingPlan.Intent.Source != currentPlan.Intent.Source || pendingPlan.Intent.Name != currentPlan.Intent.Name || pendingPlan.Intent.Environment != "local" {
		return nil, errors.New("interrupted checkpoint review mismatch")
	}
	if s.ActiveRevision == "" {
		return []string{"Confirmed the interrupted first attempt had no previous verified revision."}, nil
	}
	if _, err := l.verifyActive(ctx, s); err != nil {
		return nil, err
	}
	return []string{"Verified the preserved local checkpoint after interruption."}, nil
}

func (l Lab) verifyActive(ctx context.Context, s launchjournal.State) ([]c.Observation, error) {
	if s.ActiveRevision == "" || s.ActiveOperation == "" || l.Load == nil {
		return nil, errors.New("previous checkpoint unavailable")
	}
	verified, ok := verifiedResult(s, s.ActiveOperation, s.ActiveRevision)
	if !ok {
		return nil, errors.New("previous verified checkpoint unavailable")
	}
	previous, err := l.load(ctx, s.ActiveOperation)
	if err != nil {
		return nil, err
	}
	old := previous.Scenario.Plan
	if previous.ID != verified.ReviewID || old.Intent.Source != l.Review.Scenario.Plan.Intent.Source || old.Intent.Name != l.Review.Scenario.Plan.Intent.Name || old.Intent.Revision != s.ActiveRevision || old.Intent.Environment != "local" {
		return nil, errors.New("checkpoint mismatch")
	}
	restored, err := launchprobe.Observe(ctx, old, "healthy")
	if err != nil {
		return nil, err
	}
	if launchrecovery.Decide("", old, restored, time.Now().UTC()).Status != "verified" {
		return nil, errors.New("previous checkpoint failed its recovery probe")
	}
	return restored, nil
}

func verifiedResult(s launchjournal.State, operation, revision string) (Result, bool) {
	for _, data := range s.Results {
		var result Result
		if json.Unmarshal(data, &result) == nil && result.OperationID == operation && result.Revision == revision && result.Status == "verified" && result.ActiveRevision == revision {
			return result, true
		}
	}
	return Result{}, false
}

func (l Lab) load(ctx context.Context, operation string) (launchreview.Review, error) {
	type response struct {
		review launchreview.Review
		err    error
	}
	loaded := make(chan response, 1)
	go func() {
		review, err := l.Load(operation)
		loaded <- response{review: review, err: err}
	}()
	select {
	case <-ctx.Done():
		return launchreview.Review{}, ctx.Err()
	case result := <-loaded:
		return result.review, result.err
	}
}
