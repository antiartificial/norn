package config

import "regexp"

var pilotID = regexp.MustCompile(`^[a-z0-9]{8,24}$`)

// IsWorkPilotAuthority binds the GitHub environment to one disposable runner profile.
func (c *Config) IsWorkPilotAuthority() bool {
	return c.IsFleetAuthorityOnly() && c.FleetGitHubConfigPath == "environments/disposable/fleet/nyc3/cluster.yaml" &&
		pilotID.MatchString(c.FleetGitHubPilotRunID) && len(c.GitHubActionsFleetAllowedEnvironments) == 1 &&
		c.GitHubActionsFleetAllowedEnvironments[0] == "work-pilot"
}
