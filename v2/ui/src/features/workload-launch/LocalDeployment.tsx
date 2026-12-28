import { useEffect, useRef, useState } from 'react'
import { Button, ConfirmDialog } from '../../components/ui/index.ts'
import { ApiError } from '../../lib/api.ts'
import { clearDurableIntent, durableIntent, type DurableIntent } from '../../lib/durableIntent.ts'
import { actOnLocalDeployment, getLocalDeployment, type LocalDeploymentAction, type LocalDeploymentReceipt } from './LocalDeployment.ts'

import './guided-launch.css'

interface LocalDeploymentProps {
  recheckEvidence?: (id: string) => Promise<boolean>
  reviewId: string
  digest: string
  revision: string
}

type FailedAttempt =
  | { kind: 'retryable'; action: LocalDeploymentAction; intent: DurableIntent; message: string }
  | { kind: 'terminal'; message: string }

export function LocalDeployment({ reviewId, digest, revision, recheckEvidence }: LocalDeploymentProps) {
  const [receipt, setReceipt] = useState<LocalDeploymentReceipt | null>(null)
  const [loading, setLoading] = useState(true)
  const [missing, setMissing] = useState(false)
  const [pending, setPending] = useState<LocalDeploymentAction | 'refresh' | null>(null)
  const [confirming, setConfirming] = useState<LocalDeploymentAction | null>(null)
  const [failure, setFailure] = useState<FailedAttempt | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [announcement, setAnnouncement] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const requestSequence = useRef(0)
  const pendingRef = useRef(false)
  const announcedState = useRef<string | null>(null)

  useEffect(() => {
    pendingRef.current = false
    announcedState.current = null
    setAnnouncement(null)
    void refresh()
    return () => { requestSequence.current++ }
  }, [reviewId, digest, revision])

  useEffect(() => {
    if (!receipt) return
    const signature = announcementSignature(receipt)
    if (signature === announcedState.current) return
    announcedState.current = signature
    setAnnouncement(executionAnnouncement(receipt))
  }, [receipt])

  useEffect(() => {
    if (receipt?.status !== 'running') return
    const interval = window.setInterval(() => {
      if (document.visibilityState === 'visible') void refresh()
    }, 5000)
    return () => window.clearInterval(interval)
  }, [receipt?.status, reviewId, digest, revision])

  useEffect(() => {
    const onVisibility = () => {
      if (document.visibilityState === 'visible') void refresh()
    }
    document.addEventListener('visibilitychange', onVisibility)
    return () => document.removeEventListener('visibilitychange', onVisibility)
  }, [reviewId, digest, revision])

  async function refresh() {
    if (pendingRef.current) return
    const token = ++requestSequence.current
    pendingRef.current = true
    setConfirming(null)
    setPending('refresh')
    setLoading(true)
    setMissing(false)
    setFailure(null)
    setNotice(null)
    setError(null)
    try {
      let next = await getLocalDeployment({ reviewId, digest, revision })
      if (token === requestSequence.current && next.reason === 'review_recheck_required' && recheckEvidence) {
        if (await recheckEvidence(reviewId) && token === requestSequence.current) {
          next = await getLocalDeployment({ reviewId, digest, revision })
        }
      }
      if (token === requestSequence.current) {
        setReceipt(next)
        setMissing(false)
        setConfirming(null)
      }
    } catch (caught) {
      if (token !== requestSequence.current) return
      if (caught instanceof ApiError && caught.status === 404) {
        setReceipt(null)
        setMissing(true)
      } else {
        setError(deploymentError(caught))
      }
    } finally {
      if (token === requestSequence.current) {
        pendingRef.current = false
        setPending(null)
        setLoading(false)
      }
    }
  }

  async function execute(action: LocalDeploymentAction, retryIntent?: DurableIntent) {
    if (!receipt || pendingRef.current || error || (failure && !retryIntent)) return
    if (availableAction(receipt) !== action) return
    const before = receipt
    const intent = retryIntent ?? durableIntent(`launch-review:${reviewId}:local-execution:${action}`, {
      reviewId,
      digest,
      revision,
      artifact: receipt.artifact,
      target: receipt.target,
      action,
      priorOperation: receipt.operationId,
    })
    setConfirming(null)
    pendingRef.current = true
    setPending(action)
    setFailure(null)
    setNotice(null)
    setError(null)
    try {
      const next = await actOnLocalDeployment({ reviewId, digest, revision, artifact: receipt.artifact, target: receipt.target, action, idempotencyKey: intent.key })
      clearDurableIntent(intent)
      setReceipt(next)
      setMissing(false)
    } catch (caught) {
      const knownRejection = caught instanceof ApiError && (caught.status === 404 || caught.status === 409)
      if (knownRejection) {
        clearDurableIntent(intent)
        if (caught.status === 404) {
          setReceipt(null)
          setMissing(true)
        }
        setFailure({ kind: 'terminal', message: deploymentError(caught) })
        return
      }
      try {
        const reconciled = await getLocalDeployment({ reviewId, digest, revision })
        setReceipt(reconciled)
        if (before.artifact !== reconciled.artifact || before.target !== reconciled.target) {
          setFailure({ kind: 'terminal', message: 'The grant changed. Refresh status and review the new artifact before continuing.' })
          return
        }
        if (changedAfterAttempt(before, reconciled)) {
          clearDurableIntent(intent)
          setNotice('The reply was lost, but the execution state was recovered safely without another submission.')
          return
        }
        if (availableAction(reconciled) !== action) {
          setFailure({ kind: 'terminal', message: 'The attempt is on hold. Refresh status before continuing.' })
          return
        }
      } catch { /* preserve the original failure and retry key */ }
      setFailure({ kind: 'retryable', action, intent, message: deploymentError(caught) })
    } finally {
      pendingRef.current = false
      setPending(null)
      setLoading(false)
    }
  }

  const primaryAction = receipt && !error && !failure ? availableAction(receipt) : null
  const refreshButton = <Button type="button" size="sm"
    variant={!primaryAction && failure?.kind !== 'retryable' ? 'primary' : 'secondary'}
    loading={pending === 'refresh'} disabled={pending !== null}
    onClick={() => void refresh()}>Refresh execution status</Button>

  return <section className="guided-launch-section" aria-labelledby="guided-local-execution-title">
    <div className="guided-launch-step"><span>5</span><div><strong id="guided-local-execution-title">Local execution</strong><p>This step runs on the local guest. It requires a grant for this review.</p></div></div>
    {loading && !receipt && <p className="guided-launch-empty" role="status">Checking the local execution grant…</p>}
    {missing && <div className="guided-launch-notice" role="status">No local execution grant exists for this rehearsed review.</div>}
    {!receipt && (missing || error) && refreshButton}
    {receipt && <article className="guided-launch-approval-card guided-local-deployment">
      <header>
        <div><strong>Shared local executor</strong><small>Local guest only</small></div>
        <span className={`guided-local-status is-${receipt.status}`}>{receipt.status === 'rolled-back' ? 'Rolled back' : receipt.status}</span>
      </header>
      <div className="guided-local-revisions">
        <section aria-label="Active revision">
          <span>Active</span>
          <strong>{receipt.activeRevision ? shortRevision(receipt.activeRevision) : 'Not observed'}</strong>
          <small>{activeHealthLabel(receipt)}</small>
          <small>Repair: {repairLabel(receipt)}</small>
        </section>
        <section aria-label="Candidate revision">
          <span>Candidate</span>
          <strong>{shortRevision(receipt.revision)}</strong>
          <small>{receipt.activeRevision === receipt.revision ? 'Matches active revision' : receipt.status === 'rolled-back' ? 'Not promoted' : 'Awaiting local execution'}</small>
        </section>
      </div>
      <div className={`guided-local-guidance${isDeployBlocked(receipt) ? ' is-blocked' : ''}`} role="note">
        {failure?.kind === 'retryable' ? <>
          <strong>Outcome unknown</strong>
          <span>Refresh to check the last attempt. Retrying sends the same request with its original key.</span>
        </> : error || failure ? <>
          <strong>Refresh before continuing</strong>
          <span>These are the last known details. Check execution status before starting another operation.</span>
        </> : <>
          <strong>{guidanceTitle(receipt)}</strong>
          <span>{recheckEvidence && receipt.reason === 'review_recheck_required'
            ? 'Guest checks are incomplete. Refresh execution status to check again without deploying. If still blocked, check inventory and review evidence.'
            : nextRecoveryAction(receipt)}</span>
        </>}
      </div>
      <div className="guided-launch-actions guided-local-actions">
        {primaryAction === 'deploy' && <Button type="button" size="sm" variant="primary" disabled={pending !== null} onClick={() => setConfirming('deploy')}>{receipt.status === 'rolled-back' ? 'Review and retry' : 'Deploy to local guest'}</Button>}
        {primaryAction === 'recover' && <Button type="button" size="sm" variant="danger" disabled={pending !== null} onClick={() => setConfirming('recover')}>Recover local guest</Button>}
        {failure?.kind === 'retryable' && <Button type="button" size="sm" variant="primary" disabled={pending !== null} onClick={() => void execute(failure.action, failure.intent)}>Retry same attempt</Button>}
        {refreshButton}
      </div>
      <details className="guided-local-details">
        <summary>Technical details</summary>
        <dl>
          <div><dt>Review</dt><dd><code>{receipt.reviewId}</code></dd></div>
          <div><dt>Candidate</dt><dd><code>{receipt.revision}</code></dd></div>
          <div><dt>Artifact</dt><dd><code>{receipt.artifact}</code></dd></div>
          <div><dt>Target</dt><dd>{receipt.target}</dd></div>
          <div><dt>Operation</dt><dd><code>{receipt.operationId}</code></dd></div>
          <div><dt>Active</dt><dd><code>{receipt.activeRevision || 'Not observed'}</code></dd></div>
          <div><dt>Repair</dt><dd>{repairLabel(receipt)}</dd></div>
          <div><dt>Health checked</dt><dd>{receipt.diagnostics?.checkedAt ? <time dateTime={receipt.diagnostics.checkedAt}>{formatCheckedAt(receipt.diagnostics.checkedAt)}</time> : 'Not reported'}</dd></div>
          <div><dt>Historical checkpoint</dt><dd>{receipt.observedAt ? <time dateTime={receipt.observedAt}>{receipt.observedAt}</time> : 'Not observed'}</dd></div>
          <div><dt>Reason</dt><dd>{humanReason(receipt.reason)}</dd></div>
        </dl>
        <p>Health applies to the active revision. The historical checkpoint records an execution observation and is not a current health check.</p>
      </details>
      {receipt.timeline.length > 0 && <section className="guided-local-history" aria-labelledby="guided-local-history-title">
        <div><h4 id="guided-local-history-title">Execution history</h4><span>{receipt.timeline.length}</span></div>
        <details>
          <summary>Show historical checkpoints</summary>
          <ol>
            {receipt.timeline.map((item, index) => <li key={`${item.operationId}:${item.observedAt}:${index}`}>
              <div><strong>{statusLabel(item.stage)}</strong><time dateTime={item.observedAt}>{formatCheckedAt(item.observedAt)}</time></div>
              <code>{item.operationId}</code>
              {item.reason && <span>{humanReason(item.reason)}</span>}
            </li>)}
          </ol>
        </details>
      </section>}
    </article>}
    {announcement && <div className="guided-local-announcement" role="status">{announcement}</div>}
    {notice && <div className="guided-launch-notice" role="status">{notice}</div>}
    {failure && <div className="guided-launch-error" role="alert">{failure.message}</div>}
    {error && <div className="guided-launch-error" role="alert">{error}</div>}
    <ConfirmDialog
      open={confirming !== null}
      title={confirming === 'recover' ? 'Recover local guest?' : 'Deploy to local guest?'}
      message={`Confirm ${confirming ?? 'execution'} for revision ${revision} using the exact granted artifact.`}
      consequence="This starts a real operation in the explicitly enabled local lab. It is not a simulation or external deployment."
      confirmLabel={confirming === 'recover' ? 'Confirm recovery' : 'Confirm local deployment'}
      danger={confirming === 'recover'}
      onClose={() => setConfirming(null)}
      onConfirm={() => { if (confirming) void execute(confirming) }}
    />
  </section>
}

function availableAction(receipt: LocalDeploymentReceipt): LocalDeploymentAction | null {
  if (receipt.status === 'running') return null
  if (receipt.canRecover) return 'recover'
  if (receipt.status === 'attention' || receipt.status === 'interrupted' || receipt.status === 'verified') return null
  return receipt.canDeploy && !isDeployBlocked(receipt) ? 'deploy' : null
}

function nextRecoveryAction(receipt: LocalDeploymentReceipt): string {
  if (receipt.reason === 'inventory_clock_skew') return 'The guest clock is ahead. Sync the guest clock, then refresh execution status.'
  if (receipt.reason === 'inventory_unavailable') return 'Guest inventory is unavailable. Restore inventory reporting, then refresh execution status.'
  if (receipt.reason === 'review_recheck_required') return 'The review no longer passes preflight. Refresh the evidence and review the deployment again.'
  if (receipt.reason === 'admission_hold') return 'An admission hold blocks deployment. Resolve the hold, then refresh execution status.'
  if (receipt.status === 'running') return 'Verification is in progress. This view refreshes automatically.'
  if (receipt.canRecover) return 'Review the last attempt, then confirm recovery to reconcile the guest with its saved state.'
  if (receipt.status === 'interrupted' || receipt.status === 'attention') return 'Refresh execution status to check whether recovery is available. Leave the current revision in place.'
  if (healthHold(receipt)) return 'Check the active worker, then refresh status before continuing.'
  if (repairHold(receipt)) return receipt.diagnostics?.repair === 'paused'
    ? 'Repair is paused. Review the last attempt and resolve the repair failure before deploying.'
    : 'Confirm repair is enabled or manual, then refresh execution status.'
  if (receipt.status === 'verified') return 'Deployment verified. No further action is needed.'
  if (receipt.canDeploy) return receipt.status === 'rolled-back'
    ? 'Review the candidate before retrying. Confirming starts a new attempt.'
    : 'Review the revision and artifact before confirming deployment.'
  return 'Refresh status after the operator resolves the hold.'
}

const deployBlockingReasons = new Set(['inventory_clock_skew', 'inventory_unavailable', 'admission_hold', 'review_recheck_required'])

function healthHold(receipt: LocalDeploymentReceipt): boolean {
  return Boolean(receipt.diagnostics && receipt.diagnostics.health !== 'healthy' && receipt.diagnostics.health !== 'idle')
}

function repairHold(receipt: LocalDeploymentReceipt): boolean {
  return Boolean(receipt.diagnostics && receipt.diagnostics.repair !== 'enabled' && receipt.diagnostics.repair !== 'manual')
}

function isDeployBlocked(receipt: LocalDeploymentReceipt): boolean {
  return healthHold(receipt) || repairHold(receipt) || deployBlockingReasons.has(receipt.reason)
}

function guidanceTitle(receipt: LocalDeploymentReceipt): string {
  if (receipt.reason === 'inventory_clock_skew') return 'Guest clock needs attention'
  if (receipt.reason === 'inventory_unavailable') return 'Inventory is unavailable'
  if (receipt.reason === 'review_recheck_required') return 'Review required'
  if (receipt.reason === 'admission_hold') return 'Deployment is on hold'
  if (receipt.status === 'running') return 'Deployment is running'
  if (healthHold(receipt)) return 'Check active revision health'
  if (repairHold(receipt)) return receipt.diagnostics?.repair === 'paused' ? 'Repair is paused' : 'Check repair mode'
  if (receipt.canRecover) return receipt.reason ? `${humanReason(receipt.reason)}. Recovery is available` : 'Recovery is available'
  if (receipt.status === 'interrupted' || receipt.status === 'attention') return receipt.reason ? humanReason(receipt.reason) : 'Execution needs attention'
  if (receipt.status === 'rolled-back') return receipt.reason ? `Rolled back · ${humanReason(receipt.reason)}` : 'Deployment rolled back'
  if (receipt.status === 'verified') return 'Active revision verified'
  if (receipt.canDeploy) return 'Ready for confirmation'
  return 'Operator action required'
}

function activeHealthLabel(receipt: LocalDeploymentReceipt): string {
  const health = receipt.diagnostics?.health
  const checked = receipt.diagnostics?.checkedAt
  if (!health) return 'Health not reported'
  return `${statusLabel(health)}${checked ? ` · ${formatCheckedAt(checked)}` : ''}`
}

function repairLabel(receipt: LocalDeploymentReceipt): string {
  const repair = receipt.diagnostics?.repair
  return repair ? statusLabel(repair) : 'Not reported'
}

function formatCheckedAt(value: string): string {
  return new Intl.DateTimeFormat('en', {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    hour12: false,
    timeZone: 'UTC',
    timeZoneName: 'short',
  }).format(new Date(value))
}

function shortRevision(value: string): string {
  return value.slice(0, 8)
}

function statusLabel(value: string): string {
  return value.replaceAll('-', ' ').replace(/(^|\s)\S/g, character => character.toUpperCase())
}

function humanReason(reason: string): string {
  if (!reason) return 'None reported'
  const labels: Record<string, string> = {
    inventory_clock_skew: 'Guest clock is ahead',
    inventory_unavailable: 'Guest inventory is unavailable',
    admission_hold: 'Admission hold',
    review_recheck_required: 'Review required',
    worker_canary_failed: 'Worker canary failed',
    transport_lost: 'Connection was interrupted',
  }
  return labels[reason] ?? statusLabel(reason.replaceAll('_', ' '))
}

function announcementSignature(receipt: LocalDeploymentReceipt): string {
  return [
    receipt.status,
    receipt.operationId,
    receipt.activeRevision,
    receipt.reason,
    receipt.canDeploy,
    receipt.canRecover,
    receipt.diagnostics?.health ?? '',
    receipt.diagnostics?.repair ?? '',
    receipt.diagnostics?.alert ?? '',
  ].join('|')
}

function executionAnnouncement(receipt: LocalDeploymentReceipt): string {
  const active = receipt.activeRevision ? ` Active revision ${shortRevision(receipt.activeRevision)}.` : ''
  return `Execution status: ${statusLabel(receipt.status)}.${active}`
}

function changedAfterAttempt(before: LocalDeploymentReceipt, after: LocalDeploymentReceipt): boolean {
  return before.status !== after.status
    || before.operationId !== after.operationId
    || before.activeRevision !== after.activeRevision
}

function deploymentError(caught: unknown): string {
  if (caught instanceof ApiError && caught.status === 404) return 'The local execution grant is no longer available. Refresh after an operator provisions a new exact grant.'
  if (caught instanceof ApiError && caught.status === 409) return `Execution is blocked by a conflict or hold: ${caught.message}`
  if (caught instanceof ApiError && caught.status === 503) return `The local executor is unavailable: ${caught.message}`
  return `${caught instanceof Error ? caught.message : 'The local execution outcome is unknown.'} Reconcile status or retry the same attempt.`
}
