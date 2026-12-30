# Fleet operator lifecycle delivery plan

This plan extends the [operator lifecycle contract](operator-lifecycle-flow.md).
The existing Fleet API, protected workflows, and runner-attempt records provide
parts of the journey, but do not yet provide one supported install, refresh,
and teardown controller through every client. The management authority and its
database are outside the staging Fleet being managed.

## Operator actions

An operator selects a registered environment and an action. Install creates a
new Fleet; change proposes an explicit topology or configuration change;
refresh observes and reconciles state without making provider changes; teardown
retires the reviewed Fleet. The interface must also support inspecting an
existing operation, retrying only a proven safe step, and reconciling an
ambiguous or externally removed resource. These recovery actions are distinct
from starting a new install or repeating a provider effect.

Each action follows the same journey: request a plan, review the exact account,
environment, resource and database changes, approve that plan through its
protected policy, then observe the attempt through a verified terminal result.
A lost connection must permit reopening the same operation. A failed or
uncertain step must show the reason and safe next action. In particular, a
successful workflow, an approved plan, and confirmed infrastructure are
different states. Human review required by GitHub remains a separate handoff.

## Delivery milestones

1. **Authority and operation contract.** Add a versioned, capability-gated
   lifecycle operation for registered environments and supported actions.
   Bind the action, actor, environment, authority, source revision, backend,
   and idempotency key. Persist plan, approval, attempts, checkpoints, and
   recovery status independently of a runner. Expose unsupported actions as
   unavailable rather than presenting simulated controls. The server enforces
   authorization; clients never receive provider credentials.
2. **Review and approval.** Retain a plan with exact resource addresses and
   identities, creates/updates/deletes, database scope, provider account,
   state lineage and serial, and immutable digest. Show no-op, unknown, and
   failed plans distinctly. Bind approval to that plan and invalidate it on
   changed state, source, account, or scope. Show the exact protected GitHub
   approval link and its status where it is required.
3. **Controller and executor.** Admit the approved action to one bounded
   executor with a durable attempt, lease and writer fence. Report phases,
   heartbeats and sanitized actionable failures. A restart or lost response
   first reconciles provider and state evidence; it must not blindly replay an
   ambiguous effect. Teardown preserves the management authority, its database,
   state history, and selected backups. Deleting an application release must
   not implicitly restore or roll back application data.
4. **Web, macOS and CLI.** Implement the same action availability, plan
   contents, approval handoff, operation identity and outcome in all three
   clients using the shared contract. The macOS app must reconnect to a
   persisted operation after relaunch. All clients distinguish an older
   attempt's checkpoint from current evidence, and explain whether action is
   needed from the operator or an external protected reviewer.
5. **Local qualification and brief provider rehearsal.** Run the same
   controller and client contracts locally with synthetic credentials, fake
   provider ports and a disposable database/workload. Test install, no-op
   refresh, topology change, teardown, rejected stale approvals, provider
   disagreement, interruption before and after an effect, executor replacement,
   expired credentials, and restart from durable state. Exercise the private
   access policy and a small PostgreSQL-backed app as fixtures. Then run a
   short-lived DigitalOcean rehearsal to prove actual provider, network,
   tailnet, managed database and workload behavior, followed by verified
   retirement and a separate billing review.

## State reconciliation after external removal

The December 2026 staging cleanup removed the identified provider resources
directly after the normal retirement preflight encountered conflicting provider
inventory. A refresh-only plan can describe the missing provider objects, but
the state has not yet been reconciled. This is not a successful protected
controller teardown.

Build a separate state-only recovery action for this situation. Bind its
authorization to the prior immutable state snapshot, exact absent provider
identities, source overlay, plan digest, state lineage and serial, and writer
fence. Independently validate that the saved refresh-only plan contains only
the expected missing-resource drift and derived output changes, with no
provider effects or unrelated drift. Journal before applying it once, then
verify the new state and provider inventory. Handle local-only markers through
a separately reviewed no-provider operation. Preserve the old state versions
and record that removal was external. Never treat this as proof that the
normal protected destroy path succeeded.

## Completion evidence

Completion requires runnable offline tests and client evidence for the shared
operation contract, plus a later live rehearsal proving the provider and private
network boundaries. Record the exact inputs, approval handoffs, timings,
recovery and teardown results in a concise operator runbook. Provider absence,
state reconciliation, remaining billable items, and final billing settlement
are separate claims. Do not promote the staging application or declare a
production deployment complete merely because the staging Fleet was created.
