// Package launchprobe exercises disposable local toy workloads and reports
// revision-bound observations. It never starts or contacts a real workload.
package launchprobe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"norn/v2/api/internal/launchcontract"
)

const probeTimeout = 2 * time.Second

type proof struct {
	Revision string `json:"revision"`
	Nonce    string `json:"nonce"`
}

// Observe runs an in-process local simulation for every planned endpoint and
// worker. Endpoint evidence comes from a disposable loopback HTTP server;
// worker evidence comes from a disposable goroutine that processes one
// revision-and-nonce challenge.
func Observe(ctx context.Context, plan launchcontract.Plan, mode string) ([]launchcontract.Observation, error) {
	if err := validate(plan, mode); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	observations := make([]launchcontract.Observation, 0, len(plan.Intent.Workloads))
	for _, workload := range plan.Intent.Workloads {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		nonce, err := newNonce()
		if err != nil {
			return nil, fmt.Errorf("create %q local simulation challenge: %w", workload.Name, err)
		}

		var observed proof
		switch workload.Kind {
		case "endpoint":
			observed, err = observeEndpoint(ctx, plan.Intent.Revision, nonce, mode == "failed-route")
		case "worker":
			observed, err = observeWorker(ctx, plan.Intent.Revision, nonce, mode == "failed-canary")
		}
		if err != nil {
			return nil, fmt.Errorf("observe %q local simulation: %w", workload.Name, err)
		}

		result := "pass"
		if observed.Revision != plan.Intent.Revision || observed.Nonce != nonce {
			result = "fail"
		}
		observedAt := time.Now().UTC()
		if mode == "stale" {
			observedAt = observedAt.Add(-10 * time.Minute)
		}
		observations = append(observations, launchcontract.Observation{
			Name:       workload.Name,
			Revision:   observed.Revision,
			ObservedAt: observedAt.Format(time.RFC3339Nano),
			Signal:     map[string]string{"endpoint": "route", "worker": "canary"}[workload.Kind],
			Result:     result,
		})
	}
	return observations, nil
}

func validate(plan launchcontract.Plan, mode string) error {
	switch mode {
	case "healthy", "failed-canary", "failed-route", "stale":
	default:
		return fmt.Errorf("unsupported local simulation mode %q", mode)
	}
	if len(plan.Intent.Workloads) == 0 {
		return errors.New("local simulation requires at least one workload")
	}

	hasEndpoint, hasWorker := false, false
	names := make(map[string]struct{}, len(plan.Intent.Workloads))
	for _, workload := range plan.Intent.Workloads {
		if strings.TrimSpace(workload.Name) == "" {
			return errors.New("local simulation workload name is empty")
		}
		if _, exists := names[workload.Name]; exists {
			return fmt.Errorf("local simulation workload name %q is duplicated", workload.Name)
		}
		names[workload.Name] = struct{}{}
		switch workload.Kind {
		case "endpoint":
			hasEndpoint = true
		case "worker":
			hasWorker = true
		default:
			return fmt.Errorf("local simulation workload %q has unsupported kind %q", workload.Name, workload.Kind)
		}
	}
	if mode == "failed-canary" && !hasWorker {
		return errors.New("failed-canary local simulation requires a worker workload")
	}
	if mode == "failed-route" && !hasEndpoint {
		return errors.New("failed-route local simulation requires an endpoint workload")
	}
	return nil
}

func newNonce() (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(nonce[:]), nil
}

func observeEndpoint(ctx context.Context, revision, nonce string, fail bool) (proof, error) {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp4", "127.0.0.1:0")
	if err != nil {
		return proof{}, fmt.Errorf("listen on loopback: %w", err)
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/probe" {
			http.NotFound(w, r)
			return
		}
		response := proof{Revision: revision, Nonce: r.URL.Query().Get("nonce")}
		if fail {
			response.Nonce = differentNonce(response.Nonce)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(response)
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: probeTimeout}
	served := make(chan error, 1)
	go func() { served <- server.Serve(listener) }()
	defer func() {
		_ = server.Close()
		<-served
	}()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+listener.Addr().String()+"/probe?nonce="+nonce, nil)
	if err != nil {
		return proof{}, err
	}
	transport := &http.Transport{Proxy: nil}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	response, err := client.Do(request)
	if err != nil {
		return proof{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return proof{}, fmt.Errorf("toy endpoint returned %s", response.Status)
	}
	var observed proof
	decoder := json.NewDecoder(io.LimitReader(response.Body, 4097))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&observed); err != nil {
		return proof{}, fmt.Errorf("decode toy endpoint proof: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return proof{}, errors.New("toy endpoint returned more than one JSON value")
	}
	return observed, nil
}

type workerChallenge struct {
	proof proof
	reply chan<- proof
}

func observeWorker(ctx context.Context, revision, nonce string, fail bool) (proof, error) {
	workerCtx, stop := context.WithCancel(ctx)
	challenges := make(chan workerChallenge)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-workerCtx.Done():
			return
		case challenge := <-challenges:
			result := challenge.proof
			if fail {
				result.Nonce = differentNonce(result.Nonce)
			}
			select {
			case challenge.reply <- result:
			case <-workerCtx.Done():
			}
		}
	}()
	defer func() {
		stop()
		<-done
	}()

	replies := make(chan proof, 1)
	challenge := workerChallenge{proof: proof{Revision: revision, Nonce: nonce}, reply: replies}
	select {
	case challenges <- challenge:
	case <-ctx.Done():
		return proof{}, ctx.Err()
	}
	select {
	case observed := <-replies:
		return observed, nil
	case <-ctx.Done():
		return proof{}, ctx.Err()
	}
}

func differentNonce(nonce string) string {
	if nonce == "" || nonce[0] != '0' {
		return "0" + nonce
	}
	return "1" + nonce[1:]
}
