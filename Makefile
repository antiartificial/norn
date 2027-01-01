SHELL := /bin/bash
.DEFAULT_GOAL := help

RUNTIME_TARGETS := build api cli host-agent ingress-observer ingress-publisher \
	ui doctor dev up up-fed down logs clean consul-dev nomad-dev consul-server nomad-server \
	local-fleet

UNIT_API_PACKAGES := ./auth ./beacon ./capture ./cloudflared ./config ./consul ./contract \
	./cutover ./effect ./engine ./fleet ./fleet/appdelete \
	./fleet/executor ./fleet/fleetcreate ./fleet/lifecycle ./fleet/offline ./fleet/savedplaneffect \
	./fleetdeploy ./githubattestation ./model \
	./observe ./privateattestation ./redpanda ./runtime ./saga ./secrets ./startup ./watch

.PHONY: help $(RUNTIME_TARGETS) test test-store docs docs-build

help:
	@printf '%s\n' \
		'Norn V3: active implementation in v2/' \
		'  make build        Build API, CLI, and host/ingress tools' \
		'  make ui           Build dashboard assets' \
		'  make doctor       Check local runtime prerequisites' \
		'  make test         Run fast pure unit and 500-iteration state-machine property tests (<10s)' \
		'  make test-store   Run real PostgreSQL (shared pgtest) and single-node etcd integration suites' \
		'  make local-fleet  Boot 3-etcd + Nomad + Consul + Traefik + PG + 3-API Compose cluster and run norn-qualify' \
		'  make up           Start the local development runtime' \
		'  make dev          Run the development API in the foreground' \
		'  make docs-build   Build the versioned documentation'

$(RUNTIME_TARGETS):
	+$(MAKE) -C v2 $@

test:
	NORN_TEST_SKIP_STORES=1 go -C v2/api test -short -count=1 $(GOFLAGS) $(UNIT_API_PACKAGES)
	NORN_TEST_SKIP_STORES=1 go -C v2/api test -short -count=1 $(GOFLAGS) . -run 'TestWorkloadStateMachineRandomizedInvariants|TestEtcdOperator|TestEtcdFleetCapabilities|TestFleetAuthority|TestCatalogReadOnly'
	NORN_TEST_SKIP_STORES=1 go -C v2/api test -short -count=1 $(GOFLAGS) ./handler -run 'TestNewFleetGitHubActionsOIDCExchangerReusesJWKCache|TestFleetExecutorGrant|TestOrdinaryOperationReadScopesRetainExistingBehavior|TestLocalCompatibilityOperationReadWithoutPrincipal|TestWorkflowOperationPollViewOmitsReleaseEvidence'
	go -C v2/cli test -short -count=1 $(GOFLAGS) ./cmd -run 'TestResolveDeployInfraSpecYAML'

test-store:
	@set -euo pipefail; \
	ETCD_PID=""; \
	ETCD_DIR=""; \
	cleanup() { \
		if [[ -n "$$ETCD_PID" ]]; then kill "$$ETCD_PID" 2>/dev/null || true; wait "$$ETCD_PID" 2>/dev/null || true; fi; \
		if [[ -n "$$ETCD_DIR" ]]; then rm -rf "$$ETCD_DIR"; fi; \
	}; \
	trap cleanup EXIT; \
	if [[ -z "$${NORN_TEST_ETCD_ENDPOINTS:-}" && -z "$${NORN_TEST_ETCD_TLS_ENDPOINTS:-}" ]]; then \
		command -v etcd >/dev/null 2>&1 || { echo "etcd binary is required for make test-store"; exit 1; }; \
		ETCD_DIR=$$(mktemp -d /tmp/norn-etcd-store.XXXXXX); \
		ETCD_PORT=$$((23800 + RANDOM % 1000)); \
		PEER_PORT=$$(($$ETCD_PORT + 1)); \
		etcd --name norn-test --data-dir "$$ETCD_DIR" \
			--listen-client-urls "http://127.0.0.1:$$ETCD_PORT" \
			--advertise-client-urls "http://127.0.0.1:$$ETCD_PORT" \
			--listen-peer-urls "http://127.0.0.1:$$PEER_PORT" \
			--initial-advertise-peer-urls "http://127.0.0.1:$$PEER_PORT" \
			--initial-cluster "norn-test=http://127.0.0.1:$$PEER_PORT" \
			>"$$ETCD_DIR/etcd.log" 2>&1 & \
		ETCD_PID=$$!; \
		for _ in $$(seq 1 50); do \
			if curl -fsS "http://127.0.0.1:$$ETCD_PORT/health" >/dev/null 2>&1; then break; fi; \
			sleep 0.1; \
		done; \
		export NORN_TEST_ETCD_ENDPOINTS="http://127.0.0.1:$$ETCD_PORT"; \
	fi; \
	NORN_TEST_REQUIRE_INTEGRATION=1 go -C v2/api test -count=1 $(GOFLAGS) ./store ./etcdstore ./pipeline ./worker ./retention ./startup ./database ./effect/supervisor ./hub ./ingress ./logcollect ./nomad ./storage

docs:
	pnpm --dir docs dev

docs-build:
	pnpm --dir docs build
