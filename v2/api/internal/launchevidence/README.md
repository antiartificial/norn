# Offline launch evidence

`Collect` inspects a clean Git snapshot at the plan's full revision. Every
selected workload must name a nonempty, regular, repository-relative
Dockerfile. These inspections supply the `source` and `build` checks without
running repository code or contacting a registry.

The trusted operator evidence directory must be outside that checkout. Put one
record at:

```text
EVIDENCE_DIR/example/qualification/0123456789abcdef0123456789abcdef01234567.json
```

Exact example (key names only; never values):

```json
{
  "version": "norn.launch-readiness-evidence/v1",
  "app": "example",
  "environment": "qualification",
  "revision": "0123456789abcdef0123456789abcdef01234567",
  "observedAt": "2026-12-24T12:00:00Z",
  "targetCapacity": "pass",
  "dependencies": "pass",
  "admission": "pass",
  "availableKeys": ["DATABASE_URL", "SESSION_KEY"]
}
```

The record must be a regular file of at most 64 KiB, contain no unknown JSON
fields, match the path's app/environment/revision, and be no more than five
minutes old. Future timestamps are rejected. Missing, stale, mismatched or
explicitly failed evidence fails closed. The collector does not approve or
execute a launch.
