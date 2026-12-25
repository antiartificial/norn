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
