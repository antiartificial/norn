## Offline rehearsal

For Work pilot and lifecycle changes, run `./scripts/offline-rehearsal` on the current checkout first and after relevant edits, before requesting hosted or live validation. Record the tested revision, local changes, outcome and gaps. Add a regression for reproducible incidents. A failure or missing dependency requires investigation. Never use replay to authorize actions, replace required checks, or delay safety recovery or teardown.

Run only on trusted local code. The runner accepts an optional checkout directory and exercises its working files, including uncommitted edits. Use Python 3.11+ and, for Norn, a local Go toolchain with cached modules. These checks use fixtures and are not a security sandbox.

Before using infrastructure, name the unanswered question, why local evidence is insufficient, and the smallest approved observation that can answer it. Reuse applicable evidence. Keep credentials, provider state and workload reachability out of fixture data. A change to the candidate invalidates affected results.
