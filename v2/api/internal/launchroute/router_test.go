package launchroute

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
)

const (
	revisionA = "0123456789abcdef0123456789abcdef01234567"
	revisionB = "89abcdef0123456789abcdef0123456789abcdef"
)

func TestRouterStartsUnconfiguredAndPromotes(t *testing.T) {
	router := startTestRouter(t)

	response, err := http.Get(router.URL() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured status = %d, want %d", response.StatusCode, http.StatusServiceUnavailable)
	}
	if port, revision := router.Active(); port != 0 || revision != "" {
		t.Fatalf("unconfigured active = (%d, %q)", port, revision)
	}

	fixture, port := startFixture(t, revisionA)
	defer fixture.Close()
	if err := router.Promote(context.Background(), port, revisionA); err != nil {
		t.Fatal(err)
	}
	if activePort, revision := router.Active(); activePort != port || revision != revisionA {
		t.Fatalf("active = (%d, %q), want (%d, %q)", activePort, revision, port, revisionA)
	}
	if err := checkURL(router.URL()+"/healthz", revisionA); err != nil {
		t.Fatal(err)
	}
}

func TestPromoteFailurePreservesActiveTarget(t *testing.T) {
	router := startTestRouter(t)
	fixture, port := startFixture(t, revisionA)
	defer fixture.Close()
	if err := router.Promote(context.Background(), port, revisionA); err != nil {
		t.Fatal(err)
	}

	badFixture, badPort := startFixture(t, revisionA)
	defer badFixture.Close()
	if err := router.Promote(context.Background(), badPort, revisionB); err == nil {
		t.Fatal("promotion with mismatched revision succeeded")
	}
	if activePort, revision := router.Active(); activePort != port || revision != revisionA {
		t.Fatalf("active after failed promotion = (%d, %q), want (%d, %q)", activePort, revision, port, revisionA)
	}
	if err := checkURL(router.URL()+"/healthz", revisionA); err != nil {
		t.Fatal(err)
	}
}

func TestPromoteRollsBackWhenFrontDoorVerificationFails(t *testing.T) {
	router := startTestRouter(t)
	fixture, port := startFixture(t, revisionA)
	defer fixture.Close()
	if err := router.Promote(context.Background(), port, revisionA); err != nil {
		t.Fatal(err)
	}

	var requests atomic.Int32
	unstable := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		if requests.Add(1) == 1 {
			_, _ = io.WriteString(w, revisionB)
			return
		}
		_, _ = io.WriteString(w, revisionA)
	}))
	defer unstable.Close()
	if err := router.Promote(context.Background(), serverPort(t, unstable.URL), revisionB); err == nil {
		t.Fatal("promotion with failed front door verification succeeded")
	}
	if activePort, revision := router.Active(); activePort != port || revision != revisionA {
		t.Fatalf("active after rollback = (%d, %q), want (%d, %q)", activePort, revision, port, revisionA)
	}
	if err := checkURL(router.URL()+"/healthz", revisionA); err != nil {
		t.Fatal(err)
	}
}

func TestCheckRejectsRedirectsAndInvalidInputs(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		http.Redirect(w, request, "/healthz", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	redirectPort := serverPort(t, redirect.URL)
	if err := Check(context.Background(), redirectPort, revisionA); err == nil {
		t.Fatal("redirect was accepted")
	}

	for _, test := range []struct {
		port     int
		revision string
	}{
		{port: 0, revision: revisionA},
		{port: 65536, revision: revisionA},
		{port: redirectPort, revision: "ABCDEF0123456789abcdef0123456789abcdef01"},
		{port: redirectPort, revision: "short"},
	} {
		if err := Check(context.Background(), test.port, test.revision); err == nil {
			t.Fatalf("Check(%d, %q) succeeded", test.port, test.revision)
		}
	}
}

func TestRouterRejectsOtherRequests(t *testing.T) {
	router := startTestRouter(t)
	for _, path := range []string{"/", "/readyz", "/healthz?target=other"} {
		response, err := http.Get(router.URL() + path)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want %d", path, response.StatusCode, http.StatusNotFound)
		}
	}
	request, err := http.NewRequest(http.MethodPost, router.URL()+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("POST /healthz status = %d, want %d", response.StatusCode, http.StatusNotFound)
	}
}

func TestConcurrentPromotionAndReads(t *testing.T) {
	router := startTestRouter(t)
	fixtureA, portA := startFixture(t, revisionA)
	defer fixtureA.Close()
	fixtureB, portB := startFixture(t, revisionB)
	defer fixtureB.Close()
	if err := router.Promote(context.Background(), portA, revisionA); err != nil {
		t.Fatal(err)
	}

	var wait sync.WaitGroup
	errors := make(chan error, 40)
	for i := 0; i < 20; i++ {
		wait.Add(2)
		go func(index int) {
			defer wait.Done()
			port, revision := portA, revisionA
			if index%2 == 1 {
				port, revision = portB, revisionB
			}
			if err := router.Promote(context.Background(), port, revision); err != nil {
				errors <- err
			}
		}(i)
		go func() {
			defer wait.Done()
			response, err := http.Get(router.URL() + "/healthz")
			if err != nil {
				errors <- err
				return
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				errors <- err
				return
			}
			if response.StatusCode != http.StatusOK || (string(body) != revisionA && string(body) != revisionB) {
				errors <- fmt.Errorf("health response = (%d, %q)", response.StatusCode, body)
			}
		}()
	}
	wait.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}

	port, revision := router.Active()
	if (port != portA || revision != revisionA) && (port != portB || revision != revisionB) {
		t.Fatalf("active target was torn: (%d, %q)", port, revision)
	}
}

func startTestRouter(t *testing.T) *Router {
	t.Helper()
	router, err := Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := router.Close(); err != nil {
			t.Errorf("close router: %v", err)
		}
	})
	return router
}

func startFixture(t *testing.T, revision string) (*httptest.Server, int) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Path != "/healthz" {
			http.NotFound(w, request)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, revision)
	}))
	return server, serverPort(t, server.URL)
}

func serverPort(t *testing.T, rawURL string) int {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	_, rawPort, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatal(err)
	}
	var port int
	if _, err := fmt.Sscanf(rawPort, "%d", &port); err != nil {
		t.Fatal(err)
	}
	return port
}

func checkURL(rawURL, revision string) error {
	response, err := http.Get(rawURL)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK || string(body) != revision {
		return fmt.Errorf("health response = (%d, %q)", response.StatusCode, body)
	}
	return nil
}
