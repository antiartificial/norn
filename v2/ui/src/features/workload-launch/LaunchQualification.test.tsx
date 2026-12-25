import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { GuidedLaunch } from './GuidedLaunch.tsx'
import type { LaunchReview, LaunchReviewReceipt } from './reviewApi.ts'
import { syntheticScenario } from './scenarios.ts'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  localStorage.clear()
})

describe('guided launch qualification', () => {
  it('recovers a durable pending request after a lost reply and remount without replaying the mutation', async () => {
    const actor = launchActor()
    actor.loseNextActionReply()
    vi.spyOn(globalThis, 'fetch').mockImplementation(actor.fetch)

    const firstMount = render(<GuidedLaunch initialReviewId="review-1" />)
    await screen.findByText('This review has no approval status yet.')
    fireEvent.click(screen.getByLabelText('Enable local rehearsal controls'))
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('Retry with the same idempotency key')
    expect(actor.mutationCount()).toBe(1)
    firstMount.unmount()

    render(<GuidedLaunch initialReviewId="review-1" />)

    expect(await screen.findByText('Durable operator receipt')).toBeInTheDocument()
    expect(screen.getByText('pending')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Request approval' })).not.toBeInTheDocument()
    expect(actor.mutationCount()).toBe(1)
  })

  it('keeps the newer approval after remount when an older pending status response arrives late', async () => {
    const actor = launchActor()
    const staleStatus = deferred<Response>()
    actor.deferNextStatus(staleStatus.promise)
    vi.spyOn(globalThis, 'fetch').mockImplementation(actor.fetch)

    const firstMount = render(<GuidedLaunch initialReviewId="review-1" />)
    await waitFor(() => expect(actor.statusReadCount()).toBe(1))
    firstMount.unmount()

    actor.setStatus('approved')
    render(<GuidedLaunch initialReviewId="review-1" />)
    expect(await screen.findByText('approved')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Submit local dry run' })).toBeInTheDocument()

    await act(async () => staleStatus.resolve(response(receipt('pending'))))

    expect(screen.getByText('approved')).toBeInTheDocument()
    expect(screen.queryByText('pending')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Submit local dry run' })).toBeInTheDocument()
    expect(actor.mutationCount()).toBe(0)
  })
})

function launchActor() {
  const review = reviewFixture()
  const requests: { method: string; path: string }[] = []
  let status: LaunchReviewReceipt | null = null
  let loseActionReply = false
  let nextStatusResponse: Promise<Response> | null = null
  let statusReads = 0

  async function fetch(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
    const method = init?.method ?? 'GET'
    const path = String(input)
    requests.push({ method, path })

    if (method === 'GET' && path === '/api/v1/launch/reviews/review-1') return response(review)
    if (method === 'GET' && path === '/api/v1/launch/reviews/review-1/status') {
      statusReads++
      if (nextStatusResponse) {
        const pendingResponse = nextStatusResponse
        nextStatusResponse = null
        return pendingResponse
      }
      return status ? response(status) : response({ error: 'not found' }, 404)
    }
    if (method === 'POST' && path === '/api/v1/launch/reviews/review-1/actions') {
      status = receipt('pending')
      if (loseActionReply) {
        loseActionReply = false
        throw new TypeError('Failed to fetch')
      }
      return response(status)
    }
    throw new Error(`Unexpected request: ${method} ${path}`)
  }

  return {
    fetch,
    deferNextStatus(reply: Promise<Response>) {
      nextStatusResponse = reply
    },
    loseNextActionReply() {
      loseActionReply = true
    },
    mutationCount() {
      return requests.filter(({ method }) => method === 'POST').length
    },
    setStatus(next: LaunchReviewReceipt['status']) {
      status = receipt(next)
    },
    statusReadCount() {
      return statusReads
    },
  }
}

function reviewFixture(): LaunchReview {
  const scenario = syntheticScenario()
  scenario.plan.intent = {
    ...scenario.plan.intent,
    environment: 'local',
    workloads: scenario.plan.intent.workloads.map((workload) => ({ ...workload, dockerfile: workload.kind === 'worker' ? 'workers/Dockerfile' : 'Dockerfile' })),
  }
  return { id: 'review-1', digest: 'sha256:review', candidates: ['Dockerfile', 'workers/Dockerfile'], scenario }
}

function receipt(status: LaunchReviewReceipt['status']): LaunchReviewReceipt {
  return {
    reviewId: 'review-1',
    digest: 'sha256:review',
    status,
    requester: 'operator-1',
    ...(status === 'approved' ? { decider: 'admin-2' } : {}),
    updatedAt: '2026-12-24T12:30:00Z',
  }
}

function response(value: unknown, status = 200): Response {
  return new Response(JSON.stringify(value), { status, headers: { 'Content-Type': 'application/json' } })
}

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((next) => {
    resolve = next
  })
  return { promise, resolve }
}
