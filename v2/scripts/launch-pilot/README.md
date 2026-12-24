# M4 offline readiness assessment

`assess-readiness` is a local planning aid. It reads one JSON object from disk,
checks synthetic M3 rehearsal evidence, and prints either `READY` or specific
blockers. It has no apply, deployment, network, Fleet, staging, or credential
capability. A ready result still requires separate authorization before any
staging or deployment action.

The input object must contain `rehearsal` and `rollbackRehearsal` M3 response
objects plus `owner`, `rollbackRevision`, `target`, `healthRoute`, and
`workerCanary`. The target must be `staging`. By default, every rehearsal and
observation timestamp must be no more than 900 seconds old.

Run a human-readable assessment:

```sh
v2/scripts/launch-pilot/assess-readiness ./local-m4-evidence.json
```

Emit JSON for another local planning tool or choose a shorter freshness window:

```sh
v2/scripts/launch-pilot/assess-readiness --json --max-age-seconds 300 ./local-m4-evidence.json
```

Run the local unit tests:

```sh
python3 -m unittest discover -s v2/scripts/launch-pilot -p 'test_*.py'
```
