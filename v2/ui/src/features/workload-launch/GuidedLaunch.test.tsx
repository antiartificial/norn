import { act, cleanup, fireEvent, render, screen, within } from '@testing-library/react'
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
  it('shows review history metadata, filters by app, and resumes through the existing review path', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      if (input === '/api/v1/launch/reviews') return json({ reviews: [reviewSummary(), reviewSummary({ reviewId: 'review-2', app: 'billing', status: 'pending' })] })
      if (input === '/api/v1/launch/reviews/review-2') return json(reviewResponse(discovered))
      if (input === '/api/v1/launch/reviews/review-2/status') return json({ error: 'not found' }, 404)
      throw new Error(`Unexpected request: ${String(input)}`)
    })
    render(<GuidedLaunch />)

    expect(await screen.findByText('catalog')).toBeInTheDocument()
    expect(screen.getAllByText('rolled-back')).toHaveLength(2)
    expect(screen.getByText(/this is not live health/i)).toBeInTheDocument()
    fireEvent.change(screen.getByLabelText('Filter by app'), { target: { value: 'billing' } })
    expect(screen.queryByText('catalog')).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Open review' }))

    expect(await screen.findByText(revision)).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledWith('/api/v1/launch/reviews/review-2', expect.anything())
  })

  it('opens an inbox item without requester controls and confirms its pending status', async () => {
    const fetcher = mockFetch(json(reviewResponse(discovered)), json(receipt('pending')))
    render(<GuidedLaunch initialInbox initialReviewId="review-1" />)
    expect(await screen.findByLabelText('Confirm exact digest')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Request approval' })).toBeNull()
    expect(apiCalls(fetcher)).toHaveLength(2)
  })

  it('opens the separate reviewer inbox and hands a pending review to the existing admin decision flow', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      if (input === '/api/v1/launch/inbox') return json({ reviews: [reviewSummary({ status: 'pending', requester: 'operator-7' })] })
      if (input === '/api/v1/launch/reviews/review-1') return json(reviewResponse(discovered))
      if (input === '/api/v1/launch/reviews/review-1/status') return json(receipt('pending'))
      throw new Error(`Unexpected request: ${String(input)}`)
    })
    render(<GuidedLaunch initialInbox />)

    expect(await screen.findByText('operator-7')).toBeInTheDocument()
    expect(screen.getByText(/Loading it does not approve or reject it/i)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Review and decide' }))

    expect(await screen.findByLabelText('Confirm exact digest')).toBeInTheDocument()
    expect(screen.getByText(/requester cannot approve their own review/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Approve reviewed digest' })).toBeDisabled()
  })

  it('clears the selected administrator review when switching back to operator history', async () => {
    const adminReview = deferred<Response>()
    const fetch = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      if (input === '/api/v1/launch/inbox') return json({ reviews: [reviewSummary({ status: 'pending', requester: 'operator-7' })] })
      if (input === '/api/v1/launch/reviews') return json({ reviews: [] })
      if (input === '/api/v1/launch/reviews/review-1') return adminReview.promise
      if (input === '/api/v1/launch/reviews/review-1/status') return json(receipt('pending'))
      throw new Error(`Unexpected request: ${String(input)}`)
    })
    render(<GuidedLaunch initialInbox />)

    fireEvent.click(await screen.findByRole('button', { name: 'Review and decide' }))
    expect(screen.getByLabelText('Administrator review ID')).toHaveValue('review-1')
    fireEvent.click(screen.getByRole('button', { name: 'My reviews' }))
    await screen.findByText('0 reviews')
    expect(screen.queryByLabelText('Administrator review ID')).not.toBeInTheDocument()

    await act(async () => adminReview.resolve(json(reviewResponse(discovered))))
    expect(screen.queryByLabelText('Confirm exact digest')).not.toBeInTheDocument()
    expect(fetch.mock.calls.some(([input]) => input === '/api/v1/launch/reviews/review-1/status')).toBe(false)
  })

  it('keeps standalone creation usable when the inbox rejects the caller role', async () => {
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(json({ error: 'forbidden' }, 403))
    render(<GuidedLaunch initialInbox />)

    expect(await screen.findByText(/requires a separately authenticated administrator/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Analyze repository' })).toBeEnabled()
  })

  it('resumes an initial review ID without requiring another operator action', async () => {
    const fetch = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      if (input === '/api/v1/launch/reviews') return json({ reviews: [] })
      if (input === '/api/v1/launch/reviews/review%2Fstart') return json(reviewResponse(discovered))
      if (input === '/api/v1/launch/reviews/review%2Fstart/status') return json({ error: 'not found' }, 404)
      throw new Error(`Unexpected request: ${String(input)}`)
    })
    render(<GuidedLaunch initialReviewId="review/start" />)

    expect(await screen.findByText(revision)).toBeInTheDocument()
    expect(screen.getByLabelText('Review ID')).toHaveValue('review-1')
    expect(fetch).toHaveBeenCalledWith('/api/v1/launch/reviews/review%2Fstart', expect.anything())
  })

  it('does not request continuity lists while the document is hidden', async () => {
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    const fetch = vi.spyOn(globalThis, 'fetch')
    render(<GuidedLaunch />)

    await Promise.resolve()
    expect(fetch).not.toHaveBeenCalled()
    visibility.mockReturnValue('visible')
    fetch.mockResolvedValueOnce(json({ reviews: [] }))
    await act(async () => document.dispatchEvent(new Event('visibilitychange')))
    expect(await screen.findByText('0 reviews')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledTimes(1)
  })

  it('analyzes with the minimal client contract, then reviews selected Dockerfile mappings', async () => {
    const fetch = mockFetch(
      json(reviewResponse([])),
      json(reviewResponse([{ ...discovered[0], dockerfile: 'services/api/Dockerfile' }])),
    )
    render(<GuidedLaunch />)

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'orders' } })
    fireEvent.change(screen.getByLabelText('Repository'), { target: { value: 'acme/orders' } })
    fireEvent.click(screen.getByRole('button', { name: 'Analyze repository' }))

    await screen.findByRole('checkbox', { name: /api/ })
    const firstBody = requestBody(apiCalls(fetch)[0][1])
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
    const secondBody = requestBody(apiCalls(fetch)[1][1])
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
    const fetch = mockFetch(json(reviewResponse(discovered)), json({ error: 'not found' }, 404))
    render(<GuidedLaunch />)
    fireEvent.change(screen.getByLabelText('Review ID'), { target: { value: 'review/42' } })
    fireEvent.click(screen.getByRole('button', { name: 'Resume' }))

    await screen.findByText('review-1')
    expect(apiCalls(fetch)[0][0]).toBe('/api/v1/launch/reviews/review%2F42')
    expect(apiCalls(fetch)[1][0]).toBe('/api/v1/launch/reviews/review%2F42/status')
    expect(screen.getByText(revision)).toBeInTheDocument()
    expect(screen.getByText('clear')).toBeInTheDocument()
    expect(screen.getByText('This review has no approval status yet.')).toBeInTheDocument()
  })

  it('rejects a response without a full resolved revision', async () => {
    const invalid = reviewResponse([])
    invalid.scenario.plan.intent.revision = 'main'
    mockFetch(json(invalid))
    render(<GuidedLaunch />)
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'orders' } })
    fireEvent.change(screen.getByLabelText('Repository'), { target: { value: 'acme/orders' } })
    fireEvent.click(screen.getByRole('button', { name: 'Analyze repository' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('full resolved revision')
  })

  it('requests, refreshes, and submits only an approved local dry run with durable receipts', async () => {
    const fetch = mockFetch(
      json(reviewResponse(discovered)),
      json({ error: 'not found' }, 404),
      json(receipt('pending')),
      json(receipt('approved', { decider: 'admin-2' })),
      json(receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' })),
    )
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByLabelText('Enable local rehearsal controls'))
    expect(screen.queryByRole('button', { name: 'Refresh status' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))

    await screen.findByText('pending')
    expect(screen.queryByRole('button', { name: 'Run local simulation' })).not.toBeInTheDocument()
    expect(apiCalls(fetch)[2][0]).toBe('/api/v1/launch/reviews/review-1/actions')
    expect(requestBody(apiCalls(fetch)[2][1])).toEqual({ action: 'request', digest: 'sha256:review' })
    expect(new Headers(apiCalls(fetch)[2][1]?.headers).get('Idempotency-Key')).toMatch(/^norn-web-/)
    expect(screen.queryByRole('button', { name: 'Submit local dry run' })).not.toBeInTheDocument()

    fireEvent.click(screen.getByRole('button', { name: 'Refresh status' }))
    await screen.findByText('approved')
    expect(apiCalls(fetch)[3][0]).toBe('/api/v1/launch/reviews/review-1/status')

    fireEvent.click(screen.getByRole('button', { name: 'Submit local dry run' }))
    await screen.findByText('rehearsed')
    expect(requestBody(apiCalls(fetch)[4][1])).toEqual({ action: 'submit', digest: 'sha256:review' })
    expect(await screen.findByText('dry-run-7')).toBeInTheDocument()
    expect(screen.getByText(/never deploys or starts a real runner/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Run local simulation' })).toBeInTheDocument()
  })

  it('runs an explicit local qualification and presents revisions, timeline, and observations', async () => {
    const qualification = rehearsalResult('failed-route')
    const fetch = mockFetch(
      json(reviewResponse([discovered[0]])),
      json({ error: 'not found' }, 404),
      json(receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' })),
      json(qualification),
    )
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByLabelText('Enable local rehearsal controls'))
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))

    await screen.findByText('Local recovery qualification')
    expect(apiCalls(fetch)).toHaveLength(3)
    expect(screen.getByText('Local simulation')).toBeInTheDocument()
    expect(screen.getByRole('option', { name: 'Failed route (endpoint)' })).toBeEnabled()
    expect(screen.getByRole('option', { name: 'Failed canary (worker)' })).toBeDisabled()

    fireEvent.change(screen.getByLabelText('Simulation mode'), { target: { value: 'failed-route' } })
    expect(apiCalls(fetch)).toHaveLength(3)
    fireEvent.click(screen.getByRole('button', { name: 'Run local simulation' }))

    await screen.findByText('Local simulation result')
    expect(apiCalls(fetch)[3][0]).toBe('/api/v1/launch/reviews/review-1/rehearsals')
    expect(requestBody(apiCalls(fetch)[3][1])).toEqual({ operationId: 'dry-run-7', mode: 'failed-route' })
    expect(new Headers(apiCalls(fetch)[3][1]?.headers).get('Idempotency-Key')).toMatch(/^norn-web-/)
    expect(screen.getByText('Attempted revision')).toBeInTheDocument()
    expect(screen.getByText('Active revision')).toBeInTheDocument()
    expect(screen.getByText('route failed')).toBeInTheDocument()
    expect(screen.getByText((_content, element) => element?.tagName === 'SPAN' && element.textContent === 'api · route · fail')).toBeInTheDocument()
    expect(screen.getByRole('note')).toHaveTextContent(/keep the restored revision/i)
    expect(screen.getByText(/These results describe the simulation only/i)).toBeInTheDocument()
  })

  it('loads the previous qualification only on request and handles an absent result', async () => {
    const fetch = mockFetch(
      json(reviewResponse(discovered)),
      json({ error: 'not found' }, 404),
      json(receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' })),
      json({ error: 'not found' }, 404),
    )
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByLabelText('Enable local rehearsal controls'))
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))
    await screen.findByText('Local recovery qualification')
    expect(apiCalls(fetch)).toHaveLength(3)

    fireEvent.click(screen.getByRole('button', { name: 'Load previous result' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('No previous local qualification exists')
    expect(apiCalls(fetch)[3][0]).toBe('/api/v1/launch/reviews/review-1/rehearsals')
    expect(apiCalls(fetch)[3][1]?.method).toBeUndefined()
    expect(apiCalls(fetch)[3][1]?.body).toBeUndefined()
  })

  it('loads a review for an independent administrator and requires exact-digest review before deciding', async () => {
    const adminReview = reviewResponse(discovered)
    adminReview.id = 'review/1'
    const pendingReceipt = { ...receipt('pending'), reviewId: 'review/1' }
    const approvedReceipt = { ...receipt('approved', { decider: 'admin-2' }), reviewId: 'review/1' }
    const fetch = mockFetch(json(adminReview), json(pendingReceipt), json(approvedReceipt))
    render(<GuidedLaunch />)

    fireEvent.click(screen.getByLabelText('Enable local rehearsal controls'))
    fireEvent.change(screen.getByLabelText('Administrator review ID'), { target: { value: 'review/1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Load review' }))

    await screen.findByLabelText('Confirm exact digest')
    expect(apiCalls(fetch)[0][0]).toBe('/api/v1/launch/reviews/review%2F1')
    const confirmation = screen.getByLabelText(/I reviewed this exact local plan/i)
    const approve = screen.getByRole('button', { name: 'Approve reviewed digest' })
    expect(confirmation).toBeDisabled()
    expect(approve).toBeDisabled()

    fireEvent.change(screen.getByLabelText('Confirm exact digest'), { target: { value: 'sha256:review' } })
    fireEvent.click(confirmation)
    fireEvent.click(approve)

    await screen.findByText('Durable administrator receipt')
    expect(requestBody(apiCalls(fetch)[2][1])).toEqual({ action: 'approve', digest: 'sha256:review' })
    expect(new Headers(apiCalls(fetch)[2][1]?.headers).get('Idempotency-Key')).toMatch(/^norn-web-/)
    expect(screen.getByText(/requester cannot approve their own review/i)).toBeInTheDocument()
  })

  it('does not expose administrator decision controls for a request that is no longer pending', async () => {
    mockFetch(json(reviewResponse(discovered)), json(receipt('approved', { decider: 'admin-2' })))
    render(<GuidedLaunch />)

    fireEvent.click(screen.getByLabelText('Enable local rehearsal controls'))
    fireEvent.change(screen.getByLabelText('Administrator review ID'), { target: { value: 'review-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Load review' }))

    expect(await screen.findByText(/approval request is approved/i)).toBeInTheDocument()
    expect(screen.queryByLabelText('Confirm exact digest')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Approve reviewed digest' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Reject reviewed digest' })).not.toBeInTheDocument()
  })

  it('ignores a stale administrator decision after a newer review is loaded', async () => {
    const oldDecision = deferred<Response>()
    const secondReview = reviewResponse(discovered)
    secondReview.id = 'review-2'
    secondReview.digest = 'sha256:second'
    const secondStatus = { ...receipt('pending'), reviewId: 'review-2', digest: 'sha256:second' }
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      if (input === '/api/v1/launch/reviews') return json({ reviews: [] })
      if (input === '/api/v1/launch/reviews/review-1' && init?.method === undefined) return json(reviewResponse(discovered))
      if (input === '/api/v1/launch/reviews/review-1/status') return json(receipt('pending'))
      if (input === '/api/v1/launch/reviews/review-1/actions') return oldDecision.promise
      if (input === '/api/v1/launch/reviews/review-2') return json(secondReview)
      if (input === '/api/v1/launch/reviews/review-2/status') return json(secondStatus)
      throw new Error(`Unexpected request: ${String(input)}`)
    })
    render(<GuidedLaunch />)

    fireEvent.click(screen.getByLabelText('Enable local rehearsal controls'))
    fireEvent.change(screen.getByLabelText('Administrator review ID'), { target: { value: 'review-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Load review' }))
    await screen.findByLabelText('Confirm exact digest')
    fireEvent.change(screen.getByLabelText('Confirm exact digest'), { target: { value: 'sha256:review' } })
    fireEvent.click(screen.getByLabelText(/I reviewed this exact local plan/i))
    fireEvent.click(screen.getByRole('button', { name: 'Approve reviewed digest' }))

    fireEvent.change(screen.getByLabelText('Administrator review ID'), { target: { value: 'review-2' } })
    fireEvent.click(screen.getByRole('button', { name: 'Load review' }))
    expect(await screen.findByText('sha256:second')).toBeInTheDocument()
    await act(async () => oldDecision.resolve(json(receipt('approved', { decider: 'admin-2' }))))

    expect(screen.getByLabelText('Confirm exact digest')).toHaveAttribute('placeholder', 'sha256:second')
    expect(screen.queryByText('Durable administrator receipt')).not.toBeInTheDocument()
  })

  it('reports a conflict and retries the identical operator action with the same idempotency key', async () => {
    const fetch = mockFetch(
      json(reviewResponse(discovered)),
      json({ error: 'not found' }, 404),
      json({ error: 'digest changed' }, 409),
      json(receipt('pending')),
    )
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByLabelText('Enable local rehearsal controls'))
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(/Conflict: digest changed/i)
    fireEvent.click(screen.getByRole('button', { name: 'Retry same request' }))
    await screen.findByText('pending')

    const firstHeaders = new Headers(apiCalls(fetch)[2][1]?.headers)
    const retryHeaders = new Headers(apiCalls(fetch)[3][1]?.headers)
    expect(retryHeaders.get('Idempotency-Key')).toBe(firstHeaders.get('Idempotency-Key'))
    expect(requestBody(apiCalls(fetch)[3][1])).toEqual(requestBody(apiCalls(fetch)[2][1]))
  })

  it('recovers the latest durable status and rehearsal after loading a review by ID', async () => {
    const fetch = mockFetch(
      json(reviewResponse(discovered)),
      json(receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' })),
      json(rehearsalResult('interrupted')),
    )
    render(<GuidedLaunch />)

    await resumeReview()

    expect(await screen.findByText('Durable operator receipt')).toBeInTheDocument()
    expect(await screen.findByText('Local simulation result')).toBeInTheDocument()
    expect(apiCalls(fetch)[1][0]).toBe('/api/v1/launch/reviews/review-1/status')
    expect(apiCalls(fetch)[2][0]).toBe('/api/v1/launch/reviews/review-1/rehearsals')
    expect(apiCalls(fetch)[2][1]?.method).toBeUndefined()
  })

  it('mounts local execution only for an enabled matching rehearsed requester receipt', async () => {
    const exactReview = reviewResponse(discovered)
    exactReview.id = '1'.repeat(32)
    exactReview.digest = `sha256:${'2'.repeat(64)}`
    const exactReceipt = {
      ...receipt('rehearsed', { decider: 'admin-2', operationId: 'dry-run-7' }),
      reviewId: exactReview.id,
      digest: exactReview.digest,
    }
    const grant = {
      reviewId: exactReview.id,
      digest: exactReview.digest,
      revision,
      artifact: `sha256:${'4'.repeat(64)}`,
      target: 'local-guest',
      status: 'ready',
      operationId: 'local-operation-1',
      activeRevision: '',
      observedAt: '',
      reason: '',
      canDeploy: true,
      canRecover: false,
    }
    const fetch = mockFetch(json(exactReview), json(exactReceipt), json({ error: 'not found' }, 404), json(grant))
    render(<GuidedLaunch executorEnabled />)

    fireEvent.change(screen.getByLabelText('Review ID'), { target: { value: exactReview.id } })
    fireEvent.click(screen.getByRole('button', { name: 'Resume' }))

    expect(await screen.findByText('Shared local executor')).toBeInTheDocument()
    expect(apiCalls(fetch)[3][0]).toBe(`/api/v1/launch/reviews/${exactReview.id}/deployment`)
    expect(screen.getByText(/This step runs on the local guest. It requires a grant for this review/i)).toBeInTheDocument()
  })

  it('keeps a recovered review usable when status recovery fails', async () => {
    mockFetch(json(reviewResponse(discovered)), json({ error: 'status temporarily unavailable' }, 503))
    render(<GuidedLaunch />)

    await resumeReview()

    expect(screen.getByText(revision)).toBeInTheDocument()
    expect(await screen.findByRole('alert')).toHaveTextContent('status temporarily unavailable')
    expect(screen.queryByText('This review has no approval status yet.')).not.toBeInTheDocument()
  })

  it('confirms requester cancellation and safely replays an uncertain response to terminal cancelled', async () => {
    const fetch = mockFetch(
      json(reviewResponse(discovered)),
      json(receipt('approved', { decider: 'admin-2' })),
      new TypeError('Failed to fetch'),
      json(receipt('cancelled', { decider: 'admin-2' })),
    )
    render(<GuidedLaunch />)

    await resumeReview()
    fireEvent.click(screen.getByRole('button', { name: 'Cancel request' }))
    const dialog = await screen.findByRole('dialog', { name: 'Cancel approval request?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel request' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Retry with the same idempotency key')
    fireEvent.click(screen.getByRole('button', { name: 'Retry same request' }))
    expect(await screen.findByText('cancelled')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Cancel request' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Submit local dry run' })).not.toBeInTheDocument()

    expect(requestBody(apiCalls(fetch)[2][1])).toEqual({ action: 'cancel', digest: 'sha256:review' })
    expect(requestBody(apiCalls(fetch)[3][1])).toEqual(requestBody(apiCalls(fetch)[2][1]))
    expect(new Headers(apiCalls(fetch)[3][1]?.headers).get('Idempotency-Key'))
      .toBe(new Headers(apiCalls(fetch)[2][1]?.headers).get('Idempotency-Key'))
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

function reviewSummary(optional: Partial<{ reviewId: string; app: string; status: string; requester: string }> = {}) {
  return {
    reviewId: 'review-1', app: 'catalog', environment: 'local', revision, status: 'rehearsed',
    updatedAt: '2026-12-24T12:32:00Z', operationId: 'dry-run-7', requester: 'operator-1',
    rehearsalStatus: 'rolled-back', activeRevision: 'b'.repeat(40), observedAt: '2026-12-24T12:31:00Z',
    ...optional,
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

function mockFetch(...responses: (Response | Error)[]) {
  return vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    if (input === '/api/v1/launch/reviews' && init?.method === undefined) return json({ reviews: [] })
    const response = responses.shift()
    if (response instanceof Error) throw response
    if (!response) throw new Error(`Unexpected request: ${String(input)}`)
    return response
  })
}

function apiCalls(fetch: ReturnType<typeof mockFetch>) {
  return fetch.mock.calls.filter(([input, init]) => input !== '/api/v1/launch/reviews' || init?.method !== undefined)
}

function requestBody(init: RequestInit | undefined): unknown {
  if (typeof init?.body !== 'string') throw new Error('Expected a JSON request body')
  return JSON.parse(init.body)
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((next) => {
    resolve = next
  })
  return { promise, resolve }
}
