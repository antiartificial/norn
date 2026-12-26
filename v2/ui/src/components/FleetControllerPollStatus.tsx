import { useQuery } from '@tanstack/react-query'
import { apiAuthority, apiFetch } from '../lib/api.ts'

type Poll = { report:{schemaVersion:string;status:string;reportedBy:string;recordedAt:string;authorizesApply:boolean} | null; recency:string; readiness:string; authorizesApply:boolean }

export function FleetControllerPollStatus() {
  const query = useQuery({queryKey:['fleet','lifecycle-controller-poll',apiAuthority()],retry:false,refetchInterval:15000,
    queryFn:async () => {
      const value=await apiFetch<Poll>('/api/v1/fleet/lifecycle/execution-controller/poll')
      const report=value?.report
      if (value?.report===null && value.recency==='never_recorded' && value.readiness==='not_checked' && value.authorizesApply===false) return null
      if (!report || report.schemaVersion!=='norn.fleet-lifecycle-controller-poll/v1' || !['poll_completed','poll_failed'].includes(report.status) || !report.reportedBy || !report.recordedAt || !Number.isFinite(Date.parse(report.recordedAt)) || report.authorizesApply!==false || !['recent','stale','clock_unconfirmed'].includes(value.recency) || value.readiness!=='not_checked' || value.authorizesApply!==false) throw new Error('Invalid controller poll evidence')
      return value
    }})
  return <section className="panel" aria-label="Lifecycle controller polling">
    <h3>Lifecycle controller polling</h3>
    {query.isError ? <p role="status">Controller polling evidence could not be refreshed. Current status is unknown.</p>
      : query.isPending ? <p role="status">Checking controller polling evidence…</p>
      : query.data===null ? <p role="status">No controller polling report has been recorded.</p>
      : <p role="status">At {query.data.report?.recordedAt}, the authority recorded a controller report: sweep {query.data.report?.status==='poll_completed' ? 'completed' : 'failed'}. The sweep time is not recorded. At readback, report age was {query.data.recency.replaceAll('_',' ')}. This is one historical controller report; service liveness and executor readiness are not established.</p>}
  </section>
}
