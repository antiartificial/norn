# Lima release runner

Build the Linux x64 runner in a clean temporary directory containing only Dockerfile, start.sh, gate.sh and the official actions-runner-linux-x64-2.338.2.tar.gz as runner.tgz. The Dockerfile verifies the archive checksum before extraction. Build with docker build --platform linux/amd64. Check the runtime version without network access and confirm a missing intent prevents startup. Do not attach a Docker socket, checkout, home directory or host credentials.

The workflow stays disabled unless explicitly enabled. The build requires independent approval in lima-release. The effect job uses the existing staging OIDC environment required by the Norn verifier, with a separate audience, TLS CA digest and a pinned loopback endpoint. Never supply shared staging routes or deployment secrets. The public image must be readable by all guests and have verified signatures, SLSA provenance and SPDX evidence. An offline build or locally issued bootstrap token cannot substitute for this.

## Admission

Keep the owner trust file separate from untrusted job inputs. On a trusted supervisor, use an independently pinned allowed_signers file for principal lima-owner. Verify an owner-signed intent with namespace norn-lima-release. The signed bytes are ten newline-terminated ASCII lines in order.

1. norn-lima-v1
2. antiartificial/norn
3. antiartificial/norn/.github/workflows/lima-canary.yml@refs/heads/master
4. Protected source SHA
5. Run ID
6. Attempt 1
7. norn-lima- followed by the run ID
8. Disposable audience
9. Lowercase SHA-256 of the loopback CA
10. Full digest-qualified Lima image reference

Run python3 verify-run.py DIRECTORY against the trusted directory containing intent, intent.sig, allowed_signers and ca.pem. It reads GitHub state without registering a runner. A passing result expires with any job, review, commit or configuration change. Verify the exact signed image is anonymously readable and the pinned TLS proxy routes exclusively to the disposable control plane.

Only a trusted supervisor may issue just-in-time registration for that queued job. Use a fresh isolated Linux sandbox, restrict egress, and make the four files root-owned and read-only under /etc/norn-lima. Supply JIT configuration via stdin once. Run as UID 1000, drop all capabilities, use a read-only root, no new privileges, private temporary storage and an empty executable tmpfs at /run/job. Never expose runner registration to a public PR job. Destroy the sandbox and check registration removal on every exit. No auto-registration, release, promotion or merge occurs through these preflight scripts.
