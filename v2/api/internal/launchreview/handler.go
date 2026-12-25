// Package launchreview provides the scoped, durable review boundary for guided
// launch analysis. It stores only the public launch scenario and candidate
// names; authentication and planning are supplied by the embedding server.
package launchreview

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"norn/v2/api/internal/launchcontract"
)

const (
	collectionPath   = "/api/v1/launch/reviews"
	inputFileSuffix  = ".input.json"
	maxRequestBody   = 64 << 10
	maxStoredBody    = 1 << 20
	maxScopeLength   = 512
	maxRefLength     = 256
	maxMappings      = 128
	maxWorkloads     = 128
	maxListedReviews = 100
)

var (
	fullRevisionPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	reviewIDPattern     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	workloadNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// Request is the complete client-controlled input to an initial launch review.
// Revision may be empty in Intent; the planner must resolve Ref to a full SHA.
type Request struct {
	Intent   launchcontract.Intent `json:"intent"`
	Ref      string                `json:"ref"`
	Mappings map[string]string     `json:"mappings"`
}

// Review is the immutable public result of launch analysis.
type Review struct {
	ID         string                  `json:"id"`
	Digest     string                  `json:"digest"`
	Scenario   launchcontract.Scenario `json:"scenario"`
	Candidates []string                `json:"candidates"`
}

type storedRequest struct {
	ReviewID     string  `json:"reviewId"`
	ReviewDigest string  `json:"reviewDigest"`
	Request      Request `json:"request"`
	Integrity    string  `json:"integrity"`
}

type planner func(context.Context, Request) (launchcontract.Scenario, []string, error)

type handler struct {
	dir       string
	authorize func(*http.Request) (string, error)
	plan      planner
}

// Handler returns a handler mounted at the full launch review paths. Each
// authorized scope receives an isolated file namespace below dir.
func Handler(dir string, authorize func(*http.Request) (string, error), plan func(context.Context, Request) (launchcontract.Scenario, []string, error)) http.Handler {
	return &handler{dir: dir, authorize: authorize, plan: plan}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != collectionPath && !strings.HasPrefix(r.URL.Path, collectionPath+"/") {
		http.NotFound(w, r)
		return
	}
	if h.authorize == nil {
		http.Error(w, "launch review authorization is unavailable", http.StatusInternalServerError)
		return
	}
	scope, err := h.authorize(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if err := validateScope(scope); err != nil {
		http.Error(w, "invalid authorization scope", http.StatusForbidden)
		return
	}

	switch {
	case r.URL.Path == collectionPath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.create(w, r, scope)
	case strings.Count(strings.TrimPrefix(r.URL.Path, collectionPath+"/"), "/") == 0:
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h.get(w, r, scope, strings.TrimPrefix(r.URL.Path, collectionPath+"/"))
	default:
		http.NotFound(w, r)
	}
}

func (h *handler) create(w http.ResponseWriter, r *http.Request, scope string) {
	if h.plan == nil {
		http.Error(w, "launch review planner is unavailable", http.StatusInternalServerError)
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		http.Error(w, "content type must be application/json", http.StatusUnsupportedMediaType)
		return
	}

	var request Request
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRequestBody))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		http.Error(w, "invalid launch review request", http.StatusBadRequest)
		return
	}
	if err := requireJSONEOF(decoder); err != nil {
		http.Error(w, "invalid launch review request", http.StatusBadRequest)
		return
	}
	if err := validateRequest(request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	originalRequest := cloneRequest(request)

	scenario, candidates, err := h.plan(r.Context(), request)
	if err != nil {
		http.Error(w, "launch review planning failed", http.StatusUnprocessableEntity)
		return
	}
	if !fullRevisionPattern.MatchString(scenario.Plan.Intent.Revision) {
		http.Error(w, "launch review did not resolve a full revision", http.StatusUnprocessableEntity)
		return
	}
	review, err := newReview(scenario, candidates)
	if err != nil {
		http.Error(w, "launch review result is invalid", http.StatusUnprocessableEntity)
		return
	}
	if err := h.write(scope, review, originalRequest); err != nil {
		http.Error(w, "could not persist launch review", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, review)
}

func (h *handler) get(w http.ResponseWriter, r *http.Request, scope, id string) {
	if !reviewIDPattern.MatchString(id) {
		http.NotFound(w, r)
		return
	}
	review, err := h.read(scope, id)
	if errors.Is(err, os.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "stored launch review failed integrity validation", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, review)
}

func validateScope(scope string) error {
	if scope == "" || len(scope) > maxScopeLength || strings.TrimSpace(scope) != scope {
		return errors.New("invalid scope")
	}
	for _, char := range scope {
		if char < 0x20 || char == 0x7f {
			return errors.New("invalid scope")
		}
	}
	return nil
}

func validateRequest(request Request) error {
	if request.Ref == "" || len(request.Ref) > maxRefLength || strings.TrimSpace(request.Ref) != request.Ref || !validRef(request.Ref) {
		return errors.New("ref must be a branch name or full commit SHA")
	}
	if request.Mappings == nil {
		return errors.New("mappings is required")
	}
	if len(request.Mappings) > maxMappings {
		return errors.New("too many workload mappings")
	}
	if len(request.Intent.Workloads) > maxWorkloads {
		return errors.New("too many workloads")
	}
	if len(request.Intent.Name) > 128 || len(request.Intent.Source) > 2048 || len(request.Intent.Environment) > 128 || len(request.Intent.Revision) > 40 {
		return errors.New("intent field exceeds its size limit")
	}
	if request.Intent.Revision != "" && !fullRevisionPattern.MatchString(request.Intent.Revision) {
		return errors.New("intent revision must be empty or a full commit SHA")
	}
	for _, workload := range request.Intent.Workloads {
		if len(workload.Name) > 63 || len(workload.Kind) > 32 || len(workload.Dockerfile) > 512 {
			return errors.New("workload field exceeds its size limit")
		}
	}
	for name, dockerfile := range request.Mappings {
		if !workloadNamePattern.MatchString(name) || !validRepoPath(dockerfile) {
			return errors.New("mappings must map workload names to repository-relative Dockerfiles")
		}
	}
	return nil
}

func validRef(ref string) bool {
	if fullRevisionPattern.MatchString(ref) {
		return true
	}
	if strings.HasPrefix(ref, "-") || strings.HasPrefix(ref, ".") || strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, "/") || strings.HasSuffix(ref, ".lock") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") || strings.Contains(ref, "//") {
		return false
	}
	for _, char := range ref {
		if char <= 0x20 || char == 0x7f || strings.ContainsRune(`~^:?*[\\`, char) {
			return false
		}
	}
	for _, component := range strings.Split(ref, "/") {
		if component == "" || strings.HasPrefix(component, ".") || strings.HasSuffix(component, ".lock") {
			return false
		}
	}
	return true
}

func validRepoPath(value string) bool {
	if value == "" || len(value) > 512 || strings.Contains(value, `\`) || filepath.IsAbs(value) {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(value))
	return clean == value && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

func requireJSONEOF(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple JSON values")
		}
		return err
	}
	return nil
}

func newReview(scenario launchcontract.Scenario, candidates []string) (Review, error) {
	if len(candidates) > maxWorkloads {
		return Review{}, errors.New("too many candidates")
	}
	for _, candidate := range candidates {
		if candidate == "" || len(candidate) > 512 || strings.TrimSpace(candidate) != candidate || containsControl(candidate) {
			return Review{}, errors.New("invalid candidate")
		}
	}
	idBytes := make([]byte, 16)
	if _, err := rand.Read(idBytes); err != nil {
		return Review{}, fmt.Errorf("generate review ID: %w", err)
	}
	review := Review{
		ID:         hex.EncodeToString(idBytes),
		Scenario:   scenario,
		Candidates: append([]string{}, candidates...),
	}
	digest, err := reviewDigest(review)
	if err != nil {
		return Review{}, err
	}
	review.Digest = digest
	return review, nil
}

func reviewDigest(review Review) (string, error) {
	payload := struct {
		Scenario   launchcontract.Scenario `json:"scenario"`
		Candidates []string                `json:"candidates"`
	}{review.Scenario, review.Candidates}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal review digest: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func cloneRequest(request Request) Request {
	cloned := request
	cloned.Intent.Workloads = append([]launchcontract.Workload(nil), request.Intent.Workloads...)
	cloned.Mappings = make(map[string]string, len(request.Mappings))
	for name, dockerfile := range request.Mappings {
		cloned.Mappings[name] = dockerfile
	}
	return cloned
}

func requestIntegrity(review Review, request Request) (string, error) {
	payload := struct {
		ReviewID     string  `json:"reviewId"`
		ReviewDigest string  `json:"reviewDigest"`
		Request      Request `json:"request"`
	}{review.ID, review.Digest, request}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("marshal stored request integrity: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func (h *handler) scopeDir(scope string) string {
	sum := sha256.Sum256([]byte(scope))
	return filepath.Join(h.dir, hex.EncodeToString(sum[:]))
}

func (h *handler) write(scope string, review Review, request Request) error {
	dir := h.scopeDir(scope)
	if err := ensureScopeDir(h.dir, dir); err != nil {
		return err
	}
	integrity, err := requestIntegrity(review, request)
	if err != nil {
		return err
	}
	input := storedRequest{
		ReviewID:     review.ID,
		ReviewDigest: review.Digest,
		Request:      request,
		Integrity:    integrity,
	}
	inputEncoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	reviewEncoded, err := json.Marshal(review)
	if err != nil {
		return err
	}
	if len(inputEncoded) > maxStoredBody || len(reviewEncoded) > maxStoredBody {
		return errors.New("review exceeds storage limit")
	}
	inputPath := filepath.Join(dir, review.ID+inputFileSuffix)
	if err := writeImmutable(inputPath, filepath.Join(dir, "."+review.ID+".input.tmp"), inputEncoded); err != nil {
		return err
	}
	if err := syncDir(dir); err != nil {
		_ = os.Remove(inputPath)
		return err
	}
	path := filepath.Join(dir, review.ID+".json")
	if err := writeImmutable(path, filepath.Join(dir, "."+review.ID+".tmp"), reviewEncoded); err != nil {
		_ = os.Remove(inputPath)
		_ = syncDir(dir)
		return err
	}
	return syncDir(dir)
}

func writeImmutable(path, tempPath string, encoded []byte) error {
	file, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(tempPath)
	}()
	if _, err := file.Write(encoded); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Link(tempPath, path); err != nil {
		return err
	}
	if err := os.Remove(tempPath); err != nil {
		return err
	}
	return nil
}

func containsControl(value string) bool {
	for _, char := range value {
		if char < 0x20 || char == 0x7f {
			return true
		}
	}
	return false
}

func (h *handler) read(scope, id string) (Review, error) {
	dir := h.scopeDir(scope)
	info, err := os.Lstat(dir)
	if err != nil {
		return Review{}, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return Review{}, errors.New("invalid review scope directory")
	}
	path := filepath.Join(dir, id+".json")
	info, err = os.Lstat(path)
	if err != nil {
		return Review{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxStoredBody {
		return Review{}, errors.New("invalid review file")
	}
	file, err := os.Open(path)
	if err != nil {
		return Review{}, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, maxStoredBody+1))
	decoder.DisallowUnknownFields()
	var review Review
	if err := decoder.Decode(&review); err != nil {
		return Review{}, err
	}
	if err := requireJSONEOF(decoder); err != nil {
		return Review{}, err
	}
	if review.ID != id || !reviewIDPattern.MatchString(review.ID) || !fullRevisionPattern.MatchString(review.Scenario.Plan.Intent.Revision) {
		return Review{}, errors.New("invalid stored review identity")
	}
	digest, err := reviewDigest(review)
	if err != nil || digest != review.Digest {
		return Review{}, errors.New("invalid stored review digest")
	}
	return review, nil
}

// Load returns an immutable review and its original client request for trusted
// backend revalidation. Records created before request persistence was added,
// and records with either half missing or altered, are rejected.
func Load(dir, scope, id string) (Review, Request, error) {
	if err := validateScope(scope); err != nil {
		return Review{}, Request{}, err
	}
	if !reviewIDPattern.MatchString(id) {
		return Review{}, Request{}, errors.New("invalid review ID")
	}
	h := &handler{dir: dir}
	review, err := h.read(scope, id)
	if err != nil {
		return Review{}, Request{}, err
	}
	input, err := h.readRequest(scope, id)
	if errors.Is(err, os.ErrNotExist) {
		return Review{}, Request{}, errors.New("stored launch review input is missing")
	}
	if err != nil {
		return Review{}, Request{}, err
	}
	if input.ReviewID != review.ID || input.ReviewDigest != review.Digest {
		return Review{}, Request{}, errors.New("stored launch review input does not match review")
	}
	if err := validateRequest(input.Request); err != nil {
		return Review{}, Request{}, errors.New("invalid stored launch review input")
	}
	integrity, err := requestIntegrity(review, input.Request)
	if err != nil || integrity != input.Integrity {
		return Review{}, Request{}, errors.New("stored launch review input failed integrity validation")
	}
	if revision := input.Request.Intent.Revision; revision != "" && revision != review.Scenario.Plan.Intent.Revision {
		return Review{}, Request{}, errors.New("stored launch review revision does not match review")
	}
	return review, input.Request, nil
}

// List returns the latest reviews belonging to scope, ordered newest first by
// modification time. At most 100 reviews are returned. Files outside the
// immutable review naming scheme, including interrupted-write temporaries, are
// ignored.
func List(dir, scope string) ([]Review, error) {
	if err := validateScope(scope); err != nil {
		return nil, err
	}
	h := &handler{dir: dir}
	scopeDir := h.scopeDir(scope)
	info, err := os.Lstat(scopeDir)
	if errors.Is(err, os.ErrNotExist) {
		return []Review{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("invalid review scope directory")
	}
	entries, err := os.ReadDir(scopeDir)
	if err != nil {
		return nil, err
	}

	type candidate struct {
		id      string
		modTime time.Time
	}
	candidates := make([]candidate, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if filepath.Ext(name) != ".json" {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !reviewIDPattern.MatchString(id) {
			continue
		}
		entryInfo, err := os.Lstat(filepath.Join(scopeDir, name))
		if err != nil {
			return nil, err
		}
		if !entryInfo.Mode().IsRegular() {
			return nil, errors.New("invalid review file")
		}
		candidates = append(candidates, candidate{id: id, modTime: entryInfo.ModTime()})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].modTime.Equal(candidates[j].modTime) {
			return candidates[i].id < candidates[j].id
		}
		return candidates[i].modTime.After(candidates[j].modTime)
	})
	if len(candidates) > maxListedReviews {
		candidates = candidates[:maxListedReviews]
	}

	reviews := make([]Review, 0, len(candidates))
	for _, candidate := range candidates {
		review, err := h.read(scope, candidate.id)
		if err != nil {
			return nil, err
		}
		reviews = append(reviews, review)
	}
	return reviews, nil
}

func (h *handler) readRequest(scope, id string) (storedRequest, error) {
	dir := h.scopeDir(scope)
	path := filepath.Join(dir, id+inputFileSuffix)
	info, err := os.Lstat(path)
	if err != nil {
		return storedRequest{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxStoredBody {
		return storedRequest{}, errors.New("invalid launch review input file")
	}
	file, err := os.Open(path)
	if err != nil {
		return storedRequest{}, err
	}
	defer file.Close()
	decoder := json.NewDecoder(io.LimitReader(file, maxStoredBody+1))
	decoder.DisallowUnknownFields()
	var input storedRequest
	if err := decoder.Decode(&input); err != nil {
		return storedRequest{}, err
	}
	if err := requireJSONEOF(decoder); err != nil {
		return storedRequest{}, err
	}
	return input, nil
}

func ensureScopeDir(root, dir string) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	created := false
	if err := os.Mkdir(dir, 0700); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return err
		}
	} else {
		created = true
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid review scope directory")
	}
	if created {
		return syncDir(root)
	}
	return nil
}

func syncDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
