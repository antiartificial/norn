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
func (l Lab) Latest() (Result, error) {
	s, err := launchjournal.Read(l.Dir, l.scope())
	if err != nil {
		return Result{}, err
	}
	return l.result(s, s.Latest[l.Operation])
}
func (l Lab) Run(ctx context.Context, key, mode string) (Result, error) {
	var out Result
	plan := l.Review.Scenario.Plan
	if l.Owner == "" || l.Operation == "" || l.Review.ID == "" || plan.Intent.Environment != "local" || l.Review.Scenario.Readiness.Status != "ready" || len(key) == 0 || len(key) > 200 {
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
		if _, exists := s.Results[hash]; exists {
			r, e := l.result(*s, hash)
			if e != nil || r.Mode != mode {
				return errors.New("rehearsal key conflict")
			}
			out = r
			return nil
		}
		if len(s.Results) >= 256 {
			return errors.New("local rehearsal journal full")
		}
		out = Result{ReviewID: l.Review.ID, OperationID: l.Operation, Revision: plan.Intent.Revision, Mode: mode, ActiveRevision: s.ActiveRevision, Observations: []c.Observation{}, Verification: c.Report{Status: "unknown", Findings: []c.Finding{}}, Events: []string{"Opened a local rehearsal of the pinned plan."}}
		if s.Pending != "" {
			out.Events = append(out.Events, "Recovered the previous checkpoint after interruption.")
			s.Pending = ""
		}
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
				if l.Load == nil || s.ActiveRevision == "" || s.ActiveOperation == "" {
					return errors.New("previous checkpoint unavailable")
				}
				previous, e := l.Load(s.ActiveOperation)
				if e != nil {
					return e
				}
				old := previous.Scenario.Plan
				if old.Intent.Source != plan.Intent.Source || old.Intent.Name != plan.Intent.Name || old.Intent.Revision != s.ActiveRevision || old.Intent.Environment != "local" {
					return errors.New("checkpoint mismatch")
				}
				restored, e := launchprobe.Observe(ctx, old, "healthy")
				if e != nil {
					return e
				}
				if launchrecovery.Decide("", old, restored, time.Now().UTC()).Status != "verified" {
					return errors.New("previous checkpoint failed its recovery probe")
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
