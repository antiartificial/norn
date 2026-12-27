package handler

import (
	"norn/v2/api/config"
	"testing"
)

func TestWorkPilotExternalAdmission(t *testing.T) {
	const repo = "antiartificial/norn-fleet"
	const workflow = repo + "/.github/workflows/apply.yml@"
	const sha = "ab1234567890abcdef1234567890abcdef123456"
	cfg := config.Config{
		FleetAuthorityOnly: true, Environment: "staging", FleetGitHubPilotRunID: "pilot2612261645",
		FleetGitHubEnvironment: "staging", FleetGitHubRepository: repo, FleetGitHubConfigPath: "environments/disposable/fleet/nyc3/cluster.yaml",
		ExternalFleetAdmissionApp: "hello-norn-mysql", ExternalFleetAdmissionNamespace: "norn-pilot-pilot2612261645",
		GitHubActionsAllowedRefs: []string{"refs/heads/main"}, GitHubActionsAllowedEvents: []string{"workflow_dispatch", "workflow_run"},
		GitHubActionsFleetAllowedRepository: repo + "@1344250967@3674118", GitHubActionsFleetAllowedEnvironments: []string{"work-pilot"},
		GitHubActionsFleetAllowedIntents: []string{"apply", "recover"}, GitHubActionsFleetAllowedWorkflowRefs: []string{workflow + sha},
	}
	c := githubActionsClaims{Repository: repo, RepositoryID: "1344250967", RepositoryOwnerID: "3674118", Environment: "work-pilot", Ref: "refs/heads/main", RefProtected: "true", EventName: "workflow_dispatch", WorkflowRef: workflow + "refs/heads/main", WorkflowSHA: sha, SHA: sha, RunAttempt: "1"}
	r := githubActionsExchangeRequest{Scope: ScopeFleetExternalAdmission, App: "hello-norn-mysql", Environment: "staging", Intent: "apply"}
	h := Handler{cfg: &cfg}
	if ci, err := h.authorizeGitHubActionsClaims(&c, r); err != nil || ci.GitHubEnvironment != "work-pilot" {
		t.Fatalf("pilot admission: %v", err)
	}
	for _, mutate := range []func(*githubActionsClaims, *githubActionsExchangeRequest, *config.Config){
		func(c *githubActionsClaims, _ *githubActionsExchangeRequest, _ *config.Config) {
			c.Environment = "work-staging"
		},
		func(c *githubActionsClaims, _ *githubActionsExchangeRequest, _ *config.Config) { c.SHA = "other" },
		func(c *githubActionsClaims, _ *githubActionsExchangeRequest, _ *config.Config) {
			c.RefProtected = "false"
		},
		func(c *githubActionsClaims, _ *githubActionsExchangeRequest, _ *config.Config) { c.RunAttempt = "2" },
		func(c *githubActionsClaims, _ *githubActionsExchangeRequest, _ *config.Config) { c.RepositoryID = "1" },
		func(c *githubActionsClaims, _ *githubActionsExchangeRequest, _ *config.Config) {
			c.EventName = "workflow_run"
		},
		func(_ *githubActionsClaims, r *githubActionsExchangeRequest, _ *config.Config) { r.App = "other" },
		func(_ *githubActionsClaims, r *githubActionsExchangeRequest, _ *config.Config) { r.Intent = "recover" },
		func(_ *githubActionsClaims, _ *githubActionsExchangeRequest, a *config.Config) {
			a.FleetGitHubPilotRunID = "other"
		},
		func(_ *githubActionsClaims, _ *githubActionsExchangeRequest, a *config.Config) {
			a.ExternalFleetAdmissionNamespace = "other"
		},
	} {
		claim, req, authority := c, r, cfg
		mutate(&claim, &req, &authority)
		if _, err := (&Handler{cfg: &authority}).authorizeGitHubActionsClaims(&claim, req); err == nil {
			t.Fatal("accepted mismatched pilot admission")
		}
	}
}
