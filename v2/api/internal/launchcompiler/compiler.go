// Package launchcompiler turns discovered workload intent into a conservative
// Norn InfraSpec without mutating or approving deployment.
package launchcompiler

import (
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	c "norn/v2/api/internal/launchcontract"
	"norn/v2/api/model"
)

var (
	namePattern      = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	revisionPattern  = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	scpSourcePattern = regexp.MustCompile(
		`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[A-Za-z0-9._~/-]+$`,
	)
)

// Compile resolves explicit intent over discovery and emits a deterministic,
// deployment-disabled InfraSpec. Expected input problems are returned as
// findings so an offline caller can correct all of them in one pass.
func Compile(i c.Intent, d c.Discovery) (c.Plan, error) {
	intent := normalizeIntent(i)
	plan := c.Plan{
		Intent:     intent,
		SecretKeys: uniqueSortedStrings(d.SecretKeys),
		Findings:   append([]c.Finding{}, d.Findings...),
	}

	if intent.Name == "" {
		plan.Findings = append(plan.Findings, block(
			"input.name.required",
			"The launch intent requires an application name.",
			"Set name to a lowercase application name.",
		))
	} else if !namePattern.MatchString(intent.Name) {
		plan.Findings = append(plan.Findings, block(
			"input.name.invalid",
			fmt.Sprintf("Application name %q is not a valid Norn name.", intent.Name),
			"Use lowercase letters, numbers, and hyphens, beginning with a letter or number.",
		))
	}

	if !validSource(intent.Source) {
		plan.Findings = append(plan.Findings, block(
			"input.source.invalid",
			"The source must be a credential-free HTTPS or SSH Git repository URL.",
			"Set source to a remote Git repository URL without query parameters, fragments, or embedded credentials.",
		))
	}
	if !revisionPattern.MatchString(intent.Revision) {
		plan.Findings = append(plan.Findings, block(
			"input.revision.non_immutable",
			"The source revision is not an immutable full Git commit SHA.",
			"Set revision to the full 40-character hexadecimal Git commit SHA.",
		))
	}

	resolved, findings := resolveWorkloads(intent.Workloads, d.Workloads)
	plan.Findings = append(plan.Findings, findings...)
	plan.Intent.Workloads = resolved

	processes := make(map[string]model.Process, len(resolved))
	dockerfiles := map[string]struct{}{}
	for _, workload := range resolved {
		plan.Findings = append(plan.Findings, validateWorkload(workload)...)
		if workload.Name != "" {
			processes[workload.Name] = model.Process{Port: workload.Port}
		}
		if workload.Dockerfile != "" {
			dockerfiles[workload.Dockerfile] = struct{}{}
		}
	}
	if len(resolved) == 0 {
		plan.Findings = append(plan.Findings, block(
			"workload.required",
			"No workload was selected or discovered.",
			"Select at least one workload or provide an unambiguous discovered workload.",
		))
	}
	if len(dockerfiles) > 1 {
		plan.Findings = append(plan.Findings, block(
			"build.context.ambiguous",
			"Selected workloads require different Dockerfiles, but one InfraSpec build can use only one Dockerfile.",
			"Select workloads that share one Dockerfile or compile them as separate applications.",
		))
	}

	spec := model.InfraSpec{
		App:       intent.Name,
		Repo:      &model.RepoSpec{URL: intent.Source, Branch: intent.Revision, AutoDeploy: false},
		Processes: processes,
		Secrets:   append([]string{}, plan.SecretKeys...),
		Deploy:    false,
	}
	if len(dockerfiles) == 1 {
		for dockerfile := range dockerfiles {
			spec.Build = &model.BuildSpec{Dockerfile: dockerfile}
		}
	}

	validation := model.ValidateSpec(&spec)
	validationFindings := append([]model.ValidationFinding{}, validation.Findings...)
	sort.SliceStable(validationFindings, func(left, right int) bool {
		if validationFindings[left].Code != validationFindings[right].Code {
			return validationFindings[left].Code < validationFindings[right].Code
		}
		if validationFindings[left].Field != validationFindings[right].Field {
			return validationFindings[left].Field < validationFindings[right].Field
		}
		return validationFindings[left].Message < validationFindings[right].Message
	})
	for _, finding := range validationFindings {
		plan.Findings = append(plan.Findings, validationFinding(finding))
	}
	if hasBlockingFinding(plan.Findings) {
		plan.SpecYAML = ""
		return plan, nil
	}

	encoded, err := yaml.Marshal(&spec)
	if err != nil {
		return plan, fmt.Errorf("marshal launch InfraSpec: %w", err)
	}
	plan.SpecYAML = string(encoded)
	return plan, nil
}

func normalizeIntent(intent c.Intent) c.Intent {
	intent.Name = strings.TrimSpace(intent.Name)
	intent.Source = strings.TrimSpace(intent.Source)
	intent.Revision = strings.ToLower(strings.TrimSpace(intent.Revision))
	intent.Environment = strings.TrimSpace(intent.Environment)
	intent.Workloads = append([]c.Workload{}, intent.Workloads...)
	for index := range intent.Workloads {
		intent.Workloads[index] = normalizeWorkload(intent.Workloads[index])
	}
	return intent
}

func normalizeWorkload(workload c.Workload) c.Workload {
	workload.Name = strings.TrimSpace(workload.Name)
	workload.Kind = strings.TrimSpace(workload.Kind)
	workload.Dockerfile = strings.TrimSpace(workload.Dockerfile)
	return workload
}

func resolveWorkloads(explicit, discovered []c.Workload) ([]c.Workload, []c.Finding) {
	findings := []c.Finding{}
	candidates := make(map[string][]c.Workload, len(discovered))
	for _, raw := range discovered {
		workload := normalizeWorkload(raw)
		candidates[workload.Name] = append(candidates[workload.Name], workload)
	}

	discoveredNames := make([]string, 0, len(candidates))
	for name := range candidates {
		discoveredNames = append(discoveredNames, name)
	}
	sort.Strings(discoveredNames)
	for _, name := range discoveredNames {
		if name == "" {
			findings = append(findings, block(
				"workload.name.required",
				"A discovered workload has no name.",
				"Give every discovered workload a unique lowercase name.",
			))
		}
		if len(candidates[name]) > 1 {
			findings = append(findings, block(
				"workload.name.duplicate",
				fmt.Sprintf("Workload name %q appears more than once in discovery.", name),
				"Make discovered workload names unique before compiling.",
			))
		}
	}

	if len(explicit) == 0 {
		resolved := make([]c.Workload, 0, len(discoveredNames))
		for _, name := range discoveredNames {
			if len(candidates[name]) == 1 {
				resolved = append(resolved, candidates[name][0])
			}
		}
		return resolved, findings
	}

	seen := map[string]bool{}
	resolved := make([]c.Workload, 0, len(explicit))
	for _, raw := range explicit {
		workload := normalizeWorkload(raw)
		if seen[workload.Name] {
			findings = append(findings, block(
				"workload.name.duplicate",
				fmt.Sprintf("Workload name %q appears more than once in the intent.", workload.Name),
				"Keep one explicit workload entry for each name.",
			))
		}
		seen[workload.Name] = true

		if matches := candidates[workload.Name]; len(matches) == 1 {
			workload = overlay(workload, matches[0])
		}
		resolved = append(resolved, workload)
	}
	sort.SliceStable(resolved, func(left, right int) bool {
		return resolved[left].Name < resolved[right].Name
	})
	return resolved, findings
}

func overlay(explicit, discovered c.Workload) c.Workload {
	if explicit.Kind == "" {
		explicit.Kind = discovered.Kind
	}
	if explicit.Port == 0 {
		explicit.Port = discovered.Port
	}
	if explicit.Dockerfile == "" {
		explicit.Dockerfile = discovered.Dockerfile
	}
	return explicit
}

func validateWorkload(workload c.Workload) []c.Finding {
	findings := []c.Finding{}
	if workload.Name == "" {
		findings = append(findings, block(
			"workload.name.required",
			"A selected workload has no name.",
			"Give every selected workload a unique lowercase name.",
		))
	} else if !namePattern.MatchString(workload.Name) {
		findings = append(findings, block(
			"workload.name.invalid",
			fmt.Sprintf("Workload name %q is not a valid Norn process name.", workload.Name),
			"Use lowercase letters, numbers, and hyphens, beginning with a letter or number.",
		))
	}

	switch workload.Kind {
	case "endpoint":
		if workload.Port < 1 || workload.Port > 65535 {
			findings = append(findings, block(
				"workload.endpoint.port_required",
				fmt.Sprintf("Endpoint workload %q requires a port from 1 through 65535.", workload.Name),
				"Set the endpoint workload port to its internal listening port.",
			))
		}
	case "worker":
		if workload.Port != 0 {
			findings = append(findings, block(
				"workload.worker.port_unsupported",
				fmt.Sprintf("Worker workload %q cannot declare an endpoint port.", workload.Name),
				"Remove the port or classify the workload as an endpoint.",
			))
		}
	default:
		findings = append(findings, block(
			"workload.kind.unsupported",
			fmt.Sprintf("Workload %q has unsupported kind %q.", workload.Name, workload.Kind),
			"Set kind to endpoint or worker.",
		))
	}

	if workload.Dockerfile != "" && !validDockerfile(workload.Dockerfile) {
		findings = append(findings, block(
			"build.dockerfile.invalid",
			fmt.Sprintf("Dockerfile path %q is not a safe repository-relative path.", workload.Dockerfile),
			"Use a clean relative Dockerfile path that stays inside the source repository.",
		))
	}
	return findings
}

func validSource(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "\r\n\t") {
		return false
	}
	if scpSourcePattern.MatchString(raw) {
		return !strings.HasSuffix(raw, ":")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "ssh") || parsed.Hostname() == "" {
		return false
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path == "" || parsed.Path == "/" {
		return false
	}
	if parsed.Scheme == "https" && parsed.User != nil {
		return false
	}
	if parsed.User != nil {
		if _, hasPassword := parsed.User.Password(); hasPassword {
			return false
		}
	}
	return true
}

func validDockerfile(raw string) bool {
	if path.IsAbs(raw) || strings.Contains(raw, `\`) {
		return false
	}
	cleaned := path.Clean(raw)
	return cleaned == raw && cleaned != "." && cleaned != ".." && !strings.HasPrefix(cleaned, "../")
}

func uniqueSortedStrings(values []string) []string {
	unique := make(map[string]struct{}, len(values))
	for _, value := range values {
		unique[value] = struct{}{}
	}
	result := make([]string, 0, len(unique))
	for value := range unique {
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

func validationFinding(finding model.ValidationFinding) c.Finding {
	severity := "info"
	switch finding.Severity {
	case "error":
		severity = "block"
	case "warning":
		severity = "warn"
	}
	action := strings.TrimSpace(finding.Remediation)
	if action == "" {
		action = fmt.Sprintf("Review %s and correct the InfraSpec input.", finding.Field)
	}
	code := "spec.validation." + finding.Severity
	if finding.Code != "" {
		code = "spec." + finding.Code
	}
	return c.Finding{Code: code, Severity: severity, Message: finding.Message, Action: action}
}

func hasBlockingFinding(findings []c.Finding) bool {
	for _, finding := range findings {
		if finding.Severity == "block" {
			return true
		}
	}
	return false
}

func block(code, message, action string) c.Finding {
	return c.Finding{Code: code, Severity: "block", Message: message, Action: action}
}
