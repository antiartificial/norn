import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { LaunchActivity } from './LaunchActivity.tsx'
import { useRuntimeContext } from '../runtime/AppRuntime.tsx'
import { apiFetch } from '../lib/api.ts'

vi.mock('../runtime/AppRuntime.tsx', () => ({ useRuntimeContext: vi.fn() }))
vi.mock('../lib/api.ts', () => ({ apiFetch: vi.fn() }))
vi.mock('../features/workload-launch/GuidedLaunch.tsx', () => ({
  GuidedLaunch: ({ initialReviewId, initialInbox }: { initialReviewId: string; initialInbox: boolean }) =>
    <p>{initialReviewId} {initialInbox ? 'admin' : 'owner'}</p>,
}))
function mount(features: string[], scopes: string[], app?: string) {
  vi.mocked(useRuntimeContext).mockReturnValue({ capabilities: { features, auth: { principal: { scopes } } } } as ReturnType<typeof useRuntimeContext>)
  return render(<QueryClientProvider client={new QueryClient()}><LaunchActivity app={app} /></QueryClientProvider>)
}
const review = { app: 'orders', environment: 'local', revision: 'a'.repeat(40), reviewId: '1'.repeat(32), status: 'pending' }
describe('Apps launch history', () => {
  it('does not advertise unavailable endpoints', () => {
    mount([], ['admin'])
    expect(screen.queryByRole('button')).toBeNull()
  })
  it('filters the deployment tab by app and reopens the exact review', async () => {
    vi.mocked(apiFetch).mockResolvedValueOnce({ reviews: [review, { ...review, app: 'other', reviewId: '2'.repeat(32) }] })
    mount(['guided-launch-v1'], ['api:read'], 'orders')
    expect(screen.queryByText('Approval inbox')).toBeNull()
    fireEvent.click(screen.getByText('Launch history'))
    fireEvent.click(await screen.findByText('Open review'))
    expect(screen.getByText(review.reviewId + ' owner')).toBeInTheDocument()
  })
  it('opens only pending decisions in the separate reviewer context', async () => {
    vi.mocked(apiFetch).mockResolvedValueOnce({ reviews: [review] })
    mount(['guided-launch-v1'], ['admin'])
    fireEvent.click(screen.getByText('Approval inbox'))
    fireEvent.click(await screen.findByText('Open review'))
    expect(apiFetch).toHaveBeenLastCalledWith('/api/v1/launch/inbox')
    expect(screen.getByText(review.reviewId + ' admin')).toBeInTheDocument()
  })
  it('filters reviews needing attention and gives concise historical next actions', async () => {
    vi.mocked(apiFetch).mockResolvedValueOnce({ reviews: [
      { ...review, reviewId: '2'.repeat(32), rehearsalStatus: 'blocked', activeRevision: 'b'.repeat(40), observedAt: '2026-12-24T12:31:00Z' },
      { ...review, reviewId: '3'.repeat(32), status: 'rehearsed', rehearsalStatus: 'verified', activeRevision: 'a'.repeat(40), observedAt: '2026-12-24T12:32:00Z' },
      { ...review, reviewId: '4'.repeat(32), status: 'unavailable' },
      { ...review, reviewId: '5'.repeat(32), status: 'rehearsed', rehearsalStatus: 'rolled-back' },
      { ...review, reviewId: '6'.repeat(32), status: 'rehearsed', rehearsalStatus: 'interrupted' },
    ] })
    mount(['guided-launch-v1'], ['api:read'], 'orders')
    fireEvent.click(screen.getByText('Launch history'))

    expect(await screen.findByText('Next: Review blockers')).toBeInTheDocument()
    expect(screen.getByText('Next: Review simulation')).toBeInTheDocument()
    expect(screen.getByText('Next: Retry when history is available')).toBeInTheDocument()
    expect(screen.getByText('Next: Review rollback')).toBeInTheDocument()
    expect(screen.getByText('Next: Resume simulation')).toBeInTheDocument()
    expect(screen.getAllByText(/Past observation:/)[0]).toHaveTextContent('not live health')
    expect(screen.getAllByText(/Requested/)[0]).toHaveTextContent('aaaaaaaa')
    expect(screen.getAllByText(/Active at observation/)[0]).toHaveTextContent('bbbbbbbb')

    fireEvent.click(screen.getByRole('button', { name: 'Needs attention' }))
    expect(screen.getByRole('button', { name: 'Needs attention' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.queryByText('Next: Review simulation')).not.toBeInTheDocument()
    expect(screen.getByText('Next: Review blockers')).toBeInTheDocument()
  })
  it('copies only allowlisted fields from a selected historical API simulation', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    vi.mocked(apiFetch)
      .mockResolvedValueOnce({ reviews: [{ ...review, operationId: 'dry-run-7' }] })
      .mockResolvedValueOnce({ results: [rehearsalResult()] })
    mount(['guided-launch-v1'], ['api:read'], 'orders')
    fireEvent.click(screen.getByText('Launch history'))
    fireEvent.click(await screen.findByText('Open review'))

    expect(await screen.findByText(/API rehearsal history/)).toHaveTextContent('past observations only; no live health')
    expect(screen.getByText(/Active at observation/)).toHaveTextContent('bbbbbbbb')
    fireEvent.click(screen.getByRole('button', { name: 'Copy safe diagnostic' }))
    await waitFor(() => expect(writeText).toHaveBeenCalledTimes(1))
    const copied = writeText.mock.calls[0][0]
    expect(JSON.parse(copied)).toMatchObject({
      kind: 'guided-launch-api-simulation', status: 'rolled-back',
      requestedRevision: 'a'.repeat(40), activeRevision: 'b'.repeat(40),
    })
    expect(copied).not.toContain('secret-source-name')
    expect(copied).not.toContain('secret finding message')
    expect(copied).not.toContain('secret event text')
    expect(screen.getByRole('status')).toHaveTextContent('Diagnostic copied')
  })
  it('offers a manual safe diagnostic when clipboard access fails', async () => {
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: vi.fn().mockRejectedValue(new Error('denied')) } })
    vi.mocked(apiFetch)
      .mockResolvedValueOnce({ reviews: [{ ...review, operationId: 'dry-run-7' }] })
      .mockResolvedValueOnce({ results: [rehearsalResult()] })
    mount(['guided-launch-v1'], ['api:read'], 'orders')
    fireEvent.click(screen.getByText('Launch history'))
    fireEvent.click(await screen.findByText('Open review'))
    fireEvent.click(await screen.findByRole('button', { name: 'Copy safe diagnostic' }))

    const fallback = await screen.findByRole('textbox', { name: 'Safe diagnostic fallback' })
    expect(fallback).toHaveDisplayValue(/guided-launch-api-simulation/)
    expect(fallback).not.toHaveDisplayValue(/secret event text/)
  })
})

function rehearsalResult() {
  return {
    reviewId: review.reviewId,
    operationId: 'dry-run-7',
    revision: review.revision,
    mode: 'failed-canary',
    status: 'rolled-back',
    activeRevision: 'b'.repeat(40),
    observations: [{ name: 'secret-source-name', revision: 'b'.repeat(40), signal: 'canary', result: 'fail', observedAt: '2026-12-24T12:30:00Z' }],
    verification: { status: 'failed', findings: [{ code: 'canary.failed', severity: 'high', message: 'secret finding message', action: 'secret remediation' }] },
    events: ['secret event text'],
    updatedAt: '2026-12-24T12:31:00Z',
  }
}
