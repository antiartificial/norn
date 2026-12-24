# Offline readiness evidence mapping

`Evaluate` consumes the frozen `launchcontract` types for `norn.launch/v1`.
It performs no I/O, builds, admission calls, secret reads or mutations. A ready
report is neither deployment approval nor runtime verification. Route/canary
observations and verified/failed/unknown verification belong to a separate evaluator.

Existing evidence sources (read-only integration; none invoked here):

- `pipeline/preflight.go`: terminal preflight evidence records `commitSha` and
  source identity. Successful source preparation/inspection can support `source`;
  completed build/test evidence can support `build`. Queued, running, deferred,
  canceled or absent steps cannot count as pass. Backend-neutral preflight is
  source-only and explicitly excludes build/test and production admission.
- `pipeline/preflight.go`, `checkDeclaredSecrets`: lists key names and checks
  declared requirements. Populate `AvailableKeys` with names only, never values.
- `pipeline/admission.go`: source/connector and production policy checks support
  `admission`. Artifact-bound production preflight also verifies registry digest,
  signature and vulnerability policy. Legacy preflight skips artifact admission;
  its success alone cannot establish full production admission.
- `handler/production_admission.go`: production substrate admission uses readiness
  checks for scheduler, discovery, database and durable audit. Its blocker list
  selects explicit failures and is cached for five seconds. An empty blocker list
  alone is insufficient here: adapters must establish every applicable check
  passed, including checks missing or unknown in the source report.
- `capacity` and `dependencies` need explicit, revision-associated evidence from
  existing read-only resource and dependency assessments. Neither source-only
  preflight nor an accepted operation proves these. Leave unknown when unavailable.

Contract gaps and local validation policy:

- Checks have no timestamps, producer identity, environment, plan digest, workload
  coverage or evidence references. The evaluator can check revision equality but
  cannot authenticate evidence, establish freshness or bind other plan changes.
- Plan has no validity flag or version field. Validate scenario version at the
  integration boundary. Here a valid plan has populated name/source/environment,
  a lowercase full SHA, unique named endpoint/worker workloads, no block findings,
  and a validated disabled InfraSpec. Endpoint ports are 1–65535; workers have no port.
  Dockerfile is optional as tagged. The shared parser and validator check schema, then app identity, ports, process names and secret names must agree. Source provenance still requires preflight.
- Secret key grammar is unspecified. This package accepts environment-style key
  names `[A-Za-z_][A-Za-z0-9_]*`; duplicate key names are treated as set membership.
  Unknown result keys are ignored; all five required results must be exact `pass`.
- Plan findings are preserved verbatim and sorted with generated findings by code,
  severity, message and action. Producers must sanitize them before calling.
  Generated findings never echo supplied source, YAML, key strings or result text.
  Empty findings serialize as `[]`. Inputs are never reordered or modified.

Smallest integration: call `Evaluate(plan, checks)` at the offline scenario assembly
boundary and assign the returned report to `Scenario.Readiness`. The caller must
validate version and supply sanitized, complete, revision-bound evidence; it must
not turn readiness into an authorization or replace production admission gates.
