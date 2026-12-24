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
	return string(p.Source) + ":" + p.Subject, nil
}
func registerLaunch(r chi.Router, path string) error {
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
	h := launchreview.Handler(filepath.Join(cfg.StateDir, "reviews"), launchScope, cfg.Plan)
	r.Method("POST", "/v1/launch/reviews", h)
	r.Method("GET", "/v1/launch/reviews/{id}", h)
	return nil
}
