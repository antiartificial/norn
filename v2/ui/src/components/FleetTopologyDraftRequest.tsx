import { useEffect, useRef, useState, type FormEvent } from 'react'
import { apiAuthority, apiFetch, apiSessionVersion } from '../lib/api.ts'
import { durableIntent, retainedDurableIntents } from '../lib/durableIntent.ts'

const uuid=/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
type Binding={operationId:string;targetId:string;sourceCommit:string}
type Change={pool:string;size?:string;min?:number;desired?:number;max?:number}
type Input={targetId:string;sourceCommit:string;change:Change}
type Retained={draftId:string;input:Input}
type Request={schemaVersion:string;operationId:string;draftId:string;targetId:string;sourceCommit:string;change:Change;requestedBy:string;requestedAt:string;authorizesPlan:boolean;authorizesApply:boolean;releasesFence:boolean}
type Diagnostic={schemaVersion:string;operationId:string;draftId:string;targetId:string;code:string;reportedBy:string;recordedAt:string;authorizesPlan:boolean;authorizesApply:boolean;releasesFence:boolean}
const fields=['schemaVersion','operationId','draftId','targetId','sourceCommit','change','requestedBy','requestedAt','authorizesPlan','authorizesApply','releasesFence']
const diagnosticFields=['schemaVersion','operationId','draftId','targetId','code','reportedBy','recordedAt','authorizesPlan','authorizesApply','releasesFence']
function validChange(value:unknown):value is Change {
  if (!value || typeof value!=='object' || Array.isArray(value)) return false
  const item=value as Record<string,unknown>
  if (Object.keys(item).some(k=>!['pool','size','min','desired','max'].includes(k)) || typeof item.pool!=='string' || !/^[a-z0-9][a-z0-9-]{0,127}$/.test(item.pool) || !['size','min','desired','max'].some(k=>k in item)) return false
  if ('size' in item && (typeof item.size!=='string' || !item.size || new TextEncoder().encode(item.size).length>128)) return false
  return ['min','desired','max'].every(k=>!(k in item) || (Number.isSafeInteger(item[k]) && (item[k] as number)>=0))
}
function sameChange(a:Change,b:Change) {return ['pool','size','min','desired','max'].every(k=>a[k as keyof Change]===b[k as keyof Change])}
function validRequest(value:Request,binding:Binding,id:string,change:Change) {
  return !!value && typeof value==='object' && !Array.isArray(value) && Object.keys(value).sort().join('\0')===fields.slice().sort().join('\0') && value.schemaVersion==='norn.fleet-lifecycle-topology-draft-request/v1' && value.operationId===binding.operationId && value.draftId===id && value.targetId===binding.targetId && value.sourceCommit===binding.sourceCommit && validChange(value.change) && sameChange(value.change,change) && typeof value.requestedBy==='string' && !!value.requestedBy && typeof value.requestedAt==='string' && Number.isFinite(Date.parse(value.requestedAt)) && value.authorizesPlan===false && value.authorizesApply===false && value.releasesFence===false
}
function validDiagnostic(value:Diagnostic,binding:Binding,id:string) {
  return !!value && typeof value==='object' && !Array.isArray(value) && Object.keys(value).sort().join('\0')===diagnosticFields.slice().sort().join('\0') && value.schemaVersion==='norn.fleet-lifecycle-topology-draft-diagnostic/v1' && value.operationId===binding.operationId && value.draftId===id && value.targetId===binding.targetId && ['draft_unconfirmed','publication_unconfirmed'].includes(value.code) && typeof value.reportedBy==='string' && !!value.reportedBy && typeof value.recordedAt==='string' && Number.isFinite(Date.parse(value.recordedAt)) && value.authorizesPlan===false && value.authorizesApply===false && value.releasesFence===false
}
function retained(scope:string,binding:Binding):Retained[] {
  return retainedDurableIntents(scope).filter(item=>item.scope===scope).flatMap(item=>{
    try {
      const input=JSON.parse(item.request) as Input, id=item.key.replace(/^norn-web-/,'')
      if (!uuid.test(id) || !input || Object.keys(input).sort().join(',')!=='change,sourceCommit,targetId' || input.targetId!==binding.targetId || input.sourceCommit!==binding.sourceCommit || !validChange(input.change)) return []
      return [{draftId:id,input}]
    } catch {return []}
  }).slice(0,100)
}
export function FleetTopologyDraftRequest({binding,disabled,canSubmit=true,diagnosticAvailable=false,directoryAvailable=false,onSelect,onBusyChange}:{binding:Binding;disabled:boolean;canSubmit?:boolean;diagnosticAvailable?:boolean;directoryAvailable?:boolean;onSelect:(id:string)=>void;onBusyChange:(busy:boolean)=>void}) {
  const scope=`${apiAuthority()}:fleet-topology-draft-request:${binding.operationId}:${binding.sourceCommit}`
  const [pool,setPool]=useState('')
  const [size,setSize]=useState('')
  const [min,setMin]=useState('')
  const [desired,setDesired]=useState('')
  const [max,setMax]=useState('')
  const [saved,setSaved]=useState<Retained[]>(()=>retained(scope,binding))
  const [status,setStatus]=useState('')
  const [directory,setDirectory]=useState<Request[]|null>(null)
  const [directoryNext,setDirectoryNext]=useState('')
  const [directoryError,setDirectoryError]=useState(false)
  const [directorySession,setDirectorySession]=useState(-1)
  const [directoryAuthority,setDirectoryAuthority]=useState('')
  const directoryCurrent=directorySession===apiSessionVersion() && directoryAuthority===apiAuthority()
  const visibleDirectory=directoryCurrent ? directory : null
  const visibleNext=directoryCurrent ? directoryNext : ''
  const [busy,setBusy]=useState(false)
  const sequence=useRef(0)
  useEffect(()=>()=>{sequence.current++;onBusyChange(false)},[onBusyChange])
  function setWorking(value:boolean) {setBusy(value);onBusyChange(value)}
  const path=(id:string)=>`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(binding.operationId)}/topology-draft-requests/${encodeURIComponent(id)}`
  async function readDirectory(cursor='') {
    const session=apiSessionVersion(), authority=apiAuthority(), issued=++sequence.current
    setWorking(true);setDirectoryError(false)
    try {
      const url=`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(binding.operationId)}/topology-draft-requests${cursor?`?cursor=${encodeURIComponent(cursor)}`:''}`
      const page=await apiFetch<{schemaVersion:string;operationId:string;items:Request[];nextCursor:string;authorizesPlan:boolean;authorizesApply:boolean;releasesFence:boolean}>(url,{cache:'no-store'})
      if (!page || Object.keys(page).sort().join(',')!==['schemaVersion','operationId','items','nextCursor','authorizesPlan','authorizesApply','releasesFence'].sort().join(',') || page.schemaVersion!=='norn.fleet-lifecycle-topology-draft-directory/v1' || page.operationId!==binding.operationId || !Array.isArray(page.items) || page.items.length>50 || typeof page.nextCursor!=='string' || page.authorizesPlan!==false || page.authorizesApply!==false || page.releasesFence!==false) throw new Error('Invalid directory')
      let last=cursor
      for (const item of page.items) {
        if (!item || !uuid.test(item.draftId) || (last && item.draftId<=last) || !validChange(item.change) || !validRequest(item,binding,item.draftId,item.change)) throw new Error('Invalid directory entry')
        last=item.draftId
      }
      if (page.nextCursor && (page.items.length!==50 || page.nextCursor!==last)) throw new Error('Invalid cursor')
      if (issued===sequence.current && apiSessionVersion()===session && apiAuthority()===authority) {setDirectory(page.items);setDirectoryNext(page.nextCursor);setDirectorySession(session);setDirectoryAuthority(authority)}
    } catch {if (issued===sequence.current && apiSessionVersion()===session && apiAuthority()===authority) {setDirectory(null);setDirectoryNext('');setDirectorySession(session);setDirectoryAuthority(authority);setDirectoryError(true)}}
    finally {if (issued===sequence.current) setWorking(false)}
  }
  async function inspect(item:Retained) {
    const session=apiSessionVersion(), issued=++sequence.current
    setWorking(true);setStatus('');onSelect(item.draftId)
    try {
      const result=await apiFetch<Request>(path(item.draftId),{cache:'no-store'})
      if (!validRequest(result,binding,item.draftId,item.input.change)) throw new Error('Invalid request')
      let detail='Verifier processing and draft availability are unconfirmed.'
      if (diagnosticAvailable) {
        try {
          if (issued!==sequence.current || apiSessionVersion()!==session) return
          const observed=await apiFetch<Diagnostic>(`${path(item.draftId)}/diagnostic`,{cache:'no-store'})
          if (!validDiagnostic(observed,binding,item.draftId)) throw new Error('Invalid diagnostic')
          detail=`At ${observed.recordedAt}, a verifier reported ${observed.code==='publication_unconfirmed' ? 'publication could not be confirmed; open this draft before any retry' : 'draft processing could not be confirmed'}. This is historical; a report may now exist.`
        } catch {detail='Historical diagnostic unavailable or not recorded. Verifier processing and draft availability are unconfirmed.'}
      }
      if (issued===sequence.current && apiSessionVersion()===session) setStatus(`Request ${item.draftId} is recorded. ${detail}`)
    } catch {if (issued===sequence.current && apiSessionVersion()===session) setStatus(`Request ${item.draftId} could not be confirmed. Reopen the same ID before retrying.`)}
    finally {if (issued===sequence.current) setWorking(false)}
  }
  async function submit(event:FormEvent) {
    event.preventDefault();setStatus('')
    if (disabled || busy || !canSubmit) return
    const change:Change={pool:pool.trim()}
    if (size.trim()) change.size=size.trim()
    for (const [key,raw] of [['min',min],['desired',desired],['max',max]] as const) {
      if (!raw.trim()) continue
      if (!/^(0|[1-9][0-9]*)$/.test(raw.trim())) {setStatus('Enter non-negative whole numbers for capacity.');return}
      change[key]=Number(raw.trim())
    }
    if (!validChange(change)) {setStatus('Enter a valid pool and at least one valid change.');return}
    const input:Input={targetId:binding.targetId,sourceCommit:binding.sourceCommit,change}
    const session=apiSessionVersion(), issued=++sequence.current
    setWorking(true)
    let draftId=''
    let sent=false
    try {
      const actor=await apiFetch<{schemaVersion:string;actorSha256:string;authorizesApply:boolean}>('/api/v1/fleet/lifecycle/request-actor',{cache:'no-store'})
      if (actor.schemaVersion!=='norn.fleet-lifecycle-request-actor/v1' || !/^[0-9a-f]{64}$/.test(actor.actorSha256) || actor.authorizesApply!==false || apiSessionVersion()!==session || issued!==sequence.current) throw new Error('Actor unconfirmed')
      const intent=durableIntent(scope,input,actor.actorSha256)
      draftId=intent.key.replace(/^norn-web-/,'')
      const stored=retained(scope,binding)
      if (intent.persistence!=='local' || !uuid.test(draftId) || !stored.some(item=>item.draftId===draftId && sameChange(item.input.change,change))) throw new Error('Request retention unavailable')
      setSaved(stored);onSelect(draftId)
      if (apiSessionVersion()!==session || issued!==sequence.current) throw new Error('Session changed')
      sent=true
      const result=await apiFetch<{request:Request;replayed:boolean}>(path(draftId),{method:'POST',headers:{'Content-Type':'application/json','X-Norn-Lifecycle-Request-Actor':actor.actorSha256},body:JSON.stringify({change})})
      if (typeof result.replayed!=='boolean' || !validRequest(result.request,binding,draftId,change)) throw new Error('Request response differs')
      if (apiSessionVersion()!==session || issued!==sequence.current) throw new Error('Session changed')
      const confirmed=await apiFetch<Request>(path(draftId),{cache:'no-store'})
      if (!validRequest(confirmed,binding,draftId,change)) throw new Error('Request readback differs')
      if (issued===sequence.current && apiSessionVersion()===session) setStatus(`Request ${draftId} is recorded. Verifier processing and draft availability are unconfirmed.`)
    } catch {
      if (issued===sequence.current) setStatus(sent ? `Request ${draftId} may have been recorded. Inspect this same ID before retrying.` : 'The request identity or browser retention could not be confirmed. No new request was sent.')
    } finally {if (issued===sequence.current) setWorking(false)}
  }
  return <div>
    <h5>Topology draft requests</h5>
    {canSubmit && <><p>Record the desired pool fields for a verifier. This does not generate a draft, create a commit, or authorize a plan or apply.</p>
    <form onSubmit={event=>void submit(event)}>
      <label>Pool <input value={pool} disabled={disabled||busy} onChange={event=>setPool(event.currentTarget.value)} /></label>{' '}
      <label>Size <input value={size} disabled={disabled||busy} onChange={event=>setSize(event.currentTarget.value)} /></label>{' '}
      <label>Minimum <input inputMode="numeric" value={min} disabled={disabled||busy} onChange={event=>setMin(event.currentTarget.value)} /></label>{' '}
      <label>Desired <input inputMode="numeric" value={desired} disabled={disabled||busy} onChange={event=>setDesired(event.currentTarget.value)} /></label>{' '}
      <label>Maximum <input inputMode="numeric" value={max} disabled={disabled||busy} onChange={event=>setMax(event.currentTarget.value)} /></label>{' '}
      <button type="submit" disabled={disabled||busy}>{busy?'Working…':'Record draft request'}</button>
    </form></>}
    {directoryAvailable && <div>
      <p>Browse historical requests recorded for this operation. A request does not establish verifier processing or draft availability. Pages are not a snapshot; refresh from the beginning for concurrent additions.</p>
      <button type="button" disabled={disabled||busy} onClick={()=>void readDirectory()}>Refresh request directory</button>{' '}
      {visibleNext && <button type="button" disabled={disabled||busy} onClick={()=>void readDirectory(visibleNext)}>Next requests</button>}
      {directoryCurrent && directoryError && <p role="status">The request directory could not be confirmed.</p>}
      {visibleDirectory && (visibleDirectory.length===0 ? <p>No requests in this page.</p> : <ul>{visibleDirectory.map(item=><li key={item.draftId}><code>{item.draftId}</code> · {item.change.pool} · {(['size','min','desired','max'] as const).filter(key=>item.change[key]!==undefined).map(key=>`${key}: ${item.change[key]}`).join(', ')}{' '}<button type="button" disabled={disabled||busy} onClick={()=>{if (directorySession===apiSessionVersion() && directoryAuthority===apiAuthority()) onSelect(item.draftId)}}>Use draft ID</button></li>)}</ul>)}
    </div>}
    {saved.length>0 && <div><p>Draft request identities retained in this browser:</p><ul>{saved.map(item=><li key={item.draftId}><code>{item.draftId}</code> · {item.input.change.pool} · {(['size','min','desired','max'] as const).filter(key=>item.input.change[key]!==undefined).map(key=>`${key}: ${item.input.change[key]}`).join(', ')}{' '}<button type="button" disabled={disabled||busy} onClick={()=>void inspect(item)}>Inspect request</button>{' '}{canSubmit && <button type="button" disabled={disabled||busy} onClick={()=>{const c=item.input.change;setPool(c.pool);setSize(c.size??'');setMin(c.min===undefined?'':String(c.min));setDesired(c.desired===undefined?'':String(c.desired));setMax(c.max===undefined?'':String(c.max));onSelect(item.draftId);setStatus('Details restored. Inspect the request before retrying with the same identity.')}}>Restore request details</button>}{' '}<button type="button" disabled={disabled||busy} onClick={()=>onSelect(item.draftId)}>Use draft ID</button></li>)}</ul></div>}
    {status && <p role="status">{status}</p>}
  </div>
}
