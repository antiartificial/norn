//go:build launchlab

package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"norn/v2/api/config"
	"norn/v2/api/handler"
	"norn/v2/api/internal/launchapproval"
	"norn/v2/api/internal/launchevidence"
	"norn/v2/api/internal/launchfixture"
	"norn/v2/api/internal/launchreview"
)

// TestSharedLocalLab hosts the real launch routes for two client processes.
// The only credential it accepts is a new, transient fixture bearer.
func TestSharedLocalLab(t *testing.T) {
	root := os.Getenv("NORN_LOCAL_EXECUTOR_DIR")
	if root == "" || os.Getenv("NORN_LAB_AUTHORIZE") != "disposable-guest" {
		t.Skip("isolated local integration only")
	}
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	files, e := launchfixture.Files("combined")
	must(e)
	cfg, path, base, next := launchRepoFiles(t, true, files)
	t.Setenv("NORN_LAUNCH_CONFIG", path)
	local := &config.Config{Profile: "development", Environment: "development", BindAddr: "127.0.0.1"}
	call := launchCaller(t, path)
	metadata := map[string]string{}
	dir := filepath.Join(cfg.EvidenceDir, "orders", "local")
	must(os.MkdirAll(dir, 0700))
	for _, name := range []string{"combined", "candidate"} {
		rev, previous := base, ""
		if name == "candidate" {
			rev, previous = next, base
		}
		data, e := os.ReadFile(filepath.Join(root, name+".json"))
		must(e)
		var image struct{ Revision, Digest string }
		must(json.Unmarshal(data, &image))
		if image.Revision != rev || !artifactPatternLocal.MatchString(image.Digest) {
			t.Fatal("wrong fixture image")
		}
		evidence, e := json.Marshal(launchevidence.OperatorEvidence{Version: launchevidence.EvidenceVersion, App: "orders", Environment: "local", Revision: rev, ObservedAt: time.Now().UTC(), Capacity: "pass", Dependencies: "pass", Admission: "pass", AvailableKeys: []string{}})
		must(e)
		must(os.WriteFile(filepath.Join(dir, rev+".json"), evidence, 0600))
		const url = "/api/v1/launch/reviews"
		var review launchreview.Review
		call("operator", url, "", map[string]any{"intent": map[string]string{"name": "orders", "environment": "local", "source": launchURL}, "ref": rev, "mappings": map[string]string{}}, &review)
		var receipt launchapproval.Receipt
		for _, action := range []string{"request", "approve", "submit"} {
			who := "operator"
			if action == "approve" {
				who = "different"
			}
			call(who, url+"/"+review.ID+"/actions", action+"-"+rev, map[string]string{"action": action, "digest": review.Digest}, &receipt)
		}
		if receipt.Status != "rehearsed" {
			t.Fatal("missing rehearsal")
		}
		g := localGrant{ReviewID: review.ID, Digest: review.Digest, Revision: rev, Artifact: image.Digest, Requester: "author", Target: guestTarget, Baseline: previous, ExpiresAt: time.Now().Add(12 * time.Minute)}
		b, e := json.Marshal(g)
		must(e)
		must(os.WriteFile(filepath.Join(root, review.ID+".json"), b, 0600))
		metadata[name] = review.ID
		metadata[name+"Revision"] = rev
		metadata[name+"Digest"] = review.Digest
	}
	must(os.WriteFile(filepath.Join(root, "requester"), []byte("author"), 0600))
	router := chi.NewRouter()
	router.Route("/api", func(r chi.Router) {
		must(registerLaunchLocal(r, path, localExecutorRoot(local)))
		r.Get("/v1/capabilities", func(w http.ResponseWriter, r *http.Request) { writeControlCapabilitiesForConfig(local, w, r) })
	})
	var key [32]byte
	_, e = rand.Read(key[:])
	must(e)
	metadata["token"] = hex.EncodeToString(key[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+metadata["token"] {
			http.Error(w, "unauthorized", 401)
			return
		}
		req := handler.WithAccessPrincipal(r, &handler.AccessPrincipal{Source: handler.AccessPrincipalSourceManagedToken, Subject: "operator", TokenID: "operator", Scopes: []string{handler.ScopeAPIRead, handler.ScopeAPIWrite}})
		// A lab-only one-shot fault closes the connection after the real
		// handler durably finishes. No client can enable this through HTTP.
		if r.Method == http.MethodPost && filepath.Base(r.URL.Path) == "deployment" && os.Remove(filepath.Join(root, "drop-next-reply")) == nil {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			t.Logf("dropped %s response after HTTP %d", r.Method, recorder.Code)
			panic(http.ErrAbortHandler)
		}
		router.ServeHTTP(w, req)
		t.Logf("%s %s", r.Method, r.URL.Path)
	}))
	defer srv.Close()
	metadata["url"] = srv.URL
	b, e := json.Marshal(metadata)
	must(e)
	out := filepath.Join(root, "session.json")
	must(os.WriteFile(out, b, 0600))
	defer os.Remove(out)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			t.Fatal("lab expired")
		case <-time.After(250 * time.Millisecond):
			if _, e := os.Stat(filepath.Join(root, "done")); e == nil {
				return
			}
		}
	}
}
