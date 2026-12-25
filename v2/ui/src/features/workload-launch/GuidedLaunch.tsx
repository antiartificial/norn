import { useEffect, useRef, useState } from 'react'
import { Button, ConfirmDialog } from '../../components/ui/index.ts'
import { ApiError } from '../../lib/api.ts'
import { clearDurableIntent, durableIntent, type DurableIntent } from '../../lib/durableIntent.ts'
import { orderedFindings, orderedWorkloads, requiredChecks } from './model.ts'
import { actOnLaunchReview, createLaunchReview, getLatestLaunchRehearsal, getLaunchReview, getLaunchReviewStatus, runLaunchRehearsal, type LaunchReview, type LaunchReviewAction, type LaunchReviewReceipt, type LaunchReviewRequest, type RehearsalMode, type RehearsalResult } from './reviewApi.ts'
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
  const [recoveredReceipt, setRecoveredReceipt] = useState<LaunchReviewReceipt | null>(null)
  const [statusRecovery, setStatusRecovery] = useState<'idle' | 'missing' | 'failed'>('idle')
  const [statusRecoveryError, setStatusRecoveryError] = useState<string | null>(null)
  const [recoveryVersion, setRecoveryVersion] = useState(0)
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
    setRecoveredReceipt(null)
    setStatusRecovery('idle')
    setStatusRecoveryError(null)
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
        const id = reviewID.trim()
        next = await getLaunchReview(id)
        let nextReceipt: LaunchReviewReceipt | null = null
        let nextRecovery: 'idle' | 'missing' | 'failed' = 'idle'
        let nextRecoveryError: string | null = null
        try {
          nextReceipt = await getLaunchReviewStatus(id)
        } catch (caught) {
          if (caught instanceof ApiError && caught.status === 404) {
            nextRecovery = 'missing'
          } else {
            nextRecovery = 'failed'
            nextRecoveryError = caught instanceof Error ? caught.message : 'The latest approval status could not be recovered.'
          }
        }
        if (token === requestSequence.current) {
          setRecoveredReceipt(nextReceipt)
          setStatusRecovery(nextRecovery)
          setStatusRecoveryError(nextRecoveryError)
          setRecoveryVersion((current) => current + 1)
        }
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
          <input id="guided-review-id" value={reviewID} onChange={(event) => { requestSequence.current++; setReviewID(event.target.value); setPending(null) }} placeholder="Review ID" autoComplete="off" />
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

      <ApprovalControls
        key={reviewed && result ? result.digest : 'unreviewed'}
        review={reviewed ? result : null}
        blockers={blockers.length}
        recoveredReceipt={recoveredReceipt}
        statusRecovery={statusRecovery}
        statusRecoveryError={statusRecoveryError}
        recoveryVersion={recoveryVersion}
      />
    </div>
  )
}

function ReportCard({ title, status, items, empty }: { title: string; status: string; items: string[]; empty: string }) {
  return <article className="guided-launch-report"><header><strong>{title}</strong><span>{status}</span></header>{items.length > 0 ? <ul>{items.map((item, index) => <li key={index}>{item}</li>)}</ul> : <p>{empty}</p>}</article>
}

type ApprovalPending = LaunchReviewAction | 'refresh' | 'admin-load'

interface FailedApprovalAction {
  action: LaunchReviewAction
  intent: DurableIntent
  message: string
}

function ApprovalControls({ review, blockers, recoveredReceipt, statusRecovery, statusRecoveryError, recoveryVersion }: {
  review: LaunchReview | null
  blockers: number
  recoveredReceipt: LaunchReviewReceipt | null
  statusRecovery: 'idle' | 'missing' | 'failed'
  statusRecoveryError: string | null
  recoveryVersion: number
}) {
  const [enabled, setEnabled] = useState(Boolean(recoveredReceipt))
  const [receipt, setReceipt] = useState<LaunchReviewReceipt | null>(recoveredReceipt)
  const [pending, setPending] = useState<ApprovalPending | null>(null)
  const [failure, setFailure] = useState<FailedApprovalAction | null>(null)
  const [statusError, setStatusError] = useState<string | null>(statusRecovery === 'failed' ? statusRecoveryError : null)
  const [statusMissing, setStatusMissing] = useState(statusRecovery === 'missing')
  const [adminID, setAdminID] = useState('')
  const [adminReview, setAdminReview] = useState<LaunchReview | null>(null)
  const [adminDigest, setAdminDigest] = useState('')
  const [adminReviewed, setAdminReviewed] = useState(false)
  const [adminReceipt, setAdminReceipt] = useState<LaunchReviewReceipt | null>(null)
  const [adminFailure, setAdminFailure] = useState<FailedApprovalAction | null>(null)
  const [confirmCancel, setConfirmCancel] = useState(false)

  const eligible = isLocalReadyReview(review, blockers)
  const receiptMatches = Boolean(review && receipt && receipt.reviewId === review.id && receipt.digest === review.digest)
  const canSubmit = eligible && receiptMatches && receipt?.status === 'approved'
  const canCancel = receiptMatches && (receipt?.status === 'pending' || receipt?.status === 'approved')
  const adminEligible = isLocalReadyReview(adminReview, blockingFindings(adminReview))
  const canDecide = adminEligible && adminReviewed && adminDigest.trim() === adminReview?.digest

  useEffect(() => {
    setReceipt(recoveredReceipt)
    if (recoveredReceipt) setEnabled(true)
    setStatusMissing(statusRecovery === 'missing')
    setStatusError(statusRecovery === 'failed' ? statusRecoveryError : null)
  }, [recoveredReceipt, recoveryVersion, statusRecovery, statusRecoveryError])

  async function operatorAction(action: 'request' | 'submit' | 'cancel', retryIntent?: DurableIntent) {
    if (!review || (action !== 'cancel' && !eligible) || pending) return
    const intent = retryIntent ?? durableIntent(`launch-review:${review.id}:${action}`, { reviewId: review.id, digest: review.digest, action })
    setPending(action)
    setFailure(null)
    setStatusError(null)
    try {
      const next = await actOnLaunchReview(review.id, action, review.digest, intent.key)
      clearDurableIntent(intent)
      setReceipt(next)
      setStatusMissing(false)
      setConfirmCancel(false)
    } catch (caught) {
      setFailure({ action, intent, message: approvalError(caught) })
    } finally {
      setPending(null)
    }
  }

  async function refreshStatus() {
    if (!review || pending) return
    setPending('refresh')
    setStatusError(null)
    try {
      setReceipt(await getLaunchReviewStatus(review.id))
      setStatusMissing(false)
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 404) {
        setReceipt(null)
        setStatusMissing(true)
      } else {
        setStatusMissing(false)
        setStatusError(caught instanceof Error ? caught.message : 'The durable approval status could not be refreshed.')
      }
    } finally {
      setPending(null)
    }
  }

  async function loadAdminReview() {
    const id = adminID.trim()
    if (!id || pending) return
    setPending('admin-load')
    setAdminReview(null)
    setAdminReceipt(null)
    setAdminFailure(null)
    setAdminDigest('')
    setAdminReviewed(false)
    setStatusError(null)
    try {
      setAdminReview(await getLaunchReview(id))
    } catch (caught) {
      setStatusError(caught instanceof Error ? caught.message : 'The review could not be loaded for an administrator.')
    } finally {
      setPending(null)
    }
  }

  async function adminAction(action: 'approve' | 'reject', retryIntent?: DurableIntent) {
    if (!adminReview || !canDecide || pending) return
    const intent = retryIntent ?? durableIntent(`launch-review:${adminReview.id}:${action}`, { reviewId: adminReview.id, digest: adminReview.digest, action })
    setPending(action)
    setAdminFailure(null)
    setStatusError(null)
    try {
      const next = await actOnLaunchReview(adminReview.id, action, adminReview.digest, intent.key)
      clearDurableIntent(intent)
      setAdminReceipt(next)
    } catch (caught) {
      setAdminFailure({ action, intent, message: approvalError(caught) })
    } finally {
      setPending(null)
    }
  }

  return (
    <section className="guided-launch-section" aria-labelledby="guided-approval-title">
      <div className="guided-launch-step"><span>4</span><div><strong id="guided-approval-title">Local approval rehearsal</strong><p>Opt in to approval and dry-run controls. This only rehearses the reviewed local plan; it never deploys or starts a real runner.</p></div></div>
      <label className="guided-launch-opt-in"><input type="checkbox" checked={enabled} onChange={(event) => setEnabled(event.target.checked)} /> Enable M2 local rehearsal controls</label>
      {!eligible && <div className="guided-launch-notice" role="note">A reviewed, ready, blocker-free plan with environment <code>local</code> is required.</div>}
      {statusMissing && !receipt && <div className="guided-launch-notice" role="status">This review has no approval status yet.</div>}
      {enabled && <div className="guided-launch-approval-grid">
        <article className="guided-launch-approval-card">
          <header><strong>Operator</strong><span>Request and rehearse</span></header>
          <p>Request approval for the exact review digest, refresh its durable status, then submit only the approved plan to the local dry run.</p>
          <div className="guided-launch-actions">
            <Button type="button" size="sm" variant="primary" loading={pending === 'request'} disabled={!eligible || pending !== null || receiptMatches && receipt?.status !== 'rejected'} onClick={() => void operatorAction('request')}>Request approval</Button>
            <Button type="button" size="sm" loading={pending === 'refresh'} disabled={!review || pending !== null} onClick={() => void refreshStatus()}>Refresh status</Button>
            <Button type="button" size="sm" loading={pending === 'submit'} disabled={!canSubmit || pending !== null} onClick={() => void operatorAction('submit')}>Submit local dry run</Button>
            <Button type="button" size="sm" variant="danger" disabled={!canCancel || pending !== null} onClick={() => setConfirmCancel(true)}>Cancel request</Button>
          </div>
          {failure && <RetryNotice failure={failure} pending={pending} onRetry={() => void operatorAction(operatorActionName(failure.action), failure.intent)} />}
          {receipt && <ReceiptView title="Durable operator receipt" receipt={receipt} review={review} recoverRehearsal={receipt === recoveredReceipt} />}
        </article>

        <article className="guided-launch-approval-card">
          <header><strong>Independent administrator</strong><span>Decide by ID and digest</span></header>
          <p>Use a separately authenticated administrator. The requester cannot approve their own review.</p>
          <div className="guided-launch-inline">
            <label className="sr-only" htmlFor="guided-admin-review-id">Administrator review ID</label>
            <input id="guided-admin-review-id" value={adminID} onChange={(event) => setAdminID(event.target.value)} placeholder="Requested review ID" autoComplete="off" />
            <Button type="button" size="sm" loading={pending === 'admin-load'} disabled={!adminID.trim() || pending !== null} onClick={() => void loadAdminReview()}>Load review</Button>
          </div>
          {adminReview && <div className="guided-launch-admin-review">
            <dl>
              <div><dt>Review</dt><dd>{adminReview.id}</dd></div>
              <div><dt>Digest</dt><dd><code>{adminReview.digest}</code></dd></div>
              <div><dt>Revision</dt><dd><code>{adminReview.scenario.plan.intent.revision}</code></dd></div>
              <div><dt>Environment</dt><dd>{adminReview.scenario.plan.intent.environment}</dd></div>
              <div><dt>Readiness</dt><dd>{adminReview.scenario.readiness.status}</dd></div>
            </dl>
            <div className="guided-launch-admin-workloads"><strong>Reviewed workloads</strong><ul>{adminReview.scenario.plan.intent.workloads.map((workload) => <li key={workload.name}><span>{workload.name}</span><code>{workload.dockerfile ?? 'Dockerfile not set'}</code></li>)}</ul></div>
            <label>Confirm exact digest<input value={adminDigest} onChange={(event) => { setAdminDigest(event.target.value); setAdminReviewed(false) }} placeholder={adminReview.digest} spellCheck={false} autoComplete="off" /></label>
            <label className="guided-launch-opt-in"><input type="checkbox" checked={adminReviewed} disabled={adminDigest.trim() !== adminReview.digest} onChange={(event) => setAdminReviewed(event.target.checked)} /> I reviewed this exact local plan and digest before deciding</label>
            <div className="guided-launch-actions">
              <Button type="button" size="sm" variant="primary" loading={pending === 'approve'} disabled={!canDecide || pending !== null || adminReceipt !== null} onClick={() => void adminAction('approve')}>Approve reviewed digest</Button>
              <Button type="button" size="sm" variant="danger" loading={pending === 'reject'} disabled={!canDecide || pending !== null || adminReceipt !== null} onClick={() => void adminAction('reject')}>Reject reviewed digest</Button>
            </div>
          </div>}
          {adminFailure && <RetryNotice failure={adminFailure} pending={pending} onRetry={() => void adminAction(adminFailure.action === 'approve' ? 'approve' : 'reject', adminFailure.intent)} />}
          {adminReceipt && <ReceiptView title="Durable administrator receipt" receipt={adminReceipt} review={adminReview} />}
        </article>
      </div>}
      {statusError && <div className="guided-launch-error" role="alert">{statusError}</div>}
      <ConfirmDialog
        open={confirmCancel}
        title="Cancel approval request?"
        message="Cancel this pending or approved local launch request?"
        consequence="Cancellation is terminal. This review cannot be submitted for a local dry run afterward."
        confirmLabel="Cancel request"
        confirmIcon="fa-ban"
        danger
        onClose={() => setConfirmCancel(false)}
        onConfirm={() => { setConfirmCancel(false); void operatorAction('cancel') }}
      />
    </section>
  )
}

function operatorActionName(action: LaunchReviewAction): 'request' | 'submit' | 'cancel' {
  if (action === 'submit' || action === 'cancel') return action
  return 'request'
}

function blockingFindings(review: LaunchReview | null): number {
  if (!review) return 0
  return [...review.scenario.discovery.findings, ...review.scenario.plan.findings, ...review.scenario.readiness.findings]
    .filter((finding) => finding.severity === 'block').length
}

function isLocalReadyReview(review: LaunchReview | null, blockers: number): boolean {
  return Boolean(review && review.scenario.plan.intent.environment === 'local' && review.scenario.readiness.status === 'ready' && blockers === 0)
}

function approvalError(caught: unknown): string {
  if (caught instanceof ApiError && caught.status === 409) return `Conflict: ${caught.message} Refresh the durable status and review the current digest before retrying the same request.`
  return `${caught instanceof Error ? caught.message : 'The approval action outcome is unknown.'} Retry with the same idempotency key.`
}

function RetryNotice({ failure, pending, onRetry }: { failure: FailedApprovalAction; pending: ApprovalPending | null; onRetry: () => void }) {
  return <div className="guided-launch-error" role="alert"><span>{failure.message}</span><Button type="button" size="sm" disabled={pending !== null} onClick={onRetry}>Retry same request</Button></div>
}

function ReceiptView({ title, receipt, review, recoverRehearsal = false }: { title: string; receipt: LaunchReviewReceipt; review: LaunchReview | null; recoverRehearsal?: boolean }) {
  const mismatched = Boolean(review && receipt.digest !== review.digest)
  return <div className="guided-launch-receipt" role="status">
    <strong>{title}</strong>
    {mismatched && <div className="guided-launch-error">Receipt digest conflicts with the currently loaded review. Reload and review before acting.</div>}
    <dl>
      <div><dt>Status</dt><dd>{receipt.status}</dd></div>
      <div><dt>Review</dt><dd>{receipt.reviewId}</dd></div>
      <div><dt>Digest</dt><dd><code>{receipt.digest}</code></dd></div>
      <div><dt>Requester</dt><dd>{receipt.requester}</dd></div>
      {receipt.decider && <div><dt>Decider</dt><dd>{receipt.decider}</dd></div>}
      {receipt.operationId && <div><dt>Dry-run operation</dt><dd>{receipt.operationId}</dd></div>}
      <div><dt>Updated</dt><dd><time dateTime={receipt.updatedAt}>{receipt.updatedAt}</time></dd></div>
    </dl>
    {!mismatched && receipt.status === 'rehearsed' && receipt.operationId && review && <RecoveryQualification review={review} operationId={receipt.operationId} recoverOnMount={recoverRehearsal} />}
  </div>
}

const rehearsalModes: { value: RehearsalMode; label: string; workloadKind?: Workload['kind'] }[] = [
  { value: 'healthy', label: 'Healthy' },
  { value: 'failed-route', label: 'Failed route (endpoint)', workloadKind: 'endpoint' },
  { value: 'failed-canary', label: 'Failed canary (worker)', workloadKind: 'worker' },
  { value: 'stale', label: 'Stale observations' },
  { value: 'interrupted', label: 'Interrupted run' },
]

function RecoveryQualification({ review, operationId, recoverOnMount = false }: { review: LaunchReview; operationId: string; recoverOnMount?: boolean }) {
  const [mode, setMode] = useState<RehearsalMode>('healthy')
  const [result, setResult] = useState<RehearsalResult | null>(null)
  const [pending, setPending] = useState<'run' | 'load' | null>(null)
  const [error, setError] = useState<string | null>(null)
  const workloadKinds = new Set(review.scenario.plan.intent.workloads.map((workload) => workload.kind))
  const recovered = useRef(false)

  useEffect(() => {
    if (!recoverOnMount || recovered.current) return
    recovered.current = true
    void loadPrevious()
  }, [recoverOnMount])

  async function submit() {
    if (pending) return
    const intent = durableIntent(`launch-review:${review.id}:rehearsal:${mode}`, { reviewId: review.id, operationId, mode })
    setPending('run')
    setError(null)
    setResult(null)
    try {
      const next = await runLaunchRehearsal({ id: review.id, operationId, mode, idempotencyKey: intent.key })
      clearDurableIntent(intent)
      setResult(next)
    } catch (caught) {
      setError(`${caught instanceof Error ? caught.message : 'The local qualification outcome is unknown.'} Retry to use the same idempotency key.`)
    } finally {
      setPending(null)
    }
  }

  async function loadPrevious() {
    if (pending) return
    setPending('load')
    setError(null)
    setResult(null)
    try {
      setResult(await getLatestLaunchRehearsal({ id: review.id, operationId }))
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 404) {
        setResult(null)
        setError('No previous local qualification exists for this rehearsed review.')
      } else {
        setError(caught instanceof Error ? caught.message : 'The previous local qualification could not be loaded.')
      }
    } finally {
      setPending(null)
    }
  }

  return <section className="guided-launch-qualification" aria-labelledby="guided-qualification-title">
    <header><div><strong id="guided-qualification-title">M3 local recovery qualification</strong><span>Local simulation only</span></div><p>Runs a toy-service recovery scenario. It does not perform a real rollout or contact Fleet, staging, or live services.</p></header>
    <div className="guided-launch-qualification-controls">
      <label>Simulation mode<select value={mode} disabled={pending !== null} onChange={(event) => setMode(rehearsalMode(event.target.value))}>{rehearsalModes.map((option) => <option key={option.value} value={option.value} disabled={option.workloadKind !== undefined && !workloadKinds.has(option.workloadKind)}>{option.label}</option>)}</select></label>
      <div className="guided-launch-actions">
        <Button type="button" size="sm" variant="primary" loading={pending === 'run'} disabled={pending !== null} onClick={() => void submit()}>Run local simulation</Button>
        <Button type="button" size="sm" loading={pending === 'load'} disabled={pending !== null} onClick={() => void loadPrevious()}>Load previous result</Button>
      </div>
    </div>
    {error && <div className="guided-launch-error" role="alert">{error}</div>}
    {result && <RehearsalResultView result={result} />}
  </section>
}

function rehearsalMode(value: string): RehearsalMode {
  const match = rehearsalModes.find((option) => option.value === value)
  if (!match) throw new Error('Select a supported local simulation mode.')
  return match.value
}

function RehearsalResultView({ result }: { result: RehearsalResult }) {
  return <div className="guided-launch-qualification-result">
    <strong>Local simulation result</strong>
    <dl>
      <div><dt>Status</dt><dd>{result.status}</dd></div>
      <div><dt>Mode</dt><dd>{result.mode}</dd></div>
      <div><dt>Attempted revision</dt><dd><code>{result.revision}</code></dd></div>
      <div><dt>Active revision</dt><dd><code>{result.activeRevision || 'No verified revision'}</code></dd></div>
      <div><dt>Verification</dt><dd>{result.verification.status}</dd></div>
      <div><dt>Updated</dt><dd><time dateTime={result.updatedAt}>{result.updatedAt}</time></dd></div>
    </dl>
    {result.verification.findings.length > 0 && <div><strong>Findings</strong><ul>{result.verification.findings.map((finding) => <li key={`${finding.code}:${finding.message}`}><span>{finding.severity}: {finding.message}</span><small>{finding.action}</small></li>)}</ul></div>}
    <div><strong>Timeline</strong>{result.events.length > 0 ? <ol>{result.events.map((event, index) => <li key={`${index}:${event}`}>{event}</li>)}</ol> : <p>No timeline events reported.</p>}</div>
    <div><strong>Observations</strong>{result.observations.length > 0 ? <ul>{result.observations.map((observation) => <li key={`${observation.name}:${observation.signal}:${observation.observedAt}`}><span><b>{observation.name}</b> · {observation.signal} · {observation.result}</span><small><code>{observation.revision}</code> at <time dateTime={observation.observedAt}>{observation.observedAt}</time></small></li>)}</ul> : <p>No observations reported.</p>}</div>
  </div>
}
