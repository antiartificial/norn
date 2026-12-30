# Offline operator preflight

From `v2/api`:

```sh
GOCACHE=/tmp/norn-preflight-go-cache GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test ./cmd/norn-preflight
GOCACHE=/tmp/norn-preflight-go-cache GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go run ./cmd/norn-preflight -evidence cmd/norn-preflight/testdata/complete.json -at 2026-12-30T12:00:00Z
```

Supply an explicit JSON file; no environment configuration or services are read.
The example contains only synthetic evidence. `-at` selects a replay time;
otherwise evaluation uses the current UTC clock. Exit 0 means fixture consistency,
1 means blockers, and 2 means invalid input or an I/O error. Live authorization
is always false. This is not a verifier of real infrastructure or evidence authenticity.

Schema version 1 requires `mode: synthetic`, a nonempty `binding` with `run`,
`candidate`, and `target`, and exactly one proof for each of: identity, budget,
runtime, dns_oidc, db, enrollment, routes, callback, recovery, retirement.
Every proof requires the identical binding, `status: pass`, a nonempty synthetic
`evidence` reference, and RFC3339 `observed_at` and `expires_at` timestamps.
References are labels only and are never fetched. Proofs must not be future-dated,
must be younger than 5 minutes and must not have expired. Unknown fields, duplicate
JSON keys, duplicate areas, additional JSON documents and files over 1 MiB fail.
Do not put credentials or real provider data in fixtures.

The coordinator runs the repository offline rehearsal before and after this change.
No fixture result permits enrollment, publishing routes, callbacks, recovery,
retirement, spending, or any other live action. Domain-specific real-world checks
and hosted validation are outside this command's scope.
