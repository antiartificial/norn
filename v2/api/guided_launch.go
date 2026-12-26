package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/handler"
	"norn/v2/api/internal/launchreview"
	"norn/v2/api/internal/launchservice"
)

func launchScope(r *http.Request) (string, error) {
	p, ok := handler.AccessPrincipalFromRequest(r)
	scope := handler.ScopeAPIRead
	if r.Method != http.MethodGet {
		scope = handler.ScopeAPIWrite
	}
	if !ok || p.Legacy || p.Subject == "" || p.App != "" || p.Environment != "" || p.CI != nil || !p.Allows(scope) ||
		(p.Source != handler.AccessPrincipalSourceManagedToken && p.Source != handler.AccessPrincipalSourceCloudflareAccess) {
		return "", errors.New("authenticated operator required")
	}
	if p.Source == handler.AccessPrincipalSourceManagedToken {
		if p.TokenID == "" {
			return "", errors.New("missing managed token id")
		}
		return string(p.Source) + ":" + p.TokenID, nil
	}
	return string(p.Source) + ":" + p.Subject, nil
}
func registerLaunch(r chi.Router, path string) error { return registerLaunchLocal(r, path, "") }
func registerLaunchLocal(r chi.Router, path, root string) error {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var cfg launchservice.Config
	if err = json.Unmarshal(b, &cfg); err != nil {
		return err
	}
	if err = cfg.Validate(); err != nil {
		return err
	}
	a := launchAPI{cfg: cfg, reviews: filepath.Join(cfg.StateDir, "reviews"), approvals: filepath.Join(cfg.StateDir, "approvals"), operations: filepath.Join(cfg.StateDir, "preflight")}
	if root != "" {
		local, err := newLocalExecutor(root)
		if err != nil {
			return err
		}
		handle := a.deploymentHandler(local.execute)
		r.Get("/v1/launch/reviews/{id}/deployment", handle)
		r.Post("/v1/launch/reviews/{id}/deployment", handle)
	}
	h := launchreview.Handler(a.reviews, a.reviewScope, cfg.Plan)
	r.Get("/v1/launch/inbox", a.inbox)
	r.Get("/v1/launch/reviews/{id}/history", a.timeline)
	r.Get("/v1/launch/reviews/{id}/diagnostics", a.diagnostics)
	r.Get("/v1/launch/reviews", a.history)
	r.Method("POST", "/v1/launch/reviews", h)
	r.Method("GET", "/v1/launch/reviews/{id}", h)
	r.Get("/v1/launch/reviews/{id}/status", a.status)
	r.Post("/v1/launch/reviews/{id}/actions", a.action)
	r.Get("/v1/launch/reviews/{id}/rehearsals", a.rehearsal)
	r.Post("/v1/launch/reviews/{id}/rehearsals", a.rehearsal)
	return nil
}
