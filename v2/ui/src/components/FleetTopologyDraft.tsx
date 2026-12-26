import { useEffect, useRef, useState, type FormEvent } from 'react'
import { apiFetch, apiSessionVersion } from '../lib/api.ts'
import { FleetTopologyDraftRequest } from './FleetTopologyDraftRequest.tsx'
import { FleetDraftRevision } from './FleetDraftRevision.tsx'

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
const digest = /^sha256:[0-9a-f]{64}$/
const target = 'tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801'
type Change = {field: 'size'|'min'|'desired'|'max'; before: string|number; after: string|number}
type Draft = {schemaVersion:string;operationId:string;draftId:string;targetId:string;sourceCommit:string;repository:string;sourcePath:string;sourceDigest:string;resultDigest:string;source:string;document:string;change:Record<string,unknown>;changes:Change[];reportedBy:string;recordedAt:string;requiresNewCommit:boolean;authorizesPlan:boolean;authorizesApply:boolean;releasesFence:boolean}
type Binding = {operationId:string;targetId:string;sourceCommit:string}
const fields = ['schemaVersion','operationId','draftId','targetId','sourceCommit','repository','sourcePath','sourceDigest','resultDigest','source','document','change','changes','reportedBy','recordedAt','requiresNewCommit','authorizesPlan','authorizesApply','releasesFence']
function exact(value:unknown, keys:string[]) {return !!value && typeof value==='object' && !Array.isArray(value) && Object.keys(value).sort().join('\0')===keys.slice().sort().join('\0')}
async function documentDigest(encoded:unknown):Promise<string> {
  if (typeof encoded!=='string' || encoded.length===0 || encoded.length>174764 || !globalThis.crypto?.subtle) throw new Error('Document verification unavailable')
  const binary=atob(encoded)
  if (!binary.length || binary.length>131072 || btoa(binary)!==encoded) throw new Error('Invalid document encoding')
  const bytes=Uint8Array.from(binary,c=>c.charCodeAt(0))
  const sum=await globalThis.crypto.subtle.digest('SHA-256',bytes)
  return 'sha256:'+Array.from(new Uint8Array(sum),byte=>byte.toString(16).padStart(2,'0')).join('')
}
async function valid(value:Draft, binding:Binding, draftId:string) {
  if (!exact(value,fields) || value.schemaVersion!=='norn.fleet-lifecycle-topology-draft/v1' || value.operationId!==binding.operationId || value.draftId!==draftId || value.targetId!==binding.targetId || value.targetId!==target || value.sourceCommit!==binding.sourceCommit || !/^[0-9a-f]{40}$/.test(value.sourceCommit) || value.repository!=='antiartificial/norn-fleet' || value.sourcePath!=='environments/staging/nyc3/cluster.yaml' || !digest.test(value.sourceDigest) || !digest.test(value.resultDigest) || value.sourceDigest===value.resultDigest || value.requiresNewCommit!==true || value.authorizesPlan!==false || value.authorizesApply!==false || value.releasesFence!==false || typeof value.reportedBy!=='string' || !value.reportedBy || typeof value.recordedAt!=='string' || !Number.isFinite(Date.parse(value.recordedAt)) || !value.change || typeof value.change!=='object' || Array.isArray(value.change) || typeof value.change.pool!=='string' || !/^[a-z0-9][a-z0-9-]{0,127}$/.test(value.change.pool) || !Array.isArray(value.changes) || value.changes.length<1 || value.changes.length>4) return false
  const allowed=['pool','size','min','desired','max']
  if (Object.keys(value.change).some(key=>!allowed.includes(key)) || Object.keys(value.change).length<2) return false
  const seen=new Set<string>()
  for (const item of value.changes) {
    if (!exact(item,['field','before','after']) || !['size','min','desired','max'].includes(item.field) || seen.has(item.field) || typeof item.after!==typeof item.before || item.before===item.after || item.after!==value.change[item.field] || (item.field==='size' ? typeof item.after!=='string' || !item.after || typeof item.before!=='string' : !Number.isSafeInteger(item.after) || !Number.isSafeInteger(item.before) || (item.after as number)<0 || (item.before as number)<0)) return false
    seen.add(item.field)
  }
  return await documentDigest(value.source)===value.sourceDigest && await documentDigest(value.document)===value.resultDigest
}

export function FleetTopologyDraft({binding, disabled=false, canRequest=false, canReadRequests=false, diagnosticAvailable=false,directoryAvailable=false,revisionAvailable=false,revisionRequestAvailable=false,canRequestRevision=false,onPrepareChange}:{binding:Binding;disabled?:boolean;canRequest?:boolean;canReadRequests?:boolean;diagnosticAvailable?:boolean;directoryAvailable?:boolean;revisionAvailable?:boolean;revisionRequestAvailable?:boolean;canRequestRevision?:boolean;onPrepareChange?:(binding:Binding)=>void}) {
  const [id,setId]=useState('')
  const [record,setRecord]=useState<Draft|null>(null)
  const [recordSession,setRecordSession]=useState<number|null>(null)
  const [status,setStatus]=useState('')
  const [busy,setBusy]=useState(false)
  const [requestBusy,setRequestBusy]=useState(false)
  const sequence=useRef(0)
  useEffect(()=>()=>{sequence.current++},[])
  async function open(event:FormEvent) {
    event.preventDefault()
    const current=id.trim();const session=apiSessionVersion();const request=++sequence.current
    setRecord(null);setStatus('')
    if (!uuid.test(current)) {setStatus('Enter the canonical draft UUID.');return}
    setBusy(true)
    try {
      const value=await apiFetch<Draft>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(binding.operationId)}/topology-drafts/${encodeURIComponent(current)}`,{cache:'no-store'})
      if (!await valid(value,binding,current)) throw new Error('Invalid report')
      if (request!==sequence.current) return
      if (apiSessionVersion()!==session) {setStatus('The session changed. Reopen the draft with the current session.');return}
      setRecordSession(session);setRecord(value);setStatus('Historical draft report verified by the authority.')
    } catch {
      if (request===sequence.current && apiSessionVersion()===session) setStatus('Draft could not be confirmed. Check the draft ID and authority, then try again.')
    } finally {if (request===sequence.current) setBusy(false)}
  }
  function download() {
    if (!record || recordSession!==apiSessionVersion() || disabled) return
    try {
      const bytes=Uint8Array.from(atob(record.document),c=>c.charCodeAt(0))
      const url=URL.createObjectURL(new Blob([bytes],{type:'application/yaml'}))
      const link=document.createElement('a')
      link.href=url;link.download='norn-staging-topology-draft.yaml';link.click()
      window.setTimeout(()=>URL.revokeObjectURL(url),1000)
    } catch {setStatus('The draft could not be downloaded. Reopen it before trying again.')}
  }
  return <section aria-label="Topology change draft">
    <h4>Topology change draft</h4>
    <p>Open a report using its draft ID. It is a historical source claim. Review and merge the proposed document, then create a new change request using the reviewed commit; this operation remains bound to its original commit. Norn does not automatically verify that the new commit contains this draft.</p>
    {canReadRequests && <FleetTopologyDraftRequest binding={binding} disabled={disabled || busy} canSubmit={canRequest} diagnosticAvailable={diagnosticAvailable} directoryAvailable={directoryAvailable} onBusyChange={setRequestBusy} onSelect={selected=>{sequence.current++;setId(selected);setRecord(null);setStatus('')}} />}
    <form onSubmit={event=>void open(event)}><label>Draft UUID <input value={id} disabled={busy || disabled || requestBusy} autoComplete="off" onChange={event=>{sequence.current++;setId(event.currentTarget.value);setRecord(null);setStatus('')}} /></label>{' '}<button type="submit" disabled={busy || disabled || requestBusy || !id.trim()}>{busy?'Opening…':'Open draft'}</button></form>
    {status && <p role="status">{record && recordSession!==apiSessionVersion() ? 'The session changed. Reopen the draft with the current session.' : status}</p>}
    {record && recordSession===apiSessionVersion() && <div><p>Reported {record.recordedAt} by {record.reportedBy}; source commit <code>{record.sourceCommit}</code>.</p><p>Pool: <strong>{String(record.change.pool)}</strong></p><ul>{record.changes.map(item=><li key={item.field}>{item.field}: {String(item.before)} → {String(item.after)}</li>)}</ul><p>Source digest: <code>{record.sourceDigest}</code><br />Draft digest: <code>{record.resultDigest}</code></p><button type="button" disabled={disabled} onClick={download}>Download proposed document</button>{onPrepareChange && <>{' '}<button type="button" disabled={disabled || busy || requestBusy} onClick={()=>{if (recordSession===apiSessionVersion()) onPrepareChange(binding)}}>Prepare new change request</button></>}<p>This report does not verify current protected main, approve a plan, authorize an apply, or release a fence.</p>{(revisionAvailable || revisionRequestAvailable) && <FleetDraftRevision reportAvailable={revisionAvailable} requestAvailable={revisionRequestAvailable} canRequest={canRequestRevision} key={`${record.operationId}:${record.draftId}:${record.resultDigest}`} binding={{operationId:record.operationId,draftId:record.draftId,targetId:record.targetId,sourceCommit:record.sourceCommit,resultDigest:record.resultDigest}} disabled={disabled || busy || requestBusy} />}</div>}
  </section>
}
