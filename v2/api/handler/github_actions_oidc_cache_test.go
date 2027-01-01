package handler

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"norn/v2/api/config"
	"norn/v2/api/store"
)

type fakeAuthStoreForOIDCCacheTest struct {
	store.AuthStore
}

type countingRoundTripper struct {
	calls atomic.Int32
	body  []byte
}

func (c *countingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	c.calls.Add(1)
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(c.body)),
		Request:    req,
	}, nil
}

func TestNewFleetGitHubActionsOIDCExchangerReusesJWKCache(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	jwkBody, _ := json.Marshal(map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"kid": "k1",
			"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}},
	})
	rt := &countingRoundTripper{body: jwkBody}
	prevTransport := http.DefaultTransport
	http.DefaultTransport = rt
	defer func() { http.DefaultTransport = prevTransport }()

	cfg := &config.Config{
		APIToken:                  "0123456789abcdef0123456789abcdef",
		Environment:               "staging",
		GitHubActionsOIDCJWKSURL:  "https://token.actions.githubusercontent.com/.well-known/jwks",
		GitHubActionsOIDCAudience: "norn-staging",
		GitHubActionsAllowedRefs:  []string{"refs/heads/main"},
	}
	exchanger := NewFleetGitHubActionsOIDCExchanger(cfg, fakeAuthStoreForOIDCCacheTest{})

	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss":        "https://token.actions.githubusercontent.com",
		"aud":        cfg.GitHubActionsOIDCAudience,
		"exp":        time.Now().Add(5 * time.Minute).Unix(),
		"iat":        time.Now().Unix(),
		"sub":        "repo:org/repo:ref:refs/heads/main",
		"repository": "org/repo",
	})
	tok.Header["kid"] = "k1"
	signed, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/github-actions/exchange",
			bytes.NewBufferString(`{"scope":"fleet:operate","environment":"staging","intent":"apply"}`))
		req.Header.Set("Authorization", "Bearer "+signed)
		rec := httptest.NewRecorder()
		exchanger.ServeHTTP(rec, req)
	}
	if got := rt.calls.Load(); got != 1 {
		t.Fatalf("expected JWK endpoint to be fetched once via cache across 2 requests, got %d fetches", got)
	}
}
