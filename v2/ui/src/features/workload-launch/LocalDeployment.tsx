import { useEffect, useRef, useState } from 'react'
import { Button, ConfirmDialog } from '../../components/ui/index.ts'
import { ApiError } from '../../lib/api.ts'
import { clearDurableIntent, durableIntent, type DurableIntent } from '../../lib/durableIntent.ts'
import { actOnLocalDeployment, getLocalDeployment, type LocalDeploymentAction, type LocalDeploymentReceipt } from './LocalDeployment.ts'

interface LocalDeploymentProps {
  reviewId: string
  digest: string
  revision: string
}

type FailedAttempt =
  | { kind: 'retryable'; action: LocalDeploymentAction; intent: DurableIntent; message: string }
  | { kind: 'terminal'; message: string }

export function LocalDeployment({ reviewId, digest, revision }: LocalDeploymentProps) {
  const [receipt, setReceipt] = useState<LocalDeploymentReceipt | null>(null)
  const [loading, setLoading] = useState(true)
  const [missing, setMissing] = useState(false)
  const [pending, setPending] = useState<LocalDeploymentAction | 'refresh' | null>(null)
  const [confirming, setConfirming] = useState<LocalDeploymentAction | null>(null)
  const [failure, setFailure] = useState<FailedAttempt | null>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const requestSequence = useRef(0)
  const pendingRef = useRef(false)

  useEffect(() => {
    pendingRef.current = false
    void refresh()
    return () => { requestSequence.current++ }
  }, [reviewId, digest, revision])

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
    setFailure(null)
    setNotice(null)
    setError(null)
    try {
      const next = await getLocalDeployment({ reviewId, digest, revision })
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
    if (!retryIntent && ((action === 'deploy' && !receipt.canDeploy) || (action === 'recover' && !receipt.canRecover))) return
    const before = receipt
    const intent = retryIntent ?? durableIntent(`launch-review:${reviewId}:local-execution:${action}`, {
      reviewId,
      digest,
      revision,
      artifact: receipt.artifact,
      target: receipt.target,
      action,
      attempt: crypto.randomUUID(),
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
        if (changedAfterAttempt(before, reconciled)) {
          clearDurableIntent(intent)
          setNotice('The reply was lost, but the execution state was recovered safely without another submission.')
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

  const canDeploy = Boolean(receipt?.canDeploy && !error && !failure)
  const canRecover = Boolean(receipt?.canRecover && !error && !failure)

  return <section className="guided-launch-section" aria-labelledby="guided-local-execution-title">
    <div className="guided-launch-step"><span>5</span><div><strong id="guided-local-execution-title">Local execution</strong><p>Execution is separate from the simulation. It requires an exact operator-provisioned grant for this review and local guest.</p></div></div>
    {loading && !receipt && <p className="guided-launch-empty" role="status">Checking the local execution grant…</p>}
    {missing && <div className="guided-launch-notice" role="status">No local execution grant exists for this rehearsed review.</div>}
    {receipt && <article className="guided-launch-approval-card">
      <header><strong>Shared local executor</strong><span>{receipt.status}</span></header>
      <p>Only the original requester can read or use this exact, expiring grant. Nothing runs until you confirm an action.</p>
      <dl>
        <div><dt>Review</dt><dd>{receipt.reviewId}</dd></div>
        <div><dt>Revision</dt><dd><code>{receipt.revision}</code></dd></div>
        <div><dt>Artifact</dt><dd><code>{receipt.artifact}</code></dd></div>
        <div><dt>Target</dt><dd>{receipt.target}</dd></div>
        <div><dt>Operation</dt><dd>{receipt.operationId}</dd></div>
        <div><dt>Active revision</dt><dd><code>{receipt.activeRevision || 'Not observed'}</code></dd></div>
        <div><dt>Observed</dt><dd>{receipt.observedAt ? <time dateTime={receipt.observedAt}>{receipt.observedAt}</time> : 'Not observed'}</dd></div>
        <div><dt>Reason</dt><dd>{receipt.reason || 'None'}</dd></div>
      </dl>
      <div className="guided-launch-actions">
        {canDeploy && <Button type="button" size="sm" variant="primary" disabled={pending !== null} onClick={() => setConfirming('deploy')}>Deploy to local guest</Button>}
        {canRecover && <Button type="button" size="sm" variant="danger" disabled={pending !== null} onClick={() => setConfirming('recover')}>Recover local guest</Button>}
        <Button type="button" size="sm" loading={pending === 'refresh'} disabled={pending !== null} onClick={() => void refresh()}>Refresh execution status</Button>
      </div>
      <div className="guided-launch-notice" role="note">{nextRecoveryAction(receipt)}</div>
      {receipt.timeline.length > 0 && <section aria-labelledby="guided-local-history-title">
        <h4 id="guided-local-history-title">Execution history</h4>
        <p>Historical observations for this revision. History never starts an operation.</p>
        <ol>
          {receipt.timeline.map((item, index) => <li key={`${item.operationId}:${item.observedAt}:${index}`}>
            <strong>{item.stage}</strong> · <time dateTime={item.observedAt}>{item.observedAt}</time><br />
            <code>{item.operationId}</code>{item.reason ? ` · ${item.reason}` : ''}
          </li>)}
        </ol>
      </section>}
    </article>}
    {notice && <div className="guided-launch-notice" role="status">{notice}</div>}
    {failure && <div className="guided-launch-error" role="alert"><span>{failure.message}</span>{failure.kind === 'retryable' && <Button type="button" size="sm" disabled={pending !== null} onClick={() => void execute(failure.action, failure.intent)}>Retry same attempt</Button>}</div>}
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

function nextRecoveryAction(receipt: LocalDeploymentReceipt): string {
  if (receipt.canRecover) return 'Review the last attempt, then confirm recovery to reconcile the guest with its saved state.'
  if (receipt.status === 'running') return 'Verification is in progress. This view refreshes automatically.'
  if (receipt.status === 'verified') return 'Deployment verified. No further action is needed.'
  if (receipt.canDeploy) return receipt.status === 'rolled-back'
    ? 'The previous revision is active. Review the failure before trying again.'
    : 'Review the revision and artifact before confirming deployment.'
  return 'Refresh status after the operator resolves the hold.'
}

function changedAfterAttempt(before: LocalDeploymentReceipt, after: LocalDeploymentReceipt): boolean {
  return before.status !== after.status
    || before.operationId !== after.operationId
    || before.activeRevision !== after.activeRevision
    || before.observedAt !== after.observedAt
}

function deploymentError(caught: unknown): string {
  if (caught instanceof ApiError && caught.status === 404) return 'The local execution grant is no longer available. Refresh after an operator provisions a new exact grant.'
  if (caught instanceof ApiError && caught.status === 409) return `Execution is blocked by a conflict or hold: ${caught.message}`
  if (caught instanceof ApiError && caught.status === 503) return `The local executor is unavailable: ${caught.message}`
  return `${caught instanceof Error ? caught.message : 'The local execution outcome is unknown.'} Reconcile status or retry the same attempt.`
}
