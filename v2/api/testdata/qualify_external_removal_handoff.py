"""Run the cross-repository external-removal rehearsal entirely on loopback.

Requires NORN_TEST_STAGE_CONTROLLER_PYTHON and NORN_TEST_STAGE_CONTROLLER_SCRIPTS
to name the qualification Python environment and norn-fleet scripts directory.
The fixture uses synthetic provider, state, GitHub and effect adapters. It does
not connect to DigitalOcean or mutate a real backend. One controller-driven
scenario also builds the existing toy probe and runs it against a separate
database on the disposable loopback PostgreSQL instance.
For debugging, NORN_TEST_QUALIFICATION_FILTER may select a Go test subset;
such a run is not the full qualification.

The opt-in --require-clients mode is intentionally narrower than a general
release qualification: it requires the joined local compositions and all
three actor-bound clients, runs the full default rehearsal selection without a user filter, and
accepts only explicit Go PASS markers for the six client subtests and one shared terminal read.
"""
from __future__ import annotations
import argparse
import os
from pathlib import Path
import queue
import re
import shutil
import socket
import subprocess
import tempfile
import threading
import time
import urllib.request


_CLIENT_SUBTESTS = {
    'CLI': ('cli_lifecycle_actor_retry', 'cli_target_registration_actor_retry'),
    'web': ('web_lifecycle_actor_retry', 'web_target_registration_actor_retry'),
    'macOS': ('macos_lifecycle_actor_retry', 'macos_target_registration_actor_retry'),
}
_CLIENT_TEST_PARENT = 'TestEtcdFleetTargetRoutesEtcd'


def _port():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1',0))
        return sock.getsockname()[1]


def _postgres_16(version):
    return bool(re.search(r'\bPostgreSQL\)?\s+16(?:\.|\s|$)',version))


def _client_requests(environment):
    """Describe optional tests without claiming they actually ran or passed."""
    return {'CLI': environment.get('NORN_TEST_CLI_ACTOR_BINDING') == '1',
            'web': bool(environment.get('NORN_TEST_WEB_NODE')),
            'macOS': bool(environment.get('NORN_TEST_NATIVE_PROJECT'))}


def _require_clients_preflight(joined_compositions, environment):
    """Return strict-mode setup errors before starting the local rehearsal."""
    errors = []
    if not joined_compositions:
        errors.append('--require-clients requires --joined-compositions')
    missing = [name for name, requested in _client_requests(environment).items() if not requested]
    if missing:
        errors.append('--require-clients requires all client requests: '+', '.join(missing))
    if environment.get('NORN_TEST_QUALIFICATION_FILTER'):
        errors.append('--require-clients does not permit NORN_TEST_QUALIFICATION_FILTER')
    return errors


def _required_client_failures(output):
    """Report required client subtests without an explicit Go PASS marker."""
    statuses = {}
    marker = re.compile(r'^\s*--- (PASS|SKIP|FAIL): (\S+)(?:\s|$)')
    for line in output.splitlines():
        match = marker.match(line)
        if match:
            statuses[match.group(2)] = match.group(1)
    failures = []
    for client, subtests in _CLIENT_SUBTESTS.items():
        for subtest in subtests:
            name = f'{_CLIENT_TEST_PARENT}/{subtest}'
            status = statuses.get(name)
            if status != 'PASS':
                failures.append(f'{client} {subtest}: '+('missing result' if status is None else status))
    shared = (_CLIENT_TEST_PARENT+'/python_worker_pinned_tls_and_loopback_broker/'
              'synthetic_refresh-automatic_authority_executor/shared_terminal_readback')
    if statuses.get(shared) != 'PASS':
        failures.append('shared terminal read: '+statuses.get(shared,'missing result'))
    return failures


def _run_streaming(command, *, cwd, env, timeout):
    """Run a command while teeing merged output to the terminal and memory."""
    process = subprocess.Popen(command, cwd=cwd, env=env, stdout=subprocess.PIPE,
                               stderr=subprocess.STDOUT, text=True, bufsize=1)
    events = queue.Queue()

    def read_output():
        try:
            for line in process.stdout:
                events.put(line)
        finally:
            events.put(None)

    threading.Thread(target=read_output, daemon=True).start()
    output = []
    deadline = time.monotonic()+timeout
    try:
        while True:
            remaining = deadline-time.monotonic()
            if remaining <= 0:
                raise queue.Empty
            item = events.get(timeout=remaining)
            if item is None:
                break
            output.append(item)
            print(item, end='', flush=True)
    except queue.Empty:
        process.kill()
        process.wait()
        raise subprocess.TimeoutExpired(command, timeout, output=''.join(output))
    return process.wait(), ''.join(output)


def main(argv=None):
    parser=argparse.ArgumentParser(description='Run the disposable, synthetic local lifecycle authority rehearsal')
    parser.add_argument('--python',default=os.environ.get('NORN_TEST_STAGE_CONTROLLER_PYTHON',''),help='absolute path to the qualification Python')
    parser.add_argument('--fleet-scripts',default=os.environ.get('NORN_TEST_STAGE_CONTROLLER_SCRIPTS',''),help='absolute path to norn-fleet scripts')
    parser.add_argument('--joined-compositions',action='store_true',help='also exercise the default-off verifier, executor and encrypted handoff with synthetic decisions')
    parser.add_argument('--require-clients',action='store_true',help='strict acceptance: require an unfiltered joined run and PASS markers for all CLI, web and macOS client checks')
    args=parser.parse_args(argv)
    if args.require_clients:
        errors = _require_clients_preflight(args.joined_compositions, os.environ)
        if errors:
            parser.error('; '.join(errors))
    python=args.python
    scripts=args.fleet_scripts
    if (not Path(python).is_absolute() or not Path(python).is_file() or not Path(scripts).is_absolute()
            or not (Path(scripts)/'external_removal_stage_controller.py').is_file()):
        raise SystemExit('set absolute qualification Python and norn-fleet scripts paths')
    etcd=shutil.which('etcd')
    postgres=shutil.which('postgres')
    if not etcd or not shutil.which('go') or not shutil.which('initdb') or not postgres or not shutil.which('age') or not shutil.which('age-keygen'):
        raise SystemExit('local etcd, Go, PostgreSQL 16 and age executables are required')
    for tool in (postgres,shutil.which('initdb')):
        version=subprocess.run([tool,'--version'],check=True,capture_output=True,text=True,timeout=15).stdout
        if not _postgres_16(version):
            raise SystemExit('the disposable journal requires PostgreSQL 16; put matching postgres and initdb first on PATH')
    subprocess.run([python,'-c','import psycopg, boto3'],check=True,timeout=15)
    api=Path(__file__).resolve().parent.parent
    client,peer=_port(),_port()
    while peer == client: peer=_port()
    with tempfile.TemporaryDirectory(prefix='norn-local-stage-etcd-') as root:
        probe=Path(root)/'toy-probe'
        subprocess.run(['go','build','-buildvcs=false','-o',str(probe),'.'],cwd=api.parent/'infra/toy-fleet/probe',check=True,timeout=120)
        cli = Path(root)/'norn-cli'
        if os.environ.get('NORN_TEST_CLI_ACTOR_BINDING') == '1':
            subprocess.run(['go','build','-buildvcs=false','-o',str(cli),'.'],cwd=api.parent/'cli',check=True,timeout=120)
        endpoint=f'http://127.0.0.1:{client}'
        process=subprocess.Popen([etcd,'--data-dir',root,'--listen-client-urls',endpoint,
            '--advertise-client-urls',endpoint,'--listen-peer-urls',f'http://127.0.0.1:{peer}',
            '--initial-advertise-peer-urls',f'http://127.0.0.1:{peer}',
            '--initial-cluster',f'default=http://127.0.0.1:{peer}'],stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL)
        try:
            for _ in range(100):
                if process.poll() is not None:raise RuntimeError('local etcd exited before readiness')
                try:
                    urllib.request.urlopen(endpoint+'/health',timeout=.5).read()
                    break
                except Exception:time.sleep(.1)
            else:raise RuntimeError('local etcd did not become ready')
            env={key:value for key,value in os.environ.items() if not key.startswith(('AWS_','DIGITALOCEAN_','DO_','TF_','TOFU_'))}
            env.update(NORN_TEST_ETCD_ENDPOINTS=endpoint,NORN_TEST_REQUIRE_INTEGRATION='1',NORN_TEST_TOY_PROBE_BIN=str(probe),
                       NORN_TEST_STAGE_CONTROLLER_PYTHON=python,NORN_TEST_STAGE_CONTROLLER_SCRIPTS=scripts)
            if os.environ.get('NORN_TEST_CLI_ACTOR_BINDING') == '1': env['NORN_TEST_CLI_BIN'] = str(cli)
            if args.require_clients:
                env['NORN_TEST_SHARED_TERMINAL']='1'
            if args.joined_compositions:
                env.update(NORN_TEST_LIFECYCLE_PRODUCTION_COMPOSITION='1',NORN_TEST_LIFECYCLE_VERIFIER_COMPOSITION='1',
                           NORN_TEST_EXTERNAL_REMOVAL_ENCRYPTED_HANDOFF='1')
            print('Disposable loopback rehearsal; provider, GitHub, effect and containment decisions are synthetic.',flush=True)
            for name, requested in _client_requests(os.environ).items():
                print(f'{name} actor-bound client tests: '+('requested (subject to the test filter).' if requested else 'not requested; they will be skipped.'),flush=True)
            print('The app fixture does not establish live provider or workload readiness.',flush=True)
            default_filter='TestFleetTargetDirectory|TestLifecycleDirectoryPaginatesSignedRequestsAndRejectsTampering|TestReviewedLifecycleFenceBindsReviewAndExcludesOtherWriters|TestLifecycleReservationExcludesOtherWritersAndGenericRelease|TestExternalRemovalStageRequestAndClaim|TestExternalRemovalAdmissionWaitIsHistoricalAndNeverClaims|TestSignedLifecycleReviewsRemainBoundToActionAndPlan|TestLifecycleApprovalChallengeRejectsUnknownResourceActions|TestLifecyclePlanSelectionIsSignedDurableAndConcurrent|TestLifecyclePlanVerificationRequestClaimAndTamper|TestLifecyclePlanLaunchConcurrentDeliveriesShareOneRequest|TestLifecycleTopologyDraftPublisherPinnedTLSJoined|TestEtcdFleetTargetRoutesEtcd'
            if os.environ.get('NORN_TEST_QUALIFICATION_FILTER'):
                print('A test filter is set; this is a partial rehearsal.',flush=True)
            output = []
            for package in ('./etcdstore', '.'):
                print(f'Running {package} qualification tests...',flush=True)
                selection = os.environ.get('NORN_TEST_QUALIFICATION_FILTER') or default_filter
                command = ['go','test',package,'-run',selection,'-count=1','-v']
                if args.require_clients:
                    command.append('-timeout=20m')
                    returncode, package_output = _run_streaming(command,cwd=api,env=env,timeout=1230)
                    output.append(package_output)
                else:
                    returncode = subprocess.run(command,cwd=api,env=env,timeout=600).returncode
                if returncode: return returncode
            if args.require_clients:
                failures = _required_client_failures(''.join(output))
                if failures:
                    print('Strict client acceptance failed: '+'; '.join(failures),flush=True)
                    return 1
                print('Strict client acceptance passed: all six client retries and the same-operation terminal read passed.',flush=True)
            else:
                print('Selected suites passed; inspect the test output for skipped cases.',flush=True)
            return 0
        finally:
            process.terminate()
            try:process.wait(timeout=10)
            except subprocess.TimeoutExpired:process.kill();process.wait()


if __name__=='__main__':raise SystemExit(main())
