import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { GuidedLaunch } from './GuidedLaunch.tsx'
import type { Workload } from './types.ts'

const revision = 'a'.repeat(40)
const discovered: Workload[] = [
  { name: 'api', kind: 'endpoint', port: 8080, dockerfile: 'Dockerfile' },
  { name: 'jobs', kind: 'worker', dockerfile: 'workers/Dockerfile' },
]

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  localStorage.clear()
})

describe('GuidedLaunch', () => {
  it('analyzes with the minimal client contract, then reviews selected Dockerfile mappings', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse([])))
      .mockResolvedValueOnce(json(reviewResponse([{ ...discovered[0], dockerfile: 'services/api/Dockerfile' }])))
    render(<GuidedLaunch />)

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'orders' } })
    fireEvent.change(screen.getByLabelText('Repository'), { target: { value: 'acme/orders' } })
    fireEvent.click(screen.getByRole('button', { name: 'Analyze repository' }))

    await screen.findByRole('checkbox', { name: /api/ })
    const firstBody = requestBody(fetch.mock.calls[0][1])
    expect(firstBody).toEqual({
      intent: { name: 'orders', source: 'acme/orders', environment: 'local', workloads: [] },
      ref: 'main',
      mappings: {},
    })
    expect(firstBody).not.toHaveProperty('checks')
    expect(firstBody).not.toHaveProperty('observations')

    fireEvent.click(screen.getByRole('checkbox', { name: /jobs/ }))
    fireEvent.change(screen.getByLabelText('Dockerfile', { selector: 'input[value="Dockerfile"]' }), { target: { value: 'services/api/Dockerfile' } })
    fireEvent.click(screen.getByRole('button', { name: 'Review selected workloads' }))

    await screen.findByText('clear')
    const secondBody = requestBody(fetch.mock.calls[1][1])
    expect(secondBody).toEqual({
      intent: {
        name: 'orders', source: 'acme/orders', environment: 'local', revision,
        workloads: [{ name: 'api', kind: 'endpoint', port: 8080, dockerfile: 'services/api/Dockerfile' }],
      },
      ref: 'main',
      mappings: { api: 'services/api/Dockerfile' },
    })
    expect(screen.getByText('unknown')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /approve|execute|deploy/i })).not.toBeInTheDocument()
  })

  it('resumes a saved review by encoded ID', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse(discovered)))
      .mockResolvedValueOnce(json({ error: 'not found' }, 404))
    render(<GuidedLaunch />)
    fireEvent.change(screen.getByLabelText('Review ID'), { target: { value: 'review/42' } })
    fireEvent.click(screen.getByRole('button', { name: 'Resume' }))

    await screen.findByText('review-1')
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/launch/reviews/review%2F42')
    expect(fetch.mock.calls[1][0]).toBe('/api/v1/launch/reviews/review%2F42/status')
    expect(screen.getByText(revision)).toBeInTheDocument()
    expect(screen.getByText('clear')).toBeInTheDocument()
    expect(screen.getByText('This review has no approval status yet.')).toBeInTheDocument()
  })

  it('rejects a response without a full resolved revision', async () => {
    const invalid = reviewResponse([])
    invalid.scenario.plan.intent.revision = 'main'
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(json(invalid))
    render(<GuidedLaunch />)
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'orders' } })
    fireEvent.change(screen.getByLabelText('Repository'), { target: { value: 'acme/orders' } })
    fireEvent.click(screen.getByRole('button', { name: 'Analyze repository' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('full resolved revision')
  })

  it('requests, refreshes, and submits only an approved local dry run with durable receipts', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse(discovered)))
      .mockResolvedValueOnce(json({ error: 'not found' }, 404))
      .mockResolvedValueOnce(json(receipt('pending')))
      .mockResolvedValueOnce(json(receipt('approved', { decider: 'admin-2' })))
      .mockResolvedValueOnce(json(receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' })))
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByLabelText('Enable M2 local rehearsal controls'))
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))

    await screen.findByText('pending')
    expect(screen.queryByRole('button', { name: 'Run local simulation' })).not.toBeInTheDocument()
    expect(fetch.mock.calls[2][0]).toBe('/api/v1/launch/reviews/review-1/actions')
    expect(requestBody(fetch.mock.calls[2][1])).toEqual({ action: 'request', digest: 'sha256:review' })
    expect(new Headers(fetch.mock.calls[2][1]?.headers).get('Idempotency-Key')).toMatch(/^norn-web-/)
    expect(screen.getByRole('button', { name: 'Submit local dry run' })).toBeDisabled()

    fireEvent.click(screen.getByRole('button', { name: 'Refresh status' }))
    await screen.findByText('approved')
    expect(fetch.mock.calls[3][0]).toBe('/api/v1/launch/reviews/review-1/status')

    fireEvent.click(screen.getByRole('button', { name: 'Submit local dry run' }))
    await screen.findByText('rehearsed')
    expect(requestBody(fetch.mock.calls[4][1])).toEqual({ action: 'submit', digest: 'sha256:review' })
    expect(await screen.findByText('dry-run-7')).toBeInTheDocument()
    expect(screen.getByText(/never deploys or starts a real runner/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Run local simulation' })).toBeInTheDocument()
  })

  it('runs an explicit local qualification and presents revisions, timeline, and observations', async () => {
    const qualification = rehearsalResult('failed-route')
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse([discovered[0]])))
      .mockResolvedValueOnce(json({ error: 'not found' }, 404))
      .mockResolvedValueOnce(json(receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' })))
      .mockResolvedValueOnce(json(qualification))
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByLabelText('Enable M2 local rehearsal controls'))
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))

    await screen.findByText('M3 local recovery qualification')
    expect(fetch).toHaveBeenCalledTimes(3)
    expect(screen.getByText('Local simulation only')).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Failed route (endpoint)' })).toBeEnabled()
    expect(screen.getByRole('option', { name: 'Failed canary (worker)' })).toBeDisabled()

    fireEvent.change(screen.getByLabelText('Simulation mode'), { target: { value: 'failed-route' } })
    expect(fetch).toHaveBeenCalledTimes(3)
    fireEvent.click(screen.getByRole('button', { name: 'Run local simulation' }))

    await screen.findByText('Local simulation result')
    expect(fetch.mock.calls[3][0]).toBe('/api/v1/launch/reviews/review-1/rehearsals')
    expect(requestBody(fetch.mock.calls[3][1])).toEqual({ operationId: 'dry-run-7', mode: 'failed-route' })
    expect(new Headers(fetch.mock.calls[3][1]?.headers).get('Idempotency-Key')).toMatch(/^norn-web-/)
    expect(screen.getByText('Attempted revision')).toBeInTheDocument()
    expect(screen.getByText('Active revision')).toBeInTheDocument()
    expect(screen.getByText('route failed')).toBeInTheDocument()
    expect(screen.getByText((_content, element) => element?.tagName === 'SPAN' && element.textContent === 'api · route · fail')).toBeInTheDocument()
  })

  it('loads the previous qualification only on request and handles an absent result', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse(discovered)))
      .mockResolvedValueOnce(json({ error: 'not found' }, 404))
      .mockResolvedValueOnce(json(receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' })))
      .mockResolvedValueOnce(json({ error: 'not found' }, 404))
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByLabelText('Enable M2 local rehearsal controls'))
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))
    await screen.findByText('M3 local recovery qualification')
    expect(fetch).toHaveBeenCalledTimes(3)

    fireEvent.click(screen.getByRole('button', { name: 'Load previous result' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('No previous local qualification exists')
    expect(fetch.mock.calls[3][0]).toBe('/api/v1/launch/reviews/review-1/rehearsals')
    expect(fetch.mock.calls[3][1]?.method).toBeUndefined()
    expect(fetch.mock.calls[3][1]?.body).toBeUndefined()
  })

  it('loads a review for an independent administrator and requires exact-digest review before deciding', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse(discovered)))
      .mockResolvedValueOnce(json(receipt('approved', { decider: 'admin-2' })))
    render(<GuidedLaunch />)

    fireEvent.click(screen.getByLabelText('Enable M2 local rehearsal controls'))
    fireEvent.change(screen.getByLabelText('Administrator review ID'), { target: { value: 'review/1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Load review' }))

    await screen.findByLabelText('Confirm exact digest')
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/launch/reviews/review%2F1')
    const confirmation = screen.getByLabelText(/I reviewed this exact local plan/i)
    const approve = screen.getByRole('button', { name: 'Approve reviewed digest' })
    expect(confirmation).toBeDisabled()
    expect(approve).toBeDisabled()

    fireEvent.change(screen.getByLabelText('Confirm exact digest'), { target: { value: 'sha256:review' } })
    fireEvent.click(confirmation)
    fireEvent.click(approve)

    await screen.findByText('Durable administrator receipt')
    expect(requestBody(fetch.mock.calls[1][1])).toEqual({ action: 'approve', digest: 'sha256:review' })
    expect(new Headers(fetch.mock.calls[1][1]?.headers).get('Idempotency-Key')).toMatch(/^norn-web-/)
    expect(screen.getByText(/requester cannot approve their own review/i)).toBeInTheDocument()
  })

  it('reports a conflict and retries the identical operator action with the same idempotency key', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse(discovered)))
      .mockResolvedValueOnce(json({ error: 'not found' }, 404))
      .mockResolvedValueOnce(json({ error: 'digest changed' }, 409))
      .mockResolvedValueOnce(json(receipt('pending')))
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByLabelText('Enable M2 local rehearsal controls'))
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(/Conflict: digest changed/i)
    fireEvent.click(screen.getByRole('button', { name: 'Retry same request' }))
    await screen.findByText('pending')

    const firstHeaders = new Headers(fetch.mock.calls[2][1]?.headers)
    const retryHeaders = new Headers(fetch.mock.calls[3][1]?.headers)
    expect(retryHeaders.get('Idempotency-Key')).toBe(firstHeaders.get('Idempotency-Key'))
    expect(requestBody(fetch.mock.calls[3][1])).toEqual(requestBody(fetch.mock.calls[2][1]))
  })

  it('recovers the latest durable status and rehearsal after loading a review by ID', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse(discovered)))
      .mockResolvedValueOnce(json(receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' })))
      .mockResolvedValueOnce(json(rehearsalResult('interrupted')))
    render(<GuidedLaunch />)

    await resumeReview()

    expect(await screen.findByText('Durable operator receipt')).toBeInTheDocument()
    expect(await screen.findByText('Local simulation result')).toBeInTheDocument()
    expect(fetch.mock.calls[1][0]).toBe('/api/v1/launch/reviews/review-1/status')
    expect(fetch.mock.calls[2][0]).toBe('/api/v1/launch/reviews/review-1/rehearsals')
    expect(fetch.mock.calls[2][1]?.method).toBeUndefined()
  })

  it('keeps a recovered review usable when status recovery fails', async () => {
    vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse(discovered)))
      .mockResolvedValueOnce(json({ error: 'status temporarily unavailable' }, 503))
    render(<GuidedLaunch />)

    await resumeReview()

    expect(screen.getByText(revision)).toBeInTheDocument()
    expect(await screen.findByRole('alert')).toHaveTextContent('status temporarily unavailable')
    expect(screen.queryByText('This review has no approval status yet.')).not.toBeInTheDocument()
  })

  it('confirms requester cancellation and safely replays an uncertain response to terminal cancelled', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(json(reviewResponse(discovered)))
      .mockResolvedValueOnce(json(receipt('approved', { decider: 'admin-2' })))
      .mockRejectedValueOnce(new TypeError('Failed to fetch'))
      .mockResolvedValueOnce(json(receipt('cancelled', { decider: 'admin-2' })))
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel request' }))
    const dialog = await screen.findByRole('dialog', { name: 'Cancel approval request?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel request' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Retry with the same idempotency key')
    fireEvent.click(screen.getByRole('button', { name: 'Retry same request' }))
    expect(await screen.findByText('cancelled')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Cancel request' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Submit local dry run' })).toBeDisabled()

    expect(requestBody(fetch.mock.calls[2][1])).toEqual({ action: 'cancel', digest: 'sha256:review' })
    expect(requestBody(fetch.mock.calls[3][1])).toEqual(requestBody(fetch.mock.calls[2][1]))
    expect(new Headers(fetch.mock.calls[3][1]?.headers).get('Idempotency-Key'))
      .toBe(new Headers(fetch.mock.calls[2][1]?.headers).get('Idempotency-Key'))
  })
})

function reviewResponse(workloads: Workload[]) {
  return {
    id: 'review-1',
    digest: 'sha256:review',
    candidates: ['Dockerfile', 'workers/Dockerfile', 'services/api/Dockerfile'],
    scenario: {
      version: 'norn.launch/v1' as const,
      discovery: { workloads: discovered, secretKeys: [], evidence: [], findings: [] },
      plan: { intent: { name: 'orders', source: 'acme/orders', revision, environment: 'local', workloads }, specYaml: 'name: orders', secretKeys: [], findings: [] },
      checks: { revision, results: { source: 'pass', build: 'pass', capacity: 'pass', dependencies: 'pass', admission: 'pass' }, availableKeys: [] },
      observations: [],
      readiness: { status: 'ready' as const, findings: [] },
      verification: { status: 'unknown' as const, findings: [] },
    },
  }
}

function receipt(status: 'pending' | 'approved' | 'rejected' | 'rehearsed' | 'cancelled', optional: { decider?: string; operationId?: string } = {}) {
  return {
    reviewId: 'review-1', digest: 'sha256:review', status, requester: 'operator-1',
    ...optional, updatedAt: '2026-12-24T12:30:00Z',
  }
}

function rehearsalResult(mode: 'healthy' | 'failed-canary' | 'failed-route' | 'stale' | 'interrupted') {
  return {
    reviewId: 'review-1', operationId: 'dry-run-7', revision, mode, status: 'rolled-back', activeRevision: 'b'.repeat(40),
    observations: [{ name: 'api', revision, signal: 'route', result: 'fail', observedAt: '2026-12-24T12:31:00Z' }],
    verification: { status: 'failed', findings: [{ code: 'route.failed', severity: 'block', message: 'Route failed.', action: 'Keep the prior revision active.' }] },
    events: ['toy service started', 'route failed', 'prior revision restored'], updatedAt: '2026-12-24T12:32:00Z',
  }
}

async function resumeReview() {
  fireEvent.change(screen.getByLabelText('Review ID'), { target: { value: 'review-1' } })
  fireEvent.click(screen.getByRole('button', { name: 'Resume' }))
  await screen.findByText(revision)
}

function json(value: unknown, status = 200): Response {
  return new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } })
}

function requestBody(init: RequestInit | undefined): unknown {
  if (typeof init?.body !== 'string') throw new Error('Expected a JSON request body')
  return JSON.parse(init.body)
}
