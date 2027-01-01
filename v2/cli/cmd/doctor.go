package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"norn/v2/cli/api"
	"norn/v2/cli/style"
)

func init() {
	rootCmd.AddCommand(doctorCmd)
}

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Run single-pane control plane and workload health check",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runDoctor(client, cmd.OutOrStdout())
	},
}

type doctorActiveOpsResponse struct {
	Count      int             `json:"count"`
	Operations []api.Operation `json:"operations"`
}

func runDoctor(c *api.Client, out io.Writer) error {
	if out == nil {
		out = os.Stdout
	}
	if c == nil {
		return fmt.Errorf("norn API client is not initialized")
	}

	fmt.Fprintln(out, style.Title.Render("norn doctor"))
	fmt.Fprintln(out)

	// 1. Check API reachability (/api/v1/host/status with /healthz fallback).
	reachEndpoint, reachErr := probeDoctorAPI(c)
	if reachErr != nil {
		fmt.Fprintf(out, "  %s api: unreachable (%v)\n", style.DotUnhealthy, reachErr)
		return fmt.Errorf("norn API unreachable: %w", reachErr)
	}
	fmt.Fprintf(out, "  %s api: reachable (%s)\n", style.DotHealthy, reachEndpoint)

	// 2. Query active operations count (/api/v1/operations/active).
	activeOps, opsErr := fetchDoctorActiveOperations(c)
	if opsErr != nil {
		fmt.Fprintf(out, "  %s active operations: unavailable (%v)\n", style.DotUnhealthy, opsErr)
	} else {
		fmt.Fprintf(out, "  %s active operations: %d\n", style.DotHealthy, activeOps)
	}

	// 3. Query apps (/api/v1/apps) for health and scaleDrift warnings.
	apps, appsErr := c.ListApps()
	if appsErr != nil {
		fmt.Fprintf(out, "  %s apps: failed to fetch (%v)\n", style.DotUnhealthy, appsErr)
		return fmt.Errorf("failed to fetch apps: %w", appsErr)
	}

	healthyCount := 0
	unhealthyApps := make([]string, 0)
	driftWarnings := make([]string, 0)

	fmt.Fprintln(out)
	if len(apps) == 0 {
		fmt.Fprintln(out, style.DimText.Render("  no apps discovered"))
	} else {
		for _, app := range apps {
			name := "(unknown)"
			if app.Spec != nil && strings.TrimSpace(app.Spec.App) != "" {
				name = app.Spec.App
			}
			statusLabel := app.NomadStatus
			if statusLabel == "" {
				statusLabel = "unknown"
			}
			dot := style.DotHealthy
			if app.Healthy {
				healthyCount++
			} else {
				dot = style.DotUnhealthy
				unhealthyApps = append(unhealthyApps, name)
			}

			replicaInfo := ""
			if app.SpecReplicas > 0 || app.LiveReplicas > 0 {
				replicaInfo = fmt.Sprintf(" replicas=%d/%d", app.LiveReplicas, app.SpecReplicas)
			}
			driftSuffix := ""
			if app.ScaleDrift {
				driftMsg := fmt.Sprintf("%s (live=%d spec=%d)", name, app.LiveReplicas, app.SpecReplicas)
				driftWarnings = append(driftWarnings, driftMsg)
				driftSuffix = fmt.Sprintf(" [SCALE DRIFT: live=%d spec=%d]", app.LiveReplicas, app.SpecReplicas)
			}
			fmt.Fprintf(out, "  %s %s (%s%s)%s\n", dot, style.Bold.Render(name), statusLabel, replicaInfo, driftSuffix)
		}
	}

	fmt.Fprintln(out)
	fmt.Fprintf(out, "  summary: %d/%d apps healthy, %d active operations, %d scale drift warnings\n",
		healthyCount, len(apps), activeOps, len(driftWarnings))
	for _, w := range driftWarnings {
		fmt.Fprintf(out, "  warning: scale drift on %s\n", w)
	}

	if len(unhealthyApps) > 0 {
		return fmt.Errorf("%d unhealthy app(s): %s", len(unhealthyApps), strings.Join(unhealthyApps, ", "))
	}
	return nil
}

func doctorHTTPClient(c *api.Client) *http.Client {
	if c != nil && c.HTTPClient != nil {
		return c.HTTPClient
	}
	return http.DefaultClient
}

func doctorGet(c *api.Client, path string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(c.BaseURL, "/")+path, nil)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	return doctorHTTPClient(c).Do(req)
}

func probeDoctorAPI(c *api.Client) (string, error) {
	var lastErr error
	for _, path := range []string{"/api/v1/host/status", "/healthz"} {
		resp, err := doctorGet(c, path)
		if err != nil {
			lastErr = err
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return path, nil
		}
		lastErr = fmt.Errorf("%s returned HTTP %d", path, resp.StatusCode)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("no health endpoint responded")
	}
	return "", lastErr
}

func fetchDoctorActiveOperations(c *api.Client) (int, error) {
	resp, err := doctorGet(c, "/api/v1/operations/active")
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var payload doctorActiveOpsResponse
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return 0, err
	}
	if payload.Count == 0 && len(payload.Operations) > 0 {
		return len(payload.Operations), nil
	}
	return payload.Count, nil
}
