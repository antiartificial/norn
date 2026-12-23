# Fleet lifecycle operator flow

See the [delivery plan](operator-lifecycle-delivery-plan.md) for the staged
implementation, local qualification, and external-removal recovery work.

This is a target contract, not a statement that Fleet install, refresh, or
retirement can already be completed from Norn's clients. As of the December
2026 staging rehearsal, the public Fleet surfaces expose capacity planning,
GitHub review and dispatch, attempts, and checkpoints. The work-staging
retirement transaction is a separate protected workflow with its own signed
plan and runner. A UI must not present that workflow as a controller capability
until an end-to-end implementation can execute and verify it.

## Shared operator journey

1. Select a registered environment and request install, refresh, or teardown.
   The request creates a durable, idempotent operation bound to the selected
   authority, environment, action, actor, and source revision. The controller
   validates prerequisites without running provider mutations.
2. Show a retained, immutable plan with the exact resource changes, target
   account, source revision, backend lineage and version, and whether an
   application database is in scope. A no-op and an unavailable plan must be
   visibly different. Fresh provider and state observations must still match
   when execution is admitted.
3. Approve the exact operation and plan digest through the configured protected
   policy. An approval is not transferable to a replacement plan or a
   different environment. Where GitHub requires its own human review, Norn
   shows that pending handoff and links to the exact run; a local approval
   cannot impersonate or bypass it.
4. Show the controller attempt, current phase, heartbeat, reviewed plan,
   checkpoints, and terminal result. Distinguish queued, running, failed,
   uncertain, and verified-complete states. When a checkpoint fails, show an
   actionable, sanitized reason and the next safe action. A dispatch or a
   successful workflow alone is not proof of a usable fleet or complete
   retirement.

Web, macOS, and CLI should consume the same versioned capability and operation
contract, with the server enforcing permissions and binding. Clients may retain
local selection, but reconstruct operation state from the authority. Unsupported
actions must be unavailable with a clear reason rather than simulated.

## Controller requirements

- Store the approved plan and execution journal independently of any one
  runner. Each effect must have a single bounded owner and a durable attempt.
- Keep provider credentials on the protected executor; never return them to a
  client. Bind requests to the target account and immutable source and plan.
- Fail closed on an expired lease, ambiguous provider response, changed state,
  or stale approval. Reconcile against independent evidence before retrying an
  ambiguous effect. Closing a failed attempt does not itself release its fence.
- For teardown, preserve the management authority and explicitly retained
  backups; verify deletion against both state and provider inventory and report
  remaining billable resources separately. Do not infer billing settlement
  from a successful destroy command.
- Make private staging access an explicit admission and validation condition;
  a DNS record or healthy public load balancer is not proof of tailnet-only
  access.

## Offline qualification

Exercise the same operation state machine with synthetic provider and runner
ports: plan and approval binding, stale-state rejection, no-op refresh,
interruption before and after effects, fence ownership, lost responses,
restart, and exact retirement readback. Exercise each client against the same
fixtures, including a missing or expired authority session and actionable
failure. Then use a short-lived staging rehearsal for actual provider, network,
managed database, and workload proof; local fixtures cannot establish those.
