package cmd

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"norn/v2/cli/api"
)

func isWorkStagingMarkerReview(review *api.FleetMarkerReview) bool {
	return review != nil && review.Account == "17f40050233d1cd4962b44050e82a0dd01f8dff7" &&
		review.StateBackend == "s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate" && fleetLifecycleSourceCommit.MatchString(review.SourceCommit)
}

var fleetMarkerPrepareReviewCmd = &cobra.Command{
	Use: "marker-prepare-review <operation-id> <candidate-uuid>", Short: "Prepare a marker-plan review handoff", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		request, err := client.FleetMarkerRequest(args[0], args[1])
		if err != nil {
			return fmt.Errorf("reopen candidate: %w", err)
		}
		review, err := client.FleetMarkerReview(request)
		if err != nil {
			return fmt.Errorf("reopen marker review: %w", err)
		}
		if !isWorkStagingMarkerReview(review) {
			return fmt.Errorf("work-staging marker review is unavailable for this target; no request was sent")
		}
		challenge, err := client.FleetMarkerChallenge(review, true)
		if err != nil {
			return fmt.Errorf("marker challenge unconfirmed; reopen the candidate: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Marker review challenge: %s\nAccount: %s\nBackend: %s\nPlan SHA-256: %s\n", challenge.BindingSHA256, markerSafe(review.Account), markerSafe(review.StateBackend), review.Evidence.PlanSHA256)
		fmt.Fprintf(cmd.OutOrStdout(), "When the existing enable variables allow it, use two separate workflow_dispatch runs at https://github.com/antiartificial/norn-fleet/actions/workflows/work-staging-marker-review.yml in repository antiartificial/norn-fleet (ID 1344250967). Both runs must target protected main at the same SHA %s; this client has not verified main. First, norn-work-staging-fleet[bot] (ID 343804920) dispatches required lowercase hex64 challenge_sha256=%s, decision=request, request_run_id=0. Require attempt 1, a successful validate job, actor and triggering_actor both matching that bot, and run name marker-review-request-0-%s. Then antiartificial (ID 3674118) must independently and manually dispatch the same workflow with the same challenge_sha256, decision=approve or deny, and request_run_id set to the positive decimal bot request run ID. Require attempt 1, a successful validate job, actor and triggering_actor both matching that human, the same main SHA, and run name marker-review-<decision>-<bot-request-run-id>-%s. Submit only the human decision run ID to Norn as the review ID; never submit the bot request run. This is not an environment approval and does not execute anything.\n", review.SourceCommit, challenge.BindingSHA256, challenge.BindingSHA256, challenge.BindingSHA256)
		fmt.Fprintln(cmd.OutOrStdout(), "This challenge does not approve an apply or release a fence; fresh state and containment checks remain required.")
		return nil
	},
}

var fleetMarkerSelectReviewCmd = &cobra.Command{
	Use: "marker-select-review <operation-id> <candidate-uuid> <review-run-id> [replaced-run-id]", Short: "Select an independently reviewed marker handoff", Args: cobra.RangeArgs(3, 4),
	RunE: func(cmd *cobra.Command, args []string) error {
		parse := func(raw string) (uint64, error) {
			n, err := strconv.ParseUint(raw, 10, 53)
			if err != nil || n == 0 || strconv.FormatUint(n, 10) != raw {
				return 0, fmt.Errorf("review run must be a positive exact integer")
			}
			return n, nil
		}
		run, err := parse(args[2])
		if err != nil {
			return err
		}
		var prior uint64
		if len(args) == 4 {
			prior, err = parse(args[3])
			if err != nil {
				return err
			}
		}
		if run == prior {
			return fmt.Errorf("replacement run must differ")
		}
		request, err := client.FleetMarkerRequest(args[0], args[1])
		if err != nil {
			return fmt.Errorf("reopen candidate: %w", err)
		}
		review, err := client.FleetMarkerReview(request)
		if err != nil {
			return fmt.Errorf("reopen marker review: %w", err)
		}
		if !isWorkStagingMarkerReview(review) {
			return fmt.Errorf("work-staging marker review is unavailable for this target; no request was sent")
		}
		challenge, err := client.FleetMarkerChallenge(review, false)
		if err != nil {
			return fmt.Errorf("reopen marker challenge: %w", err)
		}
		selection, err := client.SelectFleetMarkerReview(challenge, run, prior)
		if err != nil {
			return fmt.Errorf("marker selection unconfirmed; use marker-review-status before retrying: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Review run %d selected for challenge %s. Independent verification is not yet confirmed.\nThis selection does not authorize an apply or release a fence.\n", *selection.ReviewRunID, selection.ChallengeSHA256)
		return nil
	},
}

var fleetMarkerReviewStatusCmd = &cobra.Command{
	Use: "marker-review-status <operation-id> <candidate-uuid>", Short: "Reopen marker review selection and observation", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		request, err := client.FleetMarkerRequest(args[0], args[1])
		if err != nil {
			return fmt.Errorf("reopen candidate: %w", err)
		}
		review, err := client.FleetMarkerReview(request)
		if err != nil {
			return fmt.Errorf("reopen marker review: %w", err)
		}
		challenge, err := client.FleetMarkerChallenge(review, false)
		if err != nil {
			return fmt.Errorf("marker challenge unavailable; status is unconfirmed: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Challenge: %s\n", challenge.BindingSHA256)
		selection, err := client.FleetMarkerSelection(challenge)
		if err != nil {
			return fmt.Errorf("review selection unavailable; status is unconfirmed: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Selected review run: %d\n", *selection.ReviewRunID)
		observation, err := client.FleetMarkerApproval(challenge, selection)
		if err != nil {
			return fmt.Errorf("independent review observation unavailable or changed; status is unconfirmed: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Historical independent review observed: %s\nGitHub reviewer ID: %d\n", markerSafe(observation.RecordedAt), observation.Evidence.ReviewerID)
		fmt.Fprintln(cmd.OutOrStdout(), "Fresh state and containment checks remain required; this observation does not authorize an apply or release a fence.")
		return nil
	},
}

func markerSafe(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
}

var fleetMarkerRequestCmd = &cobra.Command{
	Use: "marker-request <operation-id> <candidate-uuid>", Short: "Record an inert state-marker candidate identity", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if !fleetLifecycleOperationID.MatchString(args[0]) || !fleetLifecycleOperationID.MatchString(args[1]) || args[0] == args[1] {
			return fmt.Errorf("distinct canonical operation and candidate UUIDs are required; request was not sent")
		}
		request, err := client.RequestFleetMarker(args[0], args[1])
		if err != nil {
			return fmt.Errorf("marker request unconfirmed; reopen candidate %s before retrying the same identity: %w", markerSafe(args[1]), err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Recorded candidate %s for operation %s. Planning has not been started by this request.\nReopen with: norn fleet marker-candidate %s %s\nThis record does not approve an apply or release a fence.\n", request.CandidateID, request.OperationID, request.OperationID, request.CandidateID)
		return nil
	},
}

var fleetMarkerCandidateCmd = &cobra.Command{
	Use: "marker-candidate <operation-id> <candidate-uuid>", Short: "Reopen state-marker candidate and review evidence", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if !fleetLifecycleOperationID.MatchString(args[0]) || !fleetLifecycleOperationID.MatchString(args[1]) || args[0] == args[1] {
			return fmt.Errorf("distinct canonical operation and candidate UUIDs are required")
		}
		request, err := client.FleetMarkerRequest(args[0], args[1])
		if err != nil {
			return fmt.Errorf("marker candidate unavailable; current status is unknown: %w", err)
		}
		w := cmd.OutOrStdout()
		fmt.Fprintf(w, "Candidate: %s\nOperation: %s\nTarget: %s\nSource: %s\nRecorded request: %s\nPredecessor state: %s, serial %d, version %s\nState SHA-256: %s\nTerminal evidence SHA-256: %s\n", request.CandidateID, request.OperationID, request.TargetID, request.SourceCommit, markerSafe(request.RequestedAt), request.PostLineage, *request.PostSerial, markerSafe(request.PostBackendVersionID), request.PostStateSHA256, request.TerminalEvidenceSHA256)
		review, err := client.FleetMarkerReview(request)
		if err != nil {
			return fmt.Errorf("marker review unavailable or not yet recorded; review status is unconfirmed: %w", err)
		}
		fmt.Fprintf(w, "Historical verifier report: %s\nAccount: %s\nBackend: %s\nPlan SHA-256: %s\nPlan JSON SHA-256: %s\nMarker: terraform_data.fleet_contract (identity SHA-256 %s)\nOutputs to remove: %d\n", markerSafe(review.RecordedAt), markerSafe(review.Account), markerSafe(review.StateBackend), review.Evidence.PlanSHA256, review.Evidence.PlanJSONSHA256, review.Evidence.MarkerIDSHA256, len(review.Evidence.Outputs))
		for _, output := range review.Evidence.Outputs {
			sensitivity := "not marked sensitive"
			if *output.Sensitive {
				sensitivity = "sensitive"
			}
			fmt.Fprintf(w, "  %s (%s; value withheld)\n", output.Name, sensitivity)
		}
		fmt.Fprintln(w, "This is a historical review, not approval. Current state and fence ownership are unconfirmed; no apply or fence release is authorized.")
		return nil
	},
}
