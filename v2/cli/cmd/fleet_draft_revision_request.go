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
)

var draftRevisionRetryFile string

type draftRevisionCustody struct {
	SchemaVersion  string `json:"schemaVersion"`
	Authority      string `json:"authority"`
	PredecessorID  string `json:"predecessorId"`
	DraftID        string `json:"draftId"`
	SuccessorID    string `json:"successorId"`
	TargetID       string `json:"targetId"`
	SourceCommit   string `json:"sourceCommit"`
	DocumentDigest string `json:"documentDigest"`
	Actor          string `json:"actorSha256"`
}

func readDraftRevisionCustody(path string) (draftRevisionCustody, error) {
	var v draftRevisionCustody
	raw, err := readPrivateRetryFile(path)
	if err != nil {
		return v, err
	}
	if json.Unmarshal(raw, &v) != nil {
		return v, fmt.Errorf("invalid retained request")
	}
	canonical, err := json.Marshal(v)
	if err != nil || !bytes.Equal(raw, append(canonical, '\n')) || v.SchemaVersion != "norn.cli-draft-revision-request/v1" || v.Authority == "" || v.PredecessorID == "" || v.DraftID == "" || v.SuccessorID == "" || !fleetLifecycleTargetID.MatchString(v.TargetID) || !fleetLifecycleSourceCommit.MatchString(v.SourceCommit) || !strings.HasPrefix(v.DocumentDigest, "sha256:") || len(v.DocumentDigest) != 71 || strings.Trim(v.DocumentDigest[7:], "0123456789abcdef") != "" || len(v.Actor) != 64 || strings.Trim(v.Actor, "0123456789abcdef") != "" {
		return v, fmt.Errorf("invalid retained request")
	}
	return v, nil
}

var fleetDraftRevisionRequestCmd = &cobra.Command{
	Use: "draft-revision-request <predecessor-id> <draft-id> <successor-id>", Short: "Request draft revision verification with durable retry custody", Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		path := draftRevisionRetryFile
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return fmt.Errorf("--retry-file must be an absolute clean path; no request sent")
		}
		binding, err := client.PrepareFleetDraftRevisionRequest(args[0], args[1], args[2], true)
		if err != nil {
			return fmt.Errorf("request preflight unavailable; no request sent: %w", err)
		}
		var retained draftRevisionCustody
		if _, err = os.Lstat(path); err == nil {
			retained, err = readDraftRevisionCustody(path)
			if err != nil {
				return fmt.Errorf("retry custody unavailable; no request sent: %w", err)
			}
			if retained.Authority != client.BaseURL || retained.PredecessorID != args[0] || retained.DraftID != args[1] || retained.SuccessorID != args[2] || retained.TargetID != binding.Draft.TargetID || retained.SourceCommit != binding.Successor.SourceCommit || retained.DocumentDigest != binding.Draft.ResultDigest {
				return fmt.Errorf("retry custody differs from authority or operation; no request sent")
			}
			actor, err := client.FleetLifecycleRequestActor()
			if err != nil || actor != retained.Actor {
				return fmt.Errorf("original operator identity cannot be confirmed; no request sent")
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("retry custody unavailable; no request sent: %w", err)
		} else {
			actor, err := client.FleetLifecycleRequestActor()
			if err != nil {
				return fmt.Errorf("operator binding unavailable; no request sent: %w", err)
			}
			retained = draftRevisionCustody{SchemaVersion: "norn.cli-draft-revision-request/v1", Authority: client.BaseURL, PredecessorID: args[0], DraftID: args[1], SuccessorID: args[2], TargetID: binding.Draft.TargetID, SourceCommit: binding.Successor.SourceCommit, DocumentDigest: binding.Draft.ResultDigest, Actor: actor}
			if err = createPrivateRetryFile(path, retained); err != nil {
				return fmt.Errorf("retry custody unavailable; no request sent: %w", err)
			}
			confirmed, err := readDraftRevisionCustody(path)
			if err != nil || !reflect.DeepEqual(confirmed, retained) {
				return fmt.Errorf("retry custody readback unconfirmed; no request sent")
			}
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "Retained revision request in %s. Inspect this exact request before retrying an unconfirmed response.\n", markerSafe(path))
		result, err := client.RequestFleetDraftRevision(args[0], args[1], args[2], retained.Actor, binding)
		if err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Verification request recorded for draft %s and successor %s. Verifier processing and report availability remain unconfirmed. This does not authorize a plan, apply, or fence release.\n", result.DraftID, result.SuccessorID)
		return nil
	},
}
var fleetDraftRevisionRequestStatusCmd = &cobra.Command{
	Use: "draft-revision-request-status <predecessor-id> <draft-id> <successor-id>", Short: "Inspect an exact draft revision verification request", Args: cobra.ExactArgs(3),
	RunE: func(cmd *cobra.Command, args []string) error {
		result, err := client.FleetDraftRevisionRequest(args[0], args[1], args[2])
		if err != nil {
			return fmt.Errorf("request could not be confirmed: %w", err)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Verification request recorded for draft %s and successor %s.\nRequested: %s by %s\nVerifier processing and report availability remain unconfirmed. This does not authorize a plan, apply, or fence release.\n", result.DraftID, result.SuccessorID, markerSafe(result.RequestedAt), markerSafe(result.RequestedBy))
		return nil
	},
}
