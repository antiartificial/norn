import { useEffect, useRef, useState, type FormEvent } from 'react'
import { apiFetch, apiSessionVersion } from '../lib/api.ts'
import { FleetDraftRevisionRequest } from './FleetDraftRevisionRequest.tsx'

const uuid=/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
const sha=/^[0-9a-f]{40}$/
type Binding={operationId:string;draftId:string;targetId:string;sourceCommit:string;resultDigest:string}
type Claim={schemaVersion:string;predecessorId:string;draftId:string;successorId:string;targetId:string;sourceCommit:string;sourcePath:string;documentDigest:string;reportedBy:string;recordedAt:string;authorizesPlan:boolean;authorizesApply:boolean;releasesFence:boolean}
type Operation={schemaVersion:string;id:string;targetId:string;action:string;sourceCommit:string}
const fields=['schemaVersion','predecessorId','draftId','successorId','targetId','sourceCommit','sourcePath','documentDigest','reportedBy','recordedAt','authorizesPlan','authorizesApply','releasesFence']
function valid(claim:Claim, op:Operation, binding:Binding, successor:string) {
  return !!claim && typeof claim==='object' && !Array.isArray(claim) && Object.keys(claim).sort().join('\0')===fields.slice().sort().join('\0') &&
    claim.schemaVersion==='norn.fleet-lifecycle-draft-revision/v1' && claim.predecessorId===binding.operationId && claim.draftId===binding.draftId && claim.successorId===successor &&
    claim.targetId===binding.targetId && sha.test(claim.sourceCommit) && claim.sourceCommit!==binding.sourceCommit && claim.sourcePath==='environments/staging/nyc3/cluster.yaml' &&
    claim.documentDigest===binding.resultDigest && typeof claim.reportedBy==='string' && !!claim.reportedBy && typeof claim.recordedAt==='string' && Number.isFinite(Date.parse(claim.recordedAt)) &&
    claim.authorizesPlan===false && claim.authorizesApply===false && claim.releasesFence===false && !!op && op.schemaVersion==='norn.fleet-lifecycle-operation/v1' && op.id===successor &&
    op.targetId===binding.targetId && op.action==='change' && op.sourceCommit===claim.sourceCommit
}
export function FleetDraftRevision({binding,disabled=false,reportAvailable=true,requestAvailable=false,canRequest=false}:{binding:Binding;disabled?:boolean;reportAvailable?:boolean;requestAvailable?:boolean;canRequest?:boolean}) {
  const [successor,setSuccessor]=useState('')
  const [claim,setClaim]=useState<Claim|null>(null)
  const [session,setSession]=useState<number|null>(null)
  const [status,setStatus]=useState('')
  const [busy,setBusy]=useState(false)
  const sequence=useRef(0)
  useEffect(()=>()=>{sequence.current++},[])
  async function open(event:FormEvent) {
    event.preventDefault()
    const id=successor.trim(), current=++sequence.current, issued=apiSessionVersion()
    setClaim(null);setStatus('')
    if (!uuid.test(id) || id===binding.operationId) {setStatus('Enter a different canonical successor operation UUID.');return}
    setBusy(true)
    try {
      const base='/api/v1/fleet/lifecycle/operations/'
      const [report,operation]=await Promise.all([
        apiFetch<Claim>(`${base}${encodeURIComponent(binding.operationId)}/topology-drafts/${encodeURIComponent(binding.draftId)}/successors/${encodeURIComponent(id)}/revision-report`,{cache:'no-store'}),
        apiFetch<Operation>(`${base}${encodeURIComponent(id)}`,{cache:'no-store'})
      ])
      if (!valid(report,operation,binding,id)) throw new Error('Revision binding differs')
      if (current!==sequence.current) return
      if (apiSessionVersion()!==issued) {setStatus('The session changed. Reopen the revision report.');return}
      setSession(issued);setClaim(report);setStatus('Historical revision report read from the authority.')
    } catch {
      if (current===sequence.current && apiSessionVersion()===issued) setStatus('Revision report could not be confirmed. Check the successor ID and authority, then try again.')
    } finally {if (current===sequence.current) setBusy(false)}
  }
  return <section aria-label="Draft revision evidence">
    <h5>Draft revision evidence</h5>
    <p>Open a report for a specific successor change. The verifier reports that the commit contained the exact draft when checked. This historical claim does not establish current protected main or GitHub review.</p>
    <form onSubmit={event=>void open(event)}><label>Successor operation UUID <input value={successor} disabled={busy||disabled} autoComplete="off" onChange={event=>{sequence.current++;setSuccessor(event.currentTarget.value);setClaim(null);setStatus('')}} /></label>{' '}{reportAvailable && <button type="submit" disabled={busy||disabled||!successor.trim()}>{busy?'Opening…':'Open revision report'}</button>}</form>
    {requestAvailable && <FleetDraftRevisionRequest key={`${binding.operationId}:${binding.draftId}:${successor}`} binding={binding} successor={successor.trim()} disabled={disabled||busy} canSubmit={canRequest} />}
    {status && <p role="status">{claim && session!==apiSessionVersion()?'The session changed. Reopen the revision report.':status}</p>}
    {claim && session===apiSessionVersion() && <div><p>Verifier report recorded {claim.recordedAt} by {claim.reportedBy}.</p><p>Successor commit: <code>{claim.sourceCommit}</code><br />Draft document digest: <code>{claim.documentDigest}</code></p><p>This historical report does not approve a plan, authorize an apply, or release a fence.</p></div>}
  </section>
}
