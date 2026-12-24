import { useRef, useState } from 'react'
import { Button } from '../../components/ui/index.ts'
import { orderedFindings, orderedWorkloads, requiredChecks } from './model.ts'
import { createLaunchReview, getLaunchReview, type LaunchReview, type LaunchReviewRequest } from './reviewApi.ts'
import type { Intent, Workload } from './types.ts'
import './guided-launch.css'

type PendingAction = 'analyze' | 'review' | 'resume'

interface SourceDraft {
  name: string
  source: string
  environment: string
  ref: string
}

const initialSource: SourceDraft = { name: '', source: '', environment: 'local', ref: 'main' }

export function GuidedLaunch() {
  const [source, setSource] = useState(initialSource)
  const [reviewID, setReviewID] = useState('')
  const [result, setResult] = useState<LaunchReview | null>(null)
  const [selected, setSelected] = useState<string[]>([])
  const [mappings, setMappings] = useState<Record<string, string>>({})
  const [reviewed, setReviewed] = useState(false)
  const [pending, setPending] = useState<PendingAction | null>(null)
  const [error, setError] = useState<string | null>(null)
  const requestSequence = useRef(0)

  const workloads = result ? orderedWorkloads(result.scenario.discovery.workloads) : []
  const selectedWorkloads = workloads.filter((workload) => selected.includes(workload.name))
  const canReview = selectedWorkloads.length > 0 && selectedWorkloads.every((workload) => mappings[workload.name]?.trim())
  const blockers = result ? orderedFindings([
    ...result.scenario.discovery.findings,
    ...result.scenario.plan.findings,
    ...result.scenario.readiness.findings,
  ].filter((finding) => finding.severity === 'block')) : []
  const verificationFindings = result ? orderedFindings(result.scenario.verification.findings) : []

  function updateSource(field: keyof SourceDraft, value: string) {
    requestSequence.current++
    setSource((current) => ({ ...current, [field]: value }))
    setResult(null)
    setSelected([])
    setMappings({})
    setReviewed(false)
    setPending(null)
    setError(null)
  }

  function applyResult(next: LaunchReview, isReviewed: boolean) {
    const intent = next.scenario.plan.intent
    const discovered = orderedWorkloads(next.scenario.discovery.workloads)
    const planned = new Set(intent.workloads.map((workload) => workload.name))
    const chosen = planned.size > 0 ? discovered.filter((workload) => planned.has(workload.name)) : discovered
    const nextMappings: Record<string, string> = {}
    for (const workload of discovered) {
      const plannedWorkload = intent.workloads.find((item) => item.name === workload.name)
      const dockerfile = plannedWorkload?.dockerfile || workload.dockerfile
      if (dockerfile) nextMappings[workload.name] = dockerfile
    }
    setSource({ name: intent.name, source: intent.source, environment: intent.environment, ref: isReviewed ? intent.revision : source.ref })
    setResult(next)
    setReviewID(next.id)
    setSelected(chosen.map((workload) => workload.name))
    setMappings(nextMappings)
    setReviewed(isReviewed)
  }

  async function run(action: PendingAction) {
    if (pending) return
    const token = ++requestSequence.current
    setPending(action)
    setError(null)
    try {
      let next: LaunchReview
      if (action === 'resume') {
        next = await getLaunchReview(reviewID.trim())
      } else {
        const intent: LaunchReviewRequest['intent'] = action === 'analyze'
          ? { name: source.name.trim(), source: source.source.trim(), environment: source.environment.trim(), workloads: [] }
          : reviewIntent()
        next = await createLaunchReview({ intent, ref: source.ref.trim(), mappings: action === 'review' ? selectedMappings() : {} })
      }
      if (token === requestSequence.current) applyResult(next, action !== 'analyze')
    } catch (caught) {
      if (token === requestSequence.current) setError(caught instanceof Error ? caught.message : 'The launch review could not be loaded.')
    } finally {
      if (token === requestSequence.current) setPending(null)
    }
  }

  function reviewIntent(): Intent {
    if (!result) throw new Error('Analyze the repository before reviewing workloads.')
    const current = result.scenario.plan.intent
    return {
      name: source.name.trim(),
      source: source.source.trim(),
      environment: source.environment.trim(),
      revision: current.revision,
      workloads: selectedWorkloads.map((workload) => ({ ...workload, dockerfile: mappings[workload.name].trim() })),
    }
  }

  function selectedMappings(): Record<string, string> {
    return Object.fromEntries(selectedWorkloads.map((workload) => [workload.name, mappings[workload.name].trim()]))
  }

  function setSelectedWorkload(workload: Workload, checked: boolean) {
    invalidateSelectionReview()
    setSelected((current) => checked ? [...current, workload.name] : current.filter((name) => name !== workload.name))
  }

  function invalidateSelectionReview() {
    requestSequence.current++
    setPending(null)
    setError(null)
    setReviewed(false)
  }

  return (
    <div className="guided-launch">
      <div className="guided-launch-resume">
        <div><strong>Resume a saved review</strong><span>Load the exact server-held review by ID.</span></div>
        <div className="guided-launch-inline">
          <label className="sr-only" htmlFor="guided-review-id">Review ID</label>
          <input id="guided-review-id" value={reviewID} onChange={(event) => setReviewID(event.target.value)} placeholder="Review ID" autoComplete="off" />
          <Button type="button" size="sm" loading={pending === 'resume'} disabled={!reviewID.trim() || pending !== null} onClick={() => void run('resume')}>Resume</Button>
        </div>
      </div>

      <form className="guided-launch-source" onSubmit={(event) => { event.preventDefault(); void run('analyze') }}>
        <div className="guided-launch-step"><span>1</span><div><strong>Repository</strong><p>Analyze a branch or full commit without sending secrets, checks, or observations.</p></div></div>
        <div className="guided-launch-fields">
          <label>Name<input autoFocus required value={source.name} onChange={(event) => updateSource('name', event.target.value)} placeholder="orders-api" autoComplete="off" /></label>
          <label>Environment<input required value={source.environment} onChange={(event) => updateSource('environment', event.target.value)} autoComplete="off" /></label>
          <label className="guided-launch-wide">Repository<input required value={source.source} onChange={(event) => updateSource('source', event.target.value)} placeholder="owner/repository" autoComplete="off" spellCheck={false} /></label>
          <label className="guided-launch-wide">Branch or full SHA<input required value={source.ref} onChange={(event) => updateSource('ref', event.target.value)} autoComplete="off" spellCheck={false} /></label>
        </div>
        <Button variant="primary" type="submit" loading={pending === 'analyze'} disabled={pending !== null}>Analyze repository</Button>
      </form>

      {error && <div className="guided-launch-error" role="alert">{error}</div>}

      <section className="guided-launch-section" aria-labelledby="guided-workloads-title">
        <div className="guided-launch-step"><span>2</span><div><strong id="guided-workloads-title">Workloads and Dockerfiles</strong><p>Select what belongs in this launch and map each workload to a repository-relative Dockerfile.</p></div></div>
        {!result ? <p className="guided-launch-empty">Analyze a repository to discover workloads.</p> : workloads.length === 0 ? <p className="guided-launch-empty">No workloads were discovered at this revision.</p> : (
          <div className="guided-launch-workloads">
            <datalist id="guided-dockerfile-candidates">{result.candidates.map((candidate) => <option key={candidate} value={candidate} />)}</datalist>
            {workloads.map((workload) => {
              const checked = selected.includes(workload.name)
              return <div className={`guided-launch-workload ${checked ? 'selected' : ''}`} key={workload.name}>
                <label className="guided-launch-choice"><input type="checkbox" checked={checked} onChange={(event) => setSelectedWorkload(workload, event.target.checked)} /><span><strong>{workload.name}</strong><small>{workload.kind}{workload.port ? ` · port ${workload.port}` : ''}</small></span></label>
                <label>Dockerfile<input disabled={!checked} required={checked} list="guided-dockerfile-candidates" value={mappings[workload.name] ?? ''} onChange={(event) => { invalidateSelectionReview(); setMappings((current) => ({ ...current, [workload.name]: event.target.value })) }} placeholder="services/api/Dockerfile" spellCheck={false} /></label>
              </div>
            })}
          </div>
        )}
        <Button type="button" variant="primary" loading={pending === 'review'} disabled={!result || !canReview || pending !== null} onClick={() => void run('review')}>Review selected workloads</Button>
      </section>

      <section className="guided-launch-section" aria-labelledby="guided-review-title">
        <div className="guided-launch-step"><span>3</span><div><strong id="guided-review-title">Review</strong><p>Readiness and verification are evidence summaries, not approval or execution.</p></div></div>
        {!result ? <p className="guided-launch-empty">A review will appear after repository analysis.</p> : (
          <div className="guided-launch-review">
            <dl>
              <div><dt>Review</dt><dd>{result.id}</dd></div>
              <div><dt>Resolved revision</dt><dd><code>{result.scenario.plan.intent.revision}</code></dd></div>
              <div><dt>Digest</dt><dd><code>{result.digest}</code></dd></div>
            </dl>
            {!reviewed && <div className="guided-launch-notice" role="note">Workload selection has not been reviewed yet.</div>}
            <div className="guided-launch-report-grid">
              <ReportCard title="Blockers" status={blockers.length === 0 && reviewed ? 'clear' : `${blockers.length} blocking`} items={blockers.map((finding) => `${finding.message} ${finding.action}`)} empty="No blocking findings reported." />
              <ReportCard title="Verification" status={reviewed ? result.scenario.verification.status : 'not reviewed'} items={verificationFindings.map((finding) => `${finding.message} ${finding.action}`)} empty="No verification findings reported." />
            </div>
            {reviewed && <details><summary>Readiness checks</summary><ul>{requiredChecks.map((check) => <li key={check}><span>{check}</span><strong>{result.scenario.checks.results[check] ?? 'unknown'}</strong></li>)}</ul></details>}
          </div>
        )}
      </section>
    </div>
  )
}

function ReportCard({ title, status, items, empty }: { title: string; status: string; items: string[]; empty: string }) {
  return <article className="guided-launch-report"><header><strong>{title}</strong><span>{status}</span></header>{items.length > 0 ? <ul>{items.map((item, index) => <li key={index}>{item}</li>)}</ul> : <p>{empty}</p>}</article>
}
