package operator

import (
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

type ReviewResource struct {
	Address string `json:"address"`
	Type    string `json:"type"`
	ID      string `json:"id"`
	Change  string `json:"change"`
}
type ReviewOutput struct {
	Name       string `json:"name"`
	Sensitive  bool   `json:"sensitive"`
	BeforeJSON string `json:"beforeJson,omitempty"`
	AfterJSON  string `json:"afterJson,omitempty"`
}
type PlanReview struct {
	SchemaVersion     string           `json:"schemaVersion"`
	ReviewSHA256      string           `json:"reviewSha256"`
	Resources         []ReviewResource `json:"resources"`
	Outputs           []ReviewOutput   `json:"outputs"`
	DatabaseAddresses []string         `json:"databaseAddresses"`
}

func safeReviewText(s string, max int) bool {
	if s == "" || len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
func isExternalRemovalResource(kind string) bool {
	switch kind {
	case "digitalocean_droplet", "digitalocean_database_cluster", "digitalocean_database_db", "digitalocean_database_firewall", "digitalocean_firewall", "digitalocean_loadbalancer", "digitalocean_vpc", "digitalocean_vpc_peering", "digitalocean_project", "digitalocean_project_resources", "digitalocean_tag":
		return true
	default:
		return false
	}
}
func isDatabaseResource(kind string) bool {
	return kind == "digitalocean_database_cluster" || kind == "digitalocean_database_db" || kind == "digitalocean_database_firewall"
}

// ValidateExternalRemovalReview checks a safe-to-display, bounded summary.
// The independently credentialed publisher is responsible for deriving it
// from the same reviewed artifacts identified by ReviewSHA256.
func (r PlanReview) ValidateExternalRemovalReview(plan Plan) error {
	if r.SchemaVersion != "norn.external-removal-plan-review/v1" || r.ReviewSHA256 != plan.ResourceReviewSHA256 ||
		len(r.Resources) < 1 || len(r.Resources) > 256 || len(r.Outputs) > 256 || len(r.DatabaseAddresses) > 256 ||
		r.Resources == nil || r.Outputs == nil || r.DatabaseAddresses == nil {
		return ErrInvalid
	}
	databases := make([]string, 0)
	prior := ""
	for _, resource := range r.Resources {
		if !safeReviewText(resource.Address, 1024) || !safeReviewText(resource.Type, 128) || !isExternalRemovalResource(resource.Type) || !safeReviewText(resource.ID, 1024) ||
			resource.Change != "state_forget_external_absence" || (prior != "" && strings.Compare(prior, resource.Address) >= 0) {
			return ErrInvalid
		}
		prior = resource.Address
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
		if output.Sensitive {
			if output.BeforeJSON != "" || output.AfterJSON != "" {
				return ErrInvalid
			}
		} else if len(output.BeforeJSON) > 4096 || len(output.AfterJSON) > 4096 ||
			!json.Valid([]byte(output.BeforeJSON)) || !json.Valid([]byte(output.AfterJSON)) {
			return ErrInvalid
		}
	}
	raw, err := json.Marshal(r)
	if err != nil || len(raw) > 32768 {
		return ErrInvalid
	}
	return nil
}
