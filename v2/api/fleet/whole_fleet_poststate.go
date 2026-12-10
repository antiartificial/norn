package fleet

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
)

const ProtectedFleetApplyTerminalIntentSchemaVersion = "norn.fleet-protected-fleet-apply-terminal-intent/v1"

var fleetAttemptUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

var fleetResourceTypes = []string{
	"digitalocean_database_cluster",
	"digitalocean_droplet",
	"digitalocean_firewall",
	"digitalocean_loadbalancer",
	"digitalocean_project",
	"digitalocean_vpc",
	"digitalocean_vpc_peering",
}

func (r PlanRequest) ProtectedTerminalForm() (string, error) {
	return protectedTerminalForm(r.ProtectedApplyPrestate,
		r.ProtectedApplyTransitionRule, r.ProtectedFleetApplyPrestate,
		r.ProtectedFleetApplyRule)
}

func (p CapacityPlan) ProtectedTerminalForm() (string, error) {
	return protectedTerminalForm(p.ProtectedApplyPrestate,
		p.ProtectedApplyTransitionRule, p.ProtectedFleetApplyPrestate,
		p.ProtectedFleetApplyRule)
}

func protectedTerminalForm(singlePre *ProtectedApplyPrestate,
	singleRule *ProtectedApplyTransitionRule, wholePre *ProtectedFleetApplyPrestate,
	wholeRule *ProtectedFleetApplyRule) (string, error) {
	single := singlePre != nil || singleRule != nil
	whole := wholePre != nil || wholeRule != nil
	if single && whole {
		return "", fmt.Errorf("protected apply plan has conflicting terminal forms")
	}
	if single {
		if !singlePre.Valid() || !singleRule.Valid() {
			return "", fmt.Errorf("protected apply plan has an incomplete single-target form")
		}
		return "single-target", nil
	}
	if whole {
		if !wholePre.Valid() || !wholeRule.Valid() {
			return "", fmt.Errorf("protected apply plan has an incomplete whole-fleet form")
		}
		return "whole-fleet", nil
	}
	return "", nil
}

func printableToken(value string) bool {
	if value == "" {
		return false
	}
	for _, c := range []byte(value) {
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

func validFleetSpaces(spaces ProtectedApplyStateSpaces) bool {
	return printableToken(spaces.Bucket) && printableToken(spaces.Key) &&
		printableToken(spaces.Lineage) && printableToken(spaces.VersionID) &&
		spaces.Serial >= 0 && poststateHex.MatchString(spaces.RawSHA256)
}

func (p *ProtectedFleetApplyPrestate) Valid() bool {
	return p != nil && printableToken(p.ProviderAccountUUID) &&
		validFleetSpaces(p.Spaces) &&
		poststateHex.MatchString(p.ProviderInventorySHA256) &&
		poststateHex.MatchString(p.TopologyApprovalSHA256)
}

func (r *ProtectedFleetApplyRule) Valid() bool {
	if r == nil || r.StateChange != "write" || len(r.ExpectedCounts) != len(fleetResourceTypes) {
		return false
	}
	total := 0
	for _, kind := range fleetResourceTypes {
		count, ok := r.ExpectedCounts[kind]
		if !ok || count < 0 || count > 1000 {
			return false
		}
		total += count
	}
	return total > 0
}

func (p *ObservedProtectedFleetApplyPoststate) Valid() bool {
	if p == nil || !printableToken(p.ProviderAccountUUID) ||
		!validFleetSpaces(p.Spaces) ||
		!poststateHex.MatchString(p.ProviderInventorySHA256) ||
		len(p.ResourceIDs) != len(fleetResourceTypes) {
		return false
	}
	for _, kind := range fleetResourceTypes {
		ids, ok := p.ResourceIDs[kind]
		if !ok || ids == nil {
			return false
		}
		previous := ""
		for _, id := range ids {
			if !printableToken(id) || (previous != "" && id <= previous) {
				return false
			}
			previous = id
		}
	}
	return true
}

func ValidateProtectedFleetApplyTransition(pre *ProtectedFleetApplyPrestate,
	rule *ProtectedFleetApplyRule, post *ObservedProtectedFleetApplyPoststate) error {
	if !pre.Valid() || !rule.Valid() || !post.Valid() {
		return fmt.Errorf("protected fleet apply state is invalid")
	}
	if pre.ProviderAccountUUID != post.ProviderAccountUUID ||
		pre.Spaces.Bucket != post.Spaces.Bucket ||
		pre.Spaces.Key != post.Spaces.Key ||
		pre.Spaces.Lineage != post.Spaces.Lineage ||
		post.Spaces.Serial <= pre.Spaces.Serial ||
		post.Spaces.VersionID == pre.Spaces.VersionID ||
		post.Spaces.RawSHA256 == pre.Spaces.RawSHA256 ||
		post.ProviderInventorySHA256 == pre.ProviderInventorySHA256 {
		return fmt.Errorf("protected fleet apply poststate differs from approved transition")
	}
	for _, kind := range fleetResourceTypes {
		if len(post.ResourceIDs[kind]) != rule.ExpectedCounts[kind] {
			return fmt.Errorf("protected fleet apply %s count differs from approved rule", kind)
		}
	}
	return nil
}

func fleetTerminalDigest(intent ProtectedFleetApplyTerminalIntent) (string, error) {
	canonical := map[string]interface{}{
		"schemaVersion":          intent.SchemaVersion,
		"planId":                 intent.PlanID,
		"attemptId":              intent.AttemptID,
		"sourceCommit":           intent.SourceCommit,
		"planSha256":             intent.PlanSHA256,
		"approvedPrestate":       intent.ApprovedPrestate,
		"approvedTransitionRule": intent.ApprovedTransitionRule,
		"observedPoststate":      intent.ObservedPoststate,
	}
	var output bytes.Buffer
	encoder := json.NewEncoder(&output)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(canonical); err != nil {
		return "", err
	}
	sum := sha256.Sum256(bytes.TrimSuffix(output.Bytes(), []byte("\n")))
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func BuildProtectedFleetApplyTerminalIntent(pre *ProtectedFleetApplyPrestate,
	rule *ProtectedFleetApplyRule, post *ObservedProtectedFleetApplyPoststate,
	planID, attemptID, sourceCommit, planSHA256 string) (ProtectedFleetApplyTerminalIntent, error) {
	if ValidateProtectedFleetApplyTransition(pre, rule, post) != nil ||
		!fleetAttemptUUID.MatchString(planID) || !fleetAttemptUUID.MatchString(attemptID) ||
		!poststateCommit.MatchString(sourceCommit) || !poststateHex.MatchString(planSHA256) {
		return ProtectedFleetApplyTerminalIntent{}, fmt.Errorf("protected fleet apply terminal binding is invalid")
	}
	intent := ProtectedFleetApplyTerminalIntent{
		SchemaVersion: ProtectedFleetApplyTerminalIntentSchemaVersion,
		PlanID:        planID, AttemptID: attemptID, SourceCommit: sourceCommit,
		PlanSHA256: planSHA256, ApprovedPrestate: *pre,
		ApprovedTransitionRule: *rule, ObservedPoststate: *post,
	}
	var err error
	intent.CanonicalDigest, err = fleetTerminalDigest(intent)
	return intent, err
}

func (i ProtectedFleetApplyTerminalIntent) Valid() bool {
	if i.SchemaVersion != ProtectedFleetApplyTerminalIntentSchemaVersion ||
		!fleetAttemptUUID.MatchString(i.PlanID) || !fleetAttemptUUID.MatchString(i.AttemptID) ||
		!poststateCommit.MatchString(i.SourceCommit) || !poststateHex.MatchString(i.PlanSHA256) ||
		ValidateProtectedFleetApplyTransition(&i.ApprovedPrestate, &i.ApprovedTransitionRule, &i.ObservedPoststate) != nil {
		return false
	}
	expected, err := fleetTerminalDigest(i)
	return err == nil && i.CanonicalDigest == expected
}
