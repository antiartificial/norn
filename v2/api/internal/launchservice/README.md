# Guided workload review

The control server registers the optional review routes only when
`NORN_LAUNCH_CONFIG` points to an operator-owned JSON file. Use private
directories outside the checkout. Use this only on a single local server.
The default installation has no launch storage or source permissions.

```json
{
  "stateDir": "/absolute/private/launch-state",
  "evidenceDir": "/absolute/private/launch-evidence",
  "sources": {
    "https://github.com/example/orders.git": "/absolute/private/orders-mirror.git"
  }
}
```

Source keys are exact GitHub repository URLs. Each value is a trusted bare
mirror or the same HTTPS URL for unauthenticated Git access. No user-supplied
filesystem path, credential, arbitrary host or build command is accepted.
Mirror refresh is the operator's responsibility. Source review never runs a
build. The build readiness check covers Dockerfile presence only. The
[operator evidence format](../launchevidence/README.md) describes admission,
dependency and capacity checks. Missing or expired records block readiness.

Open Apps → Create app → From repository. Choose a branch or full SHA.
Review the resolved commit, select discovered workloads and map Dockerfiles.
A single InfraSpec supports one build. For distinct images use separate app
names and select one build group per review. Saving a review does not create
an active application. Resume with the review ID using the same authenticated
identity. Requests require a non-legacy managed operator or Cloudflare
identity with API write scope for creation and API read scope for retrieval.
App-specific credentials cannot manage repository reviews.

Use a dedicated directory for immutable review records. They persist across
restarts. Keep access restricted to the server account and plan retention
before enabling this in a shared environment.
