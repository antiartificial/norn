import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { apiFetch } from '../lib/api.ts'
import { GuidedLaunch } from '../features/workload-launch/GuidedLaunch.tsx'
import { getLaunchInbox, getLaunchReviews, parseRehearsalResult, type LaunchReviewSummary as Entry, type RehearsalResult } from '../features/workload-launch/reviewApi.ts'
import { useRuntimeContext } from '../runtime/AppRuntime.tsx'
import { Button, Modal } from './ui/index.ts'

export function LaunchActivity({ app }: { app?: string }) {
  const { capabilities, sessionEpoch } = useRuntimeContext()
  if (!capabilities?.features.includes('guided-launch-v1')) return null
  const admin = capabilities.auth?.principal?.scopes.includes('admin') === true
  return <ReviewPicker key={JSON.stringify([sessionEpoch, app, admin])} executorEnabled={capabilities.features.includes('launch-executor-local-v1')} app={app} admin={admin} epoch={sessionEpoch} />
}

function ReviewPicker({ app, admin, epoch, executorEnabled }: { executorEnabled: boolean; app?: string; admin: boolean; epoch?: number }) {
  const [view, setView] = useState<'reviews' | 'inbox' | null>(null)
  const [selected, select] = useState<Entry | null>(null)
  const [attentionOnly, setAttentionOnly] = useState(false)
  const history = useQuery({
    queryKey: ['launch-activity', epoch, view],
    queryFn: () => view === 'inbox' ? getLaunchInbox() : getLaunchReviews(),
    enabled: !!view && !selected, gcTime: 0, retry: false, refetchInterval: 15000,
  })
  const rows = history.data?.filter(row =>
    (!app || row.app === app)
    && (view !== 'inbox' || row.status === 'pending')
    && (!attentionOnly || needsAttention(row)),
  )
  const close = () => { select(null); setView(null) }
  return <>
    <Button onClick={() => setView('reviews')}>Launch history</Button>
    {admin && !app && <Button onClick={() => setView('inbox')}>Approval inbox</Button>}
    <Modal open={!!view} title={view === 'inbox' ? 'Approval inbox' : 'Launch history'} onClose={close} size="lg">
      {selected ? <>
        <Button size="sm" onClick={() => { select(null); void history.refetch() }}>Back to list</Button>
        {selected.operationId && <AttemptList row={selected} epoch={epoch} />}
        <GuidedLaunch executorEnabled={executorEnabled} initialReviewId={selected.reviewId} initialInbox={view === 'inbox'} />
      </> : history.isError ? <p role="alert">Reviews unavailable. <Button onClick={() => void history.refetch()}>Try again</Button></p>
        : !rows ? <p role="status">Loading reviews…</p>
        : <>{view === 'reviews' && <div role="group" aria-label="History filters">
          <Button size="sm" aria-pressed={attentionOnly} onClick={() => setAttentionOnly(current => !current)}>Needs attention</Button>
        </div>}{!rows.length ? <p>{view === 'inbox' ? 'No requests awaiting your decision.' : 'No recent reviews for this selection.'}</p> : <div className="compact-list">{rows.map(row =>
          <div className="compact-row" key={row.reviewId}>
            <strong>{row.app}</strong><span>{row.status}</span>
            <small>Requested <code>{shortRevision(row.revision)}</code> · Active at observation <code>{shortRevision(row.activeRevision)}</code></small>
            {row.observedAt && <small>Past observation: <time dateTime={row.observedAt}>{new Date(row.observedAt).toLocaleString()}</time> · not live health</small>}
            <small>Next: {view === 'inbox' ? 'Review and decide' : nextActionLabel(row)}</small>
            <small>{row.requester ?? 'Unknown requester'} · {row.reviewId.slice(0, 8)}</small>
            <Button size="sm" disabled={row.status === 'unavailable'} onClick={() => select(row)}>Open review</Button>
          </div>)}</div>}</>}
    </Modal>
  </>
}

function AttemptList({ row, epoch }: { row: Entry; epoch?: number }) {
  const query = useQuery({
    queryKey: ['launch-attempts', epoch, row.reviewId, row.operationId],
    queryFn: async ({ signal }) => {
      const data = await apiFetch<{ results: unknown[] }>(`/api/v1/launch/reviews/${encodeURIComponent(row.reviewId)}/history`, { signal })
      return data.results.map(value => {
        const result = parseRehearsalResult(value, row.reviewId, row.operationId!)
        if (result.revision !== row.revision) throw new Error('Unexpected revision')
        return result
      })
    }, retry: false, gcTime: 0, refetchInterval: 10000,
  })
  if (query.isError) return <p role="alert">Could not verify rehearsal history. <Button onClick={() => void query.refetch()}>Retry</Button></p>
  if (!query.data?.length) return null
  return <details open>
    <summary>API rehearsal history · simulations, past observations only; no live health</summary>
    {query.data.map((item, i) => <AttemptRow key={item.updatedAt + i} item={item} />)}
  </details>
}

function AttemptRow({ item }: { item: RehearsalResult }) {
  const [copyState, setCopyState] = useState<'idle' | 'copied' | 'fallback'>('idle')
  const diagnostic = safeSimulationDiagnostic(item)
  const copyDiagnostic = async () => {
    try {
      if (!navigator.clipboard) throw new Error('Clipboard unavailable')
      await navigator.clipboard.writeText(diagnostic)
      setCopyState('copied')
    } catch {
      setCopyState('fallback')
    }
  }
  return <div className="compact-row">
    <small>Past observation: <time dateTime={item.updatedAt}>{new Date(item.updatedAt).toLocaleString()}</time> · not live health</small>
    <strong>{item.status}</strong>
    <small>Requested <code>{shortRevision(item.revision)}</code> · Active at observation <code>{shortRevision(item.activeRevision)}</code></small>
    <small>{item.observations.map(observation => `${shortRevision(observation.revision)} ${observation.signal} ${observation.result}`).join(' · ')}</small>
    <Button type="button" size="sm" onClick={() => void copyDiagnostic()}>Copy safe diagnostic</Button>
    {copyState === 'copied' && <span role="status">Diagnostic copied.</span>}
    {copyState === 'fallback' && <label>Clipboard unavailable. Select and copy this safe diagnostic.
      <textarea aria-label="Safe diagnostic fallback" readOnly value={diagnostic} />
    </label>}
  </div>
}

function needsAttention(row: Entry): boolean {
  return row.status === 'draft'
    || row.status === 'pending'
    || row.status === 'approved'
    || row.status === 'rejected'
    || row.status === 'unavailable'
    || row.rehearsalStatus === 'rolled-back'
    || row.rehearsalStatus === 'blocked'
    || row.rehearsalStatus === 'interrupted'
}

function nextActionLabel(row: Entry): string {
  if (row.status === 'unavailable') return 'Retry when history is available'
  if (row.rehearsalStatus === 'blocked') return 'Review blockers'
  if (row.rehearsalStatus === 'rolled-back') return 'Review rollback'
  if (row.rehearsalStatus === 'interrupted') return 'Resume simulation'
  switch (row.status) {
    case 'draft': return 'Resume draft'
    case 'pending': return 'Await decision'
    case 'approved': return 'Run simulation'
    case 'rejected': return 'Review rejection'
    case 'cancelled': return 'No action'
    case 'rehearsed': return 'Review simulation'
  }
}

function shortRevision(revision?: string): string {
  return revision ? revision.slice(0, 8) : 'Not observed'
}

function safeSimulationDiagnostic(item: RehearsalResult): string {
  const revisionOrNull = (value: string) => /^[0-9a-f]{40}$/.test(value) ? value : null
  const timeOrNull = (value: string) => /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?Z$/.test(value) ? value : null
  return JSON.stringify({
    kind: 'guided-launch-api-simulation',
    reviewId: /^[a-f0-9]{32}$/.test(item.reviewId) ? item.reviewId : null,
    operationId: /^[A-Za-z0-9_-]{1,128}$/.test(item.operationId) ? item.operationId : null,
    mode: item.mode,
    status: item.status,
    requestedRevision: revisionOrNull(item.revision),
    activeRevision: revisionOrNull(item.activeRevision),
    verificationStatus: item.verification.status,
    observedAt: timeOrNull(item.updatedAt),
    signals: item.observations.slice(0, 64).map(({ revision, signal, result, observedAt }) => ({ revision: revisionOrNull(revision), signal, result, observedAt: timeOrNull(observedAt) })),
  }, null, 2)
}
