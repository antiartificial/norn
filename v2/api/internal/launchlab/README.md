# Launch qualification fixtures

This package owns offline synthetic inputs and expected `launchcontract.Scenario`
JSON. It does not discover, plan, evaluate readiness, or verify a running service.
Real execution and qualification remain **pending**.

Clock: `2026-12-24T12:00:00Z`. Freshness window: five minutes. Normal observations
are one minute old; the stale observation is five minutes and one second old.
Revisions are synthetic full lowercase 40-hex SHAs, not claims about a Git object.
Source URLs use `example.invalid`; no fetch is expected. Repositories are source
folders, not nested Git checkouts. Images have not been built or pulled. Secret
inputs contain key names only. InfraSpecs explicitly set `deploy: false`.

| Fixture | Readiness | Verification | Stimulus |
| --- | --- | --- | --- |
| go-http | ready | verified | Go HTTP endpoint with route observation |
| python-worker | ready | verified | Python worker with canary observation |
| combined | ready | verified | Explicit API and worker selection |
| missing-secret | blocked | verified | DATABASE_URL absent from available keys |
| ambiguous-repo | blocked | unknown | Two entry points with no workload selection |
| wrong-revision | blocked | unknown | Checks and observation use another SHA |
| failed-canary | ready | failed | Fresh matching worker canary reports fail |
| stale-evidence | ready | unknown | Matching passing observation exceeds window |
| missing-evidence | ready | unknown | Empty observation list |

The missing-secret fixture intentionally separates readiness from verification:
a synthetic matching route observation is present even though launch readiness
is blocked. A verified observation never authorizes launch. Failed-canary likewise
separates preflight readiness from observed failure.

## What current tests prove

- The fixture inventory contains all required scenarios and no accidental extras.
- JSON decodes against the frozen contract with exact lower camel tags, no unknown,
  duplicate, missing required, null, wrongly typed or trailing fields/documents.
  Version is exactly `norn.launch/v1`. Negative decoder tests exercise these rules.
- Arrays are present as lists, names/keys/evidence/findings have stable unique
  ordering, kinds/signals/results match the conventions, check names are complete,
  revisions have the required format, and timestamps use RFC3339 UTC.
- Repository evidence enumerates actual regular files; paths are relative and
  cannot contain traversal or backslashes. Dockerfile references exist.
- Non-ambiguous specs parse with the existing read-only
  `model.ParseInfraSpecDocument` API. App/process/port/secret mappings agree with
  the fixture, and deploy is false. This is parsing and consistency validation,
  not scheduler validation or proof that an image builds.
- Expected statuses equal the explicit table. Focused stimulus assertions pin
  the distinguishing inputs without recomputing evaluator decisions.

These tests do **not** prove discovery accuracy, planner output, policy behavior,
image builds, HTTP serving, canary execution, secret availability, capacity,
admission, network routing or live infrastructure health. The worker's printed
canary message is illustrative source; observations are hand-authored inputs.
Actionable finding text is reviewed content; tests check its presence and shape,
not whether an action resolves a real incident. `ready` implies no approval or
mutation. Missing evidence is never recorded as verified.

## Integration recipe after the four packages merge

1. Add `integration_test.go` here using `package launchlab`. Import the four merged
   implementation packages and `c "norn/v2/api/internal/launchcontract"` as needed.
   Use their actual exported signatures; no speculative sibling imports exist now.
2. Define `TestMergedQualification(t *testing.T)` and call
   `runQualification(t, stages{discover: discoverAdapter, plan: planAdapter,
   readiness: readinessAdapter, verify: verifyAdapter})`.
3. Each adapter calls its real package once. Discovery receives the local repo
   path; planning receives the selected intent and actual discovery; readiness
   receives the actual plan and synthetic checks; verification receives the actual
   plan, observations, fixed clock and five-minute window. Adapt arguments only;
   do not return expected JSON or reproduce evaluator logic in adapters.
4. Run `go test -mod=readonly ./internal/launchlab/...` from `v2/api`.
   The harness calls all four stages once per scenario and compares the entire
   resulting Scenario to the stored expectation. Resolve contract gaps explicitly
   before changing goldens; never regenerate them silently to match an evaluator.

No integration test is skipped or presented as passing today: the adapter runner
has no caller until this wiring lands. The smallest next step is that one test
file with four thin adapters, after API and expectation reconciliation.

## Frozen-contract gaps for handoff

- The contract supplies data types, but no package names, function signatures,
  errors or clock-injection API. The harness callback signatures are local adapter
  seams, not claimed implementation APIs.
- Finding codes/text and ordering rules are not enumerated by the Go contract.
  Dotted codes and exact messages in these goldens are proposed fixture expectations
  requiring reconciliation with the merged implementations.
- Discovery has no explicit selection/ambiguity field. These fixtures represent
  ambiguity as empty workloads plus a blocking finding; combined selection is
  carried in Intent. A real discoverer may report both candidates before selection.
- Checks have no timestamp/provenance. Freshness can only be tested for observations;
  synthetic check values cannot prove build/capacity/dependency/admission results.
- Missing/wrong/stale observation precedence, exact freshness-boundary inclusivity,
  future timestamps and duplicate observation precedence are unspecified. These
  fixtures avoid the exact boundary and mixed contradictory observations.
- Verification is modeled independently from readiness; wrong revision is unknown,
  not failed, here. Confirm these semantics at integration.
- InfraSpec serialization/canonicalization and build mapping for multiple
  Dockerfiles are unspecified. Stored YAML is a parseable process-level expectation,
  not a deployable combined-image build recipe. Exact YAML comparison in the runner
  makes formatting differences visible rather than silently normalizing them.

## Local checks

```sh
cd v2/api
go test -mod=readonly ./internal/launchlab/...
go test -mod=readonly ./internal/launchlab -run 'TestStrictDecoding|TestScenarioStimuli' -count=1
```

Use `GOPROXY=off GOSUMDB=off` for offline checks when dependencies are cached.
