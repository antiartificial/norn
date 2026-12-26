import { useMemo, useState } from 'react'
import { ApiError, apiAuthority, apiFetch } from '../lib/api.ts'
import type { MarkerReview } from './FleetMarkerCandidate.tsx'

const hex256=/^[0-9a-f]{64}$/
const sha1=/^[0-9a-f]{40}$/
const workflowSHA='8aa9139dca1be24cf1b4993478675594b10d015cf2977fbb450f285b63600978'
const account='17f40050233d1cd4962b44050e82a0dd01f8dff7'
const backend='s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate'
type Challenge={schemaVersion:string;binding:{schemaVersion:string;operationId:string;candidateId:string;review:MarkerReview};bindingJson:string;bindingSha256:string;requestedBy:string;requestedAt:string;requiresFreshStateVerification:boolean;requiresFreshContainmentVerification:boolean;approved:boolean;authorizesApply:boolean;releasesFence:boolean}
type Selection={schemaVersion:string;operationId:string;candidateId:string;targetId:string;challengeSha256:string;reviewRunId:number;replacesReviewRunId:number;requestedBy:string;requestedAt:string;authorizesApply:boolean;releasesFence:boolean}
type Observation={schemaVersion:string;operationId:string;candidateId:string;targetId:string;evidence:{challengeSha256:string;reviewRunId:number;repositoryId:number;environmentId:number;reviewerId:number;workflowSha256:string;workflowCommit:string;transcriptSha256:string;sourceCommit:string;observedAt:string};recordedAt:string;requiresFreshStateVerification:boolean;requiresFreshContainmentVerification:boolean;authorizesApply:boolean;releasesFence:boolean}
type Pending={operationId:string;candidateId:string;challengeSha256:string;reviewRunId:number;replacesReviewRunId:number}

function exactJSON(value:unknown):string {
  if (value===null || typeof value!=='object') return JSON.stringify(value)
  if (Array.isArray(value)) return `[${value.map(exactJSON).join(',')}]`
  const object=value as Record<string,unknown>
  return `{${Object.keys(object).sort().map(key=>`${JSON.stringify(key)}:${exactJSON(object[key])}`).join(',')}}`
}
function validTime(value:unknown):boolean { return typeof value==='string' && value.length>0 && Number.isFinite(Date.parse(value)) }
function exactKeys(value:unknown,keys:string[]):boolean {return !!value && typeof value==='object' && !Array.isArray(value) && Object.keys(value).sort().join('\0')===keys.slice().sort().join('\0')}
function positive(value:unknown):value is number { return typeof value==='number' && Number.isSafeInteger(value) && value>0 }
function prior(value:unknown):value is number { return typeof value==='number' && Number.isSafeInteger(value) && value>=0 }
function exactRun(value:string, zero:boolean):number|null {
  if (!/^(0|[1-9][0-9]*)$/.test(value)) return null
  const run=Number(value)
  return Number.isSafeInteger(run) && (zero ? run>=0 : run>0) ? run : null
}
async function validChallenge(value:Challenge,review:MarkerReview):Promise<boolean> {
  if (!exactKeys(value,['schemaVersion','binding','bindingJson','bindingSha256','requestedBy','requestedAt','requiresFreshStateVerification','requiresFreshContainmentVerification','approved','authorizesApply','releasesFence']) || value.schemaVersion!=='norn.external-removal-marker-challenge/v1' || !exactKeys(value.binding,['schemaVersion','operationId','candidateId','review']) ||
      value.binding.schemaVersion!=='norn.external-removal-marker-approval-binding/v1' || value.binding.operationId!==review.operationId ||
      value.binding.candidateId!==review.candidateId || exactJSON(value.binding.review)!==exactJSON(review) ||
      typeof value.bindingJson!=='string' || value.bindingJson.length===0 || value.bindingJson.length>65536 ||
      !hex256.test(value.bindingSha256) || typeof value.requestedBy!=='string' || !value.requestedBy || !validTime(value.requestedAt) ||
      value.requiresFreshStateVerification!==true || value.requiresFreshContainmentVerification!==true || value.approved!==false ||
      value.authorizesApply!==false || value.releasesFence!==false || !globalThis.crypto?.subtle) return false
  try {
    const bytes=new TextEncoder().encode(value.bindingJson)
    if (bytes.length>65536 || exactJSON(JSON.parse(value.bindingJson))!==exactJSON(value.binding)) return false
    const hash=await crypto.subtle.digest('SHA-256',bytes)
    return Array.from(new Uint8Array(hash),byte=>byte.toString(16).padStart(2,'0')).join('')===value.bindingSha256
  } catch { return false }
}
function validSelection(value:Selection,challenge:Challenge):boolean {
  return exactKeys(value,['schemaVersion','operationId','candidateId','targetId','challengeSha256','reviewRunId','replacesReviewRunId','requestedBy','requestedAt','authorizesApply','releasesFence']) && value.schemaVersion==='norn.external-removal-marker-review-selection/v1' && value.operationId===challenge.binding.operationId &&
    value.candidateId===challenge.binding.candidateId && value.targetId===challenge.binding.review.targetId && value.challengeSha256===challenge.bindingSha256 &&
    positive(value.reviewRunId) && prior(value.replacesReviewRunId) && value.reviewRunId!==value.replacesReviewRunId &&
    typeof value.requestedBy==='string' && !!value.requestedBy && validTime(value.requestedAt) && value.authorizesApply===false && value.releasesFence===false
}
function validObservation(value:Observation,selection:Selection,review:MarkerReview):boolean {
  const e=value?.evidence
  return exactKeys(value,['schemaVersion','operationId','candidateId','targetId','evidence','recordedAt','requiresFreshStateVerification','requiresFreshContainmentVerification','authorizesApply','releasesFence']) && value.schemaVersion==='norn.external-removal-marker-approval-observation/v1' && value.operationId===selection.operationId &&
    value.candidateId===selection.candidateId && value.targetId===selection.targetId && exactKeys(e,['challengeSha256','reviewRunId','repositoryId','environmentId','reviewerId','workflowSha256','workflowCommit','transcriptSha256','sourceCommit','observedAt']) && e.challengeSha256===selection.challengeSha256 &&
    e.reviewRunId===selection.reviewRunId && positive(e.repositoryId) && positive(e.environmentId) && positive(e.reviewerId) &&
    e.workflowSha256===workflowSHA && sha1.test(e.workflowCommit) && hex256.test(e.transcriptSha256) && e.sourceCommit===review.sourceCommit &&
    validTime(e.observedAt) && validTime(value.recordedAt) && value.requiresFreshStateVerification===true &&
    value.requiresFreshContainmentVerification===true && value.authorizesApply===false && value.releasesFence===false
}
function loadPending(key:string,review:MarkerReview):Pending|null {
  const raw=localStorage.getItem(key);if (!raw) return null
  const value:Pending=JSON.parse(raw)
  if (!value || value.operationId!==review.operationId || value.candidateId!==review.candidateId || !hex256.test(value.challengeSha256) ||
      !positive(value.reviewRunId) || !prior(value.replacesReviewRunId) || value.reviewRunId===value.replacesReviewRunId) throw new Error('Invalid retained selection')
  return value
}

export function FleetMarkerApproval({review,canOperate,selectionAvailable}:{review:MarkerReview;canOperate:boolean;selectionAvailable:boolean}) {
  const key=useMemo(()=>`norn:marker-review-selection:v1:${encodeURIComponent(apiAuthority())}:${review.operationId}:${review.candidateId}`,[review.operationId,review.candidateId])
  const [pending,setPending]=useState<Pending|null>(()=>{try{return loadPending(key,review)}catch{return null}})
  const [pendingUnreadable]=useState(()=>{try{loadPending(key,review);return false}catch{return true}})
  const [challenge,setChallenge]=useState<Challenge|null>(null)
  const [selection,setSelection]=useState<Selection|null>(null)
  const [observation,setObservation]=useState<Observation|null>(null)
  const [run,setRun]=useState('')
  const [replaces,setReplaces]=useState('0')
  const [status,setStatus]=useState('')
  const [busy,setBusy]=useState(false)
  const [retryAvailable,setRetryAvailable]=useState(false)
  const path=`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(review.operationId)}/external-removal-marker-requests/${encodeURIComponent(review.candidateId)}`
  const workStaging=review.account===account && review.stateBackend===backend && sha1.test(review.sourceCommit)
  async function getChallenge(method:'GET'|'POST'):Promise<Challenge> {
    const value=await apiFetch<Challenge>(`${path}/approval-challenge`,method==='POST'?{method:'POST'}:undefined)
    if (!await validChallenge(value,review)) throw new Error('Invalid challenge')
    return value
  }
  async function prepare() {
    if (!canOperate || !workStaging) return
    setBusy(true);setSelection(null);setObservation(null);setRetryAvailable(false)
    try {const value=await getChallenge('POST');setChallenge(value);setStatus('Challenge recorded. It is not an approval or execution grant.')}
    catch {setChallenge(null);setStatus('The challenge may have been recorded. Reopen review status before retrying.')}
    finally {setBusy(false)}
  }
  async function reopen() {
    setBusy(true);setChallenge(null);setSelection(null);setObservation(null);setRetryAvailable(false)
    try {
      const value=await getChallenge('GET');setChallenge(value)
      if (!selectionAvailable) {setStatus('Historical challenge recorded. Review selection is unavailable on this authority.');return}
      let selected:Selection
      try {selected=await apiFetch<Selection>(`${path}/review-selection`);if (!validSelection(selected,value)) throw new Error('Invalid selection')}
      catch (error) {
        const saved=loadPending(key,review)
        if (error instanceof ApiError && error.status===404 && saved && saved.challengeSha256===value.bindingSha256 && saved.replacesReviewRunId===0) {
          setRetryAvailable(true);setStatus('No selection was found at this read. You can retry the exact retained first selection.')
        } else setStatus('Challenge recorded. Review selection is unavailable or not yet recorded; status is unconfirmed.')
        return
      }
      setSelection(selected)
      const saved=loadPending(key,review)
      if (saved && saved.challengeSha256===selected.challengeSha256 && saved.reviewRunId===selected.reviewRunId && saved.replacesReviewRunId===selected.replacesReviewRunId) {
        localStorage.removeItem(key)
        if (localStorage.getItem(key)!==null) throw new Error('Retained selection could not be cleared')
        setPending(null)
      } else if (saved && saved.challengeSha256===selected.challengeSha256 && saved.replacesReviewRunId===selected.reviewRunId) {
        setRetryAvailable(true)
      }
      try {
        const observed=await apiFetch<Observation>(`${path}/review-observation`)
        if (!validObservation(observed,selected,review)) throw new Error('Invalid observation')
        const current=await apiFetch<Selection>(`${path}/review-selection`)
        if (!validSelection(current,value) || exactJSON(current)!==exactJSON(selected)) throw new Error('Selection changed')
        setObservation(observed);setStatus('Historical independent review recorded. Current state and containment remain unconfirmed.')
      } catch {setStatus('A review selection was observed. Independent review is unavailable or changed; current status is unconfirmed.')}
    } catch {setChallenge(null);setSelection(null);setObservation(null);setStatus('Review status could not be confirmed. Inspect the candidate before retrying.')}
    finally {setBusy(false)}
  }
  async function select() {
    const reviewRunId=exactRun(run,false), replacesReviewRunId=exactRun(replaces,true)
    if (!canOperate || !selectionAvailable || !workStaging || !challenge || reviewRunId===null || replacesReviewRunId===null || reviewRunId===replacesReviewRunId) {setStatus('Enter an exact review run and the current prior run, or 0 for the first selection.');return}
    const saved:Pending={operationId:review.operationId,candidateId:review.candidateId,challengeSha256:challenge.bindingSha256,reviewRunId,replacesReviewRunId}
    try {
      if (loadPending(key,review)) throw new Error('Previous selection unresolved')
      const encoded=JSON.stringify(saved);localStorage.setItem(key,encoded)
      if (localStorage.getItem(key)!==encoded) throw new Error('Selection retention unconfirmed')
      setPending(saved)
    } catch {setStatus('Selection could not be retained, or a previous selection remains unconfirmed. No request was sent.');return}
    await sendRetained(saved)
  }
  async function sendRetained(saved:Pending) {
    if (busy || !canOperate || !selectionAvailable || !workStaging || !challenge || saved.challengeSha256!==challenge.bindingSha256) return
    try {if (exactJSON(loadPending(key,review))!==exactJSON(saved)) throw new Error('Retained selection changed')}
    catch {setStatus('The retained selection changed or became unreadable. No request was sent.');return}
    setBusy(true);setSelection(null);setObservation(null);setRetryAvailable(false)
    try {
      const selected=await apiFetch<Selection>(`${path}/review-selection`,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({reviewRunId:saved.reviewRunId,replacesReviewRunId:saved.replacesReviewRunId})})
      if (!validSelection(selected,challenge) || selected.reviewRunId!==saved.reviewRunId || selected.replacesReviewRunId!==saved.replacesReviewRunId) throw new Error('Selection response differs')
      localStorage.removeItem(key)
      if (localStorage.getItem(key)!==null) throw new Error('Selection retention could not be cleared')
      setPending(null);setSelection(selected);setStatus('Review run selected. Independent verification is not yet confirmed.')
    } catch {setStatus('Selection may have been recorded. Reopen review status before retrying; the exact run is retained in this browser.')}
    finally {setBusy(false)}
  }
  return <section className="marker-candidate-evidence" aria-label="Marker protected review">
    <h4>Protected marker review</h4>
    <p>The handoff is historical. Fresh state and containment checks remain required; no apply or fence release is authorized.</p>
    {!workStaging && <p>Work-staging review is unavailable for this account or backend.</p>}
    <div className="marker-candidate-actions"><button className="btn" type="button" disabled={busy} onClick={()=>void reopen()}>Reopen review status</button>
      {canOperate && workStaging && <button className="btn" type="button" disabled={busy} onClick={()=>void prepare()}>Prepare review challenge</button>}</div>
    {pending && <p>Unconfirmed selection retained: run {pending.reviewRunId}, replacing {pending.replacesReviewRunId}. Reopen review status before retrying.</p>}
    {canOperate && workStaging && retryAvailable && pending && <button className="btn" type="button" disabled={busy} onClick={()=>void sendRetained(pending)}>Retry exact retained selection</button>}
    {pendingUnreadable && <p>The retained selection could not be read. Selection requests remain disabled; inspect the authority and retained browser data.</p>}
    {challenge && <div><p>Challenge SHA-256: <code>{challenge.bindingSha256}</code></p>{workStaging && <p>When the existing enable variables allow it, use two separate <code>workflow_dispatch</code> runs of <a href="https://github.com/antiartificial/norn-fleet/actions/workflows/work-staging-marker-review.yml" target="_blank" rel="noreferrer">the protected marker workflow</a> in <code>antiartificial/norn-fleet</code> (repository ID <code>1344250967</code>). Both runs must target protected main at the same SHA <code>{review.sourceCommit}</code>; this client has not verified main. First, <code>norn-work-staging-fleet[bot]</code> (ID <code>343804920</code>) dispatches required lowercase hex64 <code>challenge_sha256={challenge.bindingSha256}</code>, <code>decision=request</code>, and <code>request_run_id=0</code>. Require attempt 1, a successful <code>validate</code> job, matching bot actor and triggering_actor, and run name <code>marker-review-request-0-{challenge.bindingSha256}</code>. Then <code>antiartificial</code> (ID <code>3674118</code>) must independently and manually dispatch the same workflow with the same digest, <code>decision=approve</code> or <code>deny</code>, and <code>request_run_id</code> set to the positive decimal bot request run ID. Require attempt 1, a successful <code>validate</code> job, matching human actor and triggering_actor, the same main SHA, and run name <code>marker-review-&lt;decision&gt;-&lt;bot-request-run-id&gt;-{challenge.bindingSha256}</code>. Enter only the human decision run ID below; never enter the bot request run. This is not an environment approval and does not execute anything.</p>}</div>}
    {selection && <p>Selection observed at read: run {selection.reviewRunId}{selection.replacesReviewRunId>0 ? ` (replaces ${selection.replacesReviewRunId})` : ''}</p>}
    {observation && <p>Historical independent review recorded: {observation.recordedAt}; reviewer ID {observation.evidence.reviewerId}.</p>}
    {canOperate && workStaging && selectionAvailable && challenge && <div className="marker-candidate-fields"><label>Review run ID <input value={run} disabled={busy} inputMode="numeric" onChange={event=>setRun(event.target.value)} /></label><label>Replaced review run ID (0 for first) <input value={replaces} disabled={busy} inputMode="numeric" onChange={event=>setReplaces(event.target.value)} /></label><button className="btn" type="button" disabled={busy || !!pending || pendingUnreadable} onClick={()=>void select()}>Select review run</button></div>}
    {status && <p role="status">{status}</p>}
  </section>
}
