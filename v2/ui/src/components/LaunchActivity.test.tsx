import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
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
})
