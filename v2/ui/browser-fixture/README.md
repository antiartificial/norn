# Isolated browser retry fixture

This fixture serves the built UI and a deterministic synthetic API from the
same IPv4 loopback authority. It has no proxy or outbound HTTP client. Unknown
`/api/*` requests return `404` and are recorded in `GET /__fixture/state`, so a
missing fixture route cannot fall through to a real Norn API.
Mutating requests with a present `Origin` header must match the fixture's exact
loopback origin, and encoded path traversal is rejected before URL resolution.

The scenarios cover:

- preflight response loss, a later `401`, and terminal same-key replay;
- partial deploy-group acceptance followed by same-parent-key recovery; and
- a running deploy whose first durable-operation poll returns `503` before
  succeeding.
- an opt-in, read-only lifecycle scenario with an initially unknown effect,
  a later terminal observation, and a stale failed controller poll report; and
- an opt-in lifecycle launch fixture that loses the first reply, retains one
  synthetic request despite repeated HTTP deliveries, and withholds readback
  until explicitly confirmed in the fixture; and
- an opt-in marker fixture that accepts a synthetic candidate, returns an
  uncertain response and exposes non-authorizing review evidence on readback;
  its review selection also loses the first response after acceptance.

Use `/apps` for the preflight and deploy scenarios. The synthetic app has
deployments enabled. Use `/platform/releases` for the `core` deploy group.

After source review, build and launch it with:

```sh
pnpm build
pnpm fixture:browser -- --port 0
```

For the lifecycle scenario, add `--scenario lifecycle`, open `/fleet`, and
open operation `01234567-89ab-4cde-8123-456789abcdef`. The first read shows an
unknown outcome; the second returns a synthetic terminal observation, and later
reads show a queued-inspection progress warning with that historical terminal.
The fixture simulates the summary without a full inspection record. It does not
implement lifecycle mutations or contact a provider.

For the lost-reply scenario, use `--scenario lifecycle-pending` and the same
operation ID. After requesting plan launch, reload and reopen the operation to
check that the local warning remains and another launch is disabled. The
fixture's `POST /__fixture/confirm-launch` then exposes the accepted synthetic
request on readback. `GET /__fixture/state` reports HTTP delivery attempts and
accepted synthetic requests separately. This fixture does not contact a
provider or execute a plan.

For the marker scenario, use `--scenario marker`, open `/fleet`, and enter
operation `01234567-89ab-4cde-8123-456789abcdef` and candidate
`11234567-89ab-4cde-8123-456789abcdef`. Record the candidate, reload, restore
the retained identity, and open it. The fixture reports one request attempt and
does not contact a provider or authorize an apply. Prepare the review challenge,
enter review run `42` and select it. After the synthetic lost response, reload,
restore and reopen the candidate, then reopen review status. The retained run is
resolved by readback and `markerSelectionAttempts` remains one. The review
observation is synthetic.

The process prints one JSON line containing its `http://127.0.0.1:<port>` URL.
Use only that printed URL. The fixture rejects any other `Host` authority and
never reads API tokens, credentials, service URLs, or provider configuration
from the environment. Stop it with `Ctrl-C`.

The browser exercise can inspect deterministic counters at
`GET /__fixture/state` or reset them with `POST /__fixture/reset`. The fixture
test itself uses a temporary static directory and an ephemeral loopback port:

```sh
pnpm test:browser-fixture
```
