FROM ubuntu@sha256:d66b366dac61b575bee2aef07e9c26e8070096fbe84a3d4d3eb0da069b5d76db
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    ca-certificates curl jq openssh-client libicu-dev libssl-dev libkrb5-3 libunwind8 zlib1g liblttng-ust1t64 \
    && rm -rf /var/lib/apt/lists/*
COPY runner.tgz /tmp/runner.tgz
RUN echo 'baebf204307bac6193480852732f0aba2ae97b6c5597c244f4d5558390147c40  /tmp/runner.tgz' | sha256sum -c - \
    && mkdir /etc/norn-lima && rm /tmp/runner.tgz
ADD runner.tgz /opt/runner/
COPY --chmod=0555 gate.sh start.sh /opt/
ENV ACTIONS_RUNNER_HOOK_JOB_STARTED=/opt/gate.sh HOME=/run/job
USER 1000:1000
ENTRYPOINT ["/opt/start.sh"]
