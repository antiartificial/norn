package handler

import (
	"norn/v2/api/config"
	"testing"
)

func TestWorkReplay(t *testing.T) {
	const prior = "455230c8233f803746c7c938ca292b78e8e66b10"
	const current = "67510a659953d7a7d3b099729dcb177cb0525cb5"
	const base = "acme/norn-fleet/.github/workflows/"
	for _, tc := range []struct {
		name, apply, recover     string
		allowApply, allowRecover bool
	}{
		{"old_process", prior, prior, false, false},
		{"only_apply_refreshed", current, prior, true, false},
		{"only_recovery_refreshed", prior, current, false, true},
		{"both_refreshed", current, current, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &Handler{cfg: &config.Config{
				FleetAuthorityOnly: true, FleetGitHubConfigPath: "environments/disposable/fleet/nyc3/cluster.yaml", FleetGitHubPilotRunID: "pilotfixture",
				GitHubActionsAllowedRefs: []string{"refs/heads/main"}, GitHubActionsAllowedEvents: []string{"workflow_dispatch", "workflow_run"},
				GitHubActionsFleetAllowedRepository: "acme/norn-fleet@101@202", GitHubActionsFleetAllowedEnvironments: []string{"work-pilot"},
				GitHubActionsFleetAllowedIntents:      []string{"apply", "recover"},
				GitHubActionsFleetAllowedWorkflowRefs: []string{base + "apply.yml@" + tc.apply, base + "recover.yml@" + tc.recover},
			}}
			for _, op := range []struct {
				intent, event string
				want          bool
			}{{"apply", "workflow_dispatch", tc.allowApply}, {"recover", "workflow_run", tc.allowRecover}, {"apply", "workflow_run", false}} {
				claims := &githubActionsClaims{Repository: "acme/norn-fleet", RepositoryID: "101", RepositoryOwnerID: "202", Environment: "work-pilot", Ref: "refs/heads/main", RefProtected: "true", EventName: op.event, WorkflowRef: base + op.intent + ".yml@refs/heads/main", WorkflowSHA: current}
				req := githubActionsExchangeRequest{Scope: ScopeFleetOperate, Environment: "staging", Intent: op.intent}
				_, err := h.authorizeGitHubActionsClaims(claims, req)
				if (err == nil) != op.want {
					t.Errorf("%s %s expected allow=%t, err=%v", op.intent, op.event, op.want, err)
				}
				claims.RefProtected = "false"
				if _, err = h.authorizeGitHubActionsClaims(claims, req); err == nil {
					t.Error("unprotected ref accepted")
				}
			}
		})
	}
}
