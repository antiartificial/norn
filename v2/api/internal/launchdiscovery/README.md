# Local repository discovery

`Discover(root string) (c.Discovery, error)` inspects a local directory using only
standard-library file reads. It never runs repository code, installs dependencies,
contacts services, or makes a readiness decision. The contract import alias is `c`.

Results contain sorted workloads, unique sorted candidate environment key names,
relative file paths as evidence, and sorted actionable findings. Empty collections
are non-nil. Invalid roots return an error; incomplete inspection returns blocking
findings alongside the available evidence.

Inspection limits: 4,096 directory entries, 16 nested directories, 256 KiB per file,
and 8 MiB of file content overall. Symlinks are skipped, and opens are confined with
`os.Root`. Environment files, dependency directories and common generated build
folders are excluded. Use a stable local checkout: this is not a filesystem snapshot
and does not defend against an attacker concurrently replacing regular files with
special devices. Repository content is never copied into findings or evidence.

Detection is heuristic: Go, Node and Python manifests/source extensions; common
HTTP server calls and launch commands; worker filenames, worker scripts and queue
consumer calls; literal ports and Dockerfile EXPOSE; literal environment references.
References are candidate requirements, not proof that a key is mandatory or secret.
Optional keys and build references may be included. Dynamic expressions, aliases,
framework conventions and unsupported languages may be missed. Comments and library
code may produce false positives. No source parser or dependency resolution runs.

Each directory with runnable hints becomes an endpoint and/or worker candidate.
Names encode relative directory identity and kind to avoid basename collisions.
Build metadata can be inherited from an ancestor; Dockerfiles are assigned only
when exactly one occurs in the workload directory. Other Dockerfile paths remain
in evidence. Multiple ports are never resolved by guessing. Multi-entrypoint
workloads in one directory and Dockerfiles shared across directories need review.

Contract gaps (frozen `launchcontract/contract.go` remains unchanged):

- Discovery has no structured language, confidence, entrypoint, command, per-workload
  environment requirements, or evidence-to-workload association fields.
- Workload has one port and Dockerfile, with no multi-port or alternative-build model.
- Discovery has no version, source revision, readiness, or verification fields.
  The caller owns `norn.launch/v1`, revision validation and subsequent checks.

Smallest integration step: call `launchdiscovery.Discover(localRoot)` from the
existing offline orchestration boundary, display findings for review, and pass the
returned discovery into its scenario. Do not translate inferred workloads into
successful source/build/capacity/dependencies/admission checks or approval.
