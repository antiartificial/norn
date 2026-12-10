# Whole-fleet terminal contract for staging create

Status: design sketch, 2026-12-10. No live effect is authorized by this
document. The protected staging writer gate remains closed.

## Existing ownership

- The owner signs the reviewed seven-node topology and saved plan in
  norn-fleet. The Linux controller admits that request and owns the one-use
  GitHub runner lifecycle.
- The protected runner writes the Spaces backend and DigitalOcean resources.
  It reports phase evidence to Norn. Its report is not independent release
  authority.
- Norn owns the durable Fleet attempt and reconciliation checkpoint.
- A separate verifier reads GitHub, Norn, Spaces, DigitalOcean, the controller
  receipt, and the PostgreSQL fence before it can release a held generation.

The current `ProtectedApplyPrestate` and `ObservedProtectedApplyPoststate`
each name one `providerTargetId`. The plan-time review receipt requires that
ID. A greenfield seven-node create has no resulting droplet IDs at plan time.
The existing `postchange_verified` checkpoint therefore cannot express this
operation's complete terminal state.

## Considered shapes

1. Change the existing single-target fields into lists. This would make every
   existing one-target reader, canonical digest, and release verifier interpret
   a new shape under the old field names. It also invites partial list
   acceptance when a caller expects one target.
2. Add a distinct whole-fleet prestate, rule, poststate, and terminal digest
   under the same `postchange_verified` phase. Require exactly one terminal
   form on a plan and on its successful checkpoint. The old single-target form
   keeps its semantics. Norn reconstructs and validates the whole-fleet
   terminal intent from its durable plan and the runner observation. The
   independent verifier compares every resulting provider ID and the exact
   Spaces version to its own readback before release.

Select shape 2. The plan and checkpoint remain owned by Norn; the runner
observes but does not authorize the transition. There is one terminal form
per plan, selected by its signed plan shape rather than a runtime flag.

## Proposed fields and validation

`ProtectedFleetApplyPrestate` holds the work account UUID, exact backend
bucket/key/lineage/serial/version/raw SHA, provider inventory digest, and the
owner-approved topology digest. `ProtectedFleetApplyRule` holds a write
transition and exact resulting resource counts by supported provider type.
`ObservedProtectedFleetApplyPoststate` holds the same account/backend
identity, the current provider inventory digest, and sorted unique provider
IDs by type. It contains no provider attributes or secrets.

Norn accepts a successful whole-fleet `postchange_verified` only when the
durable plan has the whole-fleet form, the attempt is exact, the observed
backend descends from the prestate, and every ID list matches the plan's
expected counts. Its terminal digest covers the complete prestate, rule,
poststate, plan ID, attempt ID, source commit, and plan SHA. Norn stores the
poststate and digest in the checkpoint. The independent verifier repeats the
provider and Spaces readback, checks the owner topology and plan binding,
and compares every resulting ID before releasing the PostgreSQL generation.

No single-target checkpoint may satisfy a whole-fleet plan. No whole-fleet
checkpoint may satisfy a single-target plan. An incomplete provider census,
ambiguous Spaces version history, failed GitHub job, or missing Norn terminal
attempt leaves the fence held.

## Implementation boundary

1. Add the new Norn schema, canonical digest, plan validation, checkpoint
   acceptance, and readback with both PostgreSQL and etcd tests.
2. Add norn-fleet plan review and runner observation for the same contract.
   The reviewed topology, plan, backend prestate, and provider counts must
   agree before a runner is admitted.
3. Update the independent protected-apply verifier to require the new
   whole-fleet checkpoint for reconciled create. Exercise release and
   uncertain-outcome readback against a disposable local backend.
4. Audit and fence every remaining state writer, then remove the unconditional
   staging gate in the same reviewed integration change. Prove the Linux
   controller's routine saved-plan profile and Mac recovery handoff separately.

Any deviation from this sketch requires a documented reason and acceptance
before it is treated as an implementation contract.
