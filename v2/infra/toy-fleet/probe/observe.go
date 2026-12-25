package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"
)

type observation struct {
	Type       string    `json:"type"`
	At         time.Time `json:"at"`
	RunID      string    `json:"run_id"`
	Operation  string    `json:"operation"`
	ID         string    `json:"id"`
	DurationMS int64     `json:"duration_ms"`
	Status     int       `json:"status"`
	Result     response  `json:"result"`
	Error      string    `json:"error,omitempty"`
}

type observerSummary struct {
	Type                 string    `json:"type"`
	RunID                string    `json:"run_id"`
	StartedAt            time.Time `json:"started_at"`
	EndedAt              time.Time `json:"ended_at"`
	Passed               bool      `json:"passed"`
	WriteAcknowledgments int       `json:"write_acknowledgments"`
	VerifiedIDs          int       `json:"verified_ids"`
	UnverifiedIDs        []string  `json:"unverified_ids"`
	PendingID            string    `json:"pending_id,omitempty"`
	RequestFailures      int       `json:"request_failures"`
	LongestCycleOutageMS int64     `json:"longest_cycle_outage_ms"`
	Nodes                []string  `json:"nodes"`
	Allocations          []string  `json:"allocations"`
}

type observer struct {
	base     string
	host     string
	token    string
	runID    string
	client   *http.Client
	output   *json.Encoder
	nodes    map[string]bool
	allocs   map[string]bool
	failures int
}

func (o *observer) request(ctx context.Context, operation, id string) (response, error) {
	method, path := http.MethodGet, "/read?id="+url.QueryEscape(id)
	var body io.Reader
	if operation == "write" {
		method, path = http.MethodPost, "/write"
		data, _ := json.Marshal(struct {
			ID string `json:"id"`
		}{id})
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, o.base+path, body)
	if err != nil {
		return response{}, errors.New("invalid observer request")
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if o.token != "" {
		req.Header.Set("Authorization", "Bearer "+o.token)
	}
	if o.host != "" {
		req.Host = o.host
	}
	started := time.Now()
	event := observation{Type: "request", At: started.UTC(), RunID: o.runID, Operation: operation, ID: id}
	res, err := o.client.Do(req)
	if err != nil {
		event.Error = "transport failure or timeout"
	} else {
		event.Status = res.StatusCode
		decodeErr := json.NewDecoder(io.LimitReader(res.Body, 8192)).Decode(&event.Result)
		_ = res.Body.Close()
		if decodeErr != nil {
			event.Error = "invalid JSON response"
		} else if (res.StatusCode != http.StatusOK && res.StatusCode != http.StatusCreated) || !event.Result.OK {
			event.Error = "unsuccessful response"
		} else if event.Result.Record == nil || event.Result.Record.ID != id {
			event.Error = "response did not acknowledge requested id"
		}
	}
	event.DurationMS = time.Since(started).Milliseconds()
	if event.Result.NodeID != "" {
		o.nodes[event.Result.NodeID] = true
	}
	if event.Result.AllocID != "" {
		o.allocs[event.Result.AllocID] = true
	}
	if err := o.output.Encode(event); err != nil {
		return response{}, fmt.Errorf("write evidence: %w", err)
	}
	if event.Error != "" {
		o.failures++
		return event.Result, errors.New(event.Error)
	}
	return event.Result, nil
}

func sameRecord(a, b record) bool {
	return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) && a.WriterNode == b.WriterNode && a.WriterAlloc == b.WriterAlloc
}

func observe(args []string) error {
	flags := flag.NewFlagSet("observe", flag.ContinueOnError)
	base := flags.String("url", "http://127.0.0.1:18080", "single app ingress URL to exercise through failures")
	host := flags.String("host", "", "HTTP Host header for the real ingress router")
	caFile := flags.String("ca-file", "", "PEM CA file for HTTPS verification")
	duration := flags.Duration("duration", 2*time.Minute, "traffic duration")
	interval := flags.Duration("interval", 500*time.Millisecond, "pause between write/read cycles")
	timeout := flags.Duration("timeout", 4*time.Second, "per-request timeout")
	recovery := flags.Duration("recovery", 30*time.Second, "final recovery and acknowledged-write audit budget")
	output := flags.String("output", "", "new JSONL evidence file; default stdout")
	if err := flags.Parse(args); err != nil {
		return err
	}
	u, err := url.Parse(*base)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return errors.New("url must be an HTTP(S) origin with no credentials, query, or path")
	}
	if *duration <= 0 || *interval <= 0 || *timeout <= 0 || *recovery <= 0 {
		return errors.New("duration, interval, timeout, and recovery must be positive")
	}
	if strings.ContainsAny(*host, "\r\n/\\") {
		return errors.New("host must be an HTTP host value")
	}
	token, err := probeToken()
	if err != nil {
		return err
	}
	if token != "" && u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if ip == nil || !ip.IsLoopback() {
			return errors.New("probe token requires HTTPS or a loopback IP")
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if *caFile != "" {
		if u.Scheme != "https" {
			return errors.New("CA file requires an HTTPS origin")
		}
		file, err := os.Open(*caFile)
		if err != nil {
			return errors.New("observer CA file unavailable")
		}
		pem, readErr := io.ReadAll(io.LimitReader(file, 1024*1024+1))
		_ = file.Close()
		roots := x509.NewCertPool()
		if readErr != nil || len(pem) > 1024*1024 || !roots.AppendCertsFromPEM(pem) {
			return errors.New("observer CA file invalid")
		}
		transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	}
	var destination io.Writer = os.Stdout
	if *output != "" {
		file, err := os.OpenFile(*output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return fmt.Errorf("create evidence file: %w", err)
		}
		defer file.Close()
		destination = file
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	o := observer{base: strings.TrimRight(*base, "/"), host: *host, token: token, runID: hex.EncodeToString(nonce[:]),
		client: &http.Client{Timeout: *timeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		output: json.NewEncoder(destination), nodes: map[string]bool{}, allocs: map[string]bool{}}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return o.run(ctx, *duration, *interval, *recovery)
}

func (o *observer) run(ctx context.Context, duration, interval, recovery time.Duration) error {
	started := time.Now()
	trafficEnd := started.Add(duration)
	summary := observerSummary{Type: "summary", RunID: o.runID, StartedAt: started.UTC(), UnverifiedIDs: []string{}}
	acknowledged := map[string]record{}
	pending := ""
	sequence := 0
	var outageStart time.Time
	var longestOutage time.Duration
	cycle := func() bool {
		if pending == "" {
			sequence++
			pending = fmt.Sprintf("%s:%08d", o.runID, sequence)
		}
		result, err := o.request(ctx, "write", pending)
		if err != nil {
			return false
		}
		id := pending
		acknowledged[id] = *result.Record
		pending = ""
		result, err = o.request(ctx, "read", id)
		return err == nil && sameRecord(acknowledged[id], *result.Record)
	}
	wait := func(deadline time.Time) bool {
		delay := min(interval, time.Until(deadline))
		if delay <= 0 {
			return false
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	for time.Now().Before(trafficEnd) && ctx.Err() == nil {
		cycleStarted := time.Now()
		if cycle() {
			if !outageStart.IsZero() {
				longestOutage = max(longestOutage, time.Since(outageStart))
				outageStart = time.Time{}
			}
		} else if outageStart.IsZero() {
			outageStart = cycleStarted
		}
		if !wait(trafficEnd) {
			break
		}
	}
	recoveryEnd := time.Now().Add(recovery)
	for pending != "" && time.Now().Before(recoveryEnd) && ctx.Err() == nil {
		result, err := o.request(ctx, "write", pending)
		if err == nil {
			acknowledged[pending] = *result.Record
			pending = ""
			break
		}
		if !wait(recoveryEnd) {
			break
		}
	}
	ids := make([]string, 0, len(acknowledged))
	for id := range acknowledged {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	unverified := append([]string{}, ids...)
	for len(unverified) > 0 && time.Now().Before(recoveryEnd) && ctx.Err() == nil {
		remaining := []string{}
		for _, id := range unverified {
			if time.Now().After(recoveryEnd) || ctx.Err() != nil {
				remaining = append(remaining, id)
				continue
			}
			result, err := o.request(ctx, "audit", id)
			if err != nil || !sameRecord(acknowledged[id], *result.Record) {
				remaining = append(remaining, id)
			}
		}
		unverified = remaining
		if len(unverified) > 0 && !wait(recoveryEnd) {
			break
		}
	}
	if !outageStart.IsZero() {
		longestOutage = max(longestOutage, time.Since(outageStart))
	}
	summary.EndedAt = time.Now().UTC()
	summary.WriteAcknowledgments = len(acknowledged)
	summary.VerifiedIDs = len(ids) - len(unverified)
	summary.UnverifiedIDs = unverified
	summary.PendingID = pending
	summary.RequestFailures = o.failures
	summary.LongestCycleOutageMS = longestOutage.Milliseconds()
	for node := range o.nodes {
		summary.Nodes = append(summary.Nodes, node)
	}
	for alloc := range o.allocs {
		summary.Allocations = append(summary.Allocations, alloc)
	}
	sort.Strings(summary.Nodes)
	sort.Strings(summary.Allocations)
	summary.Passed = len(ids) > 0 && len(unverified) == 0 && pending == "" && ctx.Err() == nil
	if err := o.output.Encode(summary); err != nil {
		return fmt.Errorf("write summary: %w", err)
	}
	if !summary.Passed {
		return errors.New("observer incomplete: inspect pending and unverified IDs in JSONL summary")
	}
	return nil
}
