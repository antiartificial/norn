package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"norn/v2/cli/api"
	"norn/v2/cli/style"
)

var (
	fleetLifecycleOperationID   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	fleetLifecycleTargetID      = regexp.MustCompile(`^tgt_[0-9a-f]{64}$`)
	fleetLifecycleSourceCommit  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	fleetDesired                int
	fleetSize                   string
	fleetStrategy               string
	fleetReason                 string
	fleetTemporaryRunnerSSH     bool
	fleetIdempotencyKey         string
	fleetAllowDestructive       bool
	fleetScaleUpApprovalRunID   int64
	fleetGitHubReconcileKind    string
	fleetDispatchNonceFile      string
	fleetApprovalEnvelopeSHA256 string
	fleetConfirmLostNonce       bool
	fleetLifecycleAction        string
	fleetLifecycleSource        string
	fleetLifecycleKey           string
	fleetLifecycleRetryFile     string
	fleetLifecycleWatch         bool
	fleetLifecycleWatchInterval time.Duration
	fleetTargetAccount          string
	fleetTargetBackend          string
	fleetTargetAlias            string
	fleetTargetKey              string
	fleetTargetRetryFile        string
)

func init() {
	rootCmd.AddCommand(fleetCmd)
	fleetTopologyDraftCmd.Flags().StringVar(&fleetTopologyDraftOutput, "output", "", "Write the verified proposed document to a new private file")
	fleetDraftRevisionRequestCmd.Flags().StringVar(&draftRevisionRetryFile, "retry-file", "", "Absolute path for private request custody")
	fleetLifecycleCmd.Flags().BoolVar(&fleetLifecycleWatch, "watch", false, "Watch the authority record until interrupted")
	fleetLifecycleCmd.Flags().DurationVar(&fleetLifecycleWatchInterval, "interval", 5*time.Second, "Polling interval for --watch (1s to 1m)")
	fleetLifecycleRequestCmd.Flags().StringVar(&fleetLifecycleAction, "action", "", "Lifecycle action: install, change, refresh, teardown, or reconcile_external_removal")
	fleetLifecycleRequestCmd.Flags().StringVar(&fleetLifecycleSource, "source-commit", "", "Exact reviewed Fleet repository commit (40 lowercase hex characters)")
	fleetLifecycleRequestCmd.Flags().StringVar(&fleetLifecycleKey, "idempotency-key", "", "Stable key for retrying this exact request")
	fleetLifecycleRequestCmd.Flags().StringVar(&fleetLifecycleRetryFile, "retry-file", "", "Absolute private file retaining the request and actor binding")
	_ = fleetLifecycleRequestCmd.MarkFlagRequired("action")
	_ = fleetLifecycleRequestCmd.MarkFlagRequired("source-commit")
	fleetLifecycleRegisterTargetCmd.Flags().StringVar(&fleetTargetAccount, "account", "", "DigitalOcean account identifier")
	fleetLifecycleRegisterTargetCmd.Flags().StringVar(&fleetTargetBackend, "state-backend", "", "Credential-free s3:// state URI")
	fleetLifecycleRegisterTargetCmd.Flags().StringVar(&fleetTargetAlias, "alias", "", "Immutable cluster: or environment: alias")
	fleetLifecycleRegisterTargetCmd.Flags().StringVar(&fleetTargetKey, "idempotency-key", "", "Stable key for retrying this exact registration")
	fleetLifecycleRegisterTargetCmd.Flags().StringVar(&fleetTargetRetryFile, "retry-file", "", "Absolute private file retaining the registration and token binding")
	_ = fleetLifecycleRegisterTargetCmd.MarkFlagRequired("account")
	_ = fleetLifecycleRegisterTargetCmd.MarkFlagRequired("state-backend")
	_ = fleetLifecycleRegisterTargetCmd.MarkFlagRequired("alias")
	fleetTopologyRequestsCmd.Flags().StringVar(&topologyRequestsCursor, "cursor", "", "Continue after this draft UUID")
	fleetTopologyRequestCmd.Flags().StringVar(&topologyRequestFile, "retry-file", "", "Absolute path for private request custody")
	fleetTopologyRequestCmd.Flags().StringVar(&topologyPoolName, "pool", "", "Existing pool name")
	fleetTopologyRequestCmd.Flags().StringVar(&topologySize, "size", "", "Proposed pool size")
	fleetTopologyRequestCmd.Flags().IntVar(&topologyMin, "min", 0, "Proposed minimum")
	fleetTopologyRequestCmd.Flags().IntVar(&topologyDesired, "desired", 0, "Proposed desired capacity")
	fleetTopologyRequestCmd.Flags().IntVar(&topologyMax, "max", 0, "Proposed maximum")
	fleetCmd.AddCommand(fleetTopologyRequestsCmd, fleetTopologyRequestCmd, fleetTopologyRequestInspectCmd, fleetTopologyDiagnosticCmd, fleetTopologyDraftCmd, fleetDraftRevisionCmd, fleetDraftRevisionRequestCmd, fleetDraftRevisionRequestStatusCmd, fleetDraftRevisionPollCmd, fleetPoolsCmd, fleetValidateCmd, fleetPlanCmd, fleetReplaceCmd, fleetReconcileCmd, fleetCheckpointsCmd, fleetAttemptsCmd, fleetTargetListCmd, fleetLifecycleCmd, fleetLifecycleListCmd, fleetLifecycleControllerPollCmd, fleetMarkerRequestCmd, fleetMarkerCandidateCmd, fleetMarkerPrepareReviewCmd, fleetMarkerSelectReviewCmd, fleetMarkerReviewStatusCmd, fleetLifecycleRequestCmd, fleetLifecycleRegisterTargetCmd, fleetLifecycleStageCmd, fleetLifecycleLaunchPlanCmd, fleetLifecycleExecutionRequestCmd, fleetLifecycleExecutionWithdrawCmd, fleetLifecycleRetireClaimCmd, fleetLifecycleSelectPlanCmd, fleetLifecycleVerifyPlanCmd, fleetLifecycleRetryPlanCmd, fleetLifecycleInspectCmd, fleetLifecycleInterruptionInspectCmd, fleetReviewedLifecycleInterruptionInspectCmd, fleetLifecycleApprovalChallengeCmd, fleetLifecycleSelectReviewCmd, fleetGitHubCmd)
	fleetGitHubCmd.AddCommand(fleetGitHubStatusCmd, fleetGitHubPullRequestCmd, fleetGitHubApplyCmd, fleetGitHubPrepareCmd, fleetGitHubPrepareResetCmd, fleetGitHubExecuteCmd, fleetGitHubRerunCmd, fleetGitHubReconcileCmd)
	fleetGitHubReconcileCmd.Flags().StringVar(&fleetGitHubReconcileKind, "kind", "", "Reservation kind: pull-request or apply-dispatch")
	_ = fleetGitHubReconcileCmd.MarkFlagRequired("kind")
	fleetGitHubApplyCmd.Flags().BoolVar(&fleetAllowDestructive, "allow-destructive", false, "Acknowledge a reviewed replacement or contraction")
	fleetGitHubApplyCmd.Flags().Int64Var(&fleetScaleUpApprovalRunID, "scale-up-approval-run-id", 0, "Protected owner-approval workflow run ID for disposable Fleet ingress scale-up")
	fleetGitHubPrepareCmd.Flags().BoolVar(&fleetAllowDestructive, "allow-destructive", false, "Acknowledge a reviewed replacement or contraction")
	fleetGitHubPrepareCmd.Flags().StringVar(&fleetDispatchNonceFile, "nonce-file", "", "New absolute 0600 file for the one-time external-Mac nonce")
	fleetGitHubPrepareResetCmd.Flags().BoolVar(&fleetAllowDestructive, "allow-destructive", false, "Match the original reviewed replacement or contraction acknowledgement")
	fleetGitHubPrepareResetCmd.Flags().BoolVar(&fleetConfirmLostNonce, "confirm-lost-nonce", false, "Confirm the no-store preparation response was lost before approval or execute")
	fleetGitHubExecuteCmd.Flags().BoolVar(&fleetAllowDestructive, "allow-destructive", false, "Acknowledge a reviewed replacement or contraction")
	fleetGitHubExecuteCmd.Flags().StringVar(&fleetDispatchNonceFile, "nonce-file", "", "Existing 0600 file holding the prepared nonce")
	fleetGitHubExecuteCmd.Flags().StringVar(&fleetApprovalEnvelopeSHA256, "approval-envelope-sha256", "", "Canonical signed approval-envelope SHA-256")
	fleetGitHubRerunCmd.Flags().BoolVar(&fleetAllowDestructive, "allow-destructive", false, "Acknowledge a reviewed replacement or contraction")
	fleetGitHubRerunCmd.Flags().StringVar(&fleetApprovalEnvelopeSHA256, "approval-envelope-sha256", "", "Exact approval-envelope SHA-256 bound to the source dispatch")
	for _, command := range []*cobra.Command{fleetPlanCmd, fleetReplaceCmd, fleetReconcileCmd} {
		command.Flags().IntVar(&fleetDesired, "desired", 0, "Proposed desired node count")
		command.Flags().StringVar(&fleetSize, "size", "", "Proposed immutable provider VM size")
		command.Flags().StringVar(&fleetStrategy, "strategy", "", "Replacement strategy: blueGreen or rolling")
		command.Flags().StringVar(&fleetReason, "reason", "", "Operator reason recorded with the durable plan")
		command.Flags().BoolVar(&fleetTemporaryRunnerSSH, "temporary-runner-ssh", true, "Enable the temporary runner SSH route; set false only for a reviewed cold start")
		command.Flags().StringVar(&fleetIdempotencyKey, "idempotency-key", "", "Stable retry key (generated and printed when omitted)")
	}
	if err := fleetReplaceCmd.MarkFlagRequired("size"); err != nil {
		panic(err)
	}
}

var fleetGitHubPrepareCmd = &cobra.Command{Use: "prepare <plan-id>", Short: "Prepare an external-Mac apply and store its one-time nonce", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
	if !filepath.IsAbs(fleetDispatchNonceFile) {
		return fmt.Errorf("--nonce-file must be an absolute path")
	}
	prepared, err := client.PrepareFleetApply(args[0], fleetAllowDestructive)
	if err != nil {
		return fmt.Errorf("fleet GitHub prepare: %w", err)
	}
	if len(prepared.DispatchNonce) != 64 {
		return fmt.Errorf("fleet GitHub prepare did not return a new one-time nonce; inspect the existing preparation")
	}
	f, err := os.OpenFile(fleetDispatchNonceFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create private nonce file: %w; if the prepare response is irretrievably lost before approval or execute, run `norn fleet github prepare-reset %s --confirm-lost-nonce`", err, args[0])
	}
	written, err := f.WriteString(prepared.DispatchNonce + "\n")
	if err != nil || written != 65 {
		f.Close()
		return fmt.Errorf("write private nonce file: incomplete private nonce write; do not execute; if no approval was issued, run `norn fleet github prepare-reset %s --confirm-lost-nonce`", args[0])
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("sync private nonce file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close private nonce file: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s prepared plan %s (nonce hash %s)\n", style.Healthy.Render("recorded"), prepared.PlanID, prepared.DispatchNonceSHA256)
	return nil
}}

var fleetGitHubPrepareResetCmd = &cobra.Command{Use: "prepare-reset <plan-id>", Short: "Reset only a confirmed lost unapproved external-Mac preparation", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
	if !fleetConfirmLostNonce {
		return fmt.Errorf("--confirm-lost-nonce is required; never reset after owner approval or execute")
	}
	if err := client.ResetFleetApplyPreparation(args[0], fleetAllowDestructive); err != nil {
		return fmt.Errorf("fleet GitHub prepare reset: %w", err)
	}
	fmt.Fprintln(cmd.OutOrStdout(), style.Healthy.Render("unapproved preparation reset"))
	return nil
}}

var fleetGitHubExecuteCmd = &cobra.Command{Use: "execute <plan-id>", Short: "Execute a prepared external-Mac apply with owner approval", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
	if !filepath.IsAbs(fleetDispatchNonceFile) || len(fleetApprovalEnvelopeSHA256) != 64 {
		return fmt.Errorf("--nonce-file and a 64-character --approval-envelope-sha256 are required")
	}
	nonce, err := readPrivateFleetDispatchNonce(fleetDispatchNonceFile)
	if err != nil {
		return err
	}
	op, err := client.ExecuteFleetApply(args[0], fleetAllowDestructive, nonce, fleetApprovalEnvelopeSHA256)
	if err != nil {
		return fmt.Errorf("fleet GitHub execute: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s apply dispatch receipt %s\n", style.Healthy.Render("recorded"), op.ID)
	if value, ok := op.Payload["url"].(string); ok && value != "" {
		fmt.Fprintln(cmd.OutOrStdout(), value)
	}
	return nil
}}

// readPrivateFleetDispatchNonce binds validation and reading to one opened
// inode. The write-only nonce is sensitive until execute submits it to GitHub;
// following a swapped path or symlink here would silently authorize another
// process's value.
func readPrivateFleetDispatchNonce(path string) (string, error) {
	pre, err := os.Lstat(path)
	if err != nil || !pre.Mode().IsRegular() || pre.Mode().Perm() != 0o600 {
		return "", fmt.Errorf("--nonce-file must be an existing regular mode-0600 file")
	}
	preStat, ok := pre.Sys().(*syscall.Stat_t)
	if !ok || preStat.Uid != uint32(os.Geteuid()) || preStat.Nlink != 1 || pre.Size() != 65 {
		return "", fmt.Errorf("--nonce-file must be a single-link 65-byte private file")
	}
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", fmt.Errorf("open private nonce file: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var opened syscall.Stat_t
	if err := syscall.Fstat(fd, &opened); err != nil || opened.Dev != preStat.Dev || opened.Ino != preStat.Ino || opened.Uid != uint32(os.Geteuid()) || opened.Nlink != 1 || opened.Size != 65 || opened.Mode&syscall.S_IFMT != syscall.S_IFREG || opened.Mode&0o777 != 0o600 {
		return "", fmt.Errorf("--nonce-file changed or is not an exact private regular inode")
	}
	raw, err := io.ReadAll(io.LimitReader(file, 66))
	if err != nil || len(raw) != 65 || raw[64] != '\n' {
		return "", fmt.Errorf("read private nonce file: expected one nonce line")
	}
	return string(raw[:64]), nil
}

var fleetGitHubRerunCmd = &cobra.Command{Use: "rerun <plan-id>", Short: "Rerun one conclusively failed or cancelled external-Mac apply generation", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
	if len(fleetApprovalEnvelopeSHA256) != 64 {
		return fmt.Errorf("a 64-character --approval-envelope-sha256 is required")
	}
	op, err := client.RerunFleetApply(args[0], fleetAllowDestructive, fleetApprovalEnvelopeSHA256)
	if err != nil {
		return fmt.Errorf("fleet GitHub rerun: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s apply rerun receipt %s\n", style.Healthy.Render("recorded"), op.ID)
	if value, ok := op.Payload["url"].(string); ok && value != "" {
		fmt.Fprintln(cmd.OutOrStdout(), value)
	}
	return nil
}}

var fleetCmd = &cobra.Command{Use: "fleet", Short: "Inspect and plan GitOps-managed fleet capacity"}
var fleetGitHubCmd = &cobra.Command{Use: "github", Short: "Use the repository-scoped GitHub App fleet bridge"}

var fleetGitHubStatusCmd = &cobra.Command{
	Use: "status", Short: "Verify the fleet GitHub App installation", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		status, err := client.FleetGitHubStatus()
		if err != nil {
			return fmt.Errorf("fleet GitHub status: %w", err)
		}
		state := style.Unhealthy.Render("not connected")
		if status.Connected {
			state = style.Healthy.Render("connected")
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s  %s\n", state, status.Repository)
		if status.Message != "" {
			fmt.Fprintln(cmd.OutOrStdout(), status.Message)
		}
		if status.PilotRunID != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "disposable pilot run: %s\n", status.PilotRunID)
		}
		if !status.Connected {
			return fmt.Errorf("fleet GitHub App is not ready")
		}
		return nil
	},
}

var fleetGitHubPullRequestCmd = &cobra.Command{
	Use: "pr <plan-id>", Short: "Open or recover the reviewed fleet pull request", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		op, err := client.CreateFleetPullRequest(args[0])
		if err != nil {
			return fmt.Errorf("fleet GitHub pull request: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s pull request receipt %s\n", style.Healthy.Render("recorded"), op.ID)
		if value, ok := op.Payload["url"].(string); ok && value != "" {
			fmt.Fprintln(cmd.OutOrStdout(), value)
		}
		return nil
	},
}

var fleetGitHubApplyCmd = &cobra.Command{
	Use: "apply <plan-id>", Short: "Dispatch or recover the protected apply after review", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		op, err := client.DispatchFleetApplyWithScaleUpApproval(args[0], fleetAllowDestructive, fleetScaleUpApprovalRunID)
		if err != nil {
			return fmt.Errorf("fleet GitHub apply: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s apply dispatch receipt %s\n", style.Healthy.Render("recorded"), op.ID)
		if value, ok := op.Payload["url"].(string); ok && value != "" {
			fmt.Fprintln(cmd.OutOrStdout(), value)
		}
		return nil
	},
}

var fleetGitHubReconcileCmd = &cobra.Command{Use: "reconcile <plan-id>", Short: "Verify and seal an indefinitely queued GitHub reservation", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
	result, err := client.ReconcileFleetGitHub(args[0], fleetGitHubReconcileKind)
	if err != nil {
		return fmt.Errorf("fleet GitHub reconcile: %w", err)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%s  %s\n", result.Outcome, result.Operation.ID)
	return nil
}}

var fleetPoolsCmd = &cobra.Command{
	Use: "pools", Short: "List desired node pools from the checked-out norn-fleet document", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		inventory, err := client.FleetInventory()
		if err != nil {
			return fmt.Errorf("fleet inventory: %w", err)
		}
		if !inventory.Configured {
			return fmt.Errorf("fleet is not configured; set NORN_FLEET_CONFIG on the Norn server")
		}
		if inventory.Validation != nil && !inventory.Validation.Valid {
			printFleetValidation(cmd.OutOrStdout(), inventory.Validation)
			return fmt.Errorf("configured fleet document is invalid")
		}
		names := make([]string, 0, len(inventory.NodePools))
		for name := range inventory.NodePools {
			names = append(names, name)
		}
		sort.Strings(names)
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "POOL\tSIZE\tMIN\tDESIRED\tMAX\tSTRATEGY\tDRAIN")
		for _, name := range names {
			pool := inventory.NodePools[name]
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%s\t%s\n", name, pool.Size, pool.Min, pool.Desired, pool.Max, pool.Replacement.Strategy, pool.Replacement.DrainTimeout)
		}
		return w.Flush()
	},
}

var fleetValidateCmd = &cobra.Command{
	Use: "validate <cluster.yaml>", Short: "Run strict schema and infrastructure sanity validation", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		document, err := os.ReadFile(args[0])
		if err != nil {
			return fmt.Errorf("read fleet document: %w", err)
		}
		report, err := client.ValidateFleetDocument(string(document))
		if err != nil {
			return fmt.Errorf("fleet validation: %w", err)
		}
		printFleetValidation(cmd.OutOrStdout(), report)
		if !report.Valid {
			return fmt.Errorf("fleet document is invalid")
		}
		return nil
	},
}

var fleetPlanCmd = fleetPlanCommand("plan", "Create a durable capacity plan without changing cloud resources", "")
var fleetReplaceCmd = fleetPlanCommand("replace", "Plan immutable blue/green replacement", "blueGreen")
var fleetReconcileCmd = fleetPlanCommand("reconcile", "Record a desired-state drift reconciliation plan", "")

var fleetCheckpointsCmd = &cobra.Command{
	Use: "checkpoints <plan-id>", Short: "Show durable hands-off recovery checkpoints", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		result, err := client.FleetReconciliations(args[0])
		if err != nil {
			return fmt.Errorf("fleet checkpoints: %w", err)
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ATTEMPT\tPHASE\tSTATUS\tSTATE\tEVIDENCE")
		for index := len(result.Reconciliations) - 1; index >= 0; index-- {
			op := result.Reconciliations[index]
			phase, _ := op.Payload["phase"].(string)
			evidence, _ := op.Payload["evidenceDigest"].(string)
			state := ""
			if value, ok := op.Payload["stateSerial"].(float64); ok && value > 0 {
				state = fmt.Sprintf("%.0f", value)
			}
			attemptID, _ := op.Payload["attemptId"].(string)
			if strings.TrimSpace(attemptID) == "" {
				attemptID = "unbound"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", attemptID, phase, op.Status, state, evidence)
		}
		return w.Flush()
	},
}

var fleetAttemptsCmd = &cobra.Command{
	Use: "attempts <plan-id>", Short: "Show durable runner liveness and phase state (runner mutations are GitHub-workflow-only)", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		result, err := client.FleetRunnerAttempts(args[0])
		if err != nil {
			return fmt.Errorf("fleet runner attempts: %w", err)
		}
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "ATTEMPT\tSTATUS\tPHASE\tELAPSED\tETA\tCONFIDENCE\tHEARTBEAT\tREVISION\tRUNNER")
		for _, attempt := range result.Attempts {
			elapsed, eta, confidence := fleetAttemptTimingDisplay(attempt.Timing)
			fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%d\t%s\n", attempt.Attempt, attempt.Status, attempt.CurrentPhase, elapsed, eta, confidence, attempt.HeartbeatAt, attempt.Revision, attempt.RunnerAttemptID)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		for _, attempt := range result.Attempts {
			if message := fleetAttemptFailure(attempt); message != "" {
				fmt.Fprintf(cmd.OutOrStdout(), "Attempt %d: %s\n", attempt.Attempt, message)
			}
		}
		return nil
	},
}

func fleetAttemptFailure(attempt api.FleetRunnerAttempt) string {
	if attempt.Status != "failed" && attempt.Status != "canceled" {
		return ""
	}
	message := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, attempt.LastError))
	if message == "" {
		return "No failure detail reported; inspect the protected workflow and checkpoints."
	}
	runes := []rune(message)
	if len(runes) > 500 {
		return string(runes[:500]) + "…"
	}
	return message
}

func fleetAttemptTimingDisplay(timing *api.FleetRunnerTiming) (elapsed, eta, confidence string) {
	if timing == nil {
		return "—", "—", "—"
	}
	elapsed = (time.Duration(timing.ElapsedMs) * time.Millisecond).Round(time.Second).String()
	confidence = timing.Confidence
	if timing.Availability != "available" || timing.EstimatedRemaining == nil {
		return elapsed, "—", confidence
	}
	low := (time.Duration(timing.EstimatedRemaining.LowMs) * time.Millisecond).Round(time.Second).String()
	high := (time.Duration(timing.EstimatedRemaining.HighMs) * time.Millisecond).Round(time.Second).String()
	eta = low
	if low != high {
		eta += "–" + high
	}
	return elapsed, eta, confidence
}

func fleetPlanCommand(use, short, forcedStrategy string) *cobra.Command {
	return &cobra.Command{Use: use + " <pool>", Short: short, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		var desired *int
		if cmd.Flags().Changed("desired") {
			value := fleetDesired
			desired = &value
		}
		strategy := fleetStrategy
		if forcedStrategy != "" {
			strategy = forcedStrategy
		}
		key, err := requestIdempotencyKey(cmd, fleetIdempotencyKey, "norn-fleet-plan")
		if err != nil {
			return err
		}
		var temporaryRunnerSSH *bool
		if cmd.Flags().Changed("temporary-runner-ssh") {
			value := fleetTemporaryRunnerSSH
			temporaryRunnerSSH = &value
		}
		op, err := client.PlanFleetCapacity(args[0], desired, fleetSize, strategy, fleetReason, temporaryRunnerSSH, key)
		if err != nil {
			return fmt.Errorf("fleet plan: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s capacity plan %s (%s)\n", style.Healthy.Render("recorded"), op.ID, op.Message)
		if workflow, ok := op.Payload["workflowUrl"].(string); ok && workflow != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "review/apply: %s\n", workflow)
		}
		return nil
	}}
}

func printFleetValidation(out io.Writer, report *api.FleetValidationReport) {
	status := style.Healthy.Render("✓ valid")
	if !report.Valid {
		status = style.Unhealthy.Render("✗ invalid")
	}
	fmt.Fprintf(out, "%s  %s\n", style.Bold.Render(report.Name), status)
	for _, finding := range report.Findings {
		fmt.Fprintf(out, "  %s  %s  %s\n", finding.Severity, finding.Code, finding.Message)
	}
}

func isWorkStagingLifecycleTarget(id string, target *api.FleetTarget) bool {
	return target != nil && fleetLifecycleTargetID.MatchString(id) && target.TargetID == id && target.Provider == "digitalocean" &&
		target.ProviderAccount == "17f40050233d1cd4962b44050e82a0dd01f8dff7" && target.StateBackend == "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate"
}

func isWorkStagingLifecycleReview(challenge *api.FleetLifecycleApprovalChallenge) bool {
	if challenge == nil {
		return false
	}
	b := challenge.Binding
	return b.Target.Provider == "digitalocean" && b.Target.ProviderAccount == "17f40050233d1cd4962b44050e82a0dd01f8dff7" &&
		b.Target.StateBackend == "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate" && fleetLifecycleSourceCommit.MatchString(b.SourceCommit)
}

func printLifecycleReviewGuidance(w io.Writer, challenge *api.FleetLifecycleApprovalChallenge) {
	if !isWorkStagingLifecycleReview(challenge) {
		fmt.Fprintln(w, "Work-staging review guidance is unavailable for this target or source revision. Confirm the appropriate protected review path.")
		return
	}
	fmt.Fprintf(w, "When the existing enable variables allow it, use two separate workflow_dispatch runs at https://github.com/antiartificial/norn-fleet/actions/workflows/work-staging-lifecycle-review.yml in repository antiartificial/norn-fleet (ID 1344250967). Both runs must target protected main at the same SHA %s; this client has not verified main. First, norn-work-staging-fleet[bot] (ID 343804920) dispatches required lowercase hex64 binding_sha256=%s, decision=request, request_run_id=0. Require attempt 1, a successful validate job, actor and triggering_actor both matching that bot, and run name lifecycle-review-request-0-%s. Then antiartificial (ID 3674118) must independently and manually dispatch the same workflow with the same binding_sha256, decision=approve or deny, and request_run_id set to the positive decimal bot request run ID. Require attempt 1, a successful validate job, actor and triggering_actor both matching that human, the same main SHA, and run name lifecycle-review-<decision>-<bot-request-run-id>-%s. Submit only the human decision run ID to Norn as the review ID; never submit the bot request run. This is not an environment approval and does not execute anything.\n", challenge.Binding.SourceCommit, challenge.BindingSHA256, challenge.BindingSHA256, challenge.BindingSHA256)
}

var fleetLifecycleControllerPollCmd = &cobra.Command{
	Use: "controller-poll", Short: "Read the latest lifecycle controller poll report", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		value, err := client.FleetLifecycleControllerPoll()
		if err != nil {
			return fmt.Errorf("controller poll evidence unavailable; current status is unknown: %w", err)
		}
		if value.Report == nil {
			fmt.Fprintln(cmd.OutOrStdout(), "No lifecycle controller poll report has been recorded.")
			return nil
		}
		status := "completed"
		if value.Report.Status == "poll_failed" {
			status = "failed"
		}
		fmt.Fprintf(cmd.OutOrStdout(), "At %s, the authority recorded a controller report: sweep %s. The sweep time is not recorded. At readback, report age was %s.\nThis is one historical controller report; service liveness and executor readiness are not established.\n", value.Report.RecordedAt, status, strings.ReplaceAll(value.Recency, "_", " "))
		return nil
	},
}

var fleetLifecycleListCmd = &cobra.Command{
	Use: "lifecycles [cursor]", Short: "List retained lifecycle request identities", Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cursor := ""
		if len(args) > 0 {
			cursor = args[0]
		}
		page, err := client.FleetLifecycleDirectory(cursor)
		if err != nil {
			return fmt.Errorf("fleet lifecycle directory (requires fleet-lifecycle-directory-v1): %w", err)
		}
		w := cmd.OutOrStdout()
		fmt.Fprintln(w, "Retained request identities; reopen an operation for current progress and evidence.")
		for _, item := range page.Items {
			fmt.Fprintf(w, "%s  %s  %s  %s\n", item.ID, item.Action, item.CreatedAt, item.TargetID)
		}
		if page.NextCursor != "" {
			fmt.Fprintf(w, "Older requests: norn fleet lifecycles %s\n", page.NextCursor)
		}
		return nil
	},
}

var fleetTargetListCmd = &cobra.Command{
	Use: "targets [cursor]", Short: "List registered environment targets", Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cursor := ""
		if len(args) > 0 {
			cursor = args[0]
		}
		page, err := client.FleetTargets(cursor)
		if err != nil {
			return fmt.Errorf("fleet target directory (requires fleet-target-directory-v1): %w", err)
		}
		w := cmd.OutOrStdout()
		fmt.Fprintln(w, "Registered identities; current provider and fence state are not established by this list.")
		clean := func(value string) string {
			return strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return ' '
				}
				return r
			}, value)
		}
		for _, item := range page.Items {
			fmt.Fprintf(w, "%s  %s  %s  %s  %s\n", clean(item.TargetID), clean(strings.Join(item.Aliases, ", ")), clean(item.Provider), clean(item.ProviderAccount), clean(item.StateBackend))
		}
		if page.NextCursor != "" {
			fmt.Fprintf(w, "More targets: norn fleet targets %s\n", page.NextCursor)
		}
		return nil
	},
}

var fleetLifecycleCmd = &cobra.Command{
	Use: "lifecycle <operation-id>", Short: "Reopen a retained lifecycle operation (read-only)", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if !fleetLifecycleWatch {
			return renderFleetLifecycle(cmd.OutOrStdout(), args[0])
		}
		if fleetLifecycleWatchInterval < time.Second || fleetLifecycleWatchInterval > time.Minute {
			return fmt.Errorf("watch interval must be between 1s and 1m")
		}
		return watchFleetLifecycle(cmd.Context(), cmd.OutOrStdout(), fleetLifecycleWatchInterval, func(w io.Writer) error {
			return renderFleetLifecycle(w, args[0])
		})
	},
}

// watchFleetLifecycle prints a validated snapshot when its display changes and
// confirms unchanged reads. Read failures mark the last display stale and do
// not infer completion or cause an operation mutation.
func watchFleetLifecycle(ctx context.Context, w io.Writer, interval time.Duration, read func(io.Writer) error) error {
	var previous string
	var unavailable bool
	if _, err := fmt.Fprintln(w, "Watching lifecycle record; interrupt to stop. Each snapshot is a point-in-time observation."); err != nil {
		return err
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		var snapshot bytes.Buffer
		if err := read(&snapshot); err != nil {
			if !unavailable {
				if _, err := fmt.Fprintln(w, "Authority read unavailable; the last snapshot may be out of date. Retrying read-only."); err != nil {
					return err
				}
			}
			unavailable = true
		} else {
			if unavailable {
				if _, err := fmt.Fprintln(w, "Authority read restored."); err != nil {
					return err
				}
			}
			if unavailable || snapshot.String() != previous {
				if _, err := fmt.Fprintf(w, "\nObserved %s\n%s", time.Now().UTC().Format(time.RFC3339), snapshot.String()); err != nil {
					return err
				}
				previous = snapshot.String()
			} else {
				if _, err := fmt.Fprintf(w, "Authority read confirmed %s; snapshot unchanged.\n", time.Now().UTC().Format(time.RFC3339)); err != nil {
					return err
				}
			}
			unavailable = false
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func interruptionInterpretation(terminal, journalStart, consistent bool, next, state string) (string, string) {
	if terminal && !journalStart {
		return "conflict: terminal recorded without a journal start", interruptionGuidance("investigate_conflicting_records")
	}
	if next == "inspect_unconfirmed_start" && state != "matches_reviewed_state" {
		next = "investigate_current_state"
	}
	if consistent {
		return "consistent", interruptionGuidance(next)
	}
	return "conflicted", interruptionGuidance(next)
}

func interruptionGuidance(action string) string {
	switch action {
	case "inspect_unconfirmed_start":
		return "inspect the authority and execution journal for a possible start"
	case "inspect_interrupted_effect":
		return "inspect the execution journal, executor and current state before recovery"
	case "inspect_terminal_and_journal":
		return "compare terminal evidence with the execution journal"
	case "review_held_fence_recovery":
		return "review terminal evidence and held fences using the recovery procedure"
	case "investigate_current_state":
		return "investigate current state and version against the reviewed plan and terminal evidence"
	case "investigate_conflicting_records":
		return "investigate conflicting records by comparing authority and journal evidence"
	default:
		return "inspect the operation and journal; recorded guidance is unrecognized"
	}
}

func printLifecycleWorkloadObservation(w io.Writer, observation *api.FleetLifecycleWorkloadObservation, clean func(string) string) {
	if observation == nil {
		return
	}
	fmt.Fprintf(w, "Historical application response: verified at %s and recorded at %s; the application answered for the scoped evidence then.\n", clean(observation.ObservedAt), clean(observation.RecordedAt))
	fmt.Fprintf(w, "Workload evidence: plan %s; post-state %s; terminal %s; contract %s; observation %s; nonce %s; response %s.\n", clean(observation.PlanDigest), clean(observation.PostStateSHA256), clean(observation.TerminalEvidenceSHA256), clean(observation.ContractSHA256), clean(observation.ObservationSHA256), clean(observation.NonceSHA256), clean(observation.ResponseSHA256))
	fmt.Fprintln(w, "Current application health and readiness are unknown. This historical evidence does not authorize apply or release either fence.")
}

func printLifecycleApprovalDenial(w io.Writer, denial *api.LifecycleApprovalDenialObservation, clean func(string) string) {
	fmt.Fprintf(w, "Approval denied at %s and recorded at %s. This denial does not authorize execution or retry, establish freshness, widen scope, or release either fence.\n", clean(denial.Evidence.ObservedAt), clean(denial.RecordedAt))
	fmt.Fprintf(w, "Denial evidence: decision %s; request run %d; selected review run %d.\n", clean(denial.Evidence.Decision), denial.Evidence.RequestRunID, denial.Evidence.ReviewRunID)
}

func renderFleetLifecycle(w io.Writer, operationID string) error {
	op, err := client.FleetLifecycleOperation(operationID)
	if err != nil {
		return fmt.Errorf("fleet lifecycle read (requires fleet-lifecycle-read-v1): %w", err)
	}
	clean := func(value string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, value)
	}
	fmt.Fprintf(w, "Operation: %s\nTarget: %s\nAction: %s\nRequest record phase: %s\nRevision: %d\nSource: %s\n", clean(op.ID), clean(op.TargetID), clean(op.Action), clean(op.Phase), op.Revision, clean(op.SourceCommit))
	if op.ApprovalDenial != nil {
		fmt.Fprintln(w, "At this authority read: Approval denied.")
	} else if op.Progress != nil {
		fmt.Fprintf(w, "At this authority read: %s\n", clean(op.Progress.Message))
	}
	if op.EffectStart != nil {
		fmt.Fprintln(w, "Phase describes the request record; effect evidence is shown separately below.")
	}
	if op.Phase == "requested" && op.PlanSelection == nil && op.PlanLaunch == nil && (op.Action == "install" || op.Action == "change" || op.Action == "refresh" || op.Action == "teardown") {
		confirmed := false
		if fleetLifecycleOperationID.MatchString(op.ID) && fleetLifecycleTargetID.MatchString(op.TargetID) && fleetLifecycleSourceCommit.MatchString(op.SourceCommit) {
			target, targetErr := client.FleetTarget(op.TargetID)
			confirmed = targetErr == nil && isWorkStagingLifecycleTarget(op.TargetID, target)
		}
		if confirmed {
			fmt.Fprintf(w, "No plan has been selected or dispatched by Norn. For this confirmed work-staging target, once configured, use https://github.com/antiartificial/norn-fleet/actions/workflows/plan.yml only if protected main currently points to source revision %s; this client has not verified main. Set fleet_environment=staging/nyc3, lifecycle_operation_id=%s and lifecycle_action=%s. If main has moved, inspect the operation before creating a request for the intended revision. Selection and verification are separate.\n", op.SourceCommit, op.ID, op.Action)
		} else {
			fmt.Fprintln(w, "Plan creation guidance is unavailable for this operation. Confirm its identity and target with the authority.")
		}
	}
	if op.Plan != nil && op.Plan.TeardownOverlaySHA256 != "" {
		fmt.Fprintf(w, "Teardown source overlay: %s (execution unavailable until qualified)\n", clean(op.Plan.TeardownOverlaySHA256))
	}
	if op.Plan != nil && op.Plan.SourceManifestSHA256 != "" {
		fmt.Fprintf(w, "Initialized source manifest: %s (execution binding requires separate verification)\n", clean(op.Plan.SourceManifestSHA256))
	}
	for _, stage := range op.StageRequests {
		message := "Dispatch or evidence is unconfirmed; inspect the operation and journal before retrying."
		if stage.Observation != nil {
			diagnostics := map[string]string{"broker_auth_rejected": "The local broker returned an authentication rejection. ", "broker_credential_unavailable": "The broker credential could not be read. ", "broker_transport_unconfirmed": "The local verifier connection was not confirmed. ", "broker_response_unconfirmed": "The local verifier response could not be confirmed. "}
			message = diagnostics[stage.Observation.Code] + message
		}
		if stage.Status == "dispatch_unconfirmed" && stage.Progress != nil && stage.Observation == nil {
			freshness := "Current controller activity is unconfirmed."
			if stage.ProgressRecent {
				freshness = "The heartbeat was recent when this record was read."
			}
			message = fmt.Sprintf("At %s, the controller reported monitoring the broker request. %s Broker acceptance and plan completion remain unconfirmed.", clean(stage.Progress.RecordedAt), freshness)
		}
		if stage.Status == "queued" {
			message = "Queued; waiting for the verifier."
			if stage.Request.Stage == "plan" {
				message = "Queued; waiting for the verifier and confirmed plan readiness."
				if wait := stage.WaitObservation; wait != nil {
					reason := map[string]string{"broker_auth_rejected": "the verifier broker rejected its credential", "broker_credential_unavailable": "the verifier broker credential could not be read", "implementation_unavailable": "plan inputs, a candidate, or an enabled planner were unavailable", "implementation_unconfirmed": "plan readiness could not be confirmed"}[wait.Code]
					message = fmt.Sprintf("At %s, %s. This is historical; current readiness is unknown.", clean(wait.RecordedAt), reason)
				}
			}
			if stage.Request.Stage == "refresh-inputs" && stage.WaitObservation != nil {
				message = "The verifier could not confirm refresh input preparation was available; this historical observation does not confirm current readiness."
			}
			if stage.Request.Stage == "admit" {
				message = "Queued; verifier and containment implementation availability are not confirmed by this record."
				if wait := stage.WaitObservation; wait != nil {
					reason := "could not confirm containment implementation availability"
					if wait.Code == "implementation_unavailable" {
						reason = "reported the containment implementation unavailable"
					}
					message = fmt.Sprintf("At %s, the verifier %s. This is historical; current readiness is unconfirmed.", clean(wait.RecordedAt), reason)
				}
			}
		} else if stage.Status == "evidence_recorded" {
			message = "Stage evidence recorded."
			if stage.Request.Stage == "refresh-inputs" {
				message = "The verifier reported private refresh inputs prepared; this historical report does not approve a plan or establish current state. Request plan preparation next. The verifier checks that a saved candidate or enabled planner is ready before dispatch."
			}
		}
		fmt.Fprintf(w, "Stage %s: %s\n", clean(stage.Request.Stage), message)
	}
	if reservation := op.ReservationObservation; reservation != nil {
		if reservation.Status == "held" {
			fmt.Fprintf(w, "Target fence observed held at %s (generation %d, authority epoch %d); this does not authorize an apply.\n", clean(reservation.ObservedAt), reservation.FenceGeneration, reservation.AuthorityEpoch)
		} else {
			fmt.Fprintln(w, "The current target reservation could not be verified. Inspect the fence before any action.")
		}
		if op.Action != "reconcile_external_removal" && op.EffectStart == nil && op.ApprovalDenial == nil {
			fmt.Fprintln(w, "Review selection is locked while the target reservation exists or cannot be confirmed.")
		}
	}
	if op.EffectStart != nil {
		fmt.Fprintf(w, "Start recorded: %s (fence generation %d, authority epoch %d)\n", clean(op.EffectStart.RecordedAt), op.EffectStart.FenceGeneration, op.EffectStart.AuthorityEpoch)
		if op.EffectStart.Status == "outcome_unknown" {
			fmt.Fprintln(w, "Effect outcome is unknown. Inspect the journal, fence, provider and state evidence before any retry.")
		} else if op.EffectStart.Status == "scope_verified" {
			if op.WorkloadObservation == nil {
				fmt.Fprintln(w, "Reviewed state and provider scope verified at the terminal observation; current state may have changed. Workload readiness has not been checked; this does not release either fence.")
			} else {
				fmt.Fprintln(w, "Reviewed state and provider scope verified at the terminal observation; current state may have changed. Workload readiness remains not checked; a historical application response is shown below, but current health is unknown. This does not release either fence.")
			}
		} else if op.TerminalObservation != nil && op.TerminalObservation.ContractReport != nil {
			fmt.Fprintln(w, "Post-state and provider absence verified at the terminal observation; current state may have changed. The terminal verifier reported the Fleet contract check passed for the reviewed plan and post-state. This does not release the fence or prove protected destroy.")
		} else {
			fmt.Fprintln(w, "Post-state and provider absence verified at the terminal observation; current state may have changed. This receipt does not record whether the Fleet contract check was verified. It does not release the fence or prove protected destroy.")
		}
	}
	if op.TerminalObservation != nil {
		fmt.Fprintf(w, "Post-state: %s serial %d version %s\nTerminal evidence: %s\n", clean(op.TerminalObservation.PostLineage), op.TerminalObservation.PostSerial, clean(op.TerminalObservation.PostBackendVersionID), clean(op.TerminalObservation.TerminalEvidenceSHA256))
		if op.TerminalObservation.PostVersion != nil {
			fmt.Fprintf(w, "State format version: %d\nProvider absence observation digests: %s, %s\n", *op.TerminalObservation.PostVersion, op.TerminalObservation.FirstProviderZeroSHA256, op.TerminalObservation.SecondProviderZeroSHA256)
		} else {
			fmt.Fprintln(w, "State format and provider observation digests are unavailable; the locked recovery read requires a newer authority.")
		}
	}
	if op.ScopedTerminalObservation != nil {
		fmt.Fprintf(w, "Verified post-state: %s serial %d version %s\nTerminal evidence: %s\n", clean(op.ScopedTerminalObservation.PostLineage), op.ScopedTerminalObservation.PostSerial, clean(op.ScopedTerminalObservation.PostBackendVersionID), clean(op.ScopedTerminalObservation.TerminalEvidenceSHA256))
	}
	printLifecycleWorkloadObservation(w, op.WorkloadObservation, clean)
	if op.BackendObservation != nil {
		fmt.Fprintf(w, "Backend journal: recorded %s; fence held when observed %s (generation %d). This is not a current fence status.\n", clean(op.BackendObservation.JournalCompletedAt), clean(op.BackendObservation.RecordedAt), op.BackendObservation.WriterGeneration)
	}
	if challenge := op.ApprovalChallenge; challenge != nil {
		if op.EffectStart == nil && op.ApprovalDenial == nil {
			fmt.Fprintf(w, "Approval challenge: %s\nThis challenge does not authorize execution. Fresh state verification is required before execution.\n", clean(challenge.BindingSHA256))
			printLifecycleReviewGuidance(w, challenge)
		} else {
			fmt.Fprintf(w, "Historical approval challenge: %s\n", clean(challenge.BindingSHA256))
		}
	}
	if selected := op.ApprovalReviewSelection; selected != nil {
		fmt.Fprintf(w, "GitHub review run %d (https://github.com/antiartificial/norn-fleet/actions/runs/%d): ", selected.ReviewRunID, selected.ReviewRunID)
		if denial := op.ApprovalDenial; denial != nil {
			printLifecycleApprovalDenial(w, denial, clean)
		} else if op.ApprovalReview == nil {
			fmt.Fprintln(w, "selected; independent verification is not yet recorded. Check the GitHub review and verifier.")
		} else if op.EffectStart == nil {
			fmt.Fprintf(w, "independently verified at %s. Fresh state verification is required; this does not authorize execution.\n", clean(op.ApprovalReview.ObservedAt))
		} else if op.EffectStart.Status == "scope_verified" {
			fmt.Fprintf(w, "independently verified at %s; the reviewed scope was verified and workload readiness remains unchecked.\n", clean(op.ApprovalReview.ObservedAt))
		} else {
			fmt.Fprintf(w, "independently verified at %s; the recorded start outcome is unconfirmed.\n", clean(op.ApprovalReview.ObservedAt))
		}
	}
	if inspection := op.InterruptionInspection; inspection != nil {
		fmt.Fprintf(w, "Interruption inspection %s: %s. This does not authorize retry or release.\n", clean(inspection.Request.AttemptID), clean(inspection.Status))
	}
	if observation := op.InterruptionObservation; observation != nil {
		e := observation.Evidence
		status, next := interruptionInterpretation(*e.AuthorityTerminalObserved, *e.JournalStartObserved, *e.ObservationsConsistent, e.NextAction, e.StateRelation)
		fmt.Fprintf(w, "Historical interruption observation %s: authority start=%t; journal start=%t; state=%s; records %s. Next inspection: %s. Current conditions and provider absence are not established; retry and release are not authorized.\n", clean(e.ObservedAt), *e.AuthorityStartObserved, *e.JournalStartObserved, clean(e.StateRelation), clean(status), clean(next))
	}
	if inspection := op.LifecycleInterruptionInspection; inspection != nil {
		fmt.Fprintf(w, "Lifecycle interruption inspection %s: %s. This does not authorize retry or release.\n", clean(inspection.Request.AttemptID), clean(inspection.Status))
	}
	if observation := op.LifecycleInterruptionObservation; observation != nil {
		e := observation.Evidence
		status, next := interruptionInterpretation(*e.AuthorityTerminalObserved, *e.JournalStartObserved, *e.ObservationsConsistent, e.NextAction, e.StateRelation)
		fmt.Fprintf(w, "Historical lifecycle interruption observation %s: authority start=%t; journal start=%t; state=%s; records %s. Next inspection: %s. Workload readiness was not checked; retry and release are not authorized.\n", clean(e.ObservedAt), *e.AuthorityStartObserved, *e.JournalStartObserved, clean(e.StateRelation), clean(status), clean(next))
	}
	if inspection := op.Inspection; inspection != nil {
		fmt.Fprintf(w, "Inspection %s: %s. This request does not authorize release.\n", clean(inspection.Request.AttemptID), clean(inspection.Status))
	}
	if p := op.ReleasePreflightObservation; p != nil {
		fmt.Fprintf(w, "Release preflight observed %s and recorded %s (attempt %s): the inspector reported the executor isolated, selected writer key and native lock absent, and both fences held. Credential issuance, in-flight writes and current conditions remain unconfirmed; this does not authorize release.\n", clean(p.ObservedAt), clean(p.RecordedAt), clean(p.AttemptID))
		if p.VisibleWritableKeyCount != nil {
			fmt.Fprintf(w, "Account census: %d visible write-capable key(s).\n", *p.VisibleWritableKeyCount)
		}
	}
	if p := op.HandoffObservation; p != nil {
		fmt.Fprintf(w, "Handoff intent observed %s and recorded %s (attempt %s): the inspector reported the backend fence held during the observation. Current conditions remain unconfirmed; this does not release a fence or authorize an effect. Inspect the current fences and journal before recovery.\n", clean(p.ObservedAt), clean(p.RecordedAt), clean(p.HandoffAttemptID))
	}
	if op.Phase == "planned" && op.EffectStart == nil && op.ApprovalObservation == nil && op.ApprovalRequest == nil && op.ApprovalChallenge == nil {
		fmt.Fprintln(w, "Plan recorded. Approval has not been recorded.")
	}
	if selection := op.PlanSelection; selection != nil {
		fmt.Fprintf(w, "Selected protected plan run: %d (recorded %s)\nSelection does not dispatch, approve, or apply the plan.\n", selection.PlanRunID, clean(selection.RequestedAt))
	}
	if execution := op.ExecutionRequest; execution != nil {
		switch execution.Status {
		case "queued":
			fmt.Fprintln(w, "Execution request queued; controller activity is unconfirmed. Any recorded check is historical.")
		case "review_superseded":
			fmt.Fprintln(w, "The reviewed approval was replaced before this request was claimed. Create a new operation for the current review.")
		case "withdrawn":
			if execution.RetiredClaim != nil {
				fmt.Fprintf(w, "Execution claim %s retired at %s before reservation. No effect was cancelled and no fence was released; create a new operation for another execution request.\n", clean(execution.RetiredClaim.AttemptID), clean(execution.Withdrawal.WithdrawnAt))
			} else {
				fmt.Fprintf(w, "Execution request withdrawn at %s before claim. No effect was cancelled and no fence was released; create a new operation for another execution request.\n", clean(execution.Withdrawal.WithdrawnAt))
			}
		case "dispatch_unconfirmed":
			if op.EffectStart != nil {
				fmt.Fprintln(w, "The controller claimed execution; start evidence is shown below.")
			} else if op.AdmissionObservation != nil {
				fmt.Fprintln(w, "The controller claimed execution and backend admission was recorded. No effect start is recorded; inspect admission and fence evidence before the next action.")
			} else if op.ReservationObservation != nil && op.ReservationObservation.Status == "held" {
				fmt.Fprintln(w, "The controller claimed execution and the target reservation was observed held. Admission is not recorded; inspect the operation and journal before any retry.")
			} else {
				fmt.Fprintln(w, "The controller claimed execution; dispatch is unconfirmed. Inspect the operation and journal before any retry.")
			}
		}
		if !*execution.ReviewCurrent && execution.Claim != nil {
			fmt.Fprintln(w, "The selected review has changed; the claim remains unconfirmed.")
		}
		if execution.Claim != nil {
			fmt.Fprintf(w, "Execution attempt: %s\n", clean(execution.Claim.AttemptID))
		}
	}
	if v := op.ExternalRemovalExecutionWithdrawal; v != nil {
		fmt.Fprintf(w, "Reconciliation execution request withdrawn at %s before dispatch and start. Withdrawal does not release fences; inspect their current status and recover separately.\n", clean(v.WithdrawnAt))
	}
	if request := op.ExternalRemovalExecutionRequest; request != nil && op.ExternalRemovalExecutionDispatch == nil && op.ExternalRemovalExecutionWithdrawal == nil {
		if op.ExternalRemovalExecutionPreflight != nil {
			fmt.Fprintf(w, "Reconciliation execution requested at %s. No dispatch is recorded; the latest controller observation is shown below.\n", clean(request.RequestedAt))
		} else {
			fmt.Fprintf(w, "Reconciliation execution requested at %s. No dispatch is recorded; a separately configured verifier is required.\n", clean(request.RequestedAt))
		}
	}
	if p := op.ExternalRemovalExecutionPreflight; p != nil && op.ExternalRemovalExecutionDispatch == nil && op.ExternalRemovalExecutionWithdrawal == nil {
		descriptions := map[string]string{"authority_unconfirmed": "the operation or reservation could not be confirmed", "admission_expired": "the backend admission had expired", "containment_unavailable": "the writer and credential-issuer containment implementation was unavailable", "containment_unconfirmed": "writer and credential-issuer containment could not be confirmed", "executor_unavailable": "executor readiness could not be confirmed; check the executor listener and its readiness checks", "executor_not_ready": "the executor reported it was not ready; check its runtime and containment readiness"}
		fmt.Fprintf(w, "At %s, the controller reported %s. This is a historical observation; current readiness remains unconfirmed.\n", clean(p.RecordedAt), descriptions[p.Code])
	}
	if dispatch := op.ExternalRemovalExecutionDispatch; dispatch != nil && op.EffectStart == nil {
		fmt.Fprintf(w, "Reconciliation dispatch recorded at %s; delivery and effect are unconfirmed. Inspect the executor and journal before recovery. Do not resend.\n", clean(dispatch.RecordedAt))
	}
	if d := op.TerminalDiagnostic; d != nil && op.ScopedTerminalObservation == nil {
		fmt.Fprintf(w, "Terminal verification could not be confirmed at %s. Check the verifier, credentials, state and provider evidence; reopen the operation. Do not repeat the effect based on this diagnostic.\n", clean(d.RecordedAt))
	}
	if r := op.ExecutionReturned; r != nil && op.ScopedTerminalObservation == nil {
		fmt.Fprintf(w, "The controller reported the effect returned at %s. Infrastructure scope is not independently verified, workload readiness is not checked. This report does not release a fence.\n", clean(r.RecordedAt))
	}
	if d := op.ExecutionDispatch; d != nil && op.EffectStart == nil {
		fmt.Fprintf(w, "Dispatch prepared at %s; delivery and effect are unconfirmed. Inspect the executor and journal before recovery. Do not resend.\n", clean(d.RecordedAt))
	}
	if p := op.ExecutionPreflight; p != nil && op.ExecutionRequest != nil && op.ExecutionRequest.Status == "queued" {
		descriptions := map[string]string{"review_unconfirmed": "the reviewed approval could not be verified", "broker_unavailable": "the admission listener could not be reached", "containment_unavailable": "the verifier reported that continuous writer and credential-issuer containment is unavailable", "containment_unconfirmed": "the controller could not confirm whether the containment implementation is available", "isolation_unconfirmed": "executor identity and writer isolation could not be confirmed", "load_balancer_vpc_unknown": "the verifier reported a load balancer VPC association was unknown or missing; inspect the reviewed plan and its source", "load_balancer_vpc_protected": "the verifier reported a load balancer association with a protected VPC; inspect the reviewed plan and management scope", "protected_scope_unconfirmed": "protected management resources could not be verified against the plan; inspect management-scope evidence and the plan's VPC and tag associations; the cause was not reported", "executor_unavailable": "executor readiness could not be confirmed; check the executor listener and its readiness checks", "executor_not_ready": "the executor reported it was not ready; check its runtime and containment readiness", "source_unconfirmed": "the protected source could not be verified", "state_unconfirmed": "the reviewed state could not be verified", "authority_changed": "the authority or registered target could not be confirmed against the controller configuration, or changed during the check"}
		code := p.Code
		if p.Detail != nil {
			code = *p.Detail
		}
		fmt.Fprintf(w, "Last controller check at %s: %s. This is a historical observation; reopen the operation for current progress.\n", clean(p.RecordedAt), descriptions[code])
	}
	if launch := op.PlanLaunch; launch != nil {
		switch launch.Status {
		case "queued":
			fmt.Fprintln(w, "Plan launch queued; waiting for the controller.")
		case "dispatch_unconfirmed":
			fmt.Fprintln(w, "Plan launch claimed; dispatch is unconfirmed. Check GitHub and the controller before starting another run.")
		case "dispatch_reported":
			fmt.Fprintln(w, "The launcher reported a GitHub run; independent verification is still required.")
		case "run_selected":
			fmt.Fprintln(w, "A plan run has been selected; selection alone does not establish which dispatch created it.")
		}
		if launch.Report != nil {
			fmt.Fprintf(w, "Reported run: https://github.com/antiartificial/norn-fleet/actions/runs/%d\n", launch.Report.RunID)
		}
	}
	if verification := op.PlanVerification; verification != nil {
		if verification.Claim != nil && verification.Claim.AttemptID != "" {
			fmt.Fprintf(w, "Verification attempt %d: %s\n", verification.Claim.Generation, clean(verification.Claim.AttemptID))
		}
		if verification.ClaimedRetry != nil {
			fmt.Fprintf(w, "Replacement claim follows retry of attempt %s; this is historical and does not authorize apply.\n", clean(verification.ClaimedRetry.PreviousAttemptID))
		}
		if diagnostic := verification.Diagnostic; diagnostic != nil {
			if diagnostic.Code == "plan_state_review_required" {
				fmt.Fprintf(w, "At %s, the verifier reported a state change requiring separate review, such as drift, an import, a resource move or a deposed instance. Full source and state verification did not complete. No plan review or approval was recorded; inspect the protected plan. This report does not authorize a state change.\n", clean(diagnostic.RecordedAt))
			} else if diagnostic.Code == "plan_inputs_changed" {
				fmt.Fprintf(w, "At %s, the verifier reported an input changed during plan verification. No plan review or approval was recorded. Inspect the operation, target, source and current state before preparing another plan.\n", clean(diagnostic.RecordedAt))
			} else {
				fmt.Fprintf(w, "At %s, the verifier reported that the candidate has failed, unresolved or unsupported checks. Full source and state verification did not complete. Inspect the protected plan and create a new operation with a corrected plan; this is not approval.\n", clean(diagnostic.RecordedAt))
			}
		}
		switch verification.Status {
		case "queued":
			fmt.Fprintln(w, "Plan verification queued; waiting for the verifier.")
		case "retry_queued":
			fmt.Fprintln(w, "Plan verification retry queued; the previous attempt is fenced.")
		case "dispatch_unconfirmed":
			if verification.Diagnostic != nil {
				fmt.Fprintln(w, "No verified plan review was recorded.")
			} else {
				fmt.Fprintln(w, "Verifier claimed the request; dispatch or review is unconfirmed. Reopen this operation and inspect the verifier before retrying.")
			}
		case "review_recorded":
			fmt.Fprintln(w, "Verified plan review recorded.")
		}
	}
	if op.Plan != nil {
		fmt.Fprintf(w, "Plan: %s\nAccount: %s\n", clean(op.Plan.Digest), clean(op.Plan.Account))
		if op.Plan.State.Absent {
			fmt.Fprintln(w, "State: No prior state object")
		} else {
			fmt.Fprintf(w, "State: %s serial %d version %s\n", clean(op.Plan.State.Lineage), op.Plan.State.Serial, clean(op.Plan.State.BackendVersion))
		}
	}
	if review := op.PlanReview; review != nil {
		fmt.Fprintln(w, "Reviewed resources (externally absent; state entries to remove):")
		for _, resource := range review.Resources {
			fmt.Fprintf(w, "  %s  %s  %s\n", clean(resource.Address), clean(resource.Type), clean(resource.ID))
		}
		if len(review.DatabaseAddresses) == 0 {
			fmt.Fprintln(w, "Database scope: no database resources in this review.")
		} else {
			fmt.Fprintln(w, "Database scope:")
			for _, address := range review.DatabaseAddresses {
				fmt.Fprintf(w, "  %s\n", clean(address))
			}
		}
		for _, output := range review.Outputs {
			if *output.Sensitive {
				fmt.Fprintf(w, "Output %s: sensitive values redacted\n", clean(output.Name))
			} else {
				fmt.Fprintf(w, "Output %s: %s -> %s\n", clean(output.Name), clean(output.BeforeJSON), clean(output.AfterJSON))
			}
		}
	}
	if review := op.LifecyclePlanReview; review != nil {
		fmt.Fprintf(w, "Lifecycle plan review: %s\n", clean(review.Outcome))
		fmt.Fprintln(w, "Selected topology fields are shown below; review the protected plan for the complete provider diff.")
		for _, resource := range review.Resources {
			after := resource.AfterID
			if after == "" && (resource.Change == "create" || resource.Change == "replace") {
				after = "unknown"
			}
			fmt.Fprintf(w, "  %s  %s  %s  before=%s after=%s\n", clean(resource.Address), clean(resource.Type), clean(resource.Change), clean(resource.BeforeID), clean(after))
			for _, detail := range resource.TopologyDetails {
				afterValue := detail.AfterJSON
				if detail.AfterUnknown {
					afterValue = "unknown until execution"
				}
				fmt.Fprintf(w, "    %s: %s -> %s\n", clean(detail.Field), clean(detail.BeforeJSON), clean(afterValue))
			}
		}
		if len(review.DatabaseAddresses) == 0 {
			fmt.Fprintln(w, "Database scope: no database resources in this review.")
		} else {
			fmt.Fprintln(w, "Database scope:")
			for _, address := range review.DatabaseAddresses {
				fmt.Fprintf(w, "  %s\n", clean(address))
			}
		}
		for _, output := range review.Outputs {
			if *output.Sensitive {
				fmt.Fprintf(w, "Output %s: sensitive values redacted\n", clean(output.Name))
			} else if output.AfterUnknown {
				fmt.Fprintf(w, "Output %s: %s -> unknown until execution\n", clean(output.Name), clean(output.BeforeJSON))
			} else {
				fmt.Fprintf(w, "Output %s: %s -> %s\n", clean(output.Name), clean(output.BeforeJSON), clean(output.AfterJSON))
			}
		}
	}
	if approval := op.ApprovalObservation; approval != nil {
		status := "Fresh protected checks are required before any new effect."
		if *approval.Expired {
			status = "This observation has expired."
		}
		fmt.Fprintf(w, "Independent human decision run observed %s; observation valid until %s. %s\nGitHub decision run: %s\n", clean(approval.RecordedAt), clean(approval.ExpiresAt), status, clean(approval.GitHubRunURL))
	}
	if request := op.ApprovalRequest; request != nil {
		status := "No admission observation is recorded here. An explicit independent human decision run from the two-dispatch protected workflow is required before admission; the bot request run is never approval. If admission was attempted, inspect the backend journal before retrying."
		if op.ApprovalObservation != nil || op.AdmissionObservation != nil {
			status = "Fresh verification is required before any new effect."
		}
		fmt.Fprintf(w, "Approval request recorded %s. %s\nReview binding: %s\nExecutor: %s / %s\n", clean(request.RecordedAt), status, clean(request.ApprovalBindingSHA256), clean(request.Binding.HostID), clean(request.Binding.InvocationID))
		fmt.Fprintln(w, "Independent writer and credential-issuer containment is required for admission and throughout execution. This record does not establish current containment readiness.")
		if request.Binding.SpacesWriterKeySHA256 != "" {
			fmt.Fprintf(w, "Spaces writer key ID digest: %s\n", clean(request.Binding.SpacesWriterKeySHA256))
		} else {
			fmt.Fprintln(w, "Spaces writer key ID digest: not recorded; create a new reconciliation operation to prepare a new approval.")
		}
		if request.Binding.SourceManifestSHA256 != "" {
			fmt.Fprintf(w, "Initialized source manifest digest: %s\n", clean(request.Binding.SourceManifestSHA256))
		} else {
			fmt.Fprintln(w, "Initialized source manifest digest: not recorded; inspect any held fences before creating a new reconciliation operation and approval.")
		}
		if op.ApprovalObservation == nil && op.AdmissionObservation == nil && request.Binding.SpacesWriterKeySHA256 != "" && request.Binding.SourceManifestSHA256 != "" {
			b := request.Binding
			if op.Plan != nil && b.TargetID == op.TargetID && b.AccountID == "17f40050233d1cd4962b44050e82a0dd01f8dff7" && op.Plan.Account == b.AccountID && b.Backend == "norn-work-fleet-state/staging/nyc3/terraform.tfstate" && b.StateBackendURI == "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate" && b.SourceCommit == op.SourceCommit && fleetLifecycleSourceCommit.MatchString(op.SourceCommit) {
				fmt.Fprintf(w, "When the existing enable variables allow it, use two separate workflow_dispatch runs at https://github.com/antiartificial/norn-fleet/actions/workflows/work-staging-external-removal-review.yml in repository antiartificial/norn-fleet (ID 1344250967). Both runs must target protected main at the same SHA %s; this client has not verified main. First, norn-work-staging-fleet[bot] (ID 343804920) dispatches required lowercase hex64 binding_sha256=%s, decision=request, request_run_id=0. Require attempt 1, a successful validate job, actor and triggering_actor both matching that bot, and run name external-removal-review-request-0-%s. Then antiartificial (ID 3674118) must independently and manually dispatch the same workflow with the same binding_sha256, decision=approve or deny, and request_run_id set to the positive decimal bot request run ID. Require attempt 1, a successful validate job, actor and triggering_actor both matching that human, the same main SHA, and run name external-removal-review-<decision>-<bot-request-run-id>-%s. Submit only the human decision run ID to Norn as the review ID; never submit the bot request run. This is not an environment approval and does not execute anything.\n", op.SourceCommit, clean(request.ApprovalBindingSHA256), clean(request.ApprovalBindingSHA256), clean(request.ApprovalBindingSHA256))
			} else {
				fmt.Fprintln(w, "Work-staging reconciliation review guidance is unavailable for this target or source revision. Confirm the appropriate protected review path.")
			}
		}
	}
	if admission := op.AdmissionObservation; admission != nil {
		fence := "was not confirmed held"
		if *admission.BackendFenceHeldAtObservation {
			fence = "was held"
		}
		expiry := "expires " + clean(admission.JournalExpiresAt)
		if *admission.Expired {
			expiry = "admission expired"
		}
		fmt.Fprintf(w, "Backend admission recorded %s (generation %d); %s. Fence %s when observed %s; current fence state is not established by this record.\n", clean(admission.JournalAdmittedAt), admission.WriterGeneration, expiry, fence, clean(admission.ObservedAt))
	}
	if op.ApprovalSHA256 != "" {
		fmt.Fprintf(w, "Approval: %s (expires %s)\n", clean(op.ApprovalSHA256), clean(op.ApprovalExpiresAt))
	}
	if op.AttemptID != "" {
		fmt.Fprintf(w, "Attempt: %s\n", clean(op.AttemptID))
	}
	if op.EvidenceSHA256 != "" {
		fmt.Fprintf(w, "Terminal evidence: %s\n", clean(op.EvidenceSHA256))
	}
	if op.Phase == "uncertain" {
		fmt.Fprintln(w, "Next action: inspect the retained attempt, fence, provider and state evidence before any retry.")
	}
	if op.Phase == "requested" {
		fmt.Fprintln(w, "A request is recorded; no plan or provider effect is implied.")
	}
	return nil
}

var fleetLifecycleSelectReviewCmd = &cobra.Command{
	Use: "select-approval-review <operation-id> <review-run-id> [replaced-run-id]", Short: "Select a protected GitHub review for independent verification", Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		run, err := strconv.ParseUint(args[1], 10, 53)
		if err != nil || run == 0 {
			return fmt.Errorf("review run must be a positive exact integer")
		}
		var prior uint64
		if len(args) == 3 {
			prior, err = strconv.ParseUint(args[2], 10, 53)
			if err != nil || prior == 0 {
				return fmt.Errorf("replaced run must be a positive exact integer")
			}
		}
		op, err := client.FleetLifecycleOperation(args[0])
		if err != nil {
			return fmt.Errorf("reopen operation: %w", err)
		}
		if op.ApprovalChallenge == nil {
			return fmt.Errorf("prepare the approval handoff first")
		}
		if !isWorkStagingLifecycleReview(op.ApprovalChallenge) {
			return fmt.Errorf("work-staging review is unavailable for this target or source revision; no request was sent")
		}
		selected, err := client.SelectLifecycleApprovalReview(op.ID, op.ApprovalChallenge.BindingSHA256, run, prior)
		if err != nil {
			return fmt.Errorf("review selection unconfirmed; reopen the operation: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Review run %d selected; independent verification is not yet recorded. Check the GitHub review and verifier. This does not authorize execution.\n", selected.ReviewRunID)
		return nil
	},
}

var fleetLifecycleApprovalChallengeCmd = &cobra.Command{
	Use: "prepare-approval <operation-id>", Short: "Prepare a plan-bound approval handoff", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		challenge, err := client.RequestLifecycleApprovalChallenge(args[0])
		if err != nil {
			return fmt.Errorf("approval handoff unconfirmed; reopen the operation: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Approval challenge: %s\nThis challenge does not authorize execution; state must be rechecked before execution.\n", challenge.BindingSHA256)
		printLifecycleReviewGuidance(cmd.OutOrStdout(), challenge)
		return nil
	},
}

var fleetLifecycleInspectCmd = &cobra.Command{
	Use: "inspect-release <operation-id> <attempt-uuid> [replaced-attempt-uuid]", Short: "Request a read-only release preflight", Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		prior := ""
		if len(args) == 3 {
			prior = args[2]
		}
		observation, err := client.RequestExternalRemovalInspection(args[0], args[1], prior)
		if err != nil {
			return fmt.Errorf("inspection request unconfirmed; reopen the operation and reuse attempt %s only for the same prior attempt: %w", args[1], err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Inspection %s: %s. This does not authorize release.\n", observation.Request.AttemptID, observation.Status)
		return nil
	},
}

var fleetLifecycleInterruptionInspectCmd = &cobra.Command{
	Use: "inspect-interruption <operation-id> <attempt-uuid> [replaced-attempt-uuid]", Short: "Request a read-only interruption inspection", Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		prior := ""
		if len(args) == 3 {
			prior = args[2]
		}
		observation, err := client.RequestExternalRemovalInterruptionInspection(args[0], args[1], prior)
		if err != nil {
			return fmt.Errorf("inspection request unconfirmed; reopen the operation and reuse attempt %s only for the same prior attempt: %w", args[1], err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Interruption inspection %s: %s. This does not authorize retry or release.\n", observation.Request.AttemptID, observation.Status)
		return nil
	},
}

var fleetReviewedLifecycleInterruptionInspectCmd = &cobra.Command{
	Use: "inspect-lifecycle-interruption <operation-id> <attempt-uuid> [replaced-attempt-uuid]", Short: "Request a read-only lifecycle interruption inspection", Args: cobra.RangeArgs(2, 3),
	RunE: func(cmd *cobra.Command, args []string) error {
		prior := ""
		if len(args) == 3 {
			prior = args[2]
		}
		inspection, err := client.RequestLifecycleInterruptionInspection(args[0], args[1], prior)
		if err != nil {
			return fmt.Errorf("inspection request unconfirmed; reopen the operation and reuse attempt %s only for the same prior attempt: %w", args[1], err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Lifecycle interruption inspection %s: %s. This does not authorize retry or release.\n", inspection.Request.AttemptID, inspection.Status)
		return nil
	},
}

var fleetLifecycleStageCmd = &cobra.Command{
	Use: "lifecycle-stage <operation-id> <refresh-inputs|plan|reserve|approval-request|admit>", Short: "Queue a protected external-removal preparation stage", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if args[1] == "admit" {
			op, err := client.FleetLifecycleOperation(args[0])
			if err != nil {
				return fmt.Errorf("reopen operation: %w", err)
			}
			if op.ApprovalRequest == nil || op.ApprovalRequest.Binding.SourceManifestSHA256 == "" {
				return fmt.Errorf("review lacks an initialized source manifest; inspect any held fences before creating a new operation and approval")
			}
		}
		stage, err := client.RequestExternalRemovalStage(args[0], args[1])
		if err != nil {
			return fmt.Errorf("stage request unconfirmed; reopen the operation and inspect its evidence before retrying: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Stage %s: %s. This request does not approve or apply a plan.\n", stage.Request.Stage, stage.Status)
		return nil
	},
}

var fleetLifecycleLaunchPlanCmd = &cobra.Command{
	Use: "launch-plan <operation-id>", Short: "Request a protected lifecycle plan launch", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		op, err := client.FleetLifecycleOperation(args[0])
		if err != nil {
			return fmt.Errorf("reopen operation: %w", err)
		}
		target, err := client.FleetTarget(op.TargetID)
		if err != nil || !isWorkStagingLifecycleTarget(op.TargetID, target) {
			return fmt.Errorf("plan launch unavailable: the work-staging target could not be confirmed; no request was sent")
		}
		launch, err := client.RequestLifecyclePlanLaunch(*op)
		if err != nil {
			if errors.Is(err, api.ErrLifecycleRequestNotSent) {
				return err
			}
			return fmt.Errorf("plan launch request unconfirmed; reopen the operation before retrying: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Plan launch %s. This does not approve or apply a plan; reopen the operation for progress.\n", launch.Status)
		return nil
	},
}

var fleetLifecycleExecutionRequestCmd = &cobra.Command{
	Use: "request-execution <operation-id>", Short: "Record a non-authorizing lifecycle execution request", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		op, err := client.FleetLifecycleOperation(args[0])
		if err != nil {
			return fmt.Errorf("reopen operation: %w", err)
		}
		if op.ExecutionRequest != nil {
			return fmt.Errorf("execution request already exists (%s); reopen the operation and inspect its evidence", op.ExecutionRequest.Status)
		}
		if op.Action == "reconcile_external_removal" {
			if op.ExternalRemovalExecutionRequest != nil {
				return fmt.Errorf("reconciliation execution request already exists; reopen the operation and inspect its evidence")
			}
			if _, err := client.RequestExternalRemovalExecution(*op); err != nil {
				if errors.Is(err, api.ErrLifecycleRequestNotSent) {
					return err
				}
				return fmt.Errorf("reconciliation request unconfirmed; reopen the operation before retrying: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Reconciliation execution request recorded. A separately configured verifier and protected checks are required; reopen the operation for progress.")
			return nil
		}
		if op.Plan != nil && op.Plan.TeardownOverlaySHA256 != "" {
			return fmt.Errorf("teardown source overlay execution is not yet qualified; no request was sent")
		}
		if op.Plan == nil || op.Plan.SourceManifestSHA256 == "" {
			return fmt.Errorf("review lacks an initialized source manifest; no execution request was sent. Inspect any held fences before creating a new operation and approval")
		}
		request, err := client.RequestLifecycleExecution(*op)
		if err != nil {
			if errors.Is(err, api.ErrLifecycleRequestNotSent) {
				return err
			}
			return fmt.Errorf("execution request unconfirmed; reopen the operation before retrying: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Execution request %s. Fresh state verification, protected admission and fencing are required; reopen the operation for progress.\n", request.Status)
		return nil
	},
}

var fleetLifecycleRetireClaimCmd = &cobra.Command{
	Use: "retire-execution-claim <operation-id> <attempt-id>", Short: "Retire an exact claimed request only before reservation", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		op, err := client.FleetLifecycleOperation(args[0])
		if err != nil {
			return fmt.Errorf("reopen operation: %w", err)
		}
		execution := op.ExecutionRequest
		if execution != nil && execution.Status == "withdrawn" && execution.RetiredClaim != nil && execution.RetiredClaim.AttemptID == args[1] {
			fmt.Fprintf(cmd.OutOrStdout(), "Execution claim %s was already retired. No fence was released; reopen the operation for evidence.\n", args[1])
			return nil
		}
		if execution == nil || execution.Claim == nil || execution.Claim.AttemptID != args[1] {
			return fmt.Errorf("the exact current claim was not found; no retirement request was sent")
		}
		result, err := client.RetireLifecycleExecutionClaim(*op)
		if err != nil {
			if errors.Is(err, api.ErrLifecycleRequestNotSent) {
				return err
			}
			return fmt.Errorf("claim retirement unconfirmed; reopen the operation and inspect reservation and journal evidence: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Execution claim %s retired before reservation at %s. No effect was cancelled and no fence was released.\n", result.RetiredClaim.AttemptID, result.Withdrawal.WithdrawnAt)
		return nil
	},
}

var fleetLifecycleExecutionWithdrawCmd = &cobra.Command{
	Use: "withdraw-execution <operation-id>", Short: "Withdraw an execution request before handoff", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		op, err := client.FleetLifecycleOperation(args[0])
		if err != nil {
			return fmt.Errorf("reopen operation: %w", err)
		}
		if op.Action == "reconcile_external_removal" {
			_, err := client.WithdrawExternalRemovalExecution(*op)
			if err != nil {
				if errors.Is(err, api.ErrLifecycleRequestNotSent) {
					return err
				}
				return fmt.Errorf("withdrawal unconfirmed; dispatch or start may exist. Reopen the operation and inspect both fences: %w", err)
			}
			fmt.Fprintln(cmd.OutOrStdout(), "Reconciliation execution request withdrawn before dispatch and start. Withdrawal does not release fences; inspect their current status and recover separately.")
			return nil
		}
		if existing := op.ExecutionRequest; existing != nil && existing.Status == "withdrawn" && existing.RetiredClaim != nil {
			fmt.Fprintf(cmd.OutOrStdout(), "Execution claim %s was retired before reservation. No effect was cancelled and no fence was released.\n", existing.RetiredClaim.AttemptID)
			return nil
		}
		value, err := client.WithdrawLifecycleExecution(*op)
		if err != nil {
			if errors.Is(err, api.ErrLifecycleRequestNotSent) {
				return err
			}
			return fmt.Errorf("withdrawal unconfirmed; the request may have been claimed. Reopen the operation and inspect its evidence: %w", err)
		}
		if value.RetiredClaim != nil {
			fmt.Fprintf(cmd.OutOrStdout(), "Execution claim %s was retired before reservation. No effect was cancelled and no fence was released.\n", value.RetiredClaim.AttemptID)
		} else {
			fmt.Fprintf(cmd.OutOrStdout(), "Execution request %s before claim. No effect was cancelled and no fence was released.\n", value.Status)
		}
		return nil
	},
}

var fleetLifecycleSelectPlanCmd = &cobra.Command{
	Use: "select-plan <operation-id> <plan-run-id>", Short: "Record an immutable protected plan-run selector", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		runID, err := strconv.ParseUint(args[1], 10, 53)
		if err != nil || runID == 0 {
			return fmt.Errorf("plan-run-id must be a positive exact integer")
		}
		selection, err := client.SelectLifecyclePlanRun(args[0], runID)
		if err != nil {
			return fmt.Errorf("plan selection unconfirmed; reopen the operation before retrying: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Selected protected plan run %d for operation %s. Selection does not dispatch, approve, or apply the plan.\n", selection.PlanRunID, selection.OperationID)
		return nil
	},
}

var fleetLifecycleVerifyPlanCmd = &cobra.Command{
	Use: "verify-plan <operation-id>", Short: "Request verification of the selected plan", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		op, err := client.FleetLifecycleOperation(args[0])
		if err != nil {
			return fmt.Errorf("reopen operation: %w", err)
		}
		if op.PlanSelection == nil {
			return fmt.Errorf("select a protected plan run first")
		}
		verification, err := client.RequestLifecyclePlanVerification(op.ID, op.PlanSelection.PlanRunID)
		if err != nil {
			return fmt.Errorf("verification request unconfirmed; reopen the operation before retrying: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Plan verification %s for run %d. This does not approve or apply the plan.\n", verification.Status, verification.Request.PlanRunID)
		return nil
	},
}

var fleetLifecycleRetryPlanCmd = &cobra.Command{
	Use: "retry-plan-verification <operation-id>", Short: "Fence an unconfirmed plan verification and queue a retry", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		op, err := client.FleetLifecycleOperation(args[0])
		if err != nil {
			return fmt.Errorf("reopen operation: %w", err)
		}
		if op.PlanSelection == nil || op.PlanVerification == nil || op.PlanVerification.Status != "dispatch_unconfirmed" || op.PlanVerification.Claim == nil || op.PlanVerification.Claim.AttemptID == "" {
			return fmt.Errorf("no unconfirmed verification attempt to retry")
		}
		if op.PlanVerification.Diagnostic != nil {
			return fmt.Errorf("the verifier reported a plan hold; inspect the selected protected plan before starting a new operation")
		}
		attempt := op.PlanVerification.Claim.AttemptID
		_, err = client.RetryLifecyclePlanVerification(op.ID, op.PlanSelection.PlanRunID, attempt)
		if err != nil {
			return fmt.Errorf("verification retry unconfirmed; reopen the operation: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Plan verification retry queued; attempt %s fenced. This does not approve or apply the plan.\n", attempt)
		return nil
	},
}

var fleetLifecycleRegisterTargetCmd = &cobra.Command{
	Use: "register-target", Short: "Register a DigitalOcean target and confirm its identity", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		var key, actor string
		var err error
		if fleetTargetRetryFile == "" {
			key, err = requestIdempotencyKey(cmd, fleetTargetKey, "norn-fleet-target")
		} else {
			path := fleetTargetRetryFile
			if !filepath.IsAbs(path) || filepath.Clean(path) != path {
				return fmt.Errorf("%w: --retry-file must be an absolute clean path", api.ErrLifecycleRequestNotSent)
			}
			if _, statErr := os.Lstat(path); statErr == nil {
				var retained targetRegistrationCustody
				retained, err = readTargetRegistrationCustody(path)
				if err == nil && (retained.Authority != client.BaseURL || retained.Account != fleetTargetAccount || retained.Backend != fleetTargetBackend || retained.Alias != fleetTargetAlias || (fleetTargetKey != "" && retained.IdempotencyKey != fleetTargetKey)) {
					err = fmt.Errorf("retry file does not match the exact authority and registration")
				}
				if err == nil {
					key, actor = retained.IdempotencyKey, retained.ActorSHA256
					fmt.Fprintf(cmd.ErrOrStderr(), "idempotency key: %s\n", key)
				}
			} else if !os.IsNotExist(statErr) {
				err = statErr
			} else {
				key, err = requestIdempotencyKey(cmd, fleetTargetKey, "norn-fleet-target")
				if err == nil {
					actor, err = client.FleetTargetRegistrationActor()
				}
				if err == nil {
					prepared := targetRegistrationCustody{SchemaVersion: "norn.cli-target-registration/v1", Authority: client.BaseURL, Account: fleetTargetAccount, Backend: fleetTargetBackend, Alias: fleetTargetAlias, IdempotencyKey: key, ActorSHA256: actor}
					if !prepared.valid() {
						err = fmt.Errorf("invalid registration retry binding")
					} else {
						err = createPrivateRetryFile(path, prepared)
					}
					if err == nil {
						var confirmed targetRegistrationCustody
						confirmed, err = readTargetRegistrationCustody(path)
						if err == nil && confirmed != prepared {
							err = fmt.Errorf("retry file readback differs")
						}
					}
				}
			}
			if err != nil {
				return fmt.Errorf("%w: retry file or registration actor unavailable: %v", api.ErrLifecycleRequestNotSent, err)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "registration retry file: %s\n", path)
		}
		if err != nil {
			return err
		}
		target, err := client.RegisterLifecycleTargetWithActor(fleetTargetAccount, fleetTargetBackend, fleetTargetAlias, key, actor)
		if err != nil {
			return fmt.Errorf("registration or readback unconfirmed; reuse the printed idempotency key with the same details: %w", err)
		}
		clean := func(value string) string {
			return strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return ' '
				}
				return r
			}, value)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Target registered and identity confirmed: %s\nProvider: %s\nAccount: %s\nState: %s\nAlias: %s\nNo infrastructure was created.\n", clean(target.TargetID), clean(target.Provider), clean(target.ProviderAccount), clean(target.StateBackend), clean(strings.TrimSpace(fleetTargetAlias)))
		return nil
	},
}

var fleetLifecycleRequestCmd = &cobra.Command{
	Use: "request <target-id>", Short: "Record an inert lifecycle request; planning and execution are separate", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		switch fleetLifecycleAction {
		case "install", "change", "refresh", "teardown", "reconcile_external_removal":
		default:
			return fmt.Errorf("unsupported lifecycle action")
		}
		source := strings.TrimSpace(fleetLifecycleSource)
		if len(source) != 40 || strings.Trim(source, "0123456789abcdef") != "" {
			return fmt.Errorf("--source-commit must be a full lowercase commit SHA")
		}
		var key, actor string
		var err error
		if fleetLifecycleRetryFile == "" {
			key, err = requestIdempotencyKey(cmd, fleetLifecycleKey, "norn-fleet-lifecycle")
		} else {
			path := fleetLifecycleRetryFile
			if !filepath.IsAbs(path) || filepath.Clean(path) != path {
				return fmt.Errorf("%w: --retry-file must be an absolute clean path", api.ErrLifecycleRequestNotSent)
			}
			if _, statErr := os.Lstat(path); statErr == nil {
				var retained lifecycleRequestCustody
				retained, err = readLifecycleRequestCustody(path)
				if err == nil && (retained.Authority != client.BaseURL || retained.TargetID != args[0] || retained.Action != fleetLifecycleAction || retained.SourceCommit != source || (fleetLifecycleKey != "" && fleetLifecycleKey != retained.IdempotencyKey)) {
					err = fmt.Errorf("retry file does not match the exact authority and request")
				}
				if err == nil {
					key, actor = retained.IdempotencyKey, retained.ActorSHA256
					fmt.Fprintf(cmd.ErrOrStderr(), "idempotency key: %s\n", key)
				}
			} else if !os.IsNotExist(statErr) {
				err = statErr
			} else {
				key, err = requestIdempotencyKey(cmd, fleetLifecycleKey, "norn-fleet-lifecycle")
				if err == nil {
					actor, err = client.FleetLifecycleRequestActor()
				}
				if err == nil {
					prepared := lifecycleRequestCustody{SchemaVersion: "norn.cli-lifecycle-request/v1", Authority: client.BaseURL, TargetID: args[0], Action: fleetLifecycleAction, SourceCommit: source, IdempotencyKey: key, ActorSHA256: actor}
					err = createLifecycleRequestCustody(path, prepared)
					if err == nil {
						var confirmed lifecycleRequestCustody
						confirmed, err = readLifecycleRequestCustody(path)
						if err == nil && confirmed != prepared {
							err = fmt.Errorf("retry file readback differs")
						}
					}
				}
			}
			if err != nil {
				return fmt.Errorf("%w: retry file or actor binding unavailable: %v", api.ErrLifecycleRequestNotSent, err)
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "request retry file: %s\n", path)
		}
		if err != nil {
			return err
		}
		op, err := client.RequestFleetLifecycleWithActor(args[0], fleetLifecycleAction, source, key, actor)
		if err != nil {
			return fmt.Errorf("fleet lifecycle request (reuse the printed idempotency key on retry): %w", err)
		}
		clean := func(value string) string {
			return strings.Map(func(r rune) rune {
				if unicode.IsControl(r) {
					return ' '
				}
				return r
			}, value)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Lifecycle operation: %s\nPhase: %s\n", clean(op.ID), clean(op.Phase))
		if op.Progress != nil {
			fmt.Fprintf(cmd.OutOrStdout(), "At this authority read: %s\n", clean(op.Progress.Message))
		}
		if op.EffectStart != nil {
			if op.EffectStart.Status == "outcome_unknown" {
				fmt.Fprintln(cmd.OutOrStdout(), "Start recorded; effect outcome is unknown. Inspect the journal, fence, provider and state evidence before any retry.")
			} else if op.EffectStart.Status == "scope_verified" {
				if op.WorkloadObservation == nil {
					fmt.Fprintln(cmd.OutOrStdout(), "Reviewed state and provider scope verified at the terminal observation; current state may have changed. Workload readiness is not checked; this receipt does not release either fence.")
				} else {
					fmt.Fprintf(cmd.OutOrStdout(), "Reviewed state and provider scope verified at the terminal observation; current state may have changed. The application answered at %s for the recorded scoped evidence, but current health and readiness are unknown. This receipt does not authorize apply or release either fence.\n", clean(op.WorkloadObservation.ObservedAt))
				}
			} else if op.TerminalObservation != nil && op.TerminalObservation.ContractReport != nil {
				fmt.Fprintln(cmd.OutOrStdout(), "Post-state and provider absence verified at the terminal observation; current state may have changed. The terminal verifier reported the Fleet contract check passed for the reviewed plan and post-state. This does not release the fence or prove protected destroy.")
			} else {
				fmt.Fprintln(cmd.OutOrStdout(), "Post-state and provider absence verified at the terminal observation; current state may have changed. This receipt does not record whether the Fleet contract check was verified. It does not release the fence or prove protected destroy.")
			}
		}
		if op.Phase == "requested" {
			fmt.Fprintln(cmd.OutOrStdout(), "A request is recorded; no plan or provider effect is implied.")
			if op.Action == "change" {
				fmt.Fprintln(cmd.OutOrStdout(), "The reviewed commit must contain the intended Fleet configuration change. Work-staging planning requires that revision on protected main when the plan is dispatched.")
			}
		} else {
			fmt.Fprintln(cmd.OutOrStdout(), "This is an existing operation. Reopen it with norn fleet lifecycle to inspect its current evidence.")
		}
		return nil
	},
}
