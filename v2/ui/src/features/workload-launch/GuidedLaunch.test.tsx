import { cleanup, fireEvent, render, screen } from '@testing-library/react'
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
    const fetch = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(json(reviewResponse(discovered)))
    render(<GuidedLaunch />)
    fireEvent.change(screen.getByLabelText('Review ID'), { target: { value: 'review/42' } })
    fireEvent.click(screen.getByRole('button', { name: 'Resume' }))

    await screen.findByText('review-1')
    expect(fetch.mock.calls[0][0]).toBe('/api/v1/launch/reviews/review%2F42')
    expect(screen.getByText(revision)).toBeInTheDocument()
    expect(screen.getByText('clear')).toBeInTheDocument()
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

function json(value: unknown): Response {
  return new Response(JSON.stringify(value), { status: 200, headers: { 'Content-Type': 'application/json' } })
}

function requestBody(init: RequestInit | undefined): unknown {
  if (typeof init?.body !== 'string') throw new Error('Expected a JSON request body')
  return JSON.parse(init.body)
}
