"""Exercise the revision publisher against a disposable signed authority."""
import json
import os
from pathlib import Path
import subprocess
import sys
from unittest.mock import patch

import external_removal_source
import lifecycle_staging_draft_revision_production as production
import lifecycle_staging_draft_revision_controller as controller
import lifecycle_staging_topology_source as source
from external_removal_plan_read_client import PlanReadClient

origin, ca, ca_sha, read_token, verifier_token, repo, root, predecessor, draft, successor, commit, reporter, cli_origin = sys.argv[1:]
checks=[]
def github(_self, method, path, body=None):
    assert (method,path,body)==('GET','/branches/main',None)
    checks.append(commit)
    value={'name':'main','protected':True,'commit':{'sha':commit}}
    _self.retain('https://api.github.com/repos/antiartificial/norn-fleet/branches/main',json.dumps(value).encode())
    return value
def local_source(**kwargs):
    return external_removal_source.verify(**{**kwargs,'owner_uid':os.geteuid()})
root = Path(root)
custody = root / 'revision-custody'
custody.mkdir(mode=0o700)
evidence = root / 'revision-evidence'; evidence.mkdir(mode=0o700)
github_token = root / 'revision-github-token'; github_token.write_bytes(b'synthetic-github-token'); github_token.chmod(0o600)
config={'schemaVersion':'norn.staging-draft-revision-config/v1','sourceRoot':repo,'evidenceRoot':str(evidence),
        'custodyRoot':str(custody),'nornOrigin':origin,'nornCAFile':ca,'nornCASHA256':ca_sha,
        'nornReadTokenFile':read_token,'revisionTokenFile':verifier_token,'revisionReporter':reporter,
        'githubReadTokenFile':str(github_token)}
config_path=root/'revision-config.json'; config_path.write_text(json.dumps(config)); config_path.chmod(0o600)
with patch.object(production.GitHub,'_request',github), patch.object(source,'verify_source',side_effect=local_source):
    service=controller.build(enabled=True,config_file=config_path)
    first=service['poll']()
    assert first['confirmed']==1 and first['unconfirmed']==0 and first['authorizesApply'] is False
    service['report']('poll_completed')
    poll=PlanReadClient(origin=origin,ca_file=Path(ca),ca_sha256=ca_sha,token_file=Path(read_token))._read(controller.POLL)
    assert poll['report']['status']=='poll_completed' and poll['readiness']=='not_checked' and poll['authorizesApply'] is False
    assert checks == [commit,commit]
    result=production.build(config_path,enabled=True)(predecessor_id=predecessor,draft_id=draft,successor_id=successor)
    second=service['poll']()
    assert second['confirmed']==0 and second['unconfirmed']==0
assert result['predecessorId'] == predecessor and result['successorId'] == successor
assert result['reportedBy'] == reporter and result['sourceCommit'] == commit
assert result['authorizesPlan'] is False and result['authorizesApply'] is False and result['releasesFence'] is False
assert checks == [commit, commit]
cli = os.environ.get('NORN_TEST_CLI_BIN')
if cli:
    env = {**os.environ, 'NORN_TOKEN':Path(read_token).read_text()}
    env.pop('NORN_API_TOKEN',None)
    result = subprocess.run([cli,'--api',cli_origin,'fleet','draft-revision',predecessor,draft,successor],
                            env=env,check=True,capture_output=True,text=True,timeout=30)
    assert commit in result.stdout and 'historical verifier claim' in result.stdout
    assert 'does not establish current protected main or GitHub review' in result.stdout
    poll_result = subprocess.run([cli,'--api',cli_origin,'fleet','draft-revision-poll'], env=env,check=True,capture_output=True,text=True,timeout=30)
    assert 'full scan completed' in poll_result.stdout and 'does not establish current verifier liveness' in poll_result.stdout
    print('CLI reopened and checked the signed revision report and successor')
print('signed revision claim reopened after lost POST response; protected-main responses synthetic')
