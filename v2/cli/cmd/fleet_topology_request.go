package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/spf13/cobra"
	"norn/v2/cli/api"
)

var topologyRequestFile, topologyPoolName, topologySize string
var topologyMin, topologyDesired, topologyMax int

type topologyRequestCustody struct {
	SchemaVersion string                  `json:"schemaVersion"`
	Authority     string                  `json:"authority"`
	OperationID   string                  `json:"operationId"`
	DraftID       string                  `json:"draftId"`
	TargetID      string                  `json:"targetId"`
	SourceCommit  string                  `json:"sourceCommit"`
	Actor         string                  `json:"actorSha256"`
	Change        api.FleetTopologyChange `json:"change"`
}

func readTopologyCustody(path string) (topologyRequestCustody, error) {
	var v topologyRequestCustody
	raw, err := readPrivateRetryFile(path)
	if err != nil {
		return v, err
	}
	if json.Unmarshal(raw, &v) != nil {
		return v, fmt.Errorf("invalid retained request")
	}
	canonical, err := json.Marshal(v)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) || v.SchemaVersion != "norn.cli-topology-request/v1" || v.Authority == "" || v.OperationID == "" || v.DraftID == "" || !fleetLifecycleTargetID.MatchString(v.TargetID) || !fleetLifecycleSourceCommit.MatchString(v.SourceCommit) || len(v.Actor) != 64 || strings.Trim(v.Actor, "0123456789abcdef") != "" || !api.ValidFleetTopologyChange(v.Change) {
		return v, fmt.Errorf("invalid retained request")
	}
	return v, nil
}

var fleetTopologyRequestCmd = &cobra.Command{
	Use: "topology-request <operation-id> <draft-id>", Short: "Record an inert topology draft request with durable retry custody", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		path := topologyRequestFile
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return fmt.Errorf("--retry-file must be an absolute clean path; no request sent")
		}
		var change api.FleetTopologyChange
		change.Pool = topologyPoolName
		if cmd.Flags().Changed("size") {
			change.Size = &topologySize
		}
		if cmd.Flags().Changed("min") {
			change.Min = &topologyMin
		}
		if cmd.Flags().Changed("desired") {
			change.Desired = &topologyDesired
		}
		if cmd.Flags().Changed("max") {
			change.Max = &topologyMax
		}
		op, err := client.PrepareFleetTopologyRequest(args[0], args[1])
		if err != nil {
			return fmt.Errorf("operation unavailable; no request sent: %w", err)
		}
		var retained topologyRequestCustody
		if _, err = os.Lstat(path); err == nil {
			retained, err = readTopologyCustody(path)
			if err != nil {
				return fmt.Errorf("retry custody unavailable; no request sent: %w", err)
			}
			if retained.Authority != client.BaseURL || retained.OperationID != args[0] || retained.DraftID != args[1] || retained.TargetID != op.TargetID || retained.SourceCommit != op.SourceCommit {
				return fmt.Errorf("retry custody differs from operation or authority; no request sent")
			}
			flagsProvided := cmd.Flags().Changed("pool") || cmd.Flags().Changed("size") || cmd.Flags().Changed("min") || cmd.Flags().Changed("desired") || cmd.Flags().Changed("max")
			if flagsProvided && !reflect.DeepEqual(change, retained.Change) {
				return fmt.Errorf("supplied change differs from retry custody; no request sent")
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("retry custody unavailable; no request sent: %w", err)
		} else {
			if !api.ValidFleetTopologyChange(change) {
				return fmt.Errorf("valid --pool and at least one change required; no request sent")
			}
			actor, err := client.FleetLifecycleRequestActor()
			if err != nil {
				return fmt.Errorf("operator binding unavailable; no request sent: %w", err)
			}
			retained = topologyRequestCustody{SchemaVersion: "norn.cli-topology-request/v1", Authority: client.BaseURL, OperationID: args[0], DraftID: args[1], TargetID: op.TargetID, SourceCommit: op.SourceCommit, Actor: actor, Change: change}
			if err = createPrivateRetryFile(path, retained); err != nil {
				return fmt.Errorf("retry custody unavailable; no request sent: %w", err)
			}
			confirmed, err := readTopologyCustody(path)
			if err != nil || !reflect.DeepEqual(confirmed, retained) {
				return fmt.Errorf("retry custody readback unconfirmed; no request sent")
			}
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Retained draft %s in %s. Inspect the same ID before retrying an unconfirmed request.\n", markerSafe(args[1]), markerSafe(path))
		result, err := client.RequestFleetTopologyDraft(args[0], args[1], retained.Actor, retained.Change)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Request %s is recorded for operation %s, pool %s. Verifier processing and draft availability remain unconfirmed. This does not authorize a plan, apply, or fence release.\n", result.DraftID, result.OperationID, markerSafe(result.Change.Pool))
		return nil
	},
}
var fleetTopologyRequestInspectCmd = &cobra.Command{
	Use: "topology-request-status <operation-id> <draft-id>", Short: "Reopen an exact topology draft request", Args: cobra.ExactArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		v, err := client.FleetTopologyRequest(args[0], args[1])
		if err != nil {
			return fmt.Errorf("request could not be confirmed: %w", err)
		}
		raw, _ := json.Marshal(v.Change)
		fmt.Fprintf(cmd.OutOrStdout(), "Request %s is recorded for operation %s. Change: %s\nRequested: %s by %s\nVerifier processing and draft availability remain unconfirmed. This does not authorize a plan, apply, or fence release.\n", v.DraftID, v.OperationID, markerSafe(string(raw)), markerSafe(v.RequestedAt), markerSafe(v.RequestedBy))
		return nil
	},
}
