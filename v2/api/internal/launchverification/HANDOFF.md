# Functional verification

Call `launchverification.Verify(plan, observations, now, maxAge)` and assign its
report to `Scenario.Verification`. The caller supplies the clock and freshness
policy. No network access, mutation, dependency additions, or sibling packages
are needed. A verified report is evidence evaluation only, not approval.

## Evidence policy

- Every unique intended workload requires a route (endpoint) or canary (worker)
  observation. Evidence for names outside the plan is ignored.
- Select the latest timestamp for the required signal across revisions. Older
  evidence cannot rescue a newer mismatch, unknown result, or failure. A newer
  pass can supersede an older failure or revision mismatch.
- The freshness interval includes both `now-maxAge` and `now`. A zero maximum age
  accepts only observations exactly at `now`; negative ages and a zero clock are
  invalid. Timestamps must parse as RFC3339 with a zero UTC offset.
- Identical latest results/revisions are duplicates. Different latest results or
  revisions at the same instant conflict. Findings are sorted by code and message,
  independent of input order, and empty findings serialize as `[]`.
- Malformed timestamps, future observations, and wrong signals for an intended
  workload block verification even when usable evidence also exists.
- A fresh latest explicit failure at the intended revision yields `failed`, even
  with conflicting or missing evidence elsewhere. Otherwise any evidence or plan
  problem yields `unknown`; only complete passing evidence yields `verified`.
- Blocked plans are identified by `Plan.Findings` entries with severity `block`.

## Frozen contract gaps

- `Plan` does not carry readiness or `Checks`. This function cannot enforce the
  source, build, capacity, dependencies, and admission checks. The integrator must
  evaluate those separately and preserve blocking findings on the supplied plan.
- The scenario version belongs to `Scenario`, not a Verify argument. The caller
  must validate `norn.launch/v1` at the scenario boundary.
- Observations have no source, environment, run identifier, or provenance field.
  Matching can use only workload name, revision, signal, and timestamp. The caller
  must supply evidence belonging to the intended source and environment.
- No tie-breaker or failure/unknown precedence is defined by the contract. The
  explicit policy above rejects ties with conflicting results or revisions and
  gives a fresh latest intended-revision failure precedence over unknown.

## Validation

Run from `v2/api`, using a writable temporary Go cache when sandboxed:

```sh
GOCACHE=/tmp/norn-launch-verification-go-cache GOPROXY=off GOSUMDB=off go test -mod=readonly ./internal/launchverification/...
GOCACHE=/tmp/norn-launch-verification-go-cache GOPROXY=off GOSUMDB=off go test -mod=readonly ./internal/launchverification/... -run 'TestVerifyEvidence|TestVerifyMixedWorkloads' -count=1
git diff --check
```

Tests cover timestamp boundaries, replacement by newer observations, revision
mismatches, conflicts, input ordering and immutability, partial and mixed workload
results, unsupported values, blocked/empty plans, and empty-list serialization.
