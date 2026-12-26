package handler

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"norn/v2/api/store"
)

type tokenClaims struct {
	Sub         string      `json:"sub"`
	Iss         string      `json:"iss,omitempty"`
	Aud         string      `json:"aud,omitempty"`
	Use         string      `json:"use,omitempty"`
	Managed     bool        `json:"managed,omitempty"`
	Exp         int64       `json:"exp"`
	Iat         int64       `json:"iat"`
	Jti         string      `json:"jti"`
	Did         string      `json:"did,omitempty"`
	Purpose     string      `json:"purpose,omitempty"`
	Resource    string      `json:"resource,omitempty"`
	ChallengeID string      `json:"challengeId,omitempty"`
	Scopes      []string    `json:"scp,omitempty"`
	App         string      `json:"app,omitempty"`
	Environment string      `json:"environment,omitempty"`
	CI          *CIIdentity `json:"ci,omitempty"`
}

const (
	ScopeAPIRead         = "api:read"
	ScopeAPIWrite        = "api:write"
	ScopeEventsRead      = "events:read"
	ScopeAppsExec        = "apps:exec"
	ScopePlatformOperate = "platform:operate"
	ScopeCatalogActivate = "database:catalog-activate"
	ScopeHostOperate     = "host:operate"
	ScopeReleaseAttest   = "release:attest"
	ScopeReleaseStage    = "release:stage"
	ScopeReleaseQualify  = "release:qualify"
	ScopeReleasePromote  = "release:promote"
	ScopeReleaseRollback = "release:rollback"
	ScopeFleetOperate    = "fleet:operate"
	// ScopeFleetExternalAdmission is intentionally separate from fleet:operate.
	// A protected runner needs it only to submit an independently verified
	// staging receipt for the one configured external workload.
	ScopeFleetExternalAdmission = "fleet:external-admission"
	ScopeAdmin                  = "admin"
	// ScopeFleetExecute is the Fleet executor lane. It is grantable only alone
	// and only to a fleet-executor device (see fleet_executor_principal.go).
	ScopeFleetExecute = "fleet:execute"
	// ScopeFleetDeploymentRecover authorizes only the held deployment recovery
	// endpoint and is issued only to a dedicated enrolled operator device.
	ScopeFleetDeploymentRecover = "fleet:deployment-recover"
	// ScopeFleetOfflineAttempt admits only a queued offline contraction attempt.
	// It is exclusive to a live fleet-offline-runner device and grants no effect.
	ScopeFleetOfflineAttempt = "fleet:offline-attempt"
	// ScopeFleetOfflineVerify permits only independent, read-only inspection of
	// the exact work-staging offline contraction state.
	ScopeFleetOfflineVerify = "fleet:offline-verify"
	// ScopeFleetAppDeleteVerify is exclusive to the independent work-staging
	// verifier that records and reads generic app-delete terminal evidence.
	ScopeFleetAppDeleteVerify = "fleet:app-delete-verify"
	// ScopeFleetSavedPlanEffectVerify belongs only to the independent verifier
	// that seals app-04 saved-plan effect and provider-absence observations.
	ScopeFleetSavedPlanEffectVerify = "fleet:saved-plan-effect-verify"
	// ScopeFleetProtectedTerminalVerify permits only independent inspection of
	// an exact protected Fleet runner's signed terminal receipt.
	ScopeFleetProtectedTerminalVerify = "fleet:protected-terminal-verify"
	// ScopeFleetCreateVerify is exclusive to the independent work-staging
	// verifier that records create intent and exact GitHub dispatch readback.
	ScopeFleetCreateVerify = "fleet:create-verify"
	// ScopeFleetExternalRemovalVerify is exclusive to the independent
	// work-staging state-reconciliation verifier.
	ScopeFleetExternalRemovalVerify         = "fleet:external-removal-verify"
	ScopeFleetExternalRemovalTerminalVerify = "fleet:external-removal-terminal-verify"
	ScopeFleetExternalRemovalInspect        = "fleet:external-removal-inspect"
	ScopeFleetLifecyclePlanVerify           = "fleet:lifecycle-plan-verify"
	ScopeFleetLifecycleTopologyDraftVerify  = "fleet:lifecycle-topology-draft-verify"
	ScopeFleetLifecycleDraftRevisionVerify  = "fleet:lifecycle-draft-revision-verify"
	ScopeFleetLifecyclePlanLaunch           = "fleet:lifecycle-plan-launch"
	ScopeFleetLifecycleApprovalReviewVerify = "fleet:lifecycle-approval-review-verify"
	ScopeFleetLifecycleExecutionVerify      = "fleet:lifecycle-execution-verify"
	ScopeFleetLifecycleTerminalVerify       = "fleet:lifecycle-terminal-verify"
	ScopeFleetLifecycleWorkloadVerify       = "fleet:lifecycle-workload-verify"
	ScopeFleetLifecycleInterruptionInspect  = "fleet:lifecycle-interruption-inspect"
	ScopeFleetContainedReviewVerify         = "fleet:contained-review-verify"
)

var accessTokenScopes = map[string]struct{}{
	ScopeAPIRead: {}, ScopeAPIWrite: {}, ScopeEventsRead: {}, ScopeAppsExec: {},
	ScopePlatformOperate: {}, ScopeCatalogActivate: {}, ScopeHostOperate: {}, ScopeAdmin: {},
	ScopeFleetOperate:                       {},
	ScopeFleetExternalAdmission:             {},
	ScopeFleetExecute:                       {},
	ScopeFleetDeploymentRecover:             {},
	ScopeFleetOfflineAttempt:                {},
	ScopeFleetOfflineVerify:                 {},
	ScopeFleetAppDeleteVerify:               {},
	ScopeFleetSavedPlanEffectVerify:         {},
	ScopeFleetProtectedTerminalVerify:       {},
	ScopeFleetCreateVerify:                  {},
	ScopeFleetExternalRemovalVerify:         {},
	ScopeFleetExternalRemovalTerminalVerify: {},
	ScopeFleetExternalRemovalInspect:        {},
	ScopeFleetLifecyclePlanVerify:           {},
	ScopeFleetLifecycleTopologyDraftVerify:  {},
	ScopeFleetLifecycleDraftRevisionVerify:  {},
	ScopeFleetLifecyclePlanLaunch:           {},
	ScopeFleetLifecycleApprovalReviewVerify: {},
	ScopeFleetLifecycleExecutionVerify:      {},
	ScopeFleetLifecycleTerminalVerify:       {},
	ScopeFleetLifecycleWorkloadVerify:       {},
	ScopeFleetLifecycleInterruptionInspect:  {},
	ScopeFleetContainedReviewVerify:         {},
	ScopeReleaseAttest:                      {}, ScopeReleaseStage: {}, ScopeReleaseQualify: {}, ScopeReleasePromote: {}, ScopeReleaseRollback: {},
}

func AccessTokenScopeNames() []string {
	return []string{ScopeAPIRead, ScopeAPIWrite, ScopeEventsRead, ScopeAppsExec, ScopePlatformOperate, ScopeCatalogActivate, ScopeHostOperate, ScopeReleaseAttest, ScopeReleaseStage, ScopeReleaseQualify, ScopeReleasePromote, ScopeReleaseRollback, ScopeFleetOperate, ScopeFleetExternalAdmission, ScopeFleetExecute, ScopeFleetDeploymentRecover, ScopeFleetOfflineAttempt, ScopeFleetOfflineVerify, ScopeFleetAppDeleteVerify, ScopeFleetSavedPlanEffectVerify, ScopeFleetProtectedTerminalVerify, ScopeFleetCreateVerify, ScopeFleetExternalRemovalVerify, ScopeFleetExternalRemovalTerminalVerify, ScopeFleetExternalRemovalInspect, ScopeFleetLifecyclePlanVerify, ScopeFleetLifecycleTopologyDraftVerify, ScopeFleetLifecycleDraftRevisionVerify, ScopeFleetLifecyclePlanLaunch, ScopeFleetLifecycleApprovalReviewVerify, ScopeFleetLifecycleExecutionVerify, ScopeFleetLifecycleTerminalVerify, ScopeFleetLifecycleWorkloadVerify, ScopeFleetLifecycleInterruptionInspect, ScopeFleetContainedReviewVerify, ScopeAdmin}
}

// CIIdentity is copied from a verified GitHub OIDC assertion into Norn's own
// short-lived token; release JSON is compared with these immutable claims.
type CIIdentity struct {
	Provider             string `json:"provider"`
	Repository           string `json:"repository"`
	RepositoryID         string `json:"repositoryId"`
	RepositoryOwnerID    string `json:"repositoryOwnerId"`
	RepositoryVisibility string `json:"repositoryVisibility"`
	RunID                string `json:"runId"`
	RunAttempt           string `json:"runAttempt"`
	WorkflowRef          string `json:"workflowRef"`
	WorkflowSHA          string `json:"workflowSha"`
	JobWorkflowRef       string `json:"jobWorkflowRef"`
	JobWorkflowSHA       string `json:"jobWorkflowSha"`
	Ref                  string `json:"ref"`
	RefType              string `json:"refType"`
	EventName            string `json:"eventName"`
	Environment          string `json:"environment"`
	GitHubEnvironment    string `json:"githubEnvironment,omitempty"`
	SHA                  string `json:"sha"`
	RefProtected         bool   `json:"refProtected"`
	Intent               string `json:"intent"`
}

type AccessPrincipal struct {
	Subject     string      `json:"subject,omitempty"`
	TokenID     string      `json:"tokenId,omitempty"`
	DeviceID    string      `json:"deviceId,omitempty"`
	Scopes      []string    `json:"scopes"`
	ExpiresAt   time.Time   `json:"expiresAt,omitempty"`
	Legacy      bool        `json:"legacy,omitempty"`
	App         string      `json:"app,omitempty"`
	Environment string      `json:"environment,omitempty"`
	CI          *CIIdentity `json:"ci,omitempty"`
	// Source records the authentication path that established this principal.
	// It is set by trusted authentication middleware and is deliberately not
	// serialized into API responses. Acceptance code must not infer provenance
	// from Subject, which is only a display label for several credential types.
	Source AccessPrincipalSource `json:"-"`
}

type AccessPrincipalSource string

const (
	AccessPrincipalSourceCloudflareAccess AccessPrincipalSource = "cloudflare-access"
	AccessPrincipalSourceSharedAPI        AccessPrincipalSource = "shared-api-credential"
	AccessPrincipalSourceManagedToken     AccessPrincipalSource = "managed-token"
	AccessPrincipalSourceUnmanagedLegacy  AccessPrincipalSource = "unmanaged-legacy-token"
)

type accessPrincipalContextKey struct{}

func WithAccessPrincipal(r *http.Request, principal *AccessPrincipal) *http.Request {
	if principal == nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), accessPrincipalContextKey{}, *principal))
}

func AccessPrincipalFromRequest(r *http.Request) (AccessPrincipal, bool) {
	principal, ok := r.Context().Value(accessPrincipalContextKey{}).(AccessPrincipal)
	return principal, ok
}

func (p AccessPrincipal) Allows(scope string) bool {
	if scope == "" || p.Legacy {
		return true
	}
	for _, candidate := range p.Scopes {
		if candidate == ScopeAdmin || candidate == scope {
			return true
		}
	}
	return false
}

func normalizeAccessTokenScopes(scopes []string) ([]string, error) {
	if len(scopes) == 0 {
		return []string{ScopeAPIRead, ScopeEventsRead}, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if _, ok := accessTokenScopes[scope]; !ok {
			return nil, fmt.Errorf("unsupported scope %q", scope)
		}
		if !seen[scope] {
			seen[scope] = true
			out = append(out, scope)
		}
	}
	return out, nil
}

func signToken(secret string, claims tokenClaims) (string, error) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString(payload)
	unsigned := header + "." + enc
	mac := hmac.New(sha256.New, tokenSigningKey(secret))
	mac.Write([]byte(unsigned))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return unsigned + "." + sig, nil
}

func tokenSigningKey(secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte("norn.jwt-signing/v1"))
	return mac.Sum(nil)
}

func verifyToken(secret, token string, legacySigningUntil time.Time) (*tokenClaims, error) {
	if len(token) == 0 || len(token) > 8192 {
		return nil, fmt.Errorf("malformed token")
	}
	parts := strings.SplitN(token, ".", 3)
	if len(parts) != 3 {
		return nil, fmt.Errorf("malformed token")
	}
	validSignature := func(key []byte) bool {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
		expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		return hmac.Equal([]byte(expected), []byte(parts[2]))
	}
	if !validSignature(tokenSigningKey(secret)) {
		if legacySigningUntil.IsZero() || !time.Now().Before(legacySigningUntil) || !validSignature([]byte(secret)) {
			return nil, fmt.Errorf("invalid signature")
		}
	}
	header, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("invalid header encoding")
	}
	var headerFields struct {
		Algorithm string `json:"alg"`
		Type      string `json:"typ"`
	}
	if json.Unmarshal(header, &headerFields) != nil || headerFields.Algorithm != "HS256" || headerFields.Type != "JWT" {
		return nil, fmt.Errorf("invalid token header")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("invalid payload encoding")
	}
	var claims tokenClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return nil, fmt.Errorf("invalid claims")
	}
	now := time.Now().Unix()
	if claims.Exp <= 0 || now >= claims.Exp {
		return nil, fmt.Errorf("token expired")
	}
	if claims.Iat > now+300 {
		return nil, fmt.Errorf("token issued in the future")
	}
	return &claims, nil
}

// IssueManagedAccessToken creates a normal managed access token and records its
// revocable identity in the selected control backend before returning it.
// Callers must already have authorized issuance.
func IssueManagedAccessToken(ctx context.Context, secret string, identities store.IdentityStore, subject string, scopes []string, ttl time.Duration) (string, *store.AccessToken, error) {
	if secret == "" || identities == nil || ttl <= 0 || ttl > 72*time.Hour {
		return "", nil, fmt.Errorf("managed token issuance is unavailable")
	}
	record, err := NewManagedAccessTokenRecord(subject, scopes, ttl, time.Now())
	if err != nil {
		return "", nil, err
	}
	token, err := SignManagedAccessToken(secret, record)
	if err != nil {
		return "", nil, err
	}
	if err := identities.RecordAccessToken(ctx, record); err != nil {
		return "", nil, err
	}
	return token, record, nil
}

// NewManagedAccessTokenRecord prepares the non-secret durable state for a
// managed access token. The caller chooses when to make it durable and when to
// publish its signed bearer.
func NewManagedAccessTokenRecord(subject string, scopes []string, ttl time.Duration, issuedAt time.Time) (*store.AccessToken, error) {
	if ttl <= 0 || ttl > 72*time.Hour || issuedAt.IsZero() {
		return nil, fmt.Errorf("managed token issuance is unavailable")
	}
	normalized, err := normalizeAccessTokenScopes(scopes)
	if err != nil {
		return nil, err
	}
	if containsScope(normalized, ScopeFleetExecute) || containsScope(normalized, ScopeFleetDeploymentRecover) || containsScope(normalized, ScopeFleetOfflineAttempt) {
		return nil, fmt.Errorf("Fleet runner scopes are grantable only to dedicated devices")
	}
	if containsScope(normalized, ScopeFleetOfflineVerify) && (len(normalized) != 1 || subject != "fleet-offline-verifier:work-staging") {
		return nil, fmt.Errorf("offline verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetAppDeleteVerify) && (len(normalized) != 1 || subject != "fleet-app-delete-verifier:work-staging") {
		return nil, fmt.Errorf("app delete verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetSavedPlanEffectVerify) && (len(normalized) != 1 || subject != "fleet-saved-plan-effect-verifier:work-staging") {
		return nil, fmt.Errorf("saved plan effect verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetProtectedTerminalVerify) && (len(normalized) != 1 || subject != "fleet-protected-terminal-verifier:work-staging") {
		return nil, fmt.Errorf("protected terminal verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetCreateVerify) && (len(normalized) != 1 || subject != "fleet-create-verifier:work-staging") {
		return nil, fmt.Errorf("Fleet create verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetExternalRemovalVerify) && (len(normalized) != 1 || subject != "fleet-external-removal-verifier:work-staging") {
		return nil, fmt.Errorf("external removal verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetExternalRemovalTerminalVerify) && (len(normalized) != 1 || subject != "fleet-external-removal-terminal-verifier:work-staging") {
		return nil, fmt.Errorf("external removal terminal verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetExternalRemovalInspect) && (len(normalized) != 1 || subject != "fleet-external-removal-inspector:work-staging") {
		return nil, fmt.Errorf("external removal inspector scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecycleInterruptionInspect) && (len(normalized) != 1 || subject != "fleet-lifecycle-interruption-inspector:work-staging") {
		return nil, fmt.Errorf("lifecycle interruption inspector scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetContainedReviewVerify) && (len(normalized) != 1 || subject != "fleet-contained-review-verifier:qualification") {
		return nil, fmt.Errorf("contained review verifier scope requires its dedicated qualification identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecycleApprovalReviewVerify) && (len(normalized) != 1 || subject != "fleet-lifecycle-approval-review-verifier:work-staging") {
		return nil, fmt.Errorf("lifecycle approval review verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecycleExecutionVerify) && (len(normalized) != 1 || subject != "fleet-lifecycle-execution-verifier:work-staging") {
		return nil, fmt.Errorf("lifecycle execution verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecycleTerminalVerify) && (len(normalized) != 1 || subject != "fleet-lifecycle-terminal-verifier:work-staging") {
		return nil, fmt.Errorf("lifecycle terminal verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecycleWorkloadVerify) && (len(normalized) != 1 || subject != "fleet-lifecycle-workload-verifier:work-staging") {
		return nil, fmt.Errorf("lifecycle workload verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecycleTopologyDraftVerify) && (len(normalized) != 1 || subject != "fleet-lifecycle-topology-draft-verifier:work-staging") {
		return nil, fmt.Errorf("lifecycle topology draft verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecycleDraftRevisionVerify) && (len(normalized) != 1 || subject != "fleet-lifecycle-draft-revision-verifier:work-staging") {
		return nil, fmt.Errorf("lifecycle draft revision verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecyclePlanVerify) && (len(normalized) != 1 || subject != "fleet-lifecycle-plan-verifier:work-staging") {
		return nil, fmt.Errorf("lifecycle plan verifier scope requires its dedicated work-staging identity alone")
	}
	if containsScope(normalized, ScopeFleetLifecyclePlanLaunch) && (len(normalized) != 1 || subject != "fleet-lifecycle-plan-launcher:work-staging") {
		return nil, fmt.Errorf("lifecycle plan launcher scope requires its dedicated work-staging identity alone")
	}
	issuedAt = issuedAt.UTC()
	return &store.AccessToken{JTI: "norn_" + uuid.NewString(), Subject: subject, Scopes: normalized, IssuedAt: issuedAt, ExpiresAt: issuedAt.Add(ttl)}, nil
}

// SignManagedAccessToken recreates the opaque bearer for a durable managed
// token record. The record deliberately contains no bearer material: its
// stable identity, issuance time, expiry and normalized scopes are enough to
// produce the same signed JWT after a crash between durable acceptance and
// local secret-file publication.
//
// Callers that create new credentials must make the record durable before
// publishing the returned token. This function does not write identity state.
func SignManagedAccessToken(secret string, record *store.AccessToken) (string, error) {
	if secret == "" || record == nil || record.JTI == "" || record.ExpiresAt.IsZero() || record.IssuedAt.IsZero() || record.RevokedAt != nil || record.RotatedFrom != "" {
		return "", fmt.Errorf("managed token signing is unavailable")
	}
	normalized, err := normalizeAccessTokenScopes(record.Scopes)
	if err != nil {
		return "", err
	}
	if record.ExpiresAt.Before(record.IssuedAt) || record.ExpiresAt.Equal(record.IssuedAt) {
		return "", fmt.Errorf("managed token expiry must follow issuance")
	}
	claims := tokenClaims{Sub: record.Subject, Iss: "norn", Aud: "norn-control", Use: "access", Managed: true, Iat: record.IssuedAt.Unix(), Exp: record.ExpiresAt.Unix(), Jti: record.JTI, Scopes: normalized}
	return signToken(secret, claims)
}

func (h *Handler) CreateAccessToken(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireControlScope(w, r, ScopeAdmin); !ok {
		return
	}
	if h.db == nil {
		WriteControlProblem(w, r, http.StatusServiceUnavailable, "token_registry_unavailable", "managed token issuance is unavailable")
		return
	}
	var req struct {
		TTL    string   `json:"ttl"`
		Note   string   `json:"note"`
		Scopes []string `json:"scopes"`
	}
	if err := decodeControlJSON(w, r, &req); err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_request", "invalid request body")
		return
	}
	if req.TTL == "" {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_token_ttl", "ttl is required")
		return
	}
	req.Note = strings.TrimSpace(req.Note)
	if len(req.Note) > 120 {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_token_note", "note must not exceed 120 characters")
		return
	}
	ttl, err := time.ParseDuration(req.TTL)
	if err != nil || ttl <= 0 {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_token_ttl", "invalid ttl duration")
		return
	}
	if ttl > 72*time.Hour {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_token_ttl", "ttl must not exceed 72h")
		return
	}
	scopes, err := normalizeAccessTokenScopes(req.Scopes)
	if err != nil {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", err.Error())
		return
	}
	if containsScope(scopes, ScopeFleetExecute) || containsScope(scopes, ScopeFleetDeploymentRecover) || containsScope(scopes, ScopeFleetOfflineAttempt) {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "Fleet runner scopes are grantable only to dedicated devices")
		return
	}
	if containsScope(scopes, ScopeFleetContainedReviewVerify) {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "contained review verifier scope is not grantable through the public token API")
		return
	}
	if containsScope(scopes, ScopeFleetOfflineVerify) && (len(scopes) != 1 || req.Note != "fleet-offline-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "offline verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetAppDeleteVerify) && (len(scopes) != 1 || req.Note != "fleet-app-delete-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "app delete verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetProtectedTerminalVerify) && (len(scopes) != 1 || req.Note != "fleet-protected-terminal-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "protected terminal verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetExternalRemovalVerify) && (len(scopes) != 1 || req.Note != "fleet-external-removal-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "external removal verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetExternalRemovalTerminalVerify) && (len(scopes) != 1 || req.Note != "fleet-external-removal-terminal-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "external removal terminal verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetExternalRemovalInspect) && (len(scopes) != 1 || req.Note != "fleet-external-removal-inspector:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "external removal inspector scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecycleInterruptionInspect) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-interruption-inspector:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle interruption inspector scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecycleApprovalReviewVerify) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-approval-review-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle approval review verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecycleExecutionVerify) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-execution-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle execution verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecycleTerminalVerify) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-terminal-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle terminal verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecycleWorkloadVerify) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-workload-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle workload verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecycleTopologyDraftVerify) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-topology-draft-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle topology draft verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecycleDraftRevisionVerify) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-draft-revision-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle draft revision verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecyclePlanVerify) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-plan-verifier:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle plan verifier scope requires its dedicated work-staging identity alone")
		return
	}
	if containsScope(scopes, ScopeFleetLifecyclePlanLaunch) && (len(scopes) != 1 || req.Note != "fleet-lifecycle-plan-launcher:work-staging") {
		WriteControlProblem(w, r, http.StatusBadRequest, "invalid_scope", "lifecycle plan launcher scope requires its dedicated work-staging identity alone")
		return
	}
	token, record, err := IssueManagedAccessToken(r.Context(), h.cfg.APIToken, h.db, req.Note, scopes, ttl)
	if err != nil {
		WriteControlProblem(w, r, http.StatusInternalServerError, "token_issue_failed", "failed to record token")
		return
	}
	preventSensitiveResponseCaching(w)
	writeJSONStatus(w, http.StatusCreated, map[string]interface{}{
		"token":     token,
		"expiresAt": record.ExpiresAt.Format(time.RFC3339),
		"note":      req.Note,
		"scopes":    scopes,
	})
}

func (h *Handler) VerifyAccessToken(token string) (*AccessPrincipal, bool) {
	if h.cfg == nil {
		return nil, false
	}
	var identities store.IdentityStore
	if h.db != nil {
		identities = h.db
	}
	return VerifyAccessTokenWithIdentityStore(h.cfg.APIToken, token, h.cfg.LegacyTokenSigningUntil, identities)
}

// VerifyAccessTokenWithIdentityStore applies the same managed-token and legacy
// rules as Handler.VerifyAccessToken against a backend-neutral identity store.
// A managed token never authenticates when its durable registry is absent.
func VerifyAccessTokenWithIdentityStore(secret, token string, legacySigningUntil time.Time, identities store.IdentityStore) (*AccessPrincipal, bool) {
	if secret == "" {
		return nil, false
	}
	claims, err := verifyToken(secret, token, legacySigningUntil)
	if err != nil {
		return nil, false
	}
	modern := claims.Managed || claims.Iss != "" || claims.Aud != "" || claims.Use != ""
	if modern && (claims.Iss != "norn" || claims.Aud != "norn-control" || claims.Use != "access" || !claims.Managed) {
		return nil, false
	}
	if claims.Managed && identities == nil {
		return nil, false
	}
	if identities != nil && claims.Jti != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		active, lookupErr := identities.AccessTokenActive(ctx, claims.Jti)
		if lookupErr == nil && !active {
			return nil, false
		}
		if claims.Managed && lookupErr == pgx.ErrNoRows {
			return nil, false
		}
		if lookupErr != nil && lookupErr != pgx.ErrNoRows {
			return nil, false
		}
		if lookupErr == nil && claims.Did != "" {
			_ = identities.TouchAccessDevice(ctx, claims.Did)
		}
	}
	return &AccessPrincipal{
		Subject: claims.Sub, TokenID: claims.Jti, DeviceID: claims.Did, Scopes: claims.Scopes,
		ExpiresAt: time.Unix(claims.Exp, 0).UTC(), Legacy: !modern && len(claims.Scopes) == 0,
		App: claims.App, Environment: claims.Environment, CI: claims.CI,
		Source: func() AccessPrincipalSource {
			if claims.Managed {
				return AccessPrincipalSourceManagedToken
			}
			return AccessPrincipalSourceUnmanagedLegacy
		}(),
	}, true
}
