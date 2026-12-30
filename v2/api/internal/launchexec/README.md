# Disposable workload qualification

This path exercises a trusted example in an isolated Linux ARM64 guest.
It does not enable deployments from the review API, Mac app or web client.
The API uses two fixture identities and a private bare repository. The
GitHub URL is a local mirror key. The harness never checks out a remote.

Use a fresh guest with containerd, nerdctl, CNI, no host mounts, no forwarded
application ports, no credentials, and outbound access blocked. Destroy the
guest after the run, including on failure. Use only a guest dedicated to this
test. Running the test requires administrative access inside that guest.

## Prepare the artifacts

From v2/api on the build machine, create a private temporary directory and
set LAB to its absolute path. Collect current guest inventory in
$LAB/inventory.json using the guest's free filesystem bytes, available RAM
in bytes and UTC observation time. The JSON fields are FreeBytes,
FreeMemoryBytes and ObservedAt (RFC3339). A sample older than two minutes
requires a fresh observation. Use a new output directory on every run.

```sh
NORN_LAB_AUTHORIZE=disposable-guest NORN_LAB_EXPORT="$LAB/data" \
  go test -count=1 -v -run '^TestGuidedExportLab$' .
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -tags launchlab -c \
  -o "$LAB/data/probe" ./internal/launchexec
```

The export checks the embedded source against the pinned Git blob, builds
a static binary offline, creates an OCI archive, reloads the approval and
preflight records, rechecks the plan, and tests replay of the accepted
operation. Protect the resulting directory as trusted local build output.
The artifact and its metadata must travel together over the authenticated
local guest channel. Do not use downloaded bundles.

## Verify the rollout

Transfer only the data directory into a new private guest directory.
Run the following there as the guest administrator.

```sh
NORN_LAB_AUTHORIZE=disposable-guest ./probe -test.v -test.run '^TestDisposableRollout$'
```

Check for a verified baseline and two rollbacks to that exact revision
after worker and route faults. The router is recreated from disk between
faults. The healthy retry must serve the candidate and return its revision
from a fresh worker challenge. Endpoint-only and worker-only fixtures must
also pass. A rollback that cannot be verified leaves the checkpoint in
attention. Inspect the retained baseline and pending operation before
attempting recovery. Never treat a queue acceptance as a verified rollout.

## Exercise the shared executor with both clients

Use the same isolation and artifact export described above, in a fresh
guest. This mode is limited to the combined orders fixture. It requires
a loopback development controller, NORN_LAUNCH_CONFIG and a private
absolute NORN_LOCAL_EXECUTOR_DIR. Fleet authority and read-only modes
cannot enable it. A successful rehearsal alone never starts a container.

Build from v2/api with the following command.

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o "$LAB/executor" ./cmd/norn-local-executor
```

Copy the executor to the guest. In a private guest directory, save
combined.tar and candidate.tar as the corresponding Revision from each
JSON file followed by .tar. Run the executor as the guest lab user with
permission to operate nerdctl, passing -dir with that directory and
-fail-canary-once with the candidate revision. Forward its executor.sock
over SSH to executor.sock in a fresh mode 0700 host controller directory.
Copy combined.json and candidate.json into that host directory.

Set NORN_LOCAL_EXECUTOR_DIR to the host directory. Start the test server
from v2/api in its own terminal.

```sh
NORN_LAB_AUTHORIZE=disposable-guest go test -tags launchlab -count=1 -timeout 15m -run '^TestSharedLocalLab$' -v .
```

The harness creates the two reviews, approval fixtures and expiring grants.
Keep session.json private. It contains an ephemeral bearer. Each grant
file is named after the review ID with a .json extension, mode 0600.
It pins reviewId, digest, revision, artifact, requester, target, baseline
and expiresAt. The requester file holds the matching operator alias without
a newline. Never reuse this directory across users or guests.

1. Set NORN_LAB_SESSION to the absolute session.json path and VITE_API_URL
   to its url field. In v2/ui run
   `NORN_LAB_RETRY=0 pnpm exec vitest run launch-lab/shared.test.jsx`.
2. In NornUI run the NornUI scheme's
   `-only-testing:NornUITests/NornClientTests/testSharedLocalExecutor`
   with xcodebuild test, TEST_RUNNER_NORN_LAB_SESSION set to the same path
   and TEST_RUNNER_NORN_LAB_VERIFY=0. Check for one rolled-back attempt
   despite replaying the request. Restart the daemon with the same directory.
3. Repeat the web command with NORN_LAB_RETRY=1. Restart again and repeat
   the Mac test with TEST_RUNNER_NORN_LAB_VERIFY=1.
4. Check /healthz through the Unix socket after each step. Compare its
   revision with the expected active revision and inspect the guest's
   norn-lab-shared namespace for exactly one worker and one endpoint.
   On interruption, refresh the saved review before confirming recovery.
   Replay an uncertain request with its original key.
5. Create an empty done file in the host controller directory, close the
   forward, and destroy the disposable guest.

## Interrupt a candidate during verification

For the interruption variant, pause after step 2. Run the same opt-in web
test with NORN_LAB_RETRY=crash. In the disposable guest only, watch new
orders.events.jsonl records. Terminate the dedicated executor process with
SIGKILL when the new candidate reaches verifying. Restart it in the same
directory with the same fault configuration. A previously consumed canary
fault must stay consumed.

The saved review should show attention and offer only recovery. A fresh
/healthz probe must return the baseline revision. The pending pair may
still be running until explicit recovery. This fixture has no external
effects. Real workers would need fencing before processing shared work.

* Run the Mac test with TEST_RUNNER_NORN_LAB_VERIFY=interrupted. Check
  that reopening reads the incomplete history without deploying.
* Run the web test with NORN_LAB_RETRY=recover. Confirm the baseline
  remains active and only its two containers remain. The newest event
  should be rolled-back with reason interrupted_attempt.
* Create an empty drop-next-reply file in the private controller directory.
  The launchlab test server consumes it once, after accepting the next
  deployment request, and closes the connection before replying. Run the
  web test with NORN_LAB_RETRY=lost and check the server recorded HTTP 200.
* Restart the executor. Use TEST_RUNNER_NORN_LAB_VERIFY=1 together with
  TEST_RUNNER_NORN_LAB_INTERRUPTED=1, then NORN_LAB_RETRY=reopen on web.
  Check for three candidate starts in total, two separate rollbacks and
  one verified candidate. Neither refresh nor reopening should add starts.
  Finish with steps 4 and 5 above.

The latest 32 revision events are historical. Use current action flags to
decide what can be confirmed. A past verifying event can remain visible
while the executor waits for recovery.

## Verify worker exclusivity

In the shared guest, readiness probes can succeed for both workers. Real
fixture work uses a separate command. During the interruption above, run
the following inside the guest for each exact worker name listed by
`nerdctl --namespace norn-lab-shared ps`.

```sh
sudo nerdctl --namespace norn-lab-shared exec "$worker" /workload work
```

Only the baseline may return its revision while verification is pending.
The interrupted candidate must exit unsuccessfully. After promotion only
the new worker may succeed. The worker holds a shared lock for the entire
simulated action. The executor transfers the owner under an exclusive
lock after recording verification and before retiring the old pair.
For a timeout drill, hold a shared lock on fence/lock for 30 seconds
before a first deployment. The 25-second guest deadline should put the
attempt on hold. Release the lock, reconcile and check only one start.

This fence covers the cooperative fixture on a single guest. External
queues, databases and multiple hosts need their own enforcement at the
point of work. A successful container health check cannot prove that.

## Opt-in recovery in the disposable guest

Manual recovery remains the default. To enable automatic cleanup for this
lab only, launch the guest executor with -auto-repair and start the
development controller with NORN_LOCAL_AUTO_REPAIR=1. Use both settings
for the automatic acknowledgement drill.

On startup and every five seconds, the guest inspects the durable checkpoint.
It may roll back a pending candidate or finish retiring a previous pair.
It never launches a replacement. Three consecutive failures pause the
loop until restart. Inspect the guest log and reconcile explicitly if
the checkpoint remains on hold.

After an uncertain deployment response, the controller checks the saved
guest result for up to 90 seconds. Only the original operation, matching
revision and still-valid grant can resolve its dispatch. If the controller
itself stops or that window closes, reopen the review and check the
current status. Manual acknowledgement may still be needed.

Repeat the interruption drill with the flags above. Before restarting,
verify that the baseline alone can perform work. After restart, wait for
rolled-back status without submitting recovery. Confirm one remaining
pair and two candidate starts including the failed canary. Only then
confirm retry. In a separate fresh run, kill the executor just after the
candidate verified event. On restart, check that the committed candidate
retains the route, owns work, and the old pair is retired. In both cases
compare container inventory and /healthz with the reported revision.

## Offline lifecycle scenarios

Run `./scripts/offline-rehearsal` and `./scripts/local-lifecycle-rehearsal`
from the repository root with a warm Go cache and race detector support.
The second command starts disposable child processes on random IPv4 loopback
ports. No guest credentials or container daemon are needed.

* Normal checks TLS readiness, checkpointed canary rollback and retry, simulated
  topology change and ordered process cleanup.
* Interrupted kills and restarts the runner, toggles simulated database
  readiness, exercises scale recovery and resumes a cleanup checkpoint.
* Unattended advances a synthetic owner-absence clock and checks that cleanup
  rejects live management and duplicate backend observations.

The processes represent roles, not VMs. Database readiness, backend inventories,
routes and the clock are fixtures. These tests do not arm a retirement service,
grant access, or qualify a live deployment. The separate guest test above
requires its own disposable environment.
