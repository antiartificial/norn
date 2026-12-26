"""Publish a protected-source draft to a disposable signed Norn authority."""
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
from unittest.mock import patch

import external_removal_source
import lifecycle_staging_topology_production as production
import lifecycle_staging_topology_controller as controller
import lifecycle_staging_topology_source as source
from external_removal_plan_read_client import PlanReadClient

origin, ca, ca_sha, read_token, verifier_token, repo, proposer, root, operation_id, commit, cli_origin, draft_id = sys.argv[1:]
root=Path(root)
evidence=root/'private-evidence';evidence.mkdir(mode=0o700)
github_token=root/'github-token';github_token.write_bytes(b'synthetic-github-token');github_token.chmod(0o600)
config={'schemaVersion':'norn.staging-topology-draft-config/v1','sourceRoot':repo,
        'proposalExecutable':proposer,'proposalSHA256':hashlib.sha256(Path(proposer).read_bytes()).hexdigest(),
        'evidenceRoot':str(evidence),'nornOrigin':origin,'nornCAFile':ca,'nornCASHA256':ca_sha,
        'nornReadTokenFile':read_token,'githubReadTokenFile':str(github_token)}
config_path=root/'topology-config.json';config_path.write_text(json.dumps(config));config_path.chmod(0o600)
main_available=[False]
def github(_self,method,path,body=None):
    assert (method,path,body)==('GET','/branches/main',None)
    if not main_available[0]:raise ValueError('synthetic source verification failure')
    return {'name':'main','protected':True,'commit':{'sha':commit}}
def local_source(**kwargs):
    return external_removal_source.verify(**{**kwargs,'owner_uid':os.geteuid()})
with patch.object(production.GitHub,'_request',github), patch.object(source,'verify_source',side_effect=local_source):
    run=production.build(config_path,enabled=True,verifier_token_file=Path(verifier_token))
    queue=controller.Queue(origin=origin,ca_file=ca,ca_sha256=ca_sha,token_file=verifier_token)
    service=controller.build(enabled=True,config_file=config_path,verifier_token_file=Path(verifier_token))
    reader=PlanReadClient(origin=origin,ca_file=Path(ca),ca_sha256=ca_sha,token_file=Path(read_token))
    failed=controller.sweep(service['poll'])
    assert failed['status']=='poll_incomplete'
    diagnostic=reader._read('/api/v1/fleet/lifecycle/operations/'+operation_id+'/topology-draft-requests/'+draft_id+'/diagnostic')
    assert diagnostic['code']=='draft_unconfirmed' and diagnostic['authorizesApply'] is False and diagnostic['releasesFence'] is False
    main_available[0]=True
    initial=controller.sweep(service['poll'])
    assert initial['status']=='poll_incomplete'  # The server drops the committed POST response.
    service['report'](initial['status'])
    poll=reader._read(controller.POLL)
    assert poll['report']['status']=='poll_incomplete' and poll['readiness']=='not_checked'
    assert poll['authorizesPlan'] is False and poll['authorizesApply'] is False and poll['releasesFence'] is False
    item=run(operation_id=operation_id,draft_id=draft_id)
    assert item['operationId']==operation_id and item['draftId']==draft_id
    assert item['sourceCommit']==commit and item['targetId']==source.TARGET_ID
    assert item['changes']==[{'field':'desired','before':2,'after':3}]
    assert item['requiresNewCommit'] is True and item['authorizesPlan'] is False
    assert item['authorizesApply'] is False and item['releasesFence'] is False
    assert run(operation_id=operation_id,draft_id=draft_id)==item
    assert queue.page()['items']==[]
    cli=os.environ.get('NORN_TEST_CLI_BIN')
    if cli:
        output=root/'cli-proposal.yaml'
        env={**os.environ,'NORN_TOKEN':Path(read_token).read_text(),'SSL_CERT_FILE':ca}
        env.pop('NORN_API_TOKEN',None)
        result=subprocess.run([cli,'--api',cli_origin,'fleet','topology-draft',operation_id,draft_id,'--output',str(output)],
                              env=env,check=True,capture_output=True,text=True,timeout=30)
        assert 'desired: 2 -> 3' in result.stdout and 'does not verify current protected main' in result.stdout
        assert 'sha256:'+hashlib.sha256(output.read_bytes()).hexdigest()==item['resultDigest']
        assert output.stat().st_mode&0o777==0o600
        print('CLI reopened the signed report and exported its verified proposal')
print('real authority draft committed, lost response recovered via signed readback; one POST')
