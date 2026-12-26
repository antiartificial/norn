// Package launchnotice classifies guided-launch diagnostics for in-app notices.
package launchnotice

// Classify returns the alert derived from a deployment status and its current
// health and repair observations. Unexpected input is classified as attention.
func Classify(status, health, repair string) string {
	if !validStatus(status) || !validHealth(health) || !validRepair(repair) {
		return "attention"
	}

	switch {
	case health == "unhealthy":
		return "unhealthy"
	case repair == "paused":
		return "repair-paused"
	case status == "attention" || status == "interrupted":
		return "attention"
	case status == "blocked":
		return "blocked"
	case status == "rolled-back":
		return "rollback"
	case health == "unknown" || repair == "unknown":
		return "unavailable"
	case status == "verified" && health == "healthy":
		return "verified"
	default:
		return "none"
	}
}

func validStatus(status string) bool {
	switch status {
	case "ready", "running", "verified", "rolled-back", "blocked", "attention", "interrupted":
		return true
	default:
		return false
	}
}

func validHealth(health string) bool {
	switch health {
	case "healthy", "unhealthy", "unknown", "idle":
		return true
	default:
		return false
	}
}

func validRepair(repair string) bool {
	switch repair {
	case "manual", "enabled", "paused", "unknown":
		return true
	default:
		return false
	}
}
