# Local identity rehearsal

`Enroll` checks injected resolution, loopback confinement and verified TLS before
calling a synthetic OIDC verifier. Verified claims must bind the exact host ID,
callback URL, complete method/path set and a future expiry. `Probe` rejects
unenrolled routes, expired or closed sessions and redirects. `Close` revokes the
session, cancels pending probes and closes idle connections. No firewall state is
read or changed.

The verifier and optional in-memory dialer are trusted test dependencies. The
verifier contract includes signature, issuer and audience validation; this package
does not implement OIDC verification or contact an identity provider. Route names
in tests are synthetic fixtures, not a claim of compatibility with production
runner handlers. Callers supply their exact contract. TLS connections are pinned
to the initially resolved loopback address and retain hostname/CA verification.

Run from `v2/api`:

    GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local go test ./internal/labidentity -count=1 -timeout=20s

Tests exchange real TLS records over `net.Pipe`, since the restricted local
sandbox denies listening sockets. This verifies TLS and HTTP behavior, not OS
routing, actual DNS, firewall rules or hosted connectivity. The coordinator owns
before/after `scripts/offline-rehearsal` validation.
