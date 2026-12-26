package cmd

import (
	"fmt"
	"github.com/spf13/cobra"
	"strings"
)

var fleetDraftRevisionPollCmd = &cobra.Command{
	Use: "draft-revision-poll", Short: "Read the latest draft revision verifier scan report", Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		value, err := client.FleetDraftRevisionPoll()
		if err != nil {
			return fmt.Errorf("revision polling evidence unavailable; current status is unknown: %w", err)
		}
		if value.Report == nil {
			fmt.Fprintln(cmd.OutOrStdout(), "No draft revision polling report has been recorded.")
			return nil
		}
		status := map[string]string{"poll_completed": "a full scan completed with no unconfirmed items", "poll_incomplete": "the scan was partial or items were unconfirmed", "poll_failed": "the scan failed"}[value.Report.Status]
		fmt.Fprintf(cmd.OutOrStdout(), "At %s, the authority recorded a revision poll report: %s. The scan time is not recorded. At readback, report age was %s.\nThis historical report does not establish current verifier liveness or readiness, and does not authorize a plan, apply, or fence release.\n", markerSafe(value.Report.RecordedAt), status, strings.ReplaceAll(value.Recency, "_", " "))
		return nil
	},
}
