"""Disposable local OpenTofu marker candidate with a real pinned-TLS authority reader.

The authority, state and provider absence are fixtures. This does not apply the
marker plan, establish containment or authorize a live effect.
"""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys

from external_removal_local_marker_preparation import prepare
from external_removal_plan_read_client import PlanReadClient
from external_removal_marker_review_client import MarkerReviewClient
from external_removal_marker_review_publication import publish
from lifecycle_plan_handoff import install_plain_candidate

mode, root_arg, tofu_arg, *args = sys.argv[1:]
root = Path(root_arg)
tofu = str(Path(tofu_arg).resolve())
env = {'PATH': '/usr/bin:/bin', 'HOME': str(root), 'TF_IN_AUTOMATION': '1', 'TF_INPUT': '0'}

def run(*arguments):
    return subprocess.run([tofu, *arguments], cwd=root, env=env, check=True, capture_output=True, timeout=60).stdout

if mode == 'setup':
    lineage = args[0]
    (root/'main.tf').write_text('resource "terraform_data" "fleet_contract" { input = "fixture" }\n'
        'output "marker" { value = terraform_data.fleet_contract.id }\n' + ''.join(
            'variable "'+name+'" {\n type = set(string)\n default = []\n}\n' for name in
            ('first_boot_peer_route_nodes','first_boot_peer_route_wait_nodes','first_boot_peer_route_wait_v2_nodes')))
    assert json.loads(run('version','-json'))['terraform_version'] == '1.10.6'
    run('init','-backend=false','-input=false','-no-color')
    run('apply','-auto-approve','-input=false','-no-color')
    path = root/'terraform.tfstate'
    state = json.loads(path.read_bytes())
    state['lineage'] = lineage
    state['serial'] = 2
    path.write_text(json.dumps(state))
    print(hashlib.sha256(path.read_bytes()).hexdigest())
elif mode == 'check':
    origin, ca, ca_sha, token, verifier_token, operation_id, candidate_id = args
    reader = PlanReadClient(origin=origin, ca_file=Path(ca), ca_sha256=ca_sha, token_file=Path(token))
    operation = reader.operation(operation_id)
    target_record = reader.target(operation['targetId'])
    target = {key:target_record[key] for key in ('targetId','provider','providerAccount','stateBackend')}
    raw = (root/'terraform.tfstate').read_bytes()
    state = json.loads(raw)
    marker_id = state['resources'][0]['instances'][0]['attributes']['id']
    outputs = {name:{'value':value['value'],'type':value['type'],'sensitive':value.get('sensitive',False)}
               for name,value in state['outputs'].items()}
    def make_plan():
        run('plan','-destroy','-input=false','-no-color','-out=marker.plan')
        return (root/'marker.plan').read_bytes()
    def render(binary, _):
        assert binary == (root/'marker.plan').read_bytes()
        return run('show','-json','marker.plan')
    retained=[]
    arguments = dict(enabled=True,candidate_id=candidate_id,previous_operation_id=operation_id,
        expected_target=target,source_commit=operation['sourceCommit'],reader=reader,
        read_backend=lambda _:(raw,'v2'),verify_source=lambda _:True,create_plan=make_plan,
        render_plan=render,expected_marker_id=marker_id,expected_outputs=outputs,
        retain_plan=lambda binary,review:retained.append((binary,review)))
    class ObservingReader:
        def __init__(self): self.operations=[]; self.targets=[]; self.requests=[]
        def operation(self, identity):
            result=reader.operation(identity); self.operations.append(result); return result
        def target(self, identity):
            result=reader.target(identity); self.targets.append(result); return result
        def marker_request(self, op, candidate):
            result=reader.marker_request(op,candidate); self.requests.append(result); return result
    observing=ObservingReader()
    try:
        receipt = prepare(**{**arguments,'reader':observing})
    except ValueError:
        for name,values in [('operation',observing.operations),('target',observing.targets),('request',observing.requests)]:
            if len(values)>1:
                print(name+' changed keys: '+','.join(k for k in set(values[0]) | set(values[-1]) if values[0].get(k)!=values[-1].get(k)),file=sys.stderr)
        raise
    assert receipt['candidateId'] == candidate_id and len(retained) == 1
    assert receipt['authorizesApply'] is False and receipt['releasesFence'] is False
    class ChangedRequest:
        def __init__(self): self.calls = 0
        def operation(self, identity): return reader.operation(identity)
        def target(self, identity): return reader.target(identity)
        def marker_request(self, op, candidate):
            self.calls += 1
            result = reader.marker_request(op,candidate)
            if self.calls > 1: result['requestedBy'] = 'changed'
            return result
    retained.clear()
    try:
        prepare(**{**arguments,'reader':ChangedRequest()})
    except ValueError as error:
        assert 'changed during' in str(error)
    else:
        raise AssertionError('changed marker request was accepted')
    assert not retained and (root/'terraform.tfstate').read_bytes() == raw
    artifacts=root/'artifacts';artifacts.mkdir(mode=0o700)
    markers=root/'publication-markers';markers.mkdir(mode=0o700)
    binary=make_plan()
    install_plain_candidate(root=artifacts,operation_id=candidate_id,plan_binary=binary)
    authority=MarkerReviewClient(operation_id=operation_id,candidate_id=candidate_id,reader=reader,
        origin=origin,ca_file=Path(ca),ca_sha256=ca_sha,token_file=Path(verifier_token),marker_dir=markers)
    published=publish(enabled=True,authority=authority,candidate_id=candidate_id,previous_operation_id=operation_id,
        expected_target=target,source_commit=operation['sourceCommit'],reader=reader,read_backend=lambda _:(raw,'v2'),
        verify_source=lambda _:True,render_plan=render,expected_marker_id=marker_id,expected_outputs=outputs,artifact_root=artifacts)
    assert published['candidateId']==candidate_id and published['evidence']['planSha256']==hashlib.sha256(binary).hexdigest()
    assert published['authorizesApply'] is False and published['releasesFence'] is False
    replacement=MarkerReviewClient(operation_id=operation_id,candidate_id=candidate_id,reader=reader,
        origin=origin,ca_file=Path(ca),ca_sha256=ca_sha,token_file=Path(verifier_token),marker_dir=markers)
    assert replacement.recover()==published
    assert (root/'terraform.tfstate').read_bytes()==raw
else:
    raise ValueError('unknown qualification mode')
