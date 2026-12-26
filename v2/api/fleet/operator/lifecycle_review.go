package operator

// LifecyclePlanReview is a bounded, non-authorizing display of a plan whose
// source artifacts have been independently verified by the publisher. The
// review alone is not proof that a provider effect is safe or approved.
import (
	"encoding/json"
	"strings"

	"github.com/google/uuid"
)

type LifecycleResourceChange struct {
	Address         string                    `json:"address"`
	Type            string                    `json:"type"`
	Change          string                    `json:"change"`
	BeforeID        string                    `json:"beforeId,omitempty"`
	AfterID         string                    `json:"afterId,omitempty"`
	TopologyDetails []LifecycleTopologyDetail `json:"topologyDetails,omitempty"`
}
type LifecycleTopologyDetail struct {
	Field        string `json:"field"`
	BeforeJSON   string `json:"beforeJson"`
	AfterJSON    string `json:"afterJson,omitempty"`
	AfterUnknown bool   `json:"afterUnknown,omitempty"`
}

var lifecycleTopologyFields = map[string]map[string]bool{
	"digitalocean_droplet":          {"backups": true, "image": true, "ipv6": true, "monitoring": true, "name": true, "region": true, "size": true},
	"digitalocean_database_cluster": {"engine": true, "name": true, "node_count": true, "region": true, "size": true, "version": true},
	"digitalocean_loadbalancer":     {"algorithm": true, "name": true, "region": true, "size_unit": true},
}

func lifecycleTopologyScalar(raw string) bool {
	if len(raw) == 0 || len(raw) > 512 {
		return false
	}
	var value any
	if json.Unmarshal([]byte(raw), &value) != nil {
		return false
	}
	switch value.(type) {
	case nil, bool, float64, string:
		return true
	default:
		return false
	}
}

type LifecycleReviewOutput struct {
	Name         string `json:"name"`
	Sensitive    bool   `json:"sensitive"`
	BeforeJSON   string `json:"beforeJson,omitempty"`
	AfterJSON    string `json:"afterJson,omitempty"`
	AfterUnknown bool   `json:"afterUnknown,omitempty"`
}
type LifecyclePlanReview struct {
	SchemaVersion         string                    `json:"schemaVersion"`
	ReviewSHA256          string                    `json:"reviewSha256"`
	Action                Action                    `json:"action"`
	PlanRunID             uint64                    `json:"planRunId"`
	VerificationAttemptID string                    `json:"verificationAttemptId"`
	Outcome               string                    `json:"outcome"`
	Resources             []LifecycleResourceChange `json:"resources"`
	Outputs               []LifecycleReviewOutput   `json:"outputs"`
	DatabaseAddresses     []string                  `json:"databaseAddresses"`
}

func (r LifecyclePlanReview) Validate(plan Plan, action Action) error {
	if r.SchemaVersion != "norn.fleet-lifecycle-plan-review/v1" || r.ReviewSHA256 != plan.ResourceReviewSHA256 || r.Action != action ||
		(action != Install && action != Change && action != Refresh && action != Teardown) || r.PlanRunID == 0 || r.PlanRunID > 1<<53-1 || uuid.Validate(r.VerificationAttemptID) != nil || r.Resources == nil || r.Outputs == nil || r.DatabaseAddresses == nil ||
		len(r.Resources) > 256 || len(r.Outputs) > 256 || len(r.DatabaseAddresses) > 256 {
		return ErrInvalid
	}
	unknown := false
	databases := make([]string, 0)
	prior := ""
	for _, resource := range r.Resources {
		if !safeReviewText(resource.Address, 1024) || !safeReviewText(resource.Type, 128) ||
			(prior != "" && strings.Compare(prior, resource.Address) >= 0) ||
			(resource.BeforeID != "" && !safeReviewText(resource.BeforeID, 1024)) ||
			(resource.AfterID != "" && !safeReviewText(resource.AfterID, 1024)) {
			return ErrInvalid
		}
		prior = resource.Address
		if len(resource.TopologyDetails) > 16 {
			return ErrInvalid
		}
		previousField := ""
		for _, detail := range resource.TopologyDetails {
			if !lifecycleTopologyFields[resource.Type][detail.Field] || (previousField != "" && strings.Compare(previousField, detail.Field) >= 0) || !lifecycleTopologyScalar(detail.BeforeJSON) || (detail.AfterUnknown && detail.AfterJSON != "") || (!detail.AfterUnknown && !lifecycleTopologyScalar(detail.AfterJSON)) {
				return ErrInvalid
			}
			previousField = detail.Field
		}
		switch resource.Change {
		case "create":
			if resource.BeforeID != "" {
				return ErrInvalid
			}
		case "update":
			if resource.BeforeID == "" || (resource.AfterID != "" && resource.AfterID != resource.BeforeID) {
				return ErrInvalid
			}
		case "delete":
			if resource.BeforeID == "" || resource.AfterID != "" {
				return ErrInvalid
			}
		case "replace":
			if resource.BeforeID == "" {
				return ErrInvalid
			}
		case "unknown":
			unknown = true
		default:
			return ErrInvalid
		}
		if action == Refresh && resource.Change != "unknown" {
			return ErrInvalid
		}
		if action == Install && (resource.Change == "delete" || resource.Change == "replace") {
			return ErrInvalid
		}
		if action == Teardown && resource.Change != "delete" && resource.Change != "unknown" {
			return ErrInvalid
		}
		if isDatabaseResource(resource.Type) {
			databases = append(databases, resource.Address)
		}
	}
	if len(databases) != len(r.DatabaseAddresses) {
		return ErrInvalid
	}
	for i := range databases {
		if databases[i] != r.DatabaseAddresses[i] {
			return ErrInvalid
		}
	}
	prior = ""
	for _, output := range r.Outputs {
		if !safeReviewText(output.Name, 1024) || (prior != "" && strings.Compare(prior, output.Name) >= 0) {
			return ErrInvalid
		}
		prior = output.Name
		if output.AfterUnknown {
			unknown = true
		}
		if output.Sensitive {
			if output.BeforeJSON != "" || output.AfterJSON != "" {
				return ErrInvalid
			}
		} else if len(output.BeforeJSON) > 4096 || len(output.AfterJSON) > 4096 || !json.Valid([]byte(output.BeforeJSON)) || (output.AfterUnknown && output.AfterJSON != "") || (!output.AfterUnknown && !json.Valid([]byte(output.AfterJSON))) {
			return ErrInvalid
		}
	}
	want := "changes"
	if unknown {
		want = "unknown"
	} else if len(r.Resources) == 0 && len(r.Outputs) == 0 {
		want = "no_changes"
	}
	if r.Outcome != want {
		return ErrInvalid
	}
	raw, err := json.Marshal(r)
	if err != nil || len(raw) > 32768 {
		return ErrInvalid
	}
	return nil
}
