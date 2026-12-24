# Guided workload review

The control server registers the optional review routes only when
`NORN_LAUNCH_CONFIG` points to an operator-owned JSON file. Use private
directories outside the checkout. Use this only on a single local server.
The default installation has no launch storage or source permissions.

```json
{
  "stateDir": "/absolute/private/launch-state",
  "evidenceDir": "/absolute/private/launch-evidence",
  "operators": {
    "managed-token:example-token-id": "operator",
    "managed-token:example-admin-id": "reviewer"
  },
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

## Local decisions

The operators map contains non-secret token identifiers (never token values)
or Cloudflare Access subjects prefixed with `cloudflare-access:`. Use one
stable, unique lowercase operator ID per human across all credentials. Only
grant access to operators permitted to read every source in this server's
allowlist. The map grants no API scopes. Rotate access by updating the
configuration and restarting the server. Use an isolated state root per
trust domain and never reassign an operator ID.

For the local environment, request approval for a ready immutable review.
A different configured administrator retrieves the requested review by ID,
inspects the planned revision and digest, then approves or rejects it. The
original requester may then submit a dry run. The server rechecks the
original source, exact plan and current evidence at each forward transition.
A new review requires a new decision. Replays use the same Idempotency-Key.

The persisted operation is an offline rehearsal of the preflight request.
No job is sent to a live pipeline. The Go integration test feeds the saved
request through the pipeline preflight boundary with an in-memory test store.
