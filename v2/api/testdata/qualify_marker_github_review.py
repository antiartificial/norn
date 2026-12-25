"""Join a signed loopback challenge to synthetic, independently checked GitHub evidence."""
import base64
import json
from datetime import datetime, timezone
from pathlib import Path
import sys
from unittest.mock import patch

from external_removal_plan_read_client import PlanReadClient
import external_removal_marker_github_review as review

origin,ca,ca_sha,token,operation,candidate,*publication=sys.argv[1:]
client=PlanReadClient(origin=origin,ca_file=Path(ca),ca_sha256=ca_sha,token_file=Path(token))
challenge=client.marker_challenge(operation,candidate)
digest=challenge['bindingSha256'];commit='f'*40
repo={'id':7,'full_name':review.REPOSITORY}
run={'id':42,'run_attempt':1,'event':'workflow_dispatch','head_branch':'main','head_sha':commit,'path':review.WORKFLOW,
     'display_title':'marker-review-'+digest,'status':'completed','conclusion':'success','repository':repo,'head_repository':repo,'actor':{'id':8}}
approvals=[{'state':'approved','comment':'marker:'+digest,'user':{'id':9},'environments':[{'id':10,'name':'work-staging'}]}]
content=(Path(review.__file__).resolve().parent.parent/review.WORKFLOW).read_bytes()
workflow={'path':review.WORKFLOW,'encoding':'base64','content':base64.b64encode(content).decode()}
# Only this disposable authority uses a synthetic account and backend.
with patch.object(review,'ACCOUNT','acct'),patch.object(review,'BUCKET','bucket'),patch.object(review,'KEY','state'):
    result=review.validate(challenge=challenge,workflow_commit=commit,repository_id=7,environment_id=10,reviewer_ids=frozenset({9}),
        run_id=42,run=run,approvals=approvals,pending=[],workflow=workflow,observed_at=datetime.now(timezone.utc))
    assert result['operationId']==operation and result['candidateId']==candidate and result['challengeSha256']==digest
    assert result['authorizesApply'] is False and result['releasesFence'] is False
    assert result['requiresFreshStateVerification'] is True and result['requiresFreshContainmentVerification'] is True
    if publication:
        from external_removal_marker_approval_client import MarkerApprovalClient
        from external_removal_marker_approval_controller import ReviewQueue,run_page
        import external_removal_marker_approval_production as production
        from test_external_removal_github_review import Opener
        review_token,root_arg=publication
        root=Path(root_arg);markers=root/'approval-publication-markers';markers.mkdir(mode=0o700)
        github_token=root/'github-read-token';github_token.write_text('synthetic-token');github_token.chmod(0o600)
        run['id']=124
        base='https://api.github.com/repos/'+review.REPOSITORY;run_path='/actions/runs/124'
        opener=Opener({base+run_path:run,base+run_path+'/approvals':approvals,base+run_path+'/pending_deployments':[],
                       base+'/contents/'+review.WORKFLOW+'?ref='+commit:workflow})
        def authority():
            return MarkerApprovalClient(operation_id=operation,candidate_id=candidate,run_id=124,challenge=challenge,reader=client,
                workflow_commit=commit,repository_id=7,environment_id=10,reviewer_ids=frozenset({9}),origin=origin,
                ca_file=Path(ca),ca_sha256=ca_sha,token_file=Path(review_token),marker_dir=markers)
        evidence_root=root/'approval-evidence';evidence_root.mkdir(mode=0o700)
        config={'schemaVersion':'norn.external-removal-marker-approval-verifier-config/v1','nornOrigin':origin,'nornCAFile':ca,
                'nornCASHA256':ca_sha,'nornReadTokenFile':token,'nornReviewTokenFile':review_token,'githubReadTokenFile':str(github_token),
                'evidenceRoot':str(evidence_root),'markerRoot':str(markers),'repositoryId':7,'environmentId':10,'reviewerIds':[9],'workflowCommit':commit}
        config_path=root/'approval-verifier-config';config_path.write_text(json.dumps(config));config_path.chmod(0o600)
        collect=review.collect
        with patch.object(production,'ACCOUNT','acct'),patch.object(production,'BUCKET','bucket'),patch.object(production,'KEY','state'), \
             patch.object(review,'collect',side_effect=lambda **kwargs:collect(**{**kwargs,'opener':opener})):
            verifier=production.build(config_path,enabled=True)
            queue=ReviewQueue(**verifier.queue_config)
            failures=[]
            def checked_verifier(**kwargs):
                try: return verifier(**kwargs)
                except Exception as error:
                    failures.append(type(error).__name__+': '+str(error));raise
            poll=run_page(enabled=True,queue=queue,verify=checked_verifier)
        assert poll['observed']==1 and poll['unconfirmed']==0 and poll['authorizesApply'] is False and poll['releasesFence'] is False,(poll,failures)
        assert queue.page()['items']==[]
        observed=authority().recover()
        retained=list((evidence_root/candidate).glob('*.json'))
        assert len(retained)==6 and observed['evidence']['reviewRunId']==124
        assert observed['authorizesApply'] is False and observed['requiresFreshContainmentVerification'] is True
        assert authority().recover()==observed
