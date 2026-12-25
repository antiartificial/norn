import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { apiFetch } from '../lib/api.ts'
import { GuidedLaunch } from '../features/workload-launch/GuidedLaunch.tsx'
import { getLaunchInbox, getLaunchReviews, parseRehearsalResult, type LaunchReviewSummary as Entry } from '../features/workload-launch/reviewApi.ts'
import { useRuntimeContext } from '../runtime/AppRuntime.tsx'
import { Button, Modal } from './ui/index.ts'

export function LaunchActivity({ app }: { app?: string }) {
  const { capabilities, sessionEpoch } = useRuntimeContext()
  if (!capabilities?.features.includes('guided-launch-v1')) return null
  const admin = capabilities.auth?.principal?.scopes.includes('admin') === true
  return <ReviewPicker key={JSON.stringify([sessionEpoch, app, admin])} app={app} admin={admin} epoch={sessionEpoch} />
}

function ReviewPicker({ app, admin, epoch }: { app?: string; admin: boolean; epoch?: number }) {
  const [view, setView] = useState<'reviews' | 'inbox' | null>(null)
  const [selected, select] = useState<Entry | null>(null)
  const history = useQuery({
    queryKey: ['launch-activity', epoch, view],
    queryFn: () => view === 'inbox' ? getLaunchInbox() : getLaunchReviews(),
    enabled: !!view && !selected, gcTime: 0, retry: false, refetchInterval: 15000,
  })
  const rows = history.data?.filter(row => (!app || row.app === app) && (view !== 'inbox' || row.status === 'pending'))
  const close = () => { select(null); setView(null) }
  return <>
    <Button onClick={() => setView('reviews')}>Launch history</Button>
    {admin && !app && <Button onClick={() => setView('inbox')}>Approval inbox</Button>}
    <Modal open={!!view} title={view === 'inbox' ? 'Approval inbox' : 'Launch history'} onClose={close} size="lg">
      {selected ? <>
        <Button size="sm" onClick={() => { select(null); void history.refetch() }}>Back to list</Button>
        {selected.operationId && <AttemptList row={selected} epoch={epoch} />}
        <GuidedLaunch initialReviewId={selected.reviewId} initialInbox={view === 'inbox'} />
      </> : history.isError ? <p role="alert">Reviews unavailable. <Button onClick={() => void history.refetch()}>Try again</Button></p>
        : !rows ? <p role="status">Loading reviews…</p>
        : !rows.length ? <p>{view === 'inbox' ? 'No requests awaiting your decision.' : 'No recent reviews for this selection.'}</p>
        : <div className="compact-list">{rows.map(row =>
          <div className="compact-row" key={row.reviewId}>
            <strong>{row.app}</strong><code>{row.revision.slice(0, 8)}</code>
            <span>{row.status}</span><small>{row.requester} · {row.reviewId.slice(0, 8)}</small>
            <Button size="sm" disabled={row.status === 'unavailable'} onClick={() => select(row)}>Open review</Button>
          </div>)}</div>}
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
    <summary>Local simulations · latest first</summary>
    {query.data.map((item, i) => <div key={item.updatedAt + i} className="compact-row">
      <time dateTime={item.updatedAt}>{new Date(item.updatedAt).toLocaleString()}</time>
      <strong>{item.status}</strong><code>{item.activeRevision.slice(0, 8) || 'No baseline'}</code>
      <small>{item.observations.map(o => `${o.revision.slice(0, 8)} ${o.signal} ${o.result}`).join(' · ')}</small>
    </div>)}
  </details>
}
