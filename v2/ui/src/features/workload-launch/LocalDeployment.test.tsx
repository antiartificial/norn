import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { LocalDeployment } from './LocalDeployment.tsx'
import type { LocalDeploymentReceipt } from './LocalDeployment.ts'

const reviewId = '1'.repeat(32)
const digest = `sha256:${'2'.repeat(64)}`
const revision = '3'.repeat(40)
const artifact = `sha256:${'4'.repeat(64)}`

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  localStorage.clear()
})

describe('LocalDeployment', () => {
  it('requires an independent ready read after a guest recheck', async () => {
    mockFetch(json(deploymentReceipt({ reason: 'review_recheck_required' })),
      json(deploymentReceipt({ reason: 'admission_hold' })))
    const probe = vi.fn().mockResolvedValue(true)
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} recheckEvidence={probe} />)
    expect(await screen.findByText(/resolve the hold/i)).toBeInTheDocument()
    expect(probe).toHaveBeenCalledWith(reviewId)
    expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).toBeNull()
  })

  it.each([404, 503])('can refresh after the initial grant read returns %i without submitting', async status => {
    const fetch = mockFetch(json({ error: 'unavailable' }, status), json(deploymentReceipt()))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    fireEvent.click(await screen.findByRole('button', { name: 'Refresh execution status' }))

    expect(await screen.findByRole('button', { name: 'Deploy to local guest' })).toBeEnabled()
    expect(fetch).toHaveBeenCalledTimes(2)
    expect(fetch.mock.calls.some(([, init]) => init?.method === 'POST')).toBe(false)
  })

  it('requires fresh recovery eligibility after interruption and never auto-posts on refresh', async () => {
    const interrupted = deploymentReceipt({ status: 'interrupted', reason: 'transport_lost', canDeploy: true })
    const fetch = mockFetch(json(interrupted), json({ ...interrupted, canRecover: true }))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    expect(await screen.findByRole('note')).toHaveTextContent(/Connection was interrupted.*Refresh execution status/)
    expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Refresh execution status' }))
    expect(await screen.findByRole('button', { name: 'Recover local guest' })).toBeEnabled()
    expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).not.toBeInTheDocument()
    expect(fetch.mock.calls.some(([, init]) => init?.method === 'POST')).toBe(false)
  })

  it('keeps the original request when reconciliation only advances the observation time', async () => {
    const fetch = mockFetch(json(deploymentReceipt()), new TypeError('offline'),
      json(deploymentReceipt({ observedAt: '2026-12-25T12:30:00Z' })),
      json(deploymentReceipt({ status: 'running', canDeploy: true, canRecover: true })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Deploy to local guest' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Confirm local deployment' }))
    const retry = await screen.findByRole('button', { name: 'Retry same attempt' })
    expect(screen.getByRole('note')).toHaveTextContent(/original key/)
    fireEvent.click(retry)
    fireEvent.click(retry)
    await screen.findByText('running')
    expect(screen.queryByRole('button', { name: /deploy to local|recover local|retry same/i })).not.toBeInTheDocument()
    const posts = fetch.mock.calls.filter(([, init]) => init?.method === 'POST')
    expect(posts).toHaveLength(2)
    expect(new Headers(posts[1][1]?.headers).get('Idempotency-Key')).toBe(new Headers(posts[0][1]?.headers).get('Idempotency-Key'))
  })

  it('distinguishes a new attempt after a rollback from replaying an unknown outcome', async () => {
    mockFetch(json(deploymentReceipt({ status: 'rolled-back', reason: 'worker_canary_failed' })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)
    expect(await screen.findByText('Rolled back', { selector: 'header span' })).toBeVisible()
    expect(screen.getByText('Not promoted')).toBeVisible()
    expect(await screen.findByRole('note')).toHaveTextContent(/Rolled back.*Worker canary failed.*new attempt/)
    expect(screen.getByRole('button', { name: 'Review and retry' })).toBeEnabled()
    expect(screen.queryByRole('button', { name: 'Retry same attempt' })).not.toBeInTheDocument()
  })

  it('reads the separate exact grant and posts only after explicit confirmation', async () => {
    const fetch = mockFetch(json(deploymentReceipt()), json(deploymentReceipt({ status: 'running', canDeploy: false })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    expect(await screen.findByText('Shared local executor')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('button', { name: 'Deploy to local guest' }))
    expect(fetch).toHaveBeenCalledTimes(1)

    const dialog = screen.getByRole('dialog', { name: 'Deploy to local guest?' })
    expect(within(dialog).getByText(/not a simulation or external deployment/i)).toBeInTheDocument()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm local deployment' }))

    expect(await screen.findByText('running')).toBeInTheDocument()
    expect(fetch).toHaveBeenCalledTimes(2)
    const [, init] = fetch.mock.calls[1]
    expect(init?.method).toBe('POST')
    expect(requestBody(init)).toEqual({ action: 'deploy', digest, revision, artifact, target: 'local-guest' })
    expect(new Headers(init?.headers).get('Idempotency-Key')).toMatch(/^norn-web-/)
  })

  it('validates every grant field and refuses an invalid response', async () => {
    mockFetch(json({ ...deploymentReceipt(), canRecover: 'yes' }))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    expect(await screen.findByRole('alert')).toHaveTextContent('invalid local execution receipt')
    expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).not.toBeInTheDocument()
  })

  it('treats a missing grant as unavailable without exposing execution controls', async () => {
    mockFetch(json({ error: 'not found' }, 404))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    expect(await screen.findByText(/No local execution grant exists/i)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /local guest/i })).not.toBeInTheDocument()
  })

  it('reconciles a lost reply with GET and does not submit the operation twice', async () => {
    const fetch = mockFetch(
      json(deploymentReceipt()),
      new TypeError('Failed to fetch'),
      json(deploymentReceipt({ status: 'running', canDeploy: false, observedAt: '2026-12-25T12:30:00Z' })),
    )
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    fireEvent.click(await screen.findByRole('button', { name: 'Deploy to local guest' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Confirm local deployment' }))

    expect(await screen.findByText(/reply was lost.*recovered safely/i)).toBeInTheDocument()
    expect(fetch.mock.calls.filter(([, init]) => init?.method === 'POST')).toHaveLength(1)
    expect(screen.queryByRole('button', { name: 'Retry same attempt' })).not.toBeInTheDocument()
  })

  it('retries an unresolved attempt with the same idempotency key', async () => {
    const fetch = mockFetch(
      json(deploymentReceipt()),
      new TypeError('Failed to fetch'),
      json({ error: 'executor unavailable' }, 503),
      json(deploymentReceipt({ status: 'running', canDeploy: false })),
    )
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    fireEvent.click(await screen.findByRole('button', { name: 'Deploy to local guest' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Confirm local deployment' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Retry same attempt' }))
    await screen.findByText('running')

    const posts = fetch.mock.calls.filter(([, init]) => init?.method === 'POST')
    expect(posts).toHaveLength(2)
    expect(new Headers(posts[1][1]?.headers).get('Idempotency-Key')).toBe(new Headers(posts[0][1]?.headers).get('Idempotency-Key'))
  })

  it('reuses the pending key on remount without automatically posting', async () => {
    const fetch = mockFetch(json(deploymentReceipt()), new TypeError('offline'), json({}, 503),
      json(deploymentReceipt()), json(deploymentReceipt({ status: 'running', canDeploy: false })))
    for (let attempt = 0; attempt < 2; attempt++) {
      render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)
      fireEvent.click(await screen.findByRole('button', { name: 'Deploy to local guest' }))
      expect(fetch.mock.calls.filter(([, init]) => init?.method === 'POST')).toHaveLength(attempt)
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Confirm local deployment' }))
      if (!attempt) {
        await screen.findByRole('button', { name: 'Retry same attempt' })
        cleanup()
      }
    }
    await screen.findByText('running')
    const posts = fetch.mock.calls.filter(([, init]) => init?.method === 'POST')
    expect(posts).toHaveLength(2)
    expect(requestBody(posts[1][1])).toEqual(requestBody(posts[0][1]))
    const keys = posts.map(([, init]) => new Headers(init?.headers).get('Idempotency-Key'))
    expect(keys[0]).toBeTruthy()
    expect(keys[1]).toBe(keys[0])
  })

  it('withdraws retry if reconciliation reveals a different artifact', async () => {
    const fetch = mockFetch(json(deploymentReceipt()), new TypeError('offline'),
      json(deploymentReceipt({ artifact: 'sha256:' + 'b'.repeat(64) })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Deploy to local guest' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Confirm local deployment' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('The grant changed')
    expect(screen.queryByRole('button', { name: 'Retry same attempt' })).not.toBeInTheDocument()
    expect(fetch.mock.calls.filter(([, init]) => init?.method === 'POST')).toHaveLength(1)
  })

  it('shows a declared hold without offering a transport retry', async () => {
    mockFetch(json(deploymentReceipt()), json({ error: 'executor hold' }, 409))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    fireEvent.click(await screen.findByRole('button', { name: 'Deploy to local guest' }))
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Confirm local deployment' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(/conflict or hold/i)
    expect(screen.queryByRole('button', { name: 'Retry same attempt' })).not.toBeInTheDocument()
  })

  it('renders validated history newest first and discards unsafe entries', async () => {
    mockFetch(json({ ...deploymentReceipt(), timeline: [
      { operationId: 'operation:older', stage: 'starting', observedAt: '2026-12-25T12:00:00Z', reason: '' },
      { operationId: '<unsafe>', stage: 'verified', observedAt: '2026-12-25T12:30:00Z', reason: '' },
      { operationId: 'operation:newer', stage: 'interrupted', observedAt: '2026-12-25T12:20:00Z', reason: 'transport_lost' },
    ] }))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    const history = await screen.findByRole('heading', { name: 'Execution history' })
    fireEvent.click(screen.getByText('Show historical checkpoints'))
    const items = within(history.closest('section')!).getAllByRole('listitem')
    expect(items).toHaveLength(2)
    expect(items[0]).toHaveTextContent('operation:newer')
    expect(items[1]).toHaveTextContent('operation:older')
    expect(screen.queryByText('<unsafe>')).not.toBeInTheDocument()
    expect(screen.getByText(/Review the revision and artifact/i)).toBeInTheDocument()
  })

  it('refreshes on visibility without posting or retaining stale confirmation', async () => {
    const fetch = mockFetch(json(deploymentReceipt()), json(deploymentReceipt({ canDeploy: false, status: 'blocked' })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)
    fireEvent.click(await screen.findByRole('button', { name: 'Deploy to local guest' }))

    fireEvent(document, new Event('visibilitychange'))

    expect(await screen.findByText('blocked')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(fetch.mock.calls.filter(([, init]) => init?.method === 'POST')).toHaveLength(0)
  })

  it('shows active diagnostics separately from the historical checkpoint', async () => {
    mockFetch(json(deploymentReceipt({
      activeRevision: '5'.repeat(40),
      observedAt: '2026-12-25T12:00:00Z',
      diagnostics: {
        health: 'healthy',
        checkedAt: '2026-12-25T12:30:00Z',
        repair: 'enabled',
        alert: 'verified',
      },
    })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    const active = await screen.findByRole('region', { name: 'Active revision' })
    expect(active).toHaveTextContent('55555555')
    expect(active).toHaveTextContent(/Healthy.*Dec 25.*UTC/i)
    expect(active).toHaveTextContent('Repair: Enabled')

    fireEvent.click(screen.getByText('Technical details'))
    expect(screen.getByText(/Health applies to the active revision/i)).toBeInTheDocument()
    expect(screen.getByText('2026-12-25T12:00:00Z')).toBeInTheDocument()
  })

  it('prioritizes unhealthy live status over an earlier verification', async () => {
    mockFetch(json(deploymentReceipt({
      status: 'verified', canDeploy: false, activeRevision: revision,
      diagnostics: { health: 'unhealthy', checkedAt: '2026-12-25T12:30:00Z', repair: 'enabled', alert: 'unhealthy' },
    })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)
    expect(await screen.findByText('Check active revision health')).toBeInTheDocument()
    expect(screen.queryByText(/No further action/i)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).not.toBeInTheDocument()
  })

  it.each([
    ['paused', 'Repair is paused'],
    ['unknown', 'Check repair mode'],
  ] as const)('blocks stale deploy eligibility while repair is %s and restores controls on refresh', async (repair, warning) => {
    const fetch = mockFetch(
      json(deploymentReceipt({
        status: 'verified', canDeploy: true, activeRevision: revision,
        diagnostics: { health: 'healthy', checkedAt: '2026-12-25T12:30:00Z', repair, alert: 'verified' },
      })),
      json(deploymentReceipt({
        diagnostics: { health: 'idle', checkedAt: '2026-12-25T12:31:00Z', repair: 'manual', alert: 'none' },
      })),
    )
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    expect(await screen.findByText(warning)).toBeInTheDocument()
    expect(screen.queryByText(/No further action/i)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Refresh execution status' }))

    expect(await screen.findByRole('button', { name: 'Deploy to local guest' })).toBeInTheDocument()
    expect(fetch.mock.calls.filter(([, init]) => init?.method === 'POST')).toHaveLength(0)
  })

  it('keeps explicit recovery available while repair diagnostics block deploy', async () => {
    mockFetch(json(deploymentReceipt({
      canDeploy: true,
      canRecover: true,
      diagnostics: { health: 'healthy', checkedAt: '2026-12-25T12:30:00Z', repair: 'paused', alert: 'repair-paused' },
    })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    expect(await screen.findByText('Repair is paused')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Recover local guest' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).not.toBeInTheDocument()
  })

  it('rejects invalid optional diagnostics', async () => {
    mockFetch(json({ ...deploymentReceipt(), diagnostics: { health: 'mostly-fine' } }))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    expect(await screen.findByRole('alert')).toHaveTextContent('invalid local execution receipt')
  })

  it.each([
    ['inventory_clock_skew', /sync the guest clock/i],
    ['inventory_unavailable', /restore inventory reporting/i],
    ['review_recheck_required', /refresh the evidence/i],
    ['admission_hold', /resolve the hold/i],
  ])('blocks deploy for %s and gives a human next step', async (reason, guidance) => {
    mockFetch(json(deploymentReceipt({ reason })))
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    expect(await screen.findByText(guidance)).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Refresh execution status' })).toBeInTheDocument()
  })

  it('announces meaningful state without including changing timestamps', async () => {
    const diagnostics = { health: 'healthy' as const, checkedAt: '2026-12-25T12:30:00Z', repair: 'enabled' as const, alert: 'none' as const }
    mockFetch(
      json(deploymentReceipt({ activeRevision: revision, diagnostics })),
      json(deploymentReceipt({ activeRevision: revision, observedAt: '2026-12-25T12:31:00Z', diagnostics: { ...diagnostics, checkedAt: '2026-12-25T12:31:00Z' } })),
    )
    render(<LocalDeployment reviewId={reviewId} digest={digest} revision={revision} />)

    await screen.findByText('Shared local executor')
    expect(await screen.findByRole('status')).toHaveTextContent('Execution status: Ready. Active revision 33333333.')
    fireEvent.click(screen.getByRole('button', { name: 'Refresh execution status' }))
    expect(await within(screen.getByRole('region', { name: 'Active revision' })).findByText(/Dec 25.*12:31.*UTC/i)).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('Execution status: Ready. Active revision 33333333.')
    expect(screen.getByRole('status')).not.toHaveTextContent('12:31')
  })
})

function deploymentReceipt(overrides: Partial<LocalDeploymentReceipt> = {}): LocalDeploymentReceipt {
  return { ...baseDeploymentReceipt(), ...overrides }
}

function baseDeploymentReceipt(): LocalDeploymentReceipt {
  return {
    reviewId,
    digest,
    revision,
    artifact,
    target: 'local-guest',
    status: 'ready',
    operationId: 'local-operation-1',
    activeRevision: '',
    observedAt: '',
    reason: '',
    canDeploy: true,
    canRecover: false,
    timeline: [],
  }
}

function json(value: unknown, status = 200): Response {
  return new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } })
}

function mockFetch(...responses: (Response | Error)[]) {
  return vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const response = responses.shift()
    if (response instanceof Error) throw response
    if (!response) throw new Error(`Unexpected request: ${String(input)}`)
    return response
  })
}

function requestBody(init: RequestInit | undefined): unknown {
  if (typeof init?.body !== 'string') throw new Error('Expected a JSON request body')
  return JSON.parse(init.body)
}
