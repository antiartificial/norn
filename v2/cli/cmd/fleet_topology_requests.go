package cmd

import (
	"encoding/json"
	"fmt"
	"github.com/spf13/cobra"
)

var topologyRequestsCursor string
var fleetTopologyRequestsCmd = &cobra.Command{
	Use: "topology-requests <operation-id>", Short: "List historical topology draft requests", Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		items, next, err := client.FleetTopologyRequests(args[0], topologyRequestsCursor)
		if err != nil {
			return fmt.Errorf("request directory unavailable: %w", err)
		}
		for _, v := range items {
			change, _ := json.Marshal(v.Change)
			fmt.Fprintf(cmd.OutOrStdout(), "%s · %s · %s · %s\n", v.DraftID, markerSafe(v.RequestedAt), markerSafe(v.RequestedBy), markerSafe(string(change)))
		}
		if len(items) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "No requests in this page.")
		}
		if next != "" {
			fmt.Fprintf(cmd.OutOrStdout(), "Next cursor: %s\n", next)
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Historical requests do not confirm verifier processing or draft availability. Reopen an exact request or draft. Pages are not a snapshot; rescan from the beginning for concurrent additions.")
		return nil
	},
}
