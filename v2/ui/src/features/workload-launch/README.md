# Guided workload launch

Isolated `WorkloadLaunch` export from `index.ts`. No shell registration, network calls,
new dependencies or deployment behavior. Styles use existing Norn theme tokens and
only target `.workload-launch`. All actions use native labeled controls and status
announcements. `scenarios.ts` supplies synthetic offline data, not runtime proof.

## Smallest integration step

Mount `WorkloadLaunch` in an independently owned host with `initialIntent` and three
callbacks. `initialIntent` is read on mount; remount with a new React key to replace
it. An offline harness can use `syntheticScenario()` for analyze/review and an
explicit local acknowledgment callback for approval. Do not present synthetic
results as live evidence.

- `onAnalyze(intent): Promise<Scenario>` discovers workloads and returns its proposed
  selection. Source, name, environment and revision must match the request.
- `onReview(scenario): Promise<Scenario>` receives the current selected intent and
  discovery. Derived plan/check/report/observation evidence is cleared deliberately;
  recompute it through an approved adapter. Returned selection must match exactly.
- `onRequestApproval(scenario): Promise<void>` receives a cloned reviewed snapshot.
  Resolution means the request was acknowledged, never approved or deployed. An
  integration must define idempotent request handling before enabling live requests.

Typed callbacks are the local boundary. A future network adapter must validate
untrusted JSON, normalize nil Go slices to empty lists and ensure secret payloads
contain key names only before invoking this component. No existing API is called.
Exceptions are replaced with a generic retry message to avoid leaking payloads.

Edits invalidate results immediately. Request generation tokens ignore old success
and error responses, including approval acknowledgments. Already started callbacks
cannot be canceled: integrations must bind approval requests to their exact snapshot.
Repeated submissions are locked while pending; an acknowledged request is locked
until a new review or edit. Failed requests can be retried.

## Contract gaps and conservative behavior

`types.ts` mirrors the frozen `v2/api/internal/launchcontract/contract.go` JSON;
string enums are narrowed to the assignment conventions. No Go files were changed.

- No callback transport, approval receipt, cancellation or idempotency contract is
  defined. These are injected host responsibilities, not inferred API endpoints.
- Reports do not define evidence freshness windows. The UI requires the matching
  revision and signal with a parseable UTC timestamp, chooses the latest matching
  observation, and lets a failure win timestamp ties. It does not claim freshness.
- There is no observation evidence identifier, source attestation or signature.
  Verification is a summary of supplied observations, not independent runtime proof.
- Go permits nil slices and arbitrary status/result/kind strings. The future adapter
  must normalize/validate them against the shared conventions.
- Readiness requires all five checks to pass at the current revision, available key
  names, a nonempty specification and selection, a ready report and no blocking
  discovery/plan/readiness findings. Missing evidence never enables approval.
- Verification separately requires a verified report and matching pass observations
  for every selected endpoint (route) and worker (canary). Missing evidence is
  unknown. Readiness cannot establish verification or authorization.

## Local validation

Run from `v2/ui`:

```
pnpm exec vitest run src/features/workload-launch
pnpm exec tsc --noEmit
```

Tests cover offline flow, retries, blocked and empty states, intent mismatch,
duplicate workload names, stale results, submission locking, required checks,
secret-key availability and revision/signal-specific verification. No live calls,
browser layout inspection or infrastructure validation were performed.
