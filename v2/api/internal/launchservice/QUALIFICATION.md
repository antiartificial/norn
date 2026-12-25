# Guided launch qualification and release gates

## What an operator can do today

Open Apps and select a recent review, or start a repository review. Confirm
the environment, pinned revision, workloads and readiness checks. Request
approval when the plan is ready. A different administrator opens the
approval inbox, inspects the exact plan and records a decision. The requester
can then submit the approved plan for a local dry run.

The web and Mac clients show saved simulation results. The disposable guest
test separately runs trusted containers. The clients cannot promote an
arbitrary repository into that guest or a shared environment. Only the
guest test executes a candidate. An approval never changes that boundary.

## Recovery decisions

| Observation | First action | Evidence required to proceed |
| --- | --- | --- |
| Disconnected or response lost | Reopen the same review and refresh status. Reuse the saved retry key for an uncertain action. | Exact review, digest and operation agree. |
| Approval missing | Check the requester and environment before requesting approval. | A pending receipt belongs to the requester. |
| Pending decision | Wait for the independent reviewer or cancel if the plan is obsolete. | A decision names the reviewed digest. |
| Readiness changed | Resolve capacity, dependency or key-name checks and review the plan again. | Fresh evidence passes the policy check. |
| Worker canary or route fails | Compare candidate and active revisions in the saved attempt. | The previous revision passes its checks before a rollback is recorded. |
| Interrupted promotion | Recover from the saved checkpoint under the app lease. | The previous route and worker are verified and the pending target is cleared. |
| Rollback fails | Stop submitting new attempts. Inspect the previous target and repair its failing dependency. | Recovery verifies the previous target and finishes cleanup. |
| Baseline missing | Establish a healthy baseline in the isolated lab. | A verified revision exists before attempting rollback. |
| Unreadable state or audit | Preserve evidence, repair storage and inspect the matching records. | The checkpoint and event trail agree. Do not delete records to bypass the hold. |

The guest retains the latest 512 structured events per app. Export evidence
before destroying the guest if it must be retained. The API review history
and individual rehearsal timelines are separate views, each limited to 100
entries. A saved result has an observation time and cannot establish current
service health.

## Local qualification

Run the API suite and launch package race tests from v2/api. Run the web
tests and build from v2/ui, with NORN_OFFLINE_LAUNCH set to an absolute
path to a local build of the Go cmd/norn-launch binary. Run the NornUITests
target on macOS. Follow the [isolated guest procedure](../launchexec/README.md)
for real endpoint and worker checks. Include the process-exit test between
the canary and route failures. Retain the baseline, failed candidate and
successful retry revision IDs with the test result.

## Gates before a shared rollout

1. Decide who can authorize execution and bind that separate decision to
   the exact review, artifact digest, target and expiry. Recheck on dispatch.
2. Connect a durable executor and shared operation store. Verify lease
   fencing, restart reconciliation, secret delivery, artifact provenance,
   cleanup, retention and restore across multiple controllers.
3. Add an explicit execution capability to the clients. Keep simulation
   results separate from live deployment evidence. Show the current target,
   last heartbeat, safe next action and escalation owner.
4. With separate authorization, qualify one staging workload with a baseline,
   injected failure, rollback, interrupted controller and healthy retry.
   Verify observed traffic and worker results independently.
5. Expand gradually only after the operator and rollback owner accept the
   evidence. Keep a stop switch, a tested restoration path and an audit
   export available throughout the rollout.
