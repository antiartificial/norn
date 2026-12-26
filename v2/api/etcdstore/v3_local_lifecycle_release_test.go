package etcdstore

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	clientv3 "go.etcd.io/etcd/client/v3"
	"norn/v2/api/fleet/lifecycle"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

// localLifecycleRelease is deliberately test-only. Production reviewed
// lifecycle fences still require their dedicated recovery path.
type localLifecycleRelease struct {
	SchemaVersion    string    `json:"schemaVersion"`
	OperationID      string    `json:"operationId"`
	TargetID         string    `json:"targetId"`
	FenceGeneration  int64     `json:"fenceGeneration"`
	AuthorityEpoch   int64     `json:"authorityEpoch"`
	WriterGeneration int64     `json:"writerGeneration"`
	WriterHolder     string    `json:"writerHolder"`
	BindingSHA256    string    `json:"bindingSha256"`
	TerminalSHA256   string    `json:"terminalSha256"`
	ReleasedAt       time.Time `json:"releasedAt"`
	Released         bool      `json:"released"`
}

type localLifecycleReleaseProof struct {
	Material  localLifecycleRelease     `json:"material"`
	Signature store.AcceptanceSignature `json:"signature"`
}

func (s *V3OperationStore) localLifecycleReleaseKey(id string) string {
	return s.prefix + "/test/v3/fleet-lifecycle/releases/" + id
}

func terminalReceiptSHA(receipt ReviewedLifecycleTerminalReceipt) (string, error) {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func (s *V3OperationStore) readLocalLifecycleRelease(ctx context.Context, id string) (localLifecycleRelease, error) {
	var zero localLifecycleRelease
	rows, err := s.kv.Get(ctx, s.localLifecycleReleaseKey(id))
	if err != nil {
		return zero, err
	}
	if len(rows.Kvs) == 0 {
		return zero, ErrNotFound
	}
	var proof localLifecycleReleaseProof
	if len(rows.Kvs) != 1 || json.Unmarshal(rows.Kvs[0].Value, &proof) != nil {
		return zero, ErrLifecycleReservationConflict
	}
	m := proof.Material
	if m.SchemaVersion != "norn.test-reviewed-lifecycle-release/v1" || m.OperationID != id ||
		!lifecycleTargetID.MatchString(m.TargetID) || m.FenceGeneration < 1 || m.AuthorityEpoch < 1 ||
		m.WriterGeneration < 1 || uuid.Validate(m.WriterHolder) != nil || !lifecycleSHA.MatchString(m.BindingSHA256) ||
		!lifecycleSHA.MatchString(m.TerminalSHA256) || m.ReleasedAt.IsZero() || !m.Released {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return zero, err
	}
	if err = s.signer.Verify(ctx, proof.Signature, raw); err != nil {
		return zero, &store.AcceptanceSignatureError{Err: err}
	}
	receipt, err := s.ReadReviewedLifecycleTerminal(ctx, id)
	if err != nil {
		return zero, err
	}
	digest, err := terminalReceiptSHA(receipt)
	if err != nil || digest != m.TerminalSHA256 || receipt.TargetID != m.TargetID ||
		receipt.FenceGeneration != m.FenceGeneration || receipt.AuthorityEpoch != m.AuthorityEpoch ||
		receipt.Evidence.BindingSHA256 != m.BindingSHA256 || receipt.Evidence.WriterGeneration != m.WriterGeneration ||
		receipt.Evidence.WriterHolder != m.WriterHolder {
		return zero, ErrLifecycleReservationConflict
	}
	return m, nil
}

// releaseLocalLifecycleFence records a signed release and clears the target
// fence in one CAS. Exact replay returns the historical proof and never
// examines or changes a fence that a newer generation may now hold.
func (s *V3OperationStore) releaseLocalLifecycleFence(ctx context.Context, controller *localReleaseController, receipt ReviewedLifecycleTerminalReceipt) (localLifecycleRelease, error) {
	var zero localLifecycleRelease
	release, err := s.commitLocalAuthority(ctx, controller, receipt)
	if err != nil {
		return zero, err
	}
	// A lost CAS reply leaves the journal held. Only a verified, exact
	// authority proof permits the local journal transaction on retry.
	proof, err := s.readLocalLifecycleRelease(ctx, receipt.OperationID)
	if err != nil || proof != release {
		return zero, ErrLifecycleReservationConflict
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		return zero, err
	}
	var ordered map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err = decoder.Decode(&ordered); err != nil {
		return zero, err
	}
	canonical, err := json.Marshal(ordered)
	if err != nil {
		return zero, err
	}
	digest := sha256.Sum256(canonical)
	mac := hmac.New(sha256.New, controller.key[:])
	mac.Write([]byte("committed:" + hex.EncodeToString(digest[:])))
	var verified struct {
		OK, Released        bool
		OperationID, Holder string
		Generation          int64
	}
	controller.roundTrip(map[string]any{"cmd": "release", "receipt": receipt, "ack": hex.EncodeToString(mac.Sum(nil))}, &verified)
	if !verified.OK || !verified.Released || verified.OperationID != release.OperationID || verified.Holder != release.WriterHolder || verified.Generation != release.WriterGeneration {
		return zero, ErrLifecycleReservationConflict
	}
	return release, nil
}

func (s *V3OperationStore) commitLocalAuthority(ctx context.Context, controller *localReleaseController, receipt ReviewedLifecycleTerminalReceipt) (localLifecycleRelease, error) {
	var zero localLifecycleRelease
	if existing, err := s.readLocalLifecycleRelease(ctx, receipt.OperationID); err == nil {
		digest, digestErr := terminalReceiptSHA(receipt)
		if digestErr == nil && digest == existing.TerminalSHA256 {
			return existing, nil
		}
		return zero, ErrLifecycleReservationConflict
	} else if !errors.Is(err, ErrNotFound) {
		return zero, err
	}
	storedTerminal, err := s.ReadReviewedLifecycleTerminal(ctx, receipt.OperationID)
	if err != nil || storedTerminal != receipt {
		return zero, ErrLifecycleReservationConflict
	}
	reservation, err := s.ReadReviewedLifecycleReservation(ctx, receipt.OperationID)
	if err != nil {
		return zero, err
	}
	id := receipt.OperationID
	keys := []string{s.reviewedLifecycleTerminalKey(id), s.reviewedLifecycleReservationKey(id), s.reviewedLifecycleAdmissionKey(id), s.reviewedLifecycleEffectStartKey(id),
		s.lifecycleIntentKey(id), s.lifecyclePlanProofKey(id), s.lifecyclePlanSelectionKey(id), s.lifecyclePlanVerificationKey(id),
		s.lifecyclePlanVerificationClaimKey(id), s.lifecycleApprovalChallengeKey(id), s.lifecycleApprovalReviewSelectionKey(id),
		s.lifecycleApprovalReviewHistoryKey(id, reservation.ReviewRunID), s.lifecycleApprovalReviewObservationKey(id, reservation.ReviewRunID),
		s.fleetTargetKey(reservation.TargetID), s.fleetTargetFenceKey(reservation.TargetID), s.fleetAuthorityEpochKey()}
	ops := make([]clientv3.Op, 0, len(keys))
	for _, key := range keys {
		ops = append(ops, clientv3.OpGet(key))
	}
	snapshot, err := s.kv.Txn(ctx).Then(ops...).Commit()
	if err != nil {
		return zero, err
	}
	if len(snapshot.Responses) != len(keys) {
		return zero, ErrLifecycleReservationConflict
	}
	for _, row := range snapshot.Responses {
		if len(row.GetResponseRange().Kvs) != 1 {
			return zero, ErrLifecycleReservationConflict
		}
	}
	compares := make([]clientv3.Cmp, 0, len(keys)+1)
	for i, key := range keys {
		compares = append(compares, clientv3.Compare(clientv3.ModRevision(key), "=", snapshot.Responses[i].GetResponseRange().Kvs[0].ModRevision))
	}

	if check, e := s.ReadReviewedLifecycleReservation(ctx, id); e != nil || check != reservation {
		return zero, ErrLifecycleReservationConflict
	}
	if check, e := s.ReadReviewedLifecycleTerminal(ctx, id); e != nil || check != receipt {
		return zero, ErrLifecycleReservationConflict
	}
	admission, err := s.ReadReviewedLifecycleAdmission(ctx, receipt.OperationID)
	if err != nil {
		return zero, err
	}
	fence, fenceRevision, err := s.GetFleetTargetFence(ctx, receipt.TargetID)
	if err != nil {
		return zero, err
	}
	epoch, epochRevision, err := s.fleetAuthorityEpochWithRevision(ctx)
	if err != nil {
		return zero, err
	}
	if reservation.OperationID != receipt.OperationID || reservation.TargetID != receipt.TargetID ||
		reservation.FenceGeneration != receipt.FenceGeneration || reservation.AuthorityEpoch != receipt.AuthorityEpoch ||
		admission.BindingSHA256 != receipt.Evidence.BindingSHA256 || admission.WriterGeneration != receipt.Evidence.WriterGeneration ||
		admission.WriterHolder != receipt.Evidence.WriterHolder || epoch != receipt.AuthorityEpoch || !fence.Held ||
		fence.HolderKind != reviewedLifecycleFenceKind || fence.HolderPlanID != receipt.OperationID ||
		fence.HolderNonceSHA256 != reservation.NonceSHA256 || fence.Generation != receipt.FenceGeneration ||
		fence.AuthorityEpoch != receipt.AuthorityEpoch {
		return zero, ErrLifecycleReservationConflict
	}
	digest, err := terminalReceiptSHA(receipt)
	if err != nil {
		return zero, err
	}
	item := localLifecycleRelease{SchemaVersion: "norn.test-reviewed-lifecycle-release/v1", OperationID: receipt.OperationID,
		TargetID: receipt.TargetID, FenceGeneration: receipt.FenceGeneration, AuthorityEpoch: receipt.AuthorityEpoch,
		WriterGeneration: receipt.Evidence.WriterGeneration, WriterHolder: receipt.Evidence.WriterHolder,
		BindingSHA256: receipt.Evidence.BindingSHA256, TerminalSHA256: digest,
		ReleasedAt: time.Now().UTC().Truncate(time.Microsecond), Released: true}
	raw, err := json.Marshal(item)
	if err != nil {
		return zero, err
	}
	signature, err := s.signer.Sign(ctx, raw)
	if err != nil {
		return zero, err
	}
	proof, err := json.Marshal(localLifecycleReleaseProof{Material: item, Signature: signature})
	if err != nil {
		return zero, err
	}
	next := fence
	next.Held, next.HolderPlanID, next.HolderKind, next.HolderNonceSHA256 = false, "", "", ""
	next.Revision++
	fenceRaw, err := json.Marshal(fleetTargetFenceRecord(next))
	if err != nil {
		return zero, err
	}
	var journalRelease struct {
		OK          bool   `json:"ok"`
		OperationID string `json:"operationId"`
		Generation  int64  `json:"generation"`
		Holder      string `json:"holder"`
		Released    bool   `json:"released"`
	}
	controller.roundTrip(map[string]any{"cmd": "prepare", "receipt": receipt}, &journalRelease)
	if !journalRelease.OK || journalRelease.Released || journalRelease.OperationID != id || journalRelease.Generation != receipt.Evidence.WriterGeneration || journalRelease.Holder != receipt.Evidence.WriterHolder {
		return zero, ErrLifecycleReservationConflict
	}
	compares = append(compares,
		clientv3.Compare(clientv3.ModRevision(s.fleetTargetFenceKey(receipt.TargetID)), "=", fenceRevision),
		clientv3.Compare(clientv3.ModRevision(s.fleetAuthorityEpochKey()), "=", epochRevision),
		clientv3.Compare(clientv3.CreateRevision(s.localLifecycleReleaseKey(receipt.OperationID)), "=", 0),
	)
	result, err := s.kv.Txn(ctx).If(compares...).Then(
		clientv3.OpPut(s.fleetTargetFenceKey(receipt.TargetID), string(fenceRaw)),
		clientv3.OpPut(s.localLifecycleReleaseKey(receipt.OperationID), string(proof)),
	).Commit()
	if err != nil {
		return zero, &store.AcceptanceIndeterminateError{Err: err}
	}
	if !result.Succeeded {
		if existing, readErr := s.readLocalLifecycleRelease(ctx, receipt.OperationID); readErr == nil && existing.TerminalSHA256 == digest {
			return existing, nil
		}
		return zero, ErrLifecycleReservationConflict
	}
	return item, nil
}

type localReleaseController struct {
	key    [32]byte
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	encode *json.Encoder
	decode *json.Decoder
	stderr bytes.Buffer
	closed bool
}

func startLocalReleaseController(t *testing.T, python, scripts string) *localReleaseController {
	t.Helper()
	cmd := exec.Command(python, filepath.Join(scripts, "test_local_lifecycle_release.py"), "--serve")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &localReleaseController{t: t, cmd: cmd, stdin: stdin, stderr: bytes.Buffer{}}
	cmd.Stderr = &c.stderr
	c.encode, c.decode = json.NewEncoder(stdin), json.NewDecoder(bufio.NewReader(stdout))
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	if _, err := rand.Read(c.key[:]); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdin, hex.EncodeToString(c.key[:])+"\n"); err != nil {
		t.Fatal(err)
	}
	return c
}

func (c *localReleaseController) roundTrip(request, response any) {
	c.t.Helper()
	if err := c.encode.Encode(request); err != nil {
		c.t.Fatalf("stage controller request: %v", err)
	}
	if err := c.decode.Decode(response); err != nil {
		c.t.Fatalf("stage controller response: %v", err)
	}
}

func (c *localReleaseController) close() {
	if c.closed {
		return
	}
	c.closed = true
	_ = c.stdin.Close()
	if err := c.cmd.Wait(); err != nil {
		c.t.Errorf("stage controller shutdown: %v; stderr=%s", err, c.stderr.String())
	}
}

func TestLocalLifecycleReleaseJourney(t *testing.T) {
	if os.Getenv("NORN_TEST_LOCAL_RELEASE") != "1" {
		t.Skip("set NORN_TEST_LOCAL_RELEASE=1 for the disposable joined lifecycle release journey")
	}
	if !regexp.MustCompile(`^http://127[.]0[.]0[.]1:[0-9]+$`).MatchString(os.Getenv("NORN_TEST_ETCD_ENDPOINTS")) {
		t.Fatal("disposable loopback etcd required")
	}
	python, scripts := os.Getenv("NORN_TEST_STAGE_CONTROLLER_PYTHON"), os.Getenv("NORN_TEST_STAGE_CONTROLLER_SCRIPTS")
	if python == "" || scripts == "" {
		t.Fatal("NORN_TEST_STAGE_CONTROLLER_PYTHON and NORN_TEST_STAGE_CONTROLLER_SCRIPTS are required")
	}
	controller := startLocalReleaseController(t, python, scripts)
	var invalid struct {
		OK bool `json:"ok"`
	}
	controller.roundTrip(map[string]any{"cmd": "not-a-command"}, &invalid)
	if invalid.OK {
		t.Fatal("stage controller accepted an invalid command")
	}

	h := newEtcdExecutorHarness(t)
	const backend = "norn-work-fleet-state/staging/nyc3/terraform.tfstate"
	target, err := h.s.RegisterFleetTarget(h.ctx(), lifecycle.TargetIdentity{Provider: "digitalocean", ProviderAccount: "account", StateBackend: "s3://" + backend}, []string{"cluster:local-release"}, uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	lineage := "11111111-2222-4333-8444-555555555555"
	states := []operator.StateVersion{
		{Absent: true},
		{Lineage: lineage, Serial: 1, BackendVersion: "fixture-v1", SnapshotSHA256: strings.Repeat("1", 64)},
		{Lineage: lineage, Serial: 2, BackendVersion: "fixture-v2", SnapshotSHA256: strings.Repeat("2", 64)},
		{Lineage: lineage, Serial: 2, BackendVersion: "fixture-v2", SnapshotSHA256: strings.Repeat("2", 64)},
		{Lineage: lineage, Serial: 3, BackendVersion: "fixture-v3", SnapshotSHA256: strings.Repeat("3", 64)},
	}
	actions := []operator.Action{operator.Install, operator.Change, operator.Refresh, operator.Teardown}
	var receipts []ReviewedLifecycleTerminalReceipt
	var releases []localLifecycleRelease

	prepare := func(action operator.Action, prior operator.StateVersion, sequence int) (operator.Operation, ReviewedLifecycleReservation) {
		t.Helper()
		op, _, e := signedLifecycle(h, h.ctx(), LifecycleIntentRequest{TargetID: target.TargetID, Actor: "operator", IdempotencyKey: "local-release-" + string(action), Action: action, SourceCommit: strings.Repeat("a", 40)})
		if e != nil {
			t.Fatal(e)
		}
		digest := strings.Repeat(string(rune('a'+sequence)), 64)
		plan := operator.Plan{Digest: digest, Account: "account", SourceCommit: op.SourceCommit, State: prior,
			ResourceReviewSHA256: digest, DatabaseScopeSHA256: digest, SourceManifestSHA256: strings.Repeat("e", 64)}
		if _, _, e = h.s.SelectLifecyclePlanRun(h.ctx(), op.ID, uint64(100+sequence), "operator"); e != nil {
			t.Fatal(e)
		}
		if _, _, e = h.s.RequestLifecyclePlanVerification(h.ctx(), op.ID, "operator"); e != nil {
			t.Fatal(e)
		}
		claim, e := h.s.ClaimLifecyclePlanVerification(h.ctx(), op.ID, "verifier")
		if e != nil {
			t.Fatal(e)
		}
		review := operator.LifecyclePlanReview{SchemaVersion: "norn.fleet-lifecycle-plan-review/v1", ReviewSHA256: digest, Action: action,
			PlanRunID: uint64(100 + sequence), VerificationAttemptID: claim.Claim.AttemptID, Outcome: "no_changes",
			Resources: []operator.LifecycleResourceChange{}, Outputs: []operator.LifecycleReviewOutput{}, DatabaseAddresses: []string{}}
		if action != operator.Refresh {
			resource := operator.LifecycleResourceChange{Address: "digitalocean_droplet.example", Type: "digitalocean_droplet"}
			switch action {
			case operator.Install:
				resource.Change = "create"
				resource.AfterID = "1"
			case operator.Change:
				resource.Change = "update"
				resource.BeforeID = "1"
				resource.AfterID = "1"
				resource.TopologyDetails = []operator.LifecycleTopologyDetail{{Field: "size", BeforeJSON: `"small"`, AfterJSON: `"large"`}}
			case operator.Teardown:
				resource.Change = "delete"
				resource.BeforeID = "1"
			}
			review.Outcome = "changes"
			review.Resources = []operator.LifecycleResourceChange{resource}
		}
		if _, e = h.s.RecordVerifiedLifecyclePlan(h.ctx(), op.ID, 1, plan, review); e != nil {
			t.Fatal(e)
		}
		challenge, _, e := h.s.RequestLifecycleApprovalChallenge(h.ctx(), op.ID, "operator")
		if e != nil {
			t.Fatal(e)
		}
		reviewRun := uint64(200 + sequence)
		if _, _, e = h.s.SelectLifecycleApprovalReview(h.ctx(), op.ID, reviewRun, 0, "operator"); e != nil {
			t.Fatal(e)
		}
		approval := LifecycleApprovalReviewEvidence{ChallengeSHA256: challenge.BindingSHA256, ReviewRunID: reviewRun, RepositoryID: 7,
			EnvironmentID: 10, ReviewerID: 9, WorkflowSHA256: lifecycleApprovalReviewWorkflowSHA256,
			TranscriptSHA256: strings.Repeat("d", 64), SourceCommit: op.SourceCommit, ObservedAt: time.Now().UTC().Truncate(time.Microsecond)}
		if _, e = h.s.RecordLifecycleApprovalReview(h.ctx(), op.ID, approval); e != nil {
			t.Fatal(e)
		}
		if _, _, e = h.s.RequestLifecycleExecution(h.ctx(), op.ID, "operator"); e != nil {
			t.Fatal(e)
		}
		if _, e = h.s.ClaimLifecycleExecution(h.ctx(), op.ID, "controller"); e != nil {
			t.Fatal(e)
		}
		reservation, e := h.s.ReserveReviewedLifecycleFence(h.ctx(), op.ID)
		if e != nil {
			t.Fatal(e)
		}
		planned, e := h.s.GetFleetLifecycleIntent(h.ctx(), op.ID)
		if e != nil {
			t.Fatal(e)
		}
		return planned, reservation
	}

	for i, action := range actions {
		op, reservation := prepare(action, states[i], i)
		if i > 0 {
			stale, err := h.s.releaseLocalLifecycleFence(h.ctx(), controller, receipts[i-1])
			if err != nil || stale != releases[i-1] {
				t.Fatalf("stale exact replay: %+v %v", stale, err)
			}
			stillHeld, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID)
			if err != nil || !stillHeld.Held || stillHeld.HolderPlanID != op.ID || stillHeld.Generation != reservation.FenceGeneration {
				t.Fatalf("stale release changed newer generation: %+v %v", stillHeld, err)
			}
		}
		binding := ReviewedLifecycleExecutionBinding{SchemaVersion: "norn.lifecycle-admission/v1", OperationID: op.ID, TargetID: op.TargetID,
			Account: "account", Backend: backend, Action: action, SourceCommit: op.SourceCommit, PlanDigest: op.Plan.Digest,
			ChallengeSHA256: reservation.ChallengeSHA256, ReviewRunID: reservation.ReviewRunID, FenceGeneration: reservation.FenceGeneration,
			AuthorityEpoch: reservation.AuthorityEpoch, HostID: "local-fixture", InvocationID: uuid.NewString(),
			WriterKeySHA256: strings.Repeat("9", 64), State: states[i]}
		var admitted struct {
			OK         bool      `json:"ok"`
			Generation int64     `json:"generation"`
			Holder     string    `json:"holder"`
			AdmittedAt time.Time `json:"admittedAt"`
			ExpiresAt  time.Time `json:"expiresAt"`
		}
		controller.roundTrip(map[string]any{"cmd": "admit", "binding": binding}, &admitted)
		if !admitted.OK {
			t.Fatalf("%s admission refused", action)
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		observation, err := h.s.RecordReviewedLifecycleAdmission(h.ctx(), op.ID, ReviewedLifecycleAdmissionEvidence{Binding: binding,
			WriterGeneration: admitted.Generation, WriterHolder: admitted.Holder, JournalAdmittedAt: admitted.AdmittedAt,
			JournalExpiresAt: admitted.ExpiresAt, ObservedAt: now, BackendFenceHeld: true})
		if err != nil {
			t.Fatal(err)
		}
		var started struct {
			OK bool `json:"ok"`
		}
		controller.roundTrip(map[string]any{"cmd": "start", "operationId": op.ID}, &started)
		if !started.OK {
			t.Fatalf("%s journal start refused", action)
		}
		effectExpires := time.Now().UTC().Add(30 * time.Second)
		if admitted.ExpiresAt.Before(effectExpires) {
			effectExpires = admitted.ExpiresAt
		}
		start, err := h.s.RecordReviewedLifecycleEffectStart(h.ctx(), op.ID, binding, strings.Repeat("f", 64), effectExpires)
		if err != nil {
			t.Fatal(err)
		}
		var effect struct{ OK bool }
		controller.roundTrip(map[string]any{"cmd": "effect", "operationId": op.ID}, &effect)
		if !effect.OK {
			t.Fatal("toy provider effect failed")
		}
		if action == operator.Change {
			// Drop the effect result. Neither starting again nor an invented terminal can release this generation.
			var replay struct{ OK bool }
			controller.roundTrip(map[string]any{"cmd": "start", "operationId": op.ID}, &replay)
			if replay.OK {
				t.Fatal("duplicated an uncertain start")
			}
			if _, e := h.s.releaseLocalLifecycleFence(h.ctx(), controller, ReviewedLifecycleTerminalReceipt{OperationID: op.ID, TargetID: target.TargetID}); e == nil {
				t.Fatal("missing terminal released fence")
			}
			if now, _, e := h.s.GetFleetTargetFence(h.ctx(), target.TargetID); e != nil || !now.Held || now.HolderPlanID != op.ID {
				t.Fatal("lost authority during uncertain effect")
			}
			t.Log("change interrupted, duplicate start and premature release denied, continuing through verifier")
		}
		var completed struct {
			OK       bool                              `json:"ok"`
			Evidence ReviewedLifecycleTerminalEvidence `json:"evidence"`
		}
		bindingSHA, err := binding.Digest()
		if err != nil {
			t.Fatal(err)
		}
		controller.roundTrip(map[string]any{"cmd": "complete", "operationId": op.ID, "bindingSha256": bindingSHA, "post": states[i+1]}, &completed)
		if !completed.OK || completed.Evidence.BindingSHA256 != start.BindingSHA256 ||
			completed.Evidence.WriterGeneration != observation.WriterGeneration || completed.Evidence.WriterHolder != observation.WriterHolder {
			t.Fatalf("%s completion mismatch: %+v", action, completed)
		}
		terminal, err := h.s.RecordReviewedLifecycleTerminal(h.ctx(), op.ID, completed.Evidence)
		if err != nil {
			t.Fatal(err)
		}
		forged := terminal
		forged.Evidence.TerminalEvidenceSHA256 = strings.Repeat("0", 64)
		var refused struct {
			OK bool `json:"ok"`
		}
		controller.roundTrip(map[string]any{"cmd": "prepare", "receipt": forged}, &refused)
		if refused.OK {
			t.Fatal("journal accepted an arbitrary terminal receipt")
		}
		var firstReply struct{ OK bool }
		// Treat the first reply as lost, then recover the exact release by
		// replay/readback before changing the authority fence.
		controller.roundTrip(map[string]any{"cmd": "prepare", "receipt": terminal}, &firstReply)
		if !firstReply.OK {
			t.Fatal("fixture did not confirm held journal")
		}
		if current, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID); err != nil || !current.Held || current.HolderPlanID != op.ID {
			t.Fatal("lost acknowledgement must retain authority")
		}
		t.Logf("%s operation=%s fence=%d writer=%d serial=%d", action, op.ID, reservation.FenceGeneration, observation.WriterGeneration, states[i+1].Serial)
		if _, e := h.s.commitLocalAuthority(h.ctx(), controller, terminal); e != nil {
			t.Fatal(e)
		}
		// Simulate loss after the CAS. A forged acknowledgement cannot free PostgreSQL.
		var denied struct{ OK bool }
		controller.roundTrip(map[string]any{"cmd": "release", "receipt": terminal, "ack": strings.Repeat("0", 64)}, &denied)
		if denied.OK {
			t.Fatal("accepted forged acknowledgement")
		}
		release, err := h.s.releaseLocalLifecycleFence(h.ctx(), controller, terminal)
		if err != nil {
			t.Fatal(err)
		}
		readback, err := h.s.readLocalLifecycleRelease(h.ctx(), op.ID)
		if err != nil || readback != release {
			t.Fatalf("%s authority release readback: %+v %v", action, readback, err)
		}
		fence, _, err := h.s.GetFleetTargetFence(h.ctx(), target.TargetID)
		if err != nil || fence.Held || fence.Generation != reservation.FenceGeneration {
			t.Fatalf("%s fence after release: %+v %v", action, fence, err)
		}
		if reopened, err := h.s.ReadReviewedLifecycleTerminal(h.ctx(), op.ID); err != nil || reopened != terminal {
			t.Fatalf("%s retained terminal evidence: %+v %v", action, reopened, err)
		}
		receipts = append(receipts, terminal)
		releases = append(releases, release)
	}
	if states[2] != states[3] {
		t.Fatal("refresh fixture was not an exact no-op")
	}
	if len(receipts) != len(actions) || len(releases) != len(actions) {
		t.Fatal("release history incomplete")
	}
}
