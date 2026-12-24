// Package launchdiscovery inspects local repositories without running their code.
package launchdiscovery

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	c "norn/v2/api/internal/launchcontract"
)

const (
	maxEntries    = 4096
	maxDepth      = 16
	maxFileBytes  = 256 << 10
	maxTotalBytes = 8 << 20
)

var (
	endpointPattern = regexp.MustCompile(`ListenAndServe(?:TLS)?\s*\(|\.(?:listen|Listen)\s*\(|\b(?:Flask|FastAPI)\s*\(|\b(?:uvicorn|gunicorn)\b`)
	workerPattern   = regexp.MustCompile(`\b(?:Celery|celery|Consumer|KafkaConsumer)\s*\(|\b(?:celery\s+.*worker|rq\s+worker)\b`)
	portPatterns    = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*EXPOSE\s+([^\r\n]+)`),
		regexp.MustCompile(`\.(?:listen|Listen)\s*\(\s*([0-9]+)`),
		regexp.MustCompile(`ListenAndServe(?:TLS)?\s*\(\s*["'][^"'\r\n]*:([0-9]+)["']`),
		regexp.MustCompile(`\bport\s*=\s*([0-9]+)`),
		regexp.MustCompile(`--port(?:=|\s+)([0-9]+)`),
	}
	keyPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\bos\.(?:Getenv|LookupEnv)\s*\(\s*"([A-Za-z_][A-Za-z0-9_]*)"`),
		regexp.MustCompile(`\bprocess\.env\.([A-Za-z_][A-Za-z0-9_]*)`),
		regexp.MustCompile(`\bprocess\.env\[\s*["']([A-Za-z_][A-Za-z0-9_]*)["']\s*\]`),
		regexp.MustCompile(`\bos\.(?:getenv|environ\.get)\s*\(\s*["']([A-Za-z_][A-Za-z0-9_]*)["']`),
		regexp.MustCompile(`\bos\.environ\[\s*["']([A-Za-z_][A-Za-z0-9_]*)["']\s*\]`),
	}
	dockerKeyPattern = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)
)

type unit struct {
	endpoint, worker bool
	ports            map[int]bool
	docker           []string
}

type scanner struct {
	root           *os.Root
	result         c.Discovery
	entries, bytes int
	stopped        bool
	units          map[string]*unit
	workloadDirs   map[string]string
	buildDirs      map[c.Finding]string
	builds         map[string]bool
	keys           map[string]bool
}

// Discover returns conservative static hints, not a deployment or readiness
// decision. Unreadable and bounded-out content is reported as blocking evidence
// gaps. All symlinks are skipped; os.Root also confines opens during path races.
// Environment files (including examples) are never opened. Only literal key
// references in supported source files and Dockerfiles are collected.
func Discover(root string) (c.Discovery, error) {
	s, err := scan(root)
	if err != nil {
		return s.result, err
	}
	s.finish()
	return s.result, nil
}

// Mapped applies explicit workload-to-Dockerfile selections to conservative
// discovery. Selections must name an inferred workload and one of the regular,
// repository-relative Dockerfiles observed by the bounded scan. Candidates are
// returned in stable order so callers can present the valid choices for review.
func Mapped(root string, mappings map[string]string) (c.Discovery, []string, error) {
	return Selected(root, mappings, nil)
}

// Selected evaluates build ambiguity for the requested subset. All discovered
// workloads remain visible so the operator can revise the selection.
func Selected(root string, mappings map[string]string, selection []c.Workload) (c.Discovery, []string, error) {
	s, err := scan(root)
	if err != nil {
		return s.result, nil, err
	}
	s.finish()

	candidates := s.dockerfileCandidates()
	knownCandidates := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		knownCandidates[candidate] = true
	}
	knownWorkloads := make(map[string]bool, len(s.result.Workloads))
	for _, workload := range s.result.Workloads {
		knownWorkloads[workload.Name] = true
	}
	workloadNames := make([]string, 0, len(mappings))
	for workload := range mappings {
		workloadNames = append(workloadNames, workload)
	}
	sort.Strings(workloadNames)
	for _, workload := range workloadNames {
		dockerfile := mappings[workload]
		if workload == "" || strings.TrimSpace(workload) != workload || !knownWorkloads[workload] {
			return s.result, candidates, fmt.Errorf("mapping names unknown workload %q", workload)
		}
		if !safeRepositoryPath(dockerfile) {
			return s.result, candidates, fmt.Errorf("mapping for workload %q has unsafe Dockerfile path", workload)
		}
		if !knownCandidates[dockerfile] {
			return s.result, candidates, fmt.Errorf("mapping for workload %q does not select a discovered Dockerfile candidate", workload)
		}
	}
	for index := range s.result.Workloads {
		if dockerfile, ok := mappings[s.result.Workloads[index].Name]; ok {
			s.result.Workloads[index].Dockerfile = dockerfile
		}
	}
	s.clearResolvedBuildFindings(selection)
	return s.result, candidates, nil
}

func scan(root string) (*scanner, error) {
	s := scanner{
		result:    c.Discovery{Workloads: []c.Workload{}, SecretKeys: []string{}, Evidence: []string{}, Findings: []c.Finding{}},
		buildDirs: map[c.Finding]string{}, units: map[string]*unit{}, workloadDirs: map[string]string{}, builds: map[string]bool{}, keys: map[string]bool{},
	}
	// Reject a symlink root as well as symlink descendants.
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return &s, errors.New("discovery root must be an accessible directory, not a symlink")
	}
	s.root, err = os.OpenRoot(root)
	if err != nil {
		return &s, errors.New("cannot open discovery root")
	}
	defer s.root.Close()
	s.walk(".", 0)
	return &s, nil
}

func (s *scanner) dockerfileCandidates() []string {
	candidates := []string{}
	for _, u := range s.units {
		candidates = append(candidates, u.docker...)
	}
	sort.Strings(candidates)
	return candidates
}

func safeRepositoryPath(raw string) bool {
	if raw == "" || path.IsAbs(raw) || strings.Contains(raw, `\`) {
		return false
	}
	cleaned := path.Clean(raw)
	return cleaned == raw && cleaned != "." && cleaned != ".." && !strings.HasPrefix(cleaned, "../")
}

func (s *scanner) clearResolvedBuildFindings(selection []c.Workload) {
	selected := map[string]bool{}
	for _, w := range selection {
		selected[w.Name] = true
	}
	resolvedDirs := map[string]bool{}
	for _, dir := range s.workloadDirs {
		resolvedDirs[dir] = true
	}
	for _, workload := range s.result.Workloads {
		if (len(selected) == 0 || selected[workload.Name]) && workload.Dockerfile == "" {
			resolvedDirs[s.workloadDirs[workload.Name]] = false
		}
	}
	findings := s.result.Findings[:0]
	for _, finding := range s.result.Findings {
		if dir, ok := s.buildDirs[finding]; ok && resolvedDirs[dir] {
			continue
		}
		findings = append(findings, finding)
	}
	s.result.Findings = findings
}

func (s *scanner) finding(code, severity, file, message, action string) {
	s.result.Findings = append(s.result.Findings, c.Finding{Code: "discovery." + code, Severity: severity, Message: file + ": " + message, Action: action})
	if code == "build.ambiguous" || code == "build.missing" {
		s.buildDirs[s.result.Findings[len(s.result.Findings)-1]] = file
	}
}

func (s *scanner) walk(dir string, depth int) {
	f, err := s.root.Open(dir)
	if err != nil {
		s.finding("read.failed", "block", dir, "Directory could not be read.", "Check local read permissions and retry.")
		return
	}
	defer f.Close()
	entries, err := f.ReadDir(maxEntries - s.entries + 1)
	if err != nil && err != io.EOF {
		s.finding("read.failed", "block", dir, "Directory listing is incomplete.", "Check local read permissions and retry.")
		return
	}
	if len(entries) > maxEntries-s.entries {
		s.stopped = true
		s.finding("limit.entries", "block", ".", "Repository entry limit reached; discovery is incomplete.", "Inspect a smaller repository subtree.")
		return
	}
	s.entries += len(entries)
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		file := path.Join(dir, entry.Name())
		if entry.Type()&os.ModeSymlink != 0 {
			s.finding("link.skipped", "warn", file, "Symbolic link was not inspected.", "Inspect the intended regular files separately.")
			continue
		}
		if entry.IsDir() {
			if skipDir(entry.Name()) {
				continue
			}
			if depth >= maxDepth {
				s.finding("limit.depth", "block", file, "Directory depth limit reached.", "Inspect this subtree separately.")
				continue
			}
			s.walk(file, depth+1)
		} else if entry.Type().IsRegular() {
			s.read(file)
		}
		if s.stopped {
			return
		}
	}
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".env") {
		return true
	}
	switch name {
	case ".git", "node_modules", "vendor", ".venv", "venv", "__pycache__", ".next", "dist", "build":
		return true
	}
	return false
}

func fileKind(file string) string {
	name := path.Base(file)
	if strings.HasPrefix(name, ".env") || strings.HasSuffix(name, ".env") {
		return ""
	}
	switch name {
	case "go.mod":
		return "Go"
	case "package.json":
		return "Node"
	case "pyproject.toml", "requirements.txt", "setup.py", "Pipfile":
		return "Python"
	}
	if name == "Dockerfile" || strings.HasPrefix(name, "Dockerfile.") || strings.HasSuffix(name, ".Dockerfile") {
		return "Docker"
	}
	switch path.Ext(name) {
	case ".go":
		if !strings.HasSuffix(name, "_test.go") {
			return "Go"
		}
	case ".js", ".ts", ".mjs", ".cjs", ".tsx":
		return "Node"
	case ".py":
		return "Python"
	}
	return ""
}

func (s *scanner) read(file string) {
	kind := fileKind(file)
	if kind == "" {
		return
	}
	f, err := s.root.Open(file)
	if err != nil {
		s.finding("read.failed", "block", file, "File could not be read.", "Check local read permissions and retry.")
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		s.finding("file.skipped", "block", file, "File is not a readable regular file.", "Provide a regular source file.")
		return
	}
	if info.Size() > maxFileBytes {
		s.finding("limit.file", "block", file, "File exceeds the inspection size limit.", "Inspect this file manually.")
		return
	}
	remaining := maxTotalBytes - s.bytes
	if remaining <= 0 {
		s.stopped = true
		s.finding("limit.bytes", "block", ".", "Total inspection size limit reached.", "Inspect a smaller repository subtree.")
		return
	}
	limit := maxFileBytes
	if remaining < limit {
		limit = remaining
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(limit+1)))
	s.bytes += len(data)
	if err != nil {
		s.finding("read.failed", "block", file, "File read was incomplete.", "Check local read permissions and retry.")
		return
	}
	if len(data) > limit {
		s.finding("limit.bytes", "block", file, "Inspection size limit reached.", "Inspect a smaller repository subtree.")
		s.stopped = true
		return
	}
	s.result.Evidence = append(s.result.Evidence, file)
	text := string(data)
	dir := path.Dir(file)
	u := s.units[dir]
	if u == nil {
		u = &unit{ports: map[int]bool{}}
		s.units[dir] = u
	}
	name := path.Base(file)
	if kind != "Docker" {
		s.finding("language."+strings.ToLower(kind), "info", file, kind+" source or project metadata detected.", "Confirm the intended build and launch commands.")
	}
	switch name {
	case "go.mod", "package.json", "pyproject.toml", "requirements.txt", "setup.py", "Pipfile":
		s.builds[dir] = true
	}
	if kind == "Docker" {
		u.docker = append(u.docker, file)
	}
	u.endpoint = u.endpoint || endpointPattern.MatchString(text)
	stem := strings.TrimSuffix(name, path.Ext(name))
	u.worker = u.worker || workerPattern.MatchString(text) || stem == "worker" || strings.HasSuffix(stem, "_worker") || strings.HasSuffix(stem, ".worker")
	if name == "package.json" {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(data, &pkg) != nil {
			s.finding("manifest.invalid", "block", file, "Node manifest could not be parsed.", "Correct the package manifest and retry.")
		} else {
			for script, command := range pkg.Scripts {
				if script == "worker" || strings.HasPrefix(script, "worker:") {
					u.worker = true
				}
				if (script == "start" || script == "dev") && (strings.Contains(command, "next ") || strings.Contains(command, "vite") || strings.Contains(command, "http-server")) {
					u.endpoint = true
				}
			}
		}
	}
	for i, pattern := range portPatterns {
		if i == 0 && kind != "Docker" {
			continue
		}
		for _, match := range pattern.FindAllStringSubmatch(text, -1) {
			for _, field := range strings.Fields(match[1]) {
				value := strings.TrimSuffix(strings.TrimSuffix(field, "/tcp"), "/udp")
				n, err := strconv.Atoi(value)
				if err == nil && n > 0 && n <= 65535 {
					u.ports[n] = true
					if i == 0 {
						u.endpoint = true
					}
				}
			}
		}
	}
	for _, pattern := range keyPatterns {
		for _, match := range pattern.FindAllStringSubmatch(text, -1) {
			s.keys[match[1]] = true
		}
	}
	if kind == "Docker" {
		for _, match := range dockerKeyPattern.FindAllStringSubmatch(text, -1) {
			s.keys[match[1]] = true
		}
	}
}

func (s *scanner) finish() {
	dirs := make([]string, 0, len(s.units))
	for dir := range s.units {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		u := s.units[dir]
		if !u.endpoint && !u.worker {
			continue
		}
		docker := ""
		if len(u.docker) == 1 {
			docker = u.docker[0]
		} else if len(u.docker) > 1 {
			s.finding("build.ambiguous", "block", dir, "Multiple Dockerfiles are candidates.", "Choose the Dockerfile for each workload explicitly.")
		}
		build := docker != ""
		for parent := dir; ; parent = path.Dir(parent) {
			build = build || s.builds[parent]
			if parent == "." {
				break
			}
		}
		if !build {
			s.finding("build.missing", "block", dir, "No build metadata or unambiguous local Dockerfile was found.", "Supply a build definition for this workload.")
		}
		port := 0
		if len(u.ports) == 1 {
			for p := range u.ports {
				port = p
			}
		}
		if u.endpoint && len(u.ports) != 1 {
			code, message := "port.missing", "No literal listening port was found."
			if len(u.ports) > 1 {
				code, message = "port.ambiguous", "Multiple listening ports were found; no port was selected."
			}
			s.finding(code, "block", dir, message, "Confirm the endpoint port explicitly.")
		}
		// Path encoding preserves directory identity without basename collisions.
		name := "root"
		if dir != "." {
			name = "dir-" + strings.ReplaceAll(strings.ReplaceAll(dir, "%", "%25"), "/", "%2f")
		}
		for _, kind := range []string{"endpoint", "worker"} {
			if (kind == "endpoint" && !u.endpoint) || (kind == "worker" && !u.worker) {
				continue
			}
			w := c.Workload{Name: name + "-" + kind, Kind: kind, Dockerfile: docker}
			if kind == "endpoint" {
				w.Port = port
			}
			s.result.Workloads = append(s.result.Workloads, w)
			s.workloadDirs[w.Name] = dir
		}
		s.finding("workload.inferred", "warn", dir, "Static hints suggest workloads; comments, libraries and examples may produce false positives.", "Confirm workload boundaries, commands and runtime requirements before planning.")
	}
	for key := range s.keys {
		s.result.SecretKeys = append(s.result.SecretKeys, key)
	}
	if len(s.keys) > 0 {
		s.finding("environment.inferred", "warn", ".", "Literal environment references are candidate required keys; optional and build-only keys may be included, and dynamic keys may be absent.", "Confirm the required runtime key names without sharing values.")
	}
	if len(s.result.Workloads) == 0 {
		s.finding("workload.missing", "block", ".", "No supported runnable workload hints were found.", "Identify the endpoint or worker entry points explicitly.")
	}
	sort.Strings(s.result.SecretKeys)
	sort.Strings(s.result.Evidence)
	sort.Slice(s.result.Workloads, func(i, j int) bool { return s.result.Workloads[i].Name < s.result.Workloads[j].Name })
	sort.Slice(s.result.Findings, func(i, j int) bool {
		a, b := s.result.Findings[i], s.result.Findings[j]
		if a.Code != b.Code {
			return a.Code < b.Code
		}
		return a.Message < b.Message
	})
}
