import { useMemo, useState } from 'react'
import { apiAuthority, apiFetch } from '../lib/api.ts'
import { FleetMarkerApproval } from './FleetMarkerApproval.tsx'

const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/
const sha = /^[0-9a-f]{64}$/
const targetID = /^tgt_[0-9a-f]{64}$/
const outputName = /^[A-Za-z_][A-Za-z0-9_-]{0,127}$/
type Identity = {operationId:string; candidateId:string}
type MarkerRequest = Identity & {schemaVersion:string;targetId:string;sourceCommit:string;terminalEvidenceSha256:string;postStateSha256:string;postBackendVersionId:string;postLineage:string;postSerial:number;requestedBy:string;requestedAt:string;authorizesApply:boolean;releasesFence:boolean}
export type MarkerReview = Identity & {schemaVersion:string;targetId:string;account:string;stateBackend:string;sourceCommit:string;terminalEvidenceSha256:string;postStateSha256:string;postBackendVersionId:string;postLineage:string;postSerial:number;fenceGeneration:number;authorityEpoch:number;evidence:{planSha256:string;planJsonSha256:string;markerIdSha256:string;outputs:{name:string;sensitive:boolean}[]};reportedBy:string;recordedAt:string;authorizesApply:boolean;releasesFence:boolean}

function exactKeys(value:unknown,keys:string[]):boolean {return !!value && typeof value==='object' && !Array.isArray(value) && Object.keys(value).sort().join('\0')===keys.slice().sort().join('\0')}
function validIdentity(value:Identity): boolean { return uuid.test(value.operationId) && uuid.test(value.candidateId) && value.operationId!==value.candidateId }
function validRequest(value:MarkerRequest, identity:Identity): boolean {
  return !!value && value.schemaVersion==='norn.external-removal-marker-request/v1' && value.operationId===identity.operationId && value.candidateId===identity.candidateId &&
    targetID.test(value.targetId) && /^[0-9a-f]{40}$/.test(value.sourceCommit) && sha.test(value.terminalEvidenceSha256) && sha.test(value.postStateSha256) &&
    typeof value.postBackendVersionId==='string' && !!value.postBackendVersionId && value.postBackendVersionId!=='null' && uuid.test(value.postLineage) &&
    Number.isSafeInteger(value.postSerial) && value.postSerial>=0 && typeof value.requestedBy==='string' && !!value.requestedBy &&
    typeof value.requestedAt==='string' && Number.isFinite(Date.parse(value.requestedAt)) && value.authorizesApply===false && value.releasesFence===false
}
function validReview(value:MarkerReview, request:MarkerRequest): boolean {
  return exactKeys(value,['schemaVersion','operationId','candidateId','targetId','account','stateBackend','sourceCommit','terminalEvidenceSha256','postStateSha256','postBackendVersionId','postLineage','postSerial','fenceGeneration','authorityEpoch','evidence','reportedBy','recordedAt','authorizesApply','releasesFence']) && value.schemaVersion==='norn.external-removal-marker-review/v1' && value.operationId===request.operationId && value.candidateId===request.candidateId &&
    value.targetId===request.targetId && value.sourceCommit===request.sourceCommit && value.terminalEvidenceSha256===request.terminalEvidenceSha256 &&
    value.postStateSha256===request.postStateSha256 && value.postBackendVersionId===request.postBackendVersionId && value.postLineage===request.postLineage && value.postSerial===request.postSerial &&
    typeof value.account==='string' && !!value.account && typeof value.stateBackend==='string' && !!value.stateBackend &&
    Number.isSafeInteger(value.fenceGeneration) && value.fenceGeneration>0 && Number.isSafeInteger(value.authorityEpoch) && value.authorityEpoch>0 &&
    exactKeys(value.evidence,['planSha256','planJsonSha256','markerIdSha256','outputs']) && sha.test(value.evidence.planSha256) && sha.test(value.evidence.planJsonSha256) && sha.test(value.evidence.markerIdSha256) &&
    Array.isArray(value.evidence.outputs) && value.evidence.outputs.length<=256 && value.evidence.outputs.every((item,index,all) =>
      exactKeys(item,['name','sensitive']) && typeof item.name==='string' && outputName.test(item.name) && typeof item.sensitive==='boolean' && (index===0 || all[index-1].name<item.name)) &&
    typeof value.reportedBy==='string' && !!value.reportedBy && typeof value.recordedAt==='string' && Number.isFinite(Date.parse(value.recordedAt)) &&
    value.authorizesApply===false && value.releasesFence===false
}
function loadIdentities(key:string): Identity[] {
  const raw=localStorage.getItem(key)
  if (!raw) return []
  const parsed:unknown=JSON.parse(raw)
  if (!Array.isArray(parsed) || parsed.length>50 || !parsed.every(item => item && typeof item==='object' && typeof item.operationId==='string' && typeof item.candidateId==='string' && validIdentity(item))) throw new Error('Invalid retained candidate identities')
  return parsed
}

export function FleetMarkerCandidate({canRequest=false,challengeAvailable=false,reviewSelectionAvailable=false}:{canRequest?:boolean;challengeAvailable?:boolean;reviewSelectionAvailable?:boolean}) {
  const storageKey=useMemo(()=>`norn:marker-candidates:v1:${encodeURIComponent(apiAuthority())}`,[])
  const [retained,setRetained]=useState<Identity[]>(()=>{try{return loadIdentities(storageKey)}catch{return []}})
  const [operationId,setOperationId]=useState('')
  const [candidateId,setCandidateId]=useState('')
  const [request,setRequest]=useState<MarkerRequest|null>(null)
  const [review,setReview]=useState<MarkerReview|null>(null)
  const [status,setStatus]=useState('')
  const [busy,setBusy]=useState(false)
  const identity={operationId:operationId.trim(),candidateId:candidateId.trim()}
  const path=`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(identity.operationId)}/external-removal-marker-requests`
  function reset() {setRequest(null);setReview(null);setStatus('')}
  async function readReview(record:MarkerRequest) {
    try {
      const value=await apiFetch<MarkerReview>(`${path}/${encodeURIComponent(identity.candidateId)}/review`)
      if (!validReview(value,record)) throw new Error('Invalid review evidence')
      setReview(value);setStatus('Historical verifier review recorded. Current state and fence ownership remain unconfirmed.')
    } catch {setReview(null);setStatus('Candidate request is recorded. The review is unavailable or not yet recorded; review status is unconfirmed.')}
  }
  async function openCandidate() {
    reset()
    if (!validIdentity(identity)) {setStatus('Enter distinct canonical operation and candidate UUIDs.');return}
    setBusy(true)
    try {
      const value=await apiFetch<MarkerRequest>(`${path}/${encodeURIComponent(identity.candidateId)}`)
      if (!validRequest(value,identity)) throw new Error('Invalid request evidence')
      setRequest(value);await readReview(value)
    } catch {setStatus('Candidate request could not be confirmed. Its current status is unknown.')}
    finally {setBusy(false)}
  }
  async function recordCandidate() {
    reset()
    if (!canRequest || !validIdentity(identity)) {setStatus('Enter distinct canonical operation and candidate UUIDs.');return}
    try {
      const saved=loadIdentities(storageKey)
      const next=saved.some(item=>item.operationId===identity.operationId && item.candidateId===identity.candidateId) ? saved : [...saved,identity]
      if (next.length>50) throw new Error('Candidate list full')
      const serialized=JSON.stringify(next)
      localStorage.setItem(storageKey,serialized)
      if (localStorage.getItem(storageKey)!==serialized) throw new Error('Candidate retention unconfirmed')
      setRetained(next)
    } catch {setStatus('The candidate identity could not be retained in this browser. No request was sent.');return}
    setBusy(true)
    try {
      const value=await apiFetch<MarkerRequest>(path,{method:'POST',headers:{'Idempotency-Key':identity.candidateId}})
      if (!validRequest(value,identity)) throw new Error('Invalid request evidence')
      setRequest(value);await readReview(value)
    } catch {setStatus('The request may have been recorded. Reopen this same candidate before retrying.')}
    finally {setBusy(false)}
  }
  return <section className="panel marker-candidate" aria-label="State marker candidate">
    <h3>State marker candidate</h3>
    <p>Record or reopen an identity for the remaining local state marker after external-removal reconciliation. Recording it does not start planning or authorize an apply or fence release.</p>
    <div className="marker-candidate-fields">
      <label>Reconciliation operation UUID <input value={operationId} disabled={busy} onChange={event=>{setOperationId(event.target.value);reset()}} /></label>
      <label>Marker candidate UUID <input value={candidateId} disabled={busy} onChange={event=>{setCandidateId(event.target.value);reset()}} /></label>
    </div>
    <div className="marker-candidate-actions">
      <button className="btn" type="button" disabled={busy} onClick={()=>void openCandidate()}>Open candidate</button>
      {canRequest && <button className="btn" type="button" disabled={busy} onClick={()=>{try {const id=crypto.randomUUID();if(id===identity.operationId) throw new Error('Candidate equals operation');setCandidateId(id);reset()} catch {setStatus('A candidate UUID could not be generated. Enter one manually.')}}}>Generate candidate UUID</button>}
      {canRequest && <button className="btn btn-primary" type="button" disabled={busy} onClick={()=>void recordCandidate()}>{busy ? 'Working…' : 'Record candidate'}</button>}
    </div>
    {retained.length>0 && <div className="marker-candidate-retained"><p>Candidate identities retained on this browser:</p><ul>{retained.map(item=><li key={`${item.operationId}:${item.candidateId}`}><code>{item.operationId} / {item.candidateId}</code> <button className="btn btn-small" type="button" disabled={busy} onClick={()=>{setOperationId(item.operationId);setCandidateId(item.candidateId);reset()}}>Restore identity</button></li>)}</ul></div>}
    {status && <p className="marker-candidate-status" role="status">{status}</p>}
    {request && <div className="marker-candidate-evidence"><h4>Recorded request</h4><p>Recorded: {request.requestedAt}</p><p>Target: <code>{request.targetId}</code></p><p>Source: <code>{request.sourceCommit}</code></p><p>Predecessor state: {request.postLineage}, serial {request.postSerial}, version {request.postBackendVersionId}</p><p>State SHA-256: <code>{request.postStateSha256}</code></p><p>Terminal evidence SHA-256: <code>{request.terminalEvidenceSha256}</code></p></div>}
    {review && <div className="marker-candidate-evidence"><h4>Historical verifier review</h4><p>Historical verifier report: {review.recordedAt}</p><p>Account: {review.account}</p><p>Backend: {review.stateBackend}</p><p>Plan SHA-256: <code>{review.evidence.planSha256}</code></p><p>Plan JSON SHA-256: <code>{review.evidence.planJsonSha256}</code></p><p>Marker: terraform_data.fleet_contract; identity SHA-256 <code>{review.evidence.markerIdSha256}</code></p><p>Outputs to remove: {review.evidence.outputs.length}</p><ul>{review.evidence.outputs.map(item=><li key={item.name}>{item.name} ({item.sensitive ? 'sensitive' : 'not marked sensitive'}; value withheld)</li>)}</ul><p>This review is not approval and does not authorize an apply or fence release.</p>{challengeAvailable && <FleetMarkerApproval key={`${review.operationId}:${review.candidateId}`} review={review} canOperate={canRequest} selectionAvailable={reviewSelectionAvailable}/>}</div>}
  </section>
}
