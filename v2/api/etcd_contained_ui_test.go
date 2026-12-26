package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestContainedUIBoundary(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.html", "assets/review.js", "assets/authority.token", "operator.token"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	host := "127.0.0.1:8822"
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	t.Setenv("NORN_UI_DIR", "")
	h, closeUI, err := containedUI(api, dir, host)
	if err != nil {
		t.Fatal(err)
	}
	defer closeUI()
	record := httptest.NewRecorder()
	h.ServeHTTP(record, httptest.NewRequest("GET", "http://"+host+"/fleet", nil))
	if record.Code != 401 {
		t.Fatal("implicit UI served")
	}
	if err := os.Symlink("../operator.token", filepath.Join(dir, "assets", "link.js")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NORN_UI_DIR", dir)
	h, closeUI, err = containedUI(api, dir, host)
	if err != nil {
		t.Fatal(err)
	}
	defer closeUI()
	for _, c := range []struct {
		method, path, host, origin string
		want                       int
	}{
		{"GET", "/fleet", host, "", 200}, {"GET", "/", host, "", 200}, {"GET", "/assets/review.js", host, "http://" + host, 200},
		{"GET", "/api/v1/capabilities", host, "", 401}, {"GET", "/api/v1/fleet/lifecycle/operations", host, "", 401},
		{"GET", "/operator.token", host, "", 401}, {"GET", "/assets/authority.token", host, "", 401},
		{"GET", "/assets/../operator.token", host, "", 401}, {"GET", "/assets/", host, "", 401},
		{"HEAD", "/fleet", host, "", 200}, {"HEAD", "/assets/review.js", host, "", 200},
		{"GET", "/assets/link.js", host, "", 404}, {"GET", "/assets/missing.js", host, "", 404},
		{"GET", "/assets/%2e%2e%2foperator.token", host, "", 401},
		{"POST", "/fleet", host, "", 404}, {"GET", "/fleet", "other.invalid", "", 403}, {"GET", "/fleet", host, "https://other.invalid", 403},
	} {
		r := httptest.NewRequest(c.method, "http://"+c.host+c.path, nil)
		r.Header.Set("Origin", c.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		wantBody := "fixture"
		if c.method == "HEAD" {
			wantBody = ""
		}
		if w.Code != c.want || (w.Code == 200 && (w.Header().Get("Content-Security-Policy") == "" || w.Body.String() != wantBody)) {
			t.Errorf("%s %s returned %d", c.method, c.path, w.Code)
		}
	}
}
