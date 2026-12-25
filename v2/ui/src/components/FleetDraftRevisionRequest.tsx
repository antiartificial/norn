import { useEffect, useRef, useState } from 'react'
import { apiAuthority, apiFetch, apiSessionVersion } from '../lib/api.ts'
import { clearDurableIntent, durableIntent, retainedDurableIntents, type DurableIntent } from '../lib/durableIntent.ts'

const uuid=/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
type Binding={operationId:string;draftId:string;targetId:string;sourceCommit:string;resultDigest:string}
type Operation={schemaVersion:string;id:string;targetId:string;action:string;phase:string;revision:number;sourceCommit:string}
type Request={schemaVersion:string;predecessorId:string;draftId:string;successorId:string;targetId:string;sourceCommit:string;documentDigest:string;requestedBy:string;requestedAt:string;authorizesPlan:boolean;authorizesApply:boolean;releasesFence:boolean}
const fields=['schemaVersion','predecessorId','draftId','successorId','targetId','sourceCommit','documentDigest','requestedBy','requestedAt','authorizesPlan','authorizesApply','releasesFence']
function validRequest(value:Request,binding:Binding,successor:Operation) {
  return !!value && typeof value==='object' && !Array.isArray(value) && Object.keys(value).sort().join('\0')===fields.slice().sort().join('\0') &&
    value.schemaVersion==='norn.fleet-lifecycle-draft-revision-request/v1' && value.predecessorId===binding.operationId && value.draftId===binding.draftId &&
    value.successorId===successor.id && value.targetId===binding.targetId && value.sourceCommit===successor.sourceCommit && value.documentDigest===binding.resultDigest &&
    typeof value.requestedBy==='string' && !!value.requestedBy && typeof value.requestedAt==='string' && Number.isFinite(Date.parse(value.requestedAt)) &&
    value.authorizesPlan===false && value.authorizesApply===false && value.releasesFence===false
}
function validSuccessor(value:Operation,binding:Binding,id:string) {
  return !!value && value.schemaVersion==='norn.fleet-lifecycle-operation/v1' && value.id===id && value.targetId===binding.targetId && value.action==='change' &&
    typeof value.sourceCommit==='string' && /^[0-9a-f]{40}$/.test(value.sourceCommit) && value.sourceCommit!==binding.sourceCommit
}
export function FleetDraftRevisionRequest({binding,successor,disabled,canSubmit}:{binding:Binding;successor:string;disabled:boolean;canSubmit:boolean}) {
  const [busy,setBusy]=useState(false),[status,setStatus]=useState('')
  const sequence=useRef(0)
  useEffect(()=>{sequence.current++;setBusy(false);setStatus('');return ()=>{sequence.current++}},[successor])
  const base=`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(binding.operationId)}/topology-drafts/${encodeURIComponent(binding.draftId)}/successors/${encodeURIComponent(successor)}/revision-request`
  const scope=`${apiAuthority()}:fleet-draft-revision-request:${binding.operationId}:${binding.draftId}:${successor}`
  const retained=retainedDurableIntents(scope).some(item=>item.scope===scope)
  async function run(submit:boolean) {
    if (disabled || busy || (submit && !canSubmit)) return
    const session=apiSessionVersion(), authority=apiAuthority(), issued=++sequence.current
    const localScope=`${authority}:fleet-draft-revision-request:${binding.operationId}:${binding.draftId}:${successor}`
    const current=()=>issued===sequence.current && apiSessionVersion()===session && apiAuthority()===authority
    setStatus('')
    if (!uuid.test(successor) || successor===binding.operationId) {setStatus('Enter a different canonical successor operation UUID.');return}
    setBusy(true)
    let sent=false
    let intent:DurableIntent|null=null
    let accepted:Request|null=null
    try {
      const operation=await apiFetch<Operation>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(successor)}`,{cache:'no-store'})
      if (!validSuccessor(operation,binding,successor) || !current()) throw new Error('Successor unconfirmed')
      if (submit) {
        if (operation.phase!=='requested' || operation.revision!==1) throw new Error('Successor is not eligible')
        const actor=await apiFetch<{schemaVersion:string;actorSha256:string;authorizesApply:boolean}>('/api/v1/fleet/lifecycle/request-actor',{cache:'no-store'})
        if (actor.schemaVersion!=='norn.fleet-lifecycle-request-actor/v1' || !/^[0-9a-f]{64}$/.test(actor.actorSha256) || actor.authorizesApply!==false || !current()) throw new Error('Actor unconfirmed')
        const input={targetId:binding.targetId,sourceCommit:operation.sourceCommit,documentDigest:binding.resultDigest}
        const retainedIntent=durableIntent(localScope,input,actor.actorSha256)
        intent=retainedIntent
        if (retainedIntent.persistence!=='local' || !retainedDurableIntents(localScope).some(item=>item.scope===localScope && item.key===retainedIntent.key && item.request===retainedIntent.request) || !current()) throw new Error('Retention unavailable')
        sent=true
        const receipt=await apiFetch<{request:Request;replayed:boolean}>(base,{method:'POST',headers:{'X-Norn-Lifecycle-Request-Actor':actor.actorSha256}})
        if (typeof receipt.replayed!=='boolean' || !validRequest(receipt.request,binding,operation) || !current()) throw new Error('Receipt differs')
        accepted=receipt.request
      }
      const request=await apiFetch<Request>(base,{cache:'no-store'})
      if (!validRequest(request,binding,operation) || !current() || (accepted && fields.some(key=>request[key as keyof Request]!==accepted?.[key as keyof Request]))) throw new Error('Readback differs')
      if (intent) clearDurableIntent(intent)
      setStatus(`Verification request recorded ${request.requestedAt} by ${request.requestedBy}. Verifier processing and report availability are unconfirmed.`)
    } catch {
      if (current()) setStatus(sent ? 'The request may have been recorded. Inspect this exact successor before retrying with the same identity.' : submit ? 'The request identity, successor or browser retention could not be confirmed. No new request was sent.' : 'The verification request could not be confirmed. Check the successor ID and authority.')
    } finally {if (issued===sequence.current) setBusy(false)}
  }
  return <div>
    <p>Record or inspect a verification request for this draft and successor. A recorded request does not establish verifier processing or authorize a plan or apply.</p>
    {retained && <p>A request identity is retained in this browser. Inspect this exact request before retrying with the same identity.</p>}
    {canSubmit && <><button type="button" disabled={disabled||busy||!successor} onClick={()=>void run(true)}>{busy?'Working…':'Request revision verification'}</button>{' '}</>}
    <button type="button" disabled={disabled||busy||!successor} onClick={()=>void run(false)}>Inspect verification request</button>
    {status && <p role="status">{status}</p>}
  </div>
}
