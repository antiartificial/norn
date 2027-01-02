#!/bin/bash
set -euo pipefail
mapfile -t intent </etc/norn-lima/intent
[[ ${#intent[@]} == 10 && "${intent[0]}" == norn-lima-v1 ]]
[[ "$GITHUB_REPOSITORY" == antiartificial/norn && "$GITHUB_REPOSITORY" == "${intent[1]}" ]]
[[ "$GITHUB_EVENT_NAME" == push && "$GITHUB_REF" == refs/heads/master && "$GITHUB_REF_PROTECTED" == true ]]
[[ "$GITHUB_WORKFLOW_REF" == antiartificial/norn/.github/workflows/lima-canary.yml@refs/heads/master ]]
[[ "$GITHUB_WORKFLOW_REF" == "${intent[2]}" && "$GITHUB_SHA" == "${intent[3]}" && "$GITHUB_WORKFLOW_SHA" == "$GITHUB_SHA" ]]
[[ "$GITHUB_RUN_ID" == "${intent[4]}" && "$GITHUB_RUN_ATTEMPT" == 1 && "${intent[5]}" == 1 ]]
[[ "$RUNNER_NAME" == "norn-lima-$GITHUB_RUN_ID" && "$RUNNER_NAME" == "${intent[6]}" ]]
[[ "$GITHUB_JOB" == deploy && "${intent[7]}" =~ ^lima-[0-9a-f]{12}$ ]]
[[ "$(sha256sum /etc/norn-lima/ca.pem | cut -d' ' -f1)" == "${intent[8]}" ]]
[[ "${intent[9]}" =~ ^ghcr\.io/antiartificial/norn-lima-canary@sha256:[0-9a-f]{64}$ ]]
