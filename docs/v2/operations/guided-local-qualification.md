# Guided launch on a disposable guest

Use this checklist for the shared executor in `guided_local_lab_test.go`,
`launch-lab/shared.test.jsx` and the macOS `testSharedLocalExecutor` test.
The lab uses temporary identities, synthetic evidence and local containers.
It covers one workload. Fleet changes, provider access, persistent host
recovery and production admission need separate qualification.

## Before deploying

1. Confirm the API uses the development profile and environment on loopback.
   Check that only the disposable guest is connected. Keep the executor
   directory private, including the socket, requester file, grants and ledger.
   Never copy the session token into logs or reports.
2. Match the granted orders review to the local environment, requester,
   revision, artifact digest and baseline. The requester asks for approval,
   a different operator approves, then the requester submits the dry run.
   Check for a completed rehearsal and an unexpired grant.
3. Check the active revision, worker health, last check time and repair mode.
   A historical verification can coexist with a current failure. For the
   initial deployment expect idle health. For an existing baseline expect
   healthy. Repair must be enabled or manual.
4. Confirm the intended deployment once. Record the operation ID and watch
   execution history. After promotion verify the active revision against
   the approved artifact and check that only its worker accepts work.

## If execution stops

| Observation | Next step |
|---|---|
| Running | Wait and refresh. Leave the existing attempt in control. |
| Lost reply or closed client | Reopen the same review and read status first. Use **Retry same attempt** only if offered. Stop if history is missing or ambiguous. |
| Clock or inventory hold | Synchronize the disposable guest clock or restore inventory reporting, then refresh. |
| Review required | Recheck the source and evidence. Lab evidence expires after five minutes even if the grant is still valid. Regenerate the fixture and repeat review when needed. |
| Worker unhealthy or health unknown | Inspect the active worker and endpoint. Refresh after restoring service. |
| Repair paused | Inspect executor logs and checkpoint access. Resolve the failure before restarting the disposable executor. Confirm repair resumed and verify ownership. |
| Recovery offered | Review the pending operation. Confirm recovery once and wait for pending and retiring targets to clear. Recovery can remain available after evidence expires. |
| Rolled back | Verify the original revision and sole worker ownership. Review the cause before confirming a new retry. |
| Grant missing, changed or expired | Stop. Obtain a fresh authorized review and grant. Never edit the existing grant to bypass the hold. |

## Qualification and cleanup

For the interruption drill, expect three distinct candidate starts. The failed
canary rolls back first. Interrupted verification rolls back second. The
explicit retry verifies even when the successful response is dropped. Both
clients must show the same active revision and history after reopening.

Check that revoking the grant denies access. End the lab session, verify that
the session file is gone and remove only the disposable guest. Retain the
redacted results and operation IDs.

## Executor version changes

Use a fresh private directory and disposable guest for each rehearsal. The
current reader accepts previous checkpoints. A write can add attempt identity
and retiring targets, which the previous strict reader will reject.

To revert the lab binary, stop new submissions and use the current version
to resolve pending or retiring targets. Verify ownership and save redacted
evidence before tearing down the disposable guest. Start the older version
with its own clean fixture. Never remove fields from a checkpoint or attach
an older reader to a directory written by this version. If recovery cannot
be verified, keep the guest isolated and preserve state for investigation.
