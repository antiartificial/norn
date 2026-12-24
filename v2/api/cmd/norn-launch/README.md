# Offline workload review

Run from v2/api against a stable checkout. Only the local directory is scanned.
The source URL, full revision, checks and observations are supplied claims.
No fetch, image build, secret lookup, approval or deployment occurs.

```sh
go run ./cmd/norn-launch ./internal/launchlab/testdata/go-http/repo <<'JSON'
{
  "intent": {
    "name": "demo",
    "source": "https://example.invalid/demo.git",
    "revision": "0123456789abcdef0123456789abcdef01234567",
    "environment": "local"
  },
  "checks": {
    "revision": "0123456789abcdef0123456789abcdef01234567",
    "results": {
      "source": "pass", "build": "pass", "dependencies": "pass",
      "capacity": "pass", "admission": "pass"
    }
  }
}
JSON
```

Expect ready with unknown verification. Omitting checks produces a blocked
report. Exit zero means a report was generated. Read both status fields.
Never send credentials, environment values or secret values. Optional
checks.availableKeys holds only key names. Omitting intent.workloads selects
discovered candidates. Unknown or ambiguous evidence needs review.

The output is a norn.launch/v1 scenario. Only ready plans proceed to evidence
evaluation. Each observation needs name, revision, observedAt (UTC RFC3339),
signal (route for endpoints or canary for workers) and result (pass, fail,
unknown). The freshness window is five minutes. Supplied evidence cannot
attest to the local tree or authorize a mutation.

The proposed InfraSpec is disabled. The existing clone path expects a Git
branch, so the plan's commit identifier must be resolved through a separate
immutable checkout before any future deployment integration. Do not enable
the generated draft directly. The UI component uses injected callbacks and
has no live route. Run ../scripts/test-offline-launch to exercise the CLI,
local fixtures and component together.
