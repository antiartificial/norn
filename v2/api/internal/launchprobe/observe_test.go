package launchprobe

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"norn/v2/api/internal/launchcontract"
)

const testRevision = "0123456789abcdef0123456789abcdef01234567"

func TestObserveEndpointAndWorkerModes(t *testing.T) {
	plan := testPlan(
		launchcontract.Workload{Name: "api", Kind: "endpoint", Port: 8080},
		launchcontract.Workload{Name: "jobs", Kind: "worker"},
	)
	tests := []struct {
		mode       string
		wantResult []string
		stale      bool
	}{
		{mode: "healthy", wantResult: []string{"pass", "pass"}},
		{mode: "failed-route", wantResult: []string{"fail", "pass"}},
		{mode: "failed-canary", wantResult: []string{"pass", "fail"}},
		{mode: "stale", wantResult: []string{"pass", "pass"}, stale: true},
	}
	for _, test := range tests {
		t.Run(test.mode, func(t *testing.T) {
			before := time.Now().UTC()
			observations, err := Observe(context.Background(), plan, test.mode)
			if err != nil {
				t.Fatal(err)
			}
			if len(observations) != 2 {
				t.Fatalf("observations = %#v", observations)
			}
			for i, observation := range observations {
				if observation.Name != plan.Intent.Workloads[i].Name || observation.Revision != testRevision || observation.Result != test.wantResult[i] {
					t.Fatalf("observation %d = %#v", i, observation)
				}
				wantSignal := []string{"route", "canary"}[i]
				if observation.Signal != wantSignal {
					t.Fatalf("signal = %q, want %q", observation.Signal, wantSignal)
				}
				observedAt, err := time.Parse(time.RFC3339Nano, observation.ObservedAt)
				if err != nil {
					t.Fatalf("observedAt = %q: %v", observation.ObservedAt, err)
				}
				age := before.Sub(observedAt)
				if test.stale && (age < 9*time.Minute || age > 11*time.Minute) {
					t.Fatalf("stale observation age = %v", age)
				}
				if !test.stale && age > time.Second {
					t.Fatalf("fresh observation age = %v", age)
				}
			}
		})
	}
}

func TestObserveWorkerModes(t *testing.T) {
	plan := testPlan(launchcontract.Workload{Name: "jobs", Kind: "worker"})
	for _, test := range []struct {
		mode string
		want string
	}{
		{mode: "healthy", want: "pass"},
		{mode: "failed-canary", want: "fail"},
		{mode: "stale", want: "pass"},
	} {
		t.Run(test.mode, func(t *testing.T) {
			observations, err := Observe(context.Background(), plan, test.mode)
			if err != nil {
				t.Fatal(err)
			}
			if len(observations) != 1 || observations[0].Signal != "canary" || observations[0].Result != test.want {
				t.Fatalf("observations = %#v", observations)
			}
		})
	}
}

func TestObserveRejectsInvalidOrInapplicableModes(t *testing.T) {
	tests := []struct {
		name string
		plan launchcontract.Plan
		mode string
		want string
	}{
		{name: "unknown mode", plan: testPlan(launchcontract.Workload{Name: "api", Kind: "endpoint"}), mode: "interrupted", want: "unsupported"},
		{name: "canary without worker", plan: testPlan(launchcontract.Workload{Name: "api", Kind: "endpoint"}), mode: "failed-canary", want: "worker"},
		{name: "route without endpoint", plan: testPlan(launchcontract.Workload{Name: "jobs", Kind: "worker"}), mode: "failed-route", want: "endpoint"},
		{name: "unsupported workload", plan: testPlan(launchcontract.Workload{Name: "db", Kind: "database"}), mode: "healthy", want: "unsupported kind"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := Observe(context.Background(), test.plan, test.mode)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestObserveHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Observe(ctx, testPlan(
		launchcontract.Workload{Name: "api", Kind: "endpoint"},
		launchcontract.Workload{Name: "jobs", Kind: "worker"},
	), "healthy")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
}

func testPlan(workloads ...launchcontract.Workload) launchcontract.Plan {
	return launchcontract.Plan{Intent: launchcontract.Intent{Revision: testRevision, Workloads: workloads}}
}
