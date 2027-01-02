#!/bin/bash
set -euo pipefail
umask 077
[[ "$(id -u)" != 0 && "$(stat -f -c %T /run/job)" == tmpfs ]]
mkdir /run/job/runner
cd /run/job/runner
[[ -z "$(ls -A)" ]]
cp -a --no-preserve=ownership /opt/runner/. .
if [[ "${1:-}" == --version ]]; then
  exec ./bin/Runner.Listener --version
fi
for file in allowed_signers ca.pem intent.sig intent; do
  path="/etc/norn-lima/$file"
  [[ -f "$path" && ! -L "$path" && ! -w "$path" && "$(stat -c %u "$path")" == 0 ]]
done
ssh-keygen -Y verify -f /etc/norn-lima/allowed_signers -I lima-owner -n norn-lima-release \
  -s /etc/norn-lima/intent.sig </etc/norn-lima/intent
IFS= read -r jit
[[ -n "$jit" ]]
exec ./run.sh --jitconfig "$jit" </dev/null
