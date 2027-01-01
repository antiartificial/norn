package cmd

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"norn/v2/cli/api"
)

type doctorRoundTripFunc func(*http.Request) (*http.Response, error)

func (f doctorRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newDoctorTestClient(rt doctorRoundTripFunc) *api.Client {
	return &api.Client{
		BaseURL:    "http://norn.test",
		HTTPClient: &http.Client{Transport: rt},
	}
}

func TestDoctorHealthyWithNoDrift(t *testing.T) {
	c := newDoctorTestClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v1/host/status":
			return jsonResponse(http.StatusOK, `{"status":"ok"}`), nil
		case "/api/v1/operations/active":
			return jsonResponse(http.StatusOK, `{"count":1,"operations":[{"id":"op-1","kind":"app.deploy","status":"running"}]}`), nil
		case "/api/v1/apps":
			return jsonResponse(http.StatusOK, `[
				{"spec":{"name":"web-api"},"nomadStatus":"running","healthy":true,"specReplicas":2,"liveReplicas":2,"scaleDrift":false},
				{"spec":{"name":"worker"},"nomadStatus":"running","healthy":true,"specReplicas":1,"liveReplicas":1,"scaleDrift":false}
			]`), nil
		default:
			return jsonResponse(http.StatusNotFound, `{"error":"not found"}`), nil
		}
	})

	var buf bytes.Buffer
	if err := runDoctor(c, &buf); err != nil {
		t.Fatalf("runDoctor returned unexpected error: %v\noutput:\n%s", err, buf.String())
	}
	out := buf.String()
	for _, want := range []string{"api: reachable (/api/v1/host/status)", "active operations: 1", "web-api", "worker", "2/2 apps healthy", "0 scale drift warnings"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q:\n%s", want, out)
		}
	}
}

func TestDoctorReportsScaleDriftWarning(t *testing.T) {
	c := newDoctorTestClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v1/host/status":
			return jsonResponse(http.StatusNotFound, `{}`), nil
		case "/healthz":
			return jsonResponse(http.StatusOK, `{"status":"ok"}`), nil
		case "/api/v1/operations/active":
			return jsonResponse(http.StatusOK, `{"count":0,"operations":[]}`), nil
		case "/api/v1/apps":
			return jsonResponse(http.StatusOK, `[
				{"spec":{"name":"demo-web"},"nomadStatus":"running","healthy":true,"specReplicas":2,"liveReplicas":3,"scaleDrift":true}
			]`), nil
		default:
			return jsonResponse(http.StatusNotFound, `{}`), nil
		}
	})

	var buf bytes.Buffer
	if err := runDoctor(c, &buf); err != nil {
		t.Fatalf("expected healthy app with drift to succeed, got err=%v\noutput:\n%s", err, buf.String())
	}
	out := buf.String()
	for _, want := range []string{"api: reachable (/healthz)", "SCALE DRIFT: live=3 spec=2", "1 scale drift warnings", "warning: scale drift on demo-web (live=3 spec=2)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("doctor output missing %q:\n%s", want, out)
		}
	}
}

func TestDoctorFailsOnUnhealthyApp(t *testing.T) {
	c := newDoctorTestClient(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/api/v1/host/status":
			return jsonResponse(http.StatusOK, `{"status":"ok"}`), nil
		case "/api/v1/operations/active":
			return jsonResponse(http.StatusOK, `{"count":0,"operations":[]}`), nil
		case "/api/v1/apps":
			return jsonResponse(http.StatusOK, `[
				{"spec":{"name":"healthy-app"},"nomadStatus":"running","healthy":true},
				{"spec":{"name":"broken-app"},"nomadStatus":"dead","healthy":false}
			]`), nil
		default:
			return jsonResponse(http.StatusNotFound, `{}`), nil
		}
	})

	var buf bytes.Buffer
	err := runDoctor(c, &buf)
	if err == nil {
		t.Fatalf("expected error for unhealthy app, got nil\noutput:\n%s", buf.String())
	}
	if !strings.Contains(err.Error(), "broken-app") {
		t.Fatalf("expected error to name broken-app, got %v", err)
	}
}

func TestDoctorFailsWhenAPIUnreachable(t *testing.T) {
	c := newDoctorTestClient(func(req *http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})

	var buf bytes.Buffer
	err := runDoctor(c, &buf)
	if err == nil {
		t.Fatalf("expected error when API is unreachable, got nil\noutput:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "api: unreachable") {
		t.Fatalf("expected unreachable line in output:\n%s", buf.String())
	}
}
