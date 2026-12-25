# Toy fleet probe

The probe tests application placement and continuity against one external PostgreSQL
database. It neither manages that database nor promotes replicas.

Build from this directory:

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o toy-probe .
docker build --platform linux/amd64 -t norn-toy-probe:local .
```

Run with `DATABASE_URL` for a local lab, or `DATABASE_URL_FILE` pointing to a
Nomad allocation secret file. Set exactly one. Use a dedicated lab database
and role. Startup creates only `toy_fleet` and
`toy_fleet.toy_writes`; pass `-init-db=false` if they were already provisioned and
the application role has only table access. The process uses at most two database
connections, with a three-second database deadline per HTTP operation.

```sh
./toy-probe -listen :18080
```

The API returns the serving `node_id`, `alloc_id`, and `hostname`. Set `NODE_ID`
and `NOMAD_ALLOC_ID`; node identity falls back to `NOMAD_NODE_ID` or the hostname.
No database endpoint, username, password, or underlying database error is returned.

For a controlled lab, `TOY_PROBE_TOKEN_FILE` optionally points to a private
file containing a 32–256 character token made of letters, digits, `_`, or `-`.
When set, every endpoint requires `Authorization: Bearer <token>`. The observer
uses the same setting and sends the token only over HTTPS or to a loopback IP.
The probe also requires TLS or a literal loopback IP listener when token
authentication is enabled.
For direct TLS, provide both `-tls-cert-file` and `-tls-key-file` to the probe;
the observer can use `-ca-file` to verify a private CA. This is a lab
authentication check. Existing deployments without these settings retain their
prior behavior.

| Request | Result |
| --- | --- |
| `GET /health` | 200 after a database ping; 503 when unreachable. This does not test writer permissions. |
| `POST /write` with `{"id":"run:0001"}` | 201 after committing a new row, or 200 with `duplicate:true` for an existing ID. |
| `GET /read?id=run:0001` | 200 with the original row and writer identity; 404 if absent. |

IDs are 1-128 characters: an initial letter/digit, followed by letters, digits,
periods, underscores, colons, or hyphens. Retrying an uncertain write must reuse
the same ID. Acknowledgments retain the original writer and creation time even
if a different node handles the retry.

Run the observer against the same application ingress throughout a failure test:

```sh
./toy-probe observe -url http://127.0.0.1:18080 \
  -duration 2m -interval 500ms -timeout 4s -recovery 30s \
  -output traffic.jsonl
```

The output file must not already exist. It is created with mode 0600. Each request
records its timestamp, latency, status, serving identity, and returned row. Every
run uses a random ID prefix. An uncertain write is retried with the same ID before
advancing. After traffic ends, a final audit reads every acknowledged ID and
compares its creation time and original writer. Recovery retries are bounded by
the recovery budget plus at most one request timeout. Ctrl-C writes an incomplete
summary and returns nonzero.

The final JSONL record has `type:"summary"`. `passed:true` means at least one
write was acknowledged, every acknowledged row was verified, and no write remains
uncertain. Transient request failures remain recorded even if the audit passes.
`longest_cycle_outage_ms` is a sampled upper bound that includes polling delays
and final recovery/audit time; use request timestamps for a failure window tied
to a specific fault. Placement and rescheduling claims also require Nomad node
and allocation evidence.

Run HTTP and observer behavior tests with `go test -race ./...`. To include the
real PostgreSQL round trip, provide `TOY_PROBE_TEST_DATABASE_URL` using the dedicated
lab secret environment. The integration test creates the lab schema/table if
absent and removes only its own uniquely named test row.
