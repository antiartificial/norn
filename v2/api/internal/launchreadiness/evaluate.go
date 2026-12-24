// Package launchreadiness evaluates supplied evidence without performing operations.
package launchreadiness

import (
	"io"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	c "norn/v2/api/internal/launchcontract"
)

var (
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	keyPattern      = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	codePattern     = regexp.MustCompile(`^[a-z][a-z0-9]*(\.[a-z][a-z0-9]*)+$`)
)

// Evaluate reports offline readiness, never authorization to mutate or deploy.
// Plan findings are preserved verbatim; callers must supply sanitized findings.
func Evaluate(p c.Plan, checks c.Checks) c.Report {
	report := c.Report{Status: "ready", Findings: append([]c.Finding{}, p.Findings...)}
	block := func(code, message, action string) {
		report.Findings = append(report.Findings, c.Finding{Code: code, Severity: "block", Message: message, Action: action})
		report.Status = "blocked"
	}
	for _, f := range p.Findings {
		if f.Severity == "block" {
			report.Status = "blocked"
		}
		if (f.Severity != "block" && f.Severity != "warn" && f.Severity != "info") || !codePattern.MatchString(f.Code) || strings.TrimSpace(f.Message) == "" || strings.TrimSpace(f.Action) == "" {
			block("readiness.plan.findings", "Plan findings are malformed.", "Supply findings with dotted codes, block/warn/info severity, messages and actions.")
			break
		}
	}
	if !nonblank(p.Intent.Name) || !nonblank(p.Intent.Source) || !nonblank(p.Intent.Environment) {
		block("readiness.plan.intent", "Plan identity is incomplete.", "Provide a name, source and environment without surrounding whitespace.")
	}
	if !revisionPattern.MatchString(p.Intent.Revision) {
		block("readiness.plan.revision", "Plan revision is invalid.", "Resolve the source to a lowercase full 40-hex Git SHA.")
	}
	if !validSpec(p.SpecYAML) {
		block("readiness.plan.spec", "Plan specification is missing or malformed.", "Provide one nonempty YAML mapping and validate its schema through preflight.")
	}
	if len(p.Intent.Workloads) == 0 {
		block("readiness.plan.workloads", "Plan has no workloads.", "Plan at least one endpoint or worker.")
	}
	names := map[string]bool{}
	invalidWorkload, duplicate := false, false
	for _, w := range p.Intent.Workloads {
		if names[w.Name] {
			duplicate = true
		}
		names[w.Name] = true
		if !nonblank(w.Name) || (w.Kind != "endpoint" && w.Kind != "worker") || (w.Kind == "endpoint" && (w.Port < 1 || w.Port > 65535)) || (w.Kind == "worker" && w.Port != 0) {
			invalidWorkload = true
		}
	}
	if invalidWorkload {
		block("readiness.plan.workload", "A workload is invalid.", "Use a nonempty name and endpoint with port 1–65535, or worker with no port.")
	}
	if duplicate {
		block("readiness.plan.duplicate", "Workload names are not unique.", "Assign each workload a unique name.")
	}
	if !revisionPattern.MatchString(checks.Revision) {
		block("readiness.checks.revision", "Evidence revision is missing or malformed.", "Supply evidence bound to a lowercase full 40-hex Git SHA.")
	} else if checks.Revision != p.Intent.Revision {
		block("readiness.checks.mismatch", "Evidence does not match the plan revision.", "Collect evidence for the exact planned revision.")
	}
	available := map[string]bool{}
	invalidKeys := false
	for _, key := range checks.AvailableKeys {
		if !keyPattern.MatchString(key) {
			invalidKeys = true
			continue
		}
		available[key] = true
	}
	missingKeys := false
	for _, key := range p.SecretKeys {
		if !keyPattern.MatchString(key) {
			invalidKeys = true
			continue
		}
		if !available[key] {
			missingKeys = true
		}
	}
	if invalidKeys {
		block("readiness.keys.invalid", "Secret key evidence is malformed.", "Supply key names only, using letters, digits and underscores with a letter or underscore first.")
	}
	if missingKeys {
		block("readiness.keys.missing", "Required secret keys are unavailable.", "Compare the plan's required key names with available key names and provision missing keys securely.")
	}
	for _, name := range []string{"source", "build", "capacity", "dependencies", "admission"} {
		result, exists := checks.Results[name]
		reason := ""
		switch {
		case !exists:
			reason = "missing"
		case result == "pass":
			continue
		case result == "fail":
			reason = "failed"
		case result == "unknown":
			reason = "unknown"
		default:
			reason = "malformed"
		}
		block("readiness.check."+name+"."+reason, "Required "+name+" evidence is "+reason+".", "Resolve the "+name+" check and supply an explicit pass for the planned revision.")
	}
	sort.SliceStable(report.Findings, func(i, j int) bool {
		a, b := report.Findings[i], report.Findings[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		if a.Severity != b.Severity {
			return a.Severity < b.Severity
		}
		if a.Message != b.Message {
			return a.Message < b.Message
		}
		return a.Action < b.Action
	})
	return report
}

func nonblank(s string) bool { return s != "" && strings.TrimSpace(s) == s }

func validSpec(spec string) bool {
	decoder := yaml.NewDecoder(strings.NewReader(spec))
	var mapping map[string]any
	if err := decoder.Decode(&mapping); err != nil || len(mapping) == 0 {
		return false
	}
	var extra any
	return decoder.Decode(&extra) == io.EOF
}
