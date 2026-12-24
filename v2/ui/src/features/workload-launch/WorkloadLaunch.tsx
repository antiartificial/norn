import { useEffect, useId, useRef, useState } from 'react'
import type { Intent, Scenario, WorkloadLaunchProps } from './types.ts'
import { assertResponse, compare, intentProblem, orderedFindings, orderedWorkloads, readinessFindings, requiredChecks, reviewInput, verificationStatus } from './model.ts'
import './workload-launch.css'

type Operation = 'analyze' | 'review' | 'approval'
const emptyIntent: Intent = { name: '', source: '', revision: '', environment: '', workloads: [] }

export function WorkloadLaunch({ initialIntent = emptyIntent, onAnalyze, onReview, onRequestApproval }: WorkloadLaunchProps) {
  const id = useId()
  const [intent, setIntent] = useState<Intent>(() => structuredClone(initialIntent))
  const [analysis, setAnalysis] = useState<Scenario | null>(null)
  const [review, setReview] = useState<Scenario | null>(null)
  const [busy, setBusy] = useState<Operation | null>(null)
  const [error, setError] = useState<{ operation: Operation; message: string } | null>(null)
  const [requested, setRequested] = useState(false)
  const sequence = useRef(0)
  const pending = useRef<Operation | null>(null)
  useEffect(() => () => { sequence.current++; pending.current = null }, [])
  const findings = review ? readinessFindings(review) : analysis ? orderedFindings(analysis.discovery.findings) : []
  const ready = !!review && !findings.some(f => f.severity === 'block')
  const problem = intentProblem(intent)
  const nextAction = problem ?? (!analysis ? 'Analyze the source to discover workloads.' :
    !intent.workloads.length ? 'Select at least one workload.' :
    findings.find(f => f.severity === 'block')?.action ??
    (!review ? 'Review the selected workloads to refresh readiness evidence.' :
    (requested ? 'Approval request sent. Await a separate approval decision.' : 'Review the plan below, then request approval.')))

  function edit(next: Intent, sourceChanged: boolean) {
    sequence.current++
    pending.current = null
    setBusy(null)
    setError(null)
    setRequested(false)
    setReview(null)
    if (sourceChanged) setAnalysis(null)
    setIntent(sourceChanged ? { ...next, workloads: [] } : next)
  }

  async function run(operation: Operation) {
    if (pending.current || (operation === 'approval' && requested)) return
    if (problem) { setError({ operation, message: problem }); return }
    if (operation === 'review' && (!analysis || !intent.workloads.length)) return
    if (operation === 'approval' && (!review || !ready)) return
    const token = ++sequence.current
    pending.current = operation
    setBusy(operation)
    setError(null)
    if (operation !== 'approval') { setReview(null); setRequested(false) }
    if (operation === 'analyze') setAnalysis(null)
    try {
      if (operation === 'approval' && review) {
        await onRequestApproval(structuredClone(review))
        if (token === sequence.current) setRequested(true)
      } else {
        const result = operation === 'review' && analysis
          ? await onReview(structuredClone(reviewInput(analysis, intent)))
          : await onAnalyze(structuredClone(intent))
        if (token !== sequence.current) return
        assertResponse(result, intent, operation === 'review')
        const snapshot = structuredClone(result)
        if (operation === 'review') setReview(snapshot)
        else {
          setAnalysis(snapshot)
          setReview(null)
          setIntent({ ...intent, workloads: orderedWorkloads(snapshot.plan.intent.workloads) })
        }
        setRequested(false)
      }
    } catch {
      if (token === sequence.current) setError({ operation, message: `${operation === 'approval' ? 'Approval request' : operation === 'review' ? 'Review' : 'Analysis'} could not be completed. Check the callback and matching scenario, then retry.` })
    } finally {
      if (token === sequence.current) { pending.current = null; setBusy(null) }
    }
  }

  return <section className="workload-launch" aria-labelledby={`${id}-title`}>
    <header><h2 id={`${id}-title`}>Guided workload launch</h2><p>Plan a source revision, review evidence and request approval. Ready does not mean approved, deployed or verified.</p></header>
    <aside className="wl-next" aria-live="polite"><strong>Next action</strong><p>{nextAction}</p></aside>
    {error && <div role="alert"><p>{error.message}</p><button type="button" disabled={!!busy} onClick={() => void run(error.operation)}>Retry {error.operation}</button></div>}
    <p role="status">{busy ? `${busy === 'analyze' ? 'Analyzing source' : busy === 'review' ? 'Reviewing evidence' : 'Requesting approval'}…` : requested ? 'Approval requested; no deployment is implied.' : 'No operation in progress.'}</p>
    <form onSubmit={event => { event.preventDefault(); void run('analyze') }}>
      <fieldset><legend>1. Source</legend>
        {(['name', 'source', 'revision', 'environment'] as const).map(field => <label key={field}>
          {{ name: 'Launch name', source: 'Source repository', revision: 'Git SHA', environment: 'Environment' }[field]}
          <input required value={intent[field]} spellCheck={false} autoComplete="off"
            aria-describedby={field === 'revision' ? `${id}-sha` : undefined}
            pattern={field === 'revision' ? '[a-f0-9]{40}' : undefined}
            onChange={event => edit({ ...intent, [field]: event.target.value }, true)} />
        </label>)}
        <p id={`${id}-sha`}>Use the full 40-character lowercase Git SHA. Enter secret key names only through the source adapter; never secret values.</p>
        <button type="submit" disabled={!!busy}>Analyze source</button>
      </fieldset>
    </form>
    <fieldset><legend>2. Workloads</legend>
      {!analysis ? <p>Analyze a source to see available workloads.</p> : !analysis.discovery.workloads.length ? <p>No workloads discovered. Check the source and analyze again.</p> :
        orderedWorkloads(analysis.discovery.workloads).map(workload => <label className="wl-choice" key={workload.name}>
          <input type="checkbox" checked={intent.workloads.some(w => w.name === workload.name)} onChange={event => edit({ ...intent,
            workloads: orderedWorkloads(event.target.checked ? [...intent.workloads, workload] : intent.workloads.filter(w => w.name !== workload.name)) }, false)} />
          <span>{workload.name} · {workload.kind}{workload.port ? ` · port ${workload.port}` : ''}{workload.dockerfile ? ` · ${workload.dockerfile}` : ''}</span>
        </label>)}
      <button type="button" disabled={!!busy || !analysis || !intent.workloads.length} onClick={() => void run('review')}>Review selected workloads</button>
    </fieldset>
    <section><h3>3. Readiness</h3><p><strong>{review ? ready ? 'Ready' : 'Blocked' : 'Blocked — review required'}</strong></p>
      <ul>{requiredChecks.map(check => <li key={check}>{check}: {review && review.checks.revision === intent.revision ? review.checks.results[check] ?? 'unknown' : 'unknown'}</li>)}</ul>
      {!!findings.length && <ul>{findings.map((finding, index) => <li key={`${finding.code}-${index}`}><strong>{finding.severity}: {finding.message}</strong> {finding.action} <code>{finding.code}</code></li>)}</ul>}
    </section>
    <section><h3>4. Review</h3>
      {review ? <><p>{intent.name} · {intent.environment} · {intent.source}</p><code>{intent.revision}</code>
        <p>Selected: {orderedWorkloads(intent.workloads).map(w => w.name).join(', ')}</p>
        <p>Required key names: {[...new Set([...review.discovery.secretKeys, ...review.plan.secretKeys])].sort().join(', ') || 'None'}</p>
        <details><summary>Source evidence</summary>{review.discovery.evidence.length ? <ul>{[...review.discovery.evidence].sort().map((item, index) => <li key={index}>{item}</li>)}</ul> : <p>No source evidence supplied.</p>}</details>
        <details><summary>Proposed specification</summary><pre>{review.plan.specYaml || 'No specification supplied.'}</pre></details></> : <p>Review the selected workloads to prepare a current plan.</p>}
      <button type="button" disabled={!!busy || !ready || requested} onClick={() => void run('approval')}>Request approval</button>
      <p>This requests a separate approval decision. It does not grant approval or deploy workloads.</p>
    </section>
    <section><h3>5. Verification</h3><p><strong>{review ? verificationStatus(review) : 'unknown'}</strong></p>
      <p>Verification requires matching revision evidence: route for each endpoint and canary for each worker. Missing evidence remains unknown.</p>
      {review && <><ul>{orderedWorkloads(intent.workloads).map(w => <li key={w.name}>{w.name}: {w.kind === 'endpoint' ? 'route' : 'canary'} required</li>)}</ul>
        <ul>{[...review.observations].sort((a, b) => compare(a.name, b.name) || compare(a.observedAt, b.observedAt)).map((o, index) => <li key={index}>{o.name} · {o.signal} · {o.result} · {o.observedAt} · <code>{o.revision}</code></li>)}</ul>
        <ul>{orderedFindings(review.verification.findings).map((f, index) => <li key={index}>{f.severity}: {f.message} {f.action} <code>{f.code}</code></li>)}</ul></>}
    </section>
  </section>
}
