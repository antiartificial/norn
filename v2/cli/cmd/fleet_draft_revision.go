package cmd

import (
	"fmt"
	"github.com/spf13/cobra"
)

var fleetDraftRevisionCmd = &cobra.Command{
	Use:   "draft-revision <predecessor-id> <draft-id> <successor-id>",
	Short: "Reopen a historical draft revision report",
	Args:  cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		report, err := client.FleetDraftRevision(args[0], args[1], args[2])
		if err != nil {
			return fmt.Errorf("draft revision could not be confirmed: %w", err)
		}
		w := cmd.OutOrStdout()
		fmt.Fprintf(w, "Predecessor: %s\nDraft: %s\nSuccessor: %s\nTarget: %s\nSuccessor commit: %s\nDraft document digest: %s\nReported: %s by %s\n", report.PredecessorID, report.DraftID, report.SuccessorID, report.TargetID, report.SourceCommit, report.DocumentDigest, markerSafe(report.RecordedAt), markerSafe(report.ReportedBy))
		fmt.Fprintln(w, "This is a historical verifier claim that the commit contained the exact draft when checked. It does not establish current protected main or GitHub review, approve a plan, authorize an apply, or release a fence.")
		return nil
	},
}
