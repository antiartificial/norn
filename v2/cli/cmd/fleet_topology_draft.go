package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
)

var fleetTopologyDraftOutput string

var fleetTopologyDraftCmd = &cobra.Command{
	Use:   "topology-draft <operation-id> <draft-id>",
	Short: "Reopen a non-authorizing topology draft report",
	Args:  cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		if fleetTopologyDraftOutput != "" && (!filepath.IsAbs(fleetTopologyDraftOutput) || filepath.Clean(fleetTopologyDraftOutput) != fleetTopologyDraftOutput) {
			return fmt.Errorf("--output must be an absolute clean path to a new file")
		}
		draft, err := client.FleetTopologyDraft(args[0], args[1])
		if err != nil {
			return fmt.Errorf("topology draft could not be confirmed: %w", err)
		}
		if fleetTopologyDraftOutput != "" {
			out, err := os.OpenFile(fleetTopologyDraftOutput, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return fmt.Errorf("create draft output (existing files are not replaced): %w", err)
			}
			n, writeErr := out.Write(draft.Document)
			if writeErr == nil && n != len(draft.Document) {
				writeErr = fmt.Errorf("short write")
			}
			if writeErr == nil {
				writeErr = out.Sync()
			}
			closeErr := out.Close()
			if writeErr == nil {
				writeErr = closeErr
			}
			if writeErr != nil {
				return fmt.Errorf("draft output may be incomplete; inspect %s: %w", markerSafe(fleetTopologyDraftOutput), writeErr)
			}
		}
		w := cmd.OutOrStdout()
		fmt.Fprintf(w, "Draft: %s\nOperation: %s\nTarget: %s\nSource commit: %s\nReported: %s by %s\nPool: %s\n", draft.DraftID, draft.OperationID, draft.TargetID, draft.SourceCommit, markerSafe(draft.RecordedAt), markerSafe(draft.ReportedBy), markerSafe(draft.Change.Pool))
		for _, change := range draft.Changes {
			fmt.Fprintf(w, "  %s: %s -> %s\n", change.Field, markerSafe(string(change.Before)), markerSafe(string(change.After)))
		}
		fmt.Fprintf(w, "Source digest: %s\nDraft digest: %s\n", draft.SourceDigest, draft.ResultDigest)
		if fleetTopologyDraftOutput != "" {
			fmt.Fprintf(w, "Proposed document saved to %s.\n", markerSafe(fleetTopologyDraftOutput))
		}
		fmt.Fprintln(w, "This is a historical source claim. Review and merge the proposed document, then create a new change request using the reviewed commit. This operation remains bound to its original commit. Norn does not automatically verify that the new commit contains this draft. The report does not verify current protected main, approve a plan, authorize an apply, or release a fence.")
		return nil
	},
}
