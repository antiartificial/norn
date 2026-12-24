// Package launchcontract defines the offline workload planning boundary.
package launchcontract

const Version = "norn.launch/v1"

type Workload struct {
	Name       string `json:"name"`
	Kind       string `json:"kind"` // endpoint or worker
	Port       int    `json:"port,omitempty"`
	Dockerfile string `json:"dockerfile,omitempty"`
}
type Finding struct {
	Code     string `json:"code"`
	Severity string `json:"severity"` // block, warn, info
	Message  string `json:"message"`
	Action   string `json:"action"`
}
type Discovery struct {
	Workloads  []Workload `json:"workloads"`
	SecretKeys []string   `json:"secretKeys"`
	Evidence   []string   `json:"evidence"`
	Findings   []Finding  `json:"findings"`
}
type Intent struct {
	Name        string     `json:"name"`
	Source      string     `json:"source"`
	Revision    string     `json:"revision"`
	Environment string     `json:"environment"`
	Workloads   []Workload `json:"workloads"`
}
type Plan struct {
	Intent     Intent    `json:"intent"`
	SpecYAML   string    `json:"specYaml"`
	SecretKeys []string  `json:"secretKeys"`
	Findings   []Finding `json:"findings"`
}
type Checks struct {
	Revision      string            `json:"revision"`
	Results       map[string]string `json:"results"` // pass, fail, unknown
	AvailableKeys []string          `json:"availableKeys"`
}
type Observation struct {
	Name       string `json:"name"`
	Revision   string `json:"revision"`
	ObservedAt string `json:"observedAt"` // RFC3339 UTC
	Signal     string `json:"signal"`     // route or canary
	Result     string `json:"result"`     // pass, fail, unknown
}
type Report struct {
	Status   string    `json:"status"`
	Findings []Finding `json:"findings"`
}
type Scenario struct {
	Version      string        `json:"version"`
	Discovery    Discovery     `json:"discovery"`
	Plan         Plan          `json:"plan"`
	Checks       Checks        `json:"checks"`
	Observations []Observation `json:"observations"`
	Readiness    Report        `json:"readiness"`
	Verification Report        `json:"verification"`
}
