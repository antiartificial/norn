// Package operator defines the lifecycle operation contract. Persistence and
// authority checks belong to the calling store; this package grants no effect.
package operator

import (
	"errors"
	"regexp"
	"time"

	"github.com/google/uuid"
)

const Schema = "norn.fleet-lifecycle-operation/v1"

var hash = regexp.MustCompile(`^[0-9a-f]{64}$`)
var commit = regexp.MustCompile(`^[0-9a-f]{40}$`)
var ErrInvalid = errors.New("invalid lifecycle transition or binding")

type Action string

const (
	Install           Action = "install"
	Change            Action = "change"
	Refresh           Action = "refresh"
	Teardown          Action = "teardown"
	ReconcileExternal Action = "reconcile_external_removal"
)

type Phase string

const (
	Requested Phase = "requested"
	Planned   Phase = "planned"
	Approved  Phase = "approved"
	Running   Phase = "running"
	Uncertain Phase = "uncertain"
	Failed    Phase = "failed"
	Verified  Phase = "verified"
)

type StateVersion struct {
	Absent         bool   `json:"absent,omitempty"`
	Lineage        string `json:"lineage"`
	Serial         uint64 `json:"serial"`
	BackendVersion string `json:"backendVersion"`
	SnapshotSHA256 string `json:"snapshotSha256"`
}
type Plan struct {
	Digest                string       `json:"digest"`
	Account               string       `json:"account"`
	SourceCommit          string       `json:"sourceCommit"`
	State                 StateVersion `json:"state"`
	ResourceReviewSHA256  string       `json:"resourceReviewSha256"`
	DatabaseScopeSHA256   string       `json:"databaseScopeSha256"`
	SourceManifestSHA256  string       `json:"sourceManifestSha256,omitempty"`
	TeardownOverlaySHA256 string       `json:"teardownOverlaySha256,omitempty"`
}
type Operation struct {
	SchemaVersion     string    `json:"schemaVersion"`
	ID                string    `json:"id"`
	TargetID          string    `json:"targetId"`
	Authority         string    `json:"authority"`
	Actor             string    `json:"actor"`
	Action            Action    `json:"action"`
	SourceCommit      string    `json:"sourceCommit"`
	Phase             Phase     `json:"phase"`
	Revision          uint64    `json:"revision"`
	CreatedAt         time.Time `json:"createdAt"`
	Plan              *Plan     `json:"plan,omitempty"`
	ApprovalSHA256    string    `json:"approvalSha256,omitempty"`
	ApprovalExpiresAt time.Time `json:"approvalExpiresAt,omitempty"`
	AttemptID         string    `json:"attemptId,omitempty"`
	EvidenceSHA256    string    `json:"evidenceSha256,omitempty"`
}

func (o Operation) Validate() error {
	if o.SchemaVersion != Schema || uuid.Validate(o.ID) != nil || o.TargetID == "" || o.Authority == "" || o.Actor == "" || !commit.MatchString(o.SourceCommit) || o.Revision == 0 {
		return ErrInvalid
	}
	switch o.Action {
	case Install, Change, Refresh, Teardown, ReconcileExternal:
	default:
		return ErrInvalid
	}
	switch o.Phase {
	case Requested, Planned, Approved, Running, Uncertain, Failed, Verified:
	default:
		return ErrInvalid
	}
	if o.Plan != nil {
		if o.Plan.TeardownOverlaySHA256 != "" && (o.Action != Teardown || !hash.MatchString(o.Plan.TeardownOverlaySHA256)) {
			return ErrInvalid
		}
		if !hash.MatchString(o.Plan.Digest) || o.Plan.Account == "" || o.Plan.SourceCommit != o.SourceCommit || !hash.MatchString(o.Plan.ResourceReviewSHA256) || !hash.MatchString(o.Plan.DatabaseScopeSHA256) || (o.Plan.SourceManifestSHA256 != "" && !hash.MatchString(o.Plan.SourceManifestSHA256)) {
			return ErrInvalid
		}
		state := o.Plan.State
		if state.Absent {
			if o.Action != Install || state.Lineage != "" || state.Serial != 0 || state.BackendVersion != "" || state.SnapshotSHA256 != "" {
				return ErrInvalid
			}
		} else if uuid.Validate(state.Lineage) != nil || state.BackendVersion == "" || !hash.MatchString(state.SnapshotSHA256) {
			return ErrInvalid
		}
	}
	if o.Phase != Requested && o.Plan == nil {
		return ErrInvalid
	}
	if o.Phase == Requested && o.Plan != nil {
		return ErrInvalid
	}
	if o.Phase == Approved || o.Phase == Running || o.Phase == Uncertain || o.Phase == Failed || o.Phase == Verified {
		if !hash.MatchString(o.ApprovalSHA256) || o.ApprovalExpiresAt.IsZero() {
			return ErrInvalid
		}
	} else if o.ApprovalSHA256 != "" || !o.ApprovalExpiresAt.IsZero() {
		return ErrInvalid
	}
	if o.Phase == Running || o.Phase == Uncertain || o.Phase == Failed || o.Phase == Verified {
		if uuid.Validate(o.AttemptID) != nil {
			return ErrInvalid
		}
	} else if o.AttemptID != "" {
		return ErrInvalid
	}
	if o.Phase == Verified {
		if !hash.MatchString(o.EvidenceSHA256) {
			return ErrInvalid
		}
	} else if o.EvidenceSHA256 != "" {
		return ErrInvalid
	}
	return nil
}

// RecordPlan retains an exact reviewed artifact. A replacement requires a new
// operation; callers must atomically compare Revision while persisting it.
func (o Operation) RecordPlan(p Plan) (Operation, error) {
	if o.Validate() != nil || o.Phase != Requested {
		return Operation{}, ErrInvalid
	}
	o.Plan = &p
	o.Phase = Planned
	o.Revision++
	if o.Validate() != nil {
		return Operation{}, ErrInvalid
	}
	return o, nil
}

// Approve requires the independently verified plan and state version. Approval
// is bound to the complete plan, not just a caller-selected plan identifier.
func (o Operation) Approve(plan Plan, approvalSHA256 string, expiresAt, now time.Time) (Operation, error) {
	if o.Validate() != nil || o.Phase != Planned || o.Plan == nil || *o.Plan != plan || !hash.MatchString(approvalSHA256) || now.IsZero() || !expiresAt.After(now) {
		return Operation{}, ErrInvalid
	}
	o.Phase = Approved
	o.ApprovalSHA256 = approvalSHA256
	o.ApprovalExpiresAt = expiresAt.UTC()
	o.Revision++
	return o, nil
}

// Begin requires fresh state and a held, independently checked fence. The
// boolean is not evidence: callers must enforce these facts atomically in the
// same transaction that stores this transition.
func (o Operation) Begin(current StateVersion, attemptID string, fenceHeld bool, now time.Time) (Operation, error) {
	if o.Validate() != nil || o.Phase != Approved || o.Plan.State != current || uuid.Validate(attemptID) != nil || !fenceHeld || now.IsZero() || !o.ApprovalExpiresAt.After(now) {
		return Operation{}, ErrInvalid
	}
	o.Phase = Running
	o.AttemptID = attemptID
	o.Revision++
	return o, nil
}

// Finish never treats a lost effect response as success or an automatic retry.
func (o Operation) Finish(phase Phase, evidenceSHA256 string) (Operation, error) {
	if o.Validate() != nil || o.Phase != Running || (phase != Uncertain && phase != Failed && phase != Verified) {
		return Operation{}, ErrInvalid
	}
	if phase == Verified && !hash.MatchString(evidenceSHA256) {
		return Operation{}, ErrInvalid
	}
	if phase != Verified && evidenceSHA256 != "" {
		return Operation{}, ErrInvalid
	}
	o.Phase = phase
	o.EvidenceSHA256 = evidenceSHA256
	o.Revision++
	return o, nil
}
