package operator

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func fixture() (Operation, Plan) {
	h := strings.Repeat("a", 64)
	c := strings.Repeat("b", 40)
	return Operation{SchemaVersion: Schema, ID: uuid.NewString(), TargetID: "tgt", Authority: "authority", Actor: "operator", Action: ReconcileExternal, SourceCommit: c, Phase: Requested, Revision: 1},
		Plan{Digest: h, Account: "account", SourceCommit: c, State: StateVersion{Lineage: uuid.NewString(), Serial: 4, BackendVersion: "v4", SnapshotSHA256: h}, ResourceReviewSHA256: h, DatabaseScopeSHA256: h}
}
func TestPlanApprovalAndFenceBindExactState(t *testing.T) {
	o, p := fixture()
	o, err := o.RecordPlan(p)
	if err != nil {
		t.Fatal(err)
	}
	changed := p
	changed.State.Serial++
	if _, err = o.Approve(changed, p.Digest, time.Now().Add(time.Minute), time.Now()); err == nil {
		t.Fatal("approved changed state")
	}
	if _, err = o.Approve(p, p.Digest, time.Now().Add(-time.Second), time.Now()); err == nil {
		t.Fatal("approved expired review")
	}
	o, err = o.Approve(p, p.Digest, time.Now().Add(time.Minute), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = o.Begin(changed.State, uuid.NewString(), true, time.Now()); err == nil {
		t.Fatal("started stale state")
	}
	if _, err = o.Begin(p.State, uuid.NewString(), false, time.Now()); err == nil {
		t.Fatal("started without fence")
	}
	if _, err = o.Begin(p.State, uuid.NewString(), true, time.Now().Add(time.Hour)); err == nil {
		t.Fatal("started after approval expiry")
	}
	o, err = o.Begin(p.State, uuid.NewString(), true, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = o.Finish(Verified, ""); err == nil {
		t.Fatal("verified without evidence")
	}
	o, err = o.Finish(Uncertain, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = o.Begin(p.State, uuid.NewString(), true, time.Now()); err == nil {
		t.Fatal("replayed uncertain effect")
	}
}

func TestPlanBindsOptionalSourceManifest(t *testing.T) {
	op, plan := fixture()
	op.Action = Install
	plan.SourceManifestSHA256 = strings.Repeat("c", 64)
	planned, err := op.RecordPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	changed := plan
	changed.SourceManifestSHA256 = strings.Repeat("d", 64)
	if _, err := planned.Approve(changed, plan.Digest, time.Now().Add(time.Minute), time.Now()); err == nil {
		t.Fatal("approved a different initialized source")
	}
	plan.SourceManifestSHA256 = "invalid"
	if _, err := op.RecordPlan(plan); err == nil {
		t.Fatal("accepted invalid initialized source digest")
	}
}

func TestInstallCanBindVerifiedAbsentStateButOtherActionsCannot(t *testing.T) {
	op, plan := fixture()
	op.Action = Install
	plan.State = StateVersion{Absent: true}
	planned, err := op.RecordPlan(plan)
	if err != nil {
		t.Fatalf("absent install state: %v", err)
	}
	approved, err := planned.Approve(plan, plan.Digest, time.Now().Add(time.Minute), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	created := StateVersion{Lineage: uuid.NewString(), Serial: 0, BackendVersion: "v1", SnapshotSHA256: plan.Digest}
	if _, err = approved.Begin(created, uuid.NewString(), true, time.Now()); err == nil {
		t.Fatal("install accepted state created after approval")
	}
	for _, action := range []Action{Change, Refresh, Teardown, ReconcileExternal} {
		other := op
		other.Action = action
		if _, err = other.RecordPlan(plan); err == nil {
			t.Fatalf("%s accepted absent prior state", action)
		}
	}
	invalid := plan
	invalid.State.BackendVersion = "unexpected"
	if _, err = op.RecordPlan(invalid); err == nil {
		t.Fatal("absent state accepted with a backend version")
	}
}

func TestTeardownOverlayIsActionAndApprovalBound(t *testing.T) {
	op, plan := fixture()
	plan.TeardownOverlaySHA256 = strings.Repeat("e", 64)
	if _, err := op.RecordPlan(plan); err == nil {
		t.Fatal("non-teardown accepted overlay")
	}
	op.Action = Teardown
	planned, err := op.RecordPlan(plan)
	if err != nil {
		t.Fatal(err)
	}
	changed := plan
	changed.TeardownOverlaySHA256 = strings.Repeat("f", 64)
	if _, err := planned.Approve(changed, plan.Digest, time.Now().Add(time.Minute), time.Now()); err == nil {
		t.Fatal("approved a different overlay")
	}
	plan.TeardownOverlaySHA256 = "bad"
	if _, err := op.RecordPlan(plan); err == nil {
		t.Fatal("accepted invalid overlay digest")
	}
}
