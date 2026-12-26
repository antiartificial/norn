package main

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// A contained API never discovers a UI from the host installation. Only an
// explicitly selected build can supply the local sign-in page and its assets.
var reviewAsset = regexp.MustCompile(`^/(assets/[A-Za-z0-9_.-]+\.(js|css|woff2?)|fontawesome/(css/[A-Za-z0-9_.-]+\.css|webfonts/[A-Za-z0-9_.-]+\.woff2?))$`)

func containedUI(api http.Handler, dir, host string) (http.Handler, func(), error) {
	explicit := os.Getenv("NORN_UI_DIR")
	if explicit == "" {
		return api, func() {}, nil
	}
	if explicit != dir || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, nil, errors.New("invalid isolated UI directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	if info, err := root.Lstat("index.html"); err != nil || !info.Mode().IsRegular() {
		root.Close()
		return nil, nil, errors.New("isolated UI index unavailable")
	}
	origin := "http://" + host
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != origin) {
			http.Error(w, "local origin required", http.StatusForbidden)
			return
		}
		name := r.URL.Path
		switch {
		case name == "/" || name == "/fleet":
			name = "/index.html"
		case reviewAsset.MatchString(name):
		default:
			api.ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			http.NotFound(w, r)
			return
		}
		// Never turn a link in the build tree into a credential alias.
		var expected os.FileInfo
		parts := strings.Split(name[1:], "/")
		for i := range parts {
			info, err := root.Lstat(strings.Join(parts[:i+1], "/"))
			if err != nil || info.Mode()&os.ModeSymlink != 0 || (i < len(parts)-1 && !info.IsDir()) {
				http.NotFound(w, r)
				return
			}
			expected = info
		}
		if !expected.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		file, err := root.Open(name[1:])
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(expected, info) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'; connect-src 'self'; form-action 'none'; style-src 'self' 'unsafe-inline'; img-src 'self' data:")
		http.ServeContent(w, r, name, info.ModTime(), file)
	}), func() { root.Close() }, nil
}
