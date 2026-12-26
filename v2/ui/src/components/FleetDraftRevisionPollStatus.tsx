import { useQuery } from '@tanstack/react-query'
import { apiAuthority, apiFetch } from '../lib/api.ts'

type Poll={report:{schemaVersion:string;status:string;reportedBy:string;recordedAt:string;authorizesPlan:boolean;authorizesApply:boolean;releasesFence:boolean}|null;recency:string;readiness:string;authorizesPlan:boolean;authorizesApply:boolean;releasesFence:boolean}
export function FleetDraftRevisionPollStatus() {
  const query=useQuery({queryKey:['fleet','draft-revision-poll',apiAuthority()],retry:false,refetchInterval:15000,
    queryFn:async()=>{
      const value=await apiFetch<Poll>('/api/v1/fleet/lifecycle/draft-revision-controller/poll',{cache:'no-store'})
      if (!value || value.readiness!=='not_checked' || value.authorizesPlan!==false || value.authorizesApply!==false || value.releasesFence!==false) throw new Error('Invalid draft poll evidence')
      if (value.report===null && value.recency==='never_recorded') return null
      const report=value.report
      if (!report || report.schemaVersion!=='norn.fleet-lifecycle-draft-revision-controller-poll/v1' || !['poll_completed','poll_incomplete','poll_failed'].includes(report.status) || !report.reportedBy || !Number.isFinite(Date.parse(report.recordedAt)) || report.authorizesPlan!==false || report.authorizesApply!==false || report.releasesFence!==false || !['recent','stale','clock_unconfirmed'].includes(value.recency)) throw new Error('Invalid draft poll evidence')
      return value
    }})
  return <section className="panel" aria-label="Draft revision verifier polling">
    <h3>Draft revision verifier polling</h3>
    {query.isError ? <p role="status">Revision polling evidence could not be refreshed. Current status is unknown.</p>
      : query.isPending ? <p role="status">Checking revision polling evidence…</p>
      : query.data===null ? <p role="status">No revision polling report has been recorded.</p>
      : <p role="status">At {query.data.report?.recordedAt}, the authority recorded a revision poll report: {query.data.report?.status==='poll_completed' ? 'a full sweep completed with no unconfirmed items' : query.data.report?.status==='poll_incomplete' ? 'the sweep was partial or one or more items were unconfirmed' : 'the sweep failed'}. The sweep time is not recorded. At readback, report age was {query.data.recency.replaceAll('_',' ')}. This historical report does not establish current verifier liveness or readiness, and does not authorize a plan, apply, or fence release.</p>}
  </section>
}
