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

## Local recovery rehearsal

After dry-run submission, use the web review's local rehearsal controls.
The macOS client can read the latest result. Run a healthy baseline first,
then try a second commit for the same operator, app and repository.
A failed route, failed worker canary or expired observation must preserve the
previous verified checkpoint. Interrupting a rehearsal leaves a pending marker.
The next run recovers the prior checkpoint before evaluating a new result.

The laboratory exercises disposable HTTP and worker probes. It does not run
the Git repository, build an image, provision services, route customer traffic
or restore a running deployment. The reported active revision belongs only
to the local journal. Every observation is for the local simulation.

Run the following from v2/api with Go and Git installed.

```sh
go test -count=1 -run '^TestGuided' .
go test -race ./internal/launch...
```

The end-to-end test creates two commits in a temporary local mirror. It makes
authenticated test requests through a fresh router for each transition,
checks isolation and retries, verifies a mixed service and worker, interrupts
the candidate, exercises failure and recovery, then verifies the candidate.
Use a new private lab directory for each independent rehearsal series.

## Recover an interrupted review

Use GET /api/v1/launch/reviews to find up to 100 recent reviews for the
current operator, newest first. This index never grants another operator's
access, including when the caller is an administrator. Resume older reviews
directly by ID. A draft has no approval receipt. An unavailable record needs
investigation before any retry.

Read the pinned plan and current status before sending a new action. If a
reply was lost, reuse the exact request and original idempotency key. Compare
the returned review ID and digest to the open plan. An earlier replay can
return the original receipt, so reload current status before continuing.
The original requester can cancel pending or approved work by posting the
cancel action with the review digest and a new key. Cancellation is final
for that review and does not roll back an existing operation. Once rehearsed,
inspect the operation ID and latest rehearsal before considering a new run.

## Find reviews and decisions

With guided-launch-v1 enabled, Apps shows the current operator's recent
reviews. A review can exist before the application has ever been deployed.
Select a row to resume its exact plan. If the service cannot confirm its
status, restore connectivity and check again before changing anything.

GET /api/v1/launch/inbox is for independent administrators. It returns
pending work from other configured operators only. Open the pinned plan,
inspect its revision, workload selection and findings, then approve or reject.
A different token mapped to the same human cannot approve their own review.

GET /api/v1/launch/reviews/{id}/history returns the last 100 simulation
results for the rehearsed operation, newest first. The owner or an authorized
administrator can inspect the timeline. Each active revision describes the
local checkpoint at observation time. Check the actual deployment timeline
separately before drawing conclusions about running workloads.

## Diagnose an interrupted simulation

GET /api/v1/launch/reviews/{id}/diagnostics returns the review owner's
latest saved simulation summary. Compare revision with activeRevision and
check observedAt before retrying. The summary includes controlled signal
counts and a suggested next action. It omits free-form events, source
contents, workload names and raw errors. An unavailable checkpoint requires
inspection before a new mutation.

A simulation cannot establish current service health. For the separate
container qualification procedure, see [disposable workload qualification](../launchexec/README.md).

See [qualification and recovery decisions](QUALIFICATION.md) for operator guidance and outstanding release gates.
