# Launch qualification fixtures

The table describes synthetic JSON contract examples. TestQualification also
runs discovery, compilation, readiness and verification against all nine source
folders. It maps the sample observations by signal to discovered workload names.
Both two-Dockerfile repositories block automatic planning. The combined JSON
illustrates a manually selected plan, beyond automatic single-image planning.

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

The command suppresses verification when readiness is blocked. The package
tests also exercise verification separately to distinguish those two decisions.
The CLI accepts supplied evidence for offline review only. No check authenticates
the source revision, builds images, grants approval or modifies infrastructure.

`TestGuidedReviewRegression` runs all nine repository folders through the real
discovery, compiler, readiness and verification packages. It exercises automatic
workload selection, with no explicit workload-to-Dockerfile mappings. The
`combined` and `ambiguous-repo` sources each contain two root Dockerfiles, so
discovery reports `discovery.build.ambiguous`, compilation emits no InfraSpec,
readiness is blocked and verification is unknown. This preserves the current
single-build InfraSpec limitation rather than treating both images as one app.

The negative evidence outcomes are also pinned to the evaluator's current
contract. `wrong-revision` is blocked by `readiness.checks.mismatch`, and its
functional evidence remains unknown with `verification.evidence.revision`.
`stale-evidence` is ready for launch review but verification remains unknown with
`verification.evidence.stale`; its passing observation is one second outside the
five-minute window. Neither outcome is approval to launch.

Run `v2/scripts/test-offline-launch` from the repository root for the full local
test. It builds a Go fixture, checks its loopback route, runs a Python worker
canary and passes the observations through the command. Revision and admission
remain synthetic. The UI tests use the real command with simulated evidence and
an in-memory approval callback. Only the two checked-in fixtures are executed.
The script needs Go, Python 3, and the installed UI dependencies.

## Local checks

```sh
v2/scripts/test-guided-launch-review
cd v2/api
go test -mod=readonly ./internal/launchlab/...
go test -mod=readonly ./internal/launchlab -run 'TestStrictDecoding|TestScenarioStimuli' -count=1
```

Use `GOPROXY=off GOSUMDB=off` for offline checks when dependencies are cached.
