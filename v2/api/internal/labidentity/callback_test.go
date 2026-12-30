package labidentity

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCallbackConfinement(t *testing.T) {
	const token = "synthetic-only"
	for _, mode := range []string{"ok", "redirect", "not-enrolled", "invalid-method", "escaped-path", "closed", "expired"} {
		t.Run(mode, func(t *testing.T) {
			c, _ := fixture(t)
			listener := &memoryListener{connections: make(chan net.Conn), done: make(chan struct{})}
			var posts, others atomic.Int32
			server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.RequestURI != "/runner/callback" {
					others.Add(1)
					if r.Header.Get("Authorization") != "" {
						t.Error("bearer escaped callback")
					}
					return
				}
				posts.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+token {
					t.Error("missing callback bearer")
				}
				if mode == "redirect" {
					http.Redirect(w, r, "/runner/status?echo="+token, http.StatusTemporaryRedirect)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})}}
			server.StartTLS()
			defer server.Close()
			c.Dial = listener.dial
			if mode == "not-enrolled" {
				c.Routes = c.Routes[:2]
				verify := c.Verify
				c.Verify = func(ctx context.Context, token string) (Claims, error) {
					claims, err := verify(ctx, token)
					claims.Routes = c.Routes
					return claims, err
				}
			}
			if mode == "invalid-method" {
				c.Routes[2].Method = "GET"
			}
			if mode == "escaped-path" {
				c.Callback = strings.Replace(c.Callback, "callback", "%63allback", 1)
			}
			ctx := t.Context()
			s, err := Enroll(ctx, c, "fixture")
			if mode == "escaped-path" {
				if err == nil {
					t.Fatal("accepted ambiguous callback")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.Probe(ctx, c.Routes[1]); err != nil {
				t.Fatal(err)
			}
			if err := s.Callback(ctx, ""); err == nil {
				t.Fatal("accepted empty bearer")
			}
			if mode == "closed" {
				s.Close()
			}
			if mode == "expired" {
				s.now = func() time.Time { return s.expires }
			}
			err = s.Callback(ctx, token)
			if (err == nil) != (mode == "ok") || err != nil && strings.Contains(err.Error(), token) {
				t.Fatal("unexpected callback result or reflected credential")
			}
			var want int32
			if mode == "ok" || mode == "redirect" {
				want = 1
			}
			if posts.Load() != want || others.Load() != 1 {
				t.Fatal("unexpected callback delivery or redirect")
			}
		})
	}
}
