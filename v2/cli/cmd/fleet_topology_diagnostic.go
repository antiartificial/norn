package cmd

import (
	"fmt"
	"github.com/spf13/cobra"
)

var fleetTopologyDiagnosticCmd = &cobra.Command{
	Use:   "topology-diagnostic <operation-id> <draft-id>",
	Short: "Read a historical topology draft diagnostic",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		v, err := client.FleetTopologyDraftDiagnostic(args[0], args[1])
		if err != nil {
			return fmt.Errorf("diagnostic could not be confirmed: %w", err)
		}
		w := cmd.OutOrStdout()
		fmt.Fprintf(w, "Historical diagnostic: %s\nOperation: %s\nDraft: %s\nTarget: %s\nRecorded: %s by %s\n", v.Code, v.OperationID, v.DraftID, v.TargetID, markerSafe(v.RecordedAt), markerSafe(v.ReportedBy))
		fmt.Fprintln(w, "This historical evidence may be superseded by a draft report. Reopen the exact draft before considering a retry. It does not confirm current verifier status, approve a plan, authorize an apply, or release a fence.")
		return nil
	},
}
