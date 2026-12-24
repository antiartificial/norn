import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { WorkloadLaunch } from './WorkloadLaunch.tsx'
import { syntheticScenario } from './scenarios.ts'
import type { Scenario } from './types.ts'
import { assertResponse, readinessFindings, verificationStatus } from './model.ts'

afterEach(cleanup)
function deferred<T>() {
  let resolve: (value: T) => void = () => { throw new Error('Promise not initialized') }
  let reject: (reason?: unknown) => void = () => { throw new Error('Promise not initialized') }
  const promise = new Promise<T>((yes, no) => { resolve = yes; reject = no })
  return { promise, resolve, reject }
}
function setup() {
  const scenario = syntheticScenario()
  const onAnalyze = vi.fn(async () => structuredClone(scenario))
  const onReview = vi.fn(async (input: Scenario) => ({ ...structuredClone(scenario), plan: { ...scenario.plan, intent: input.plan.intent } }))
  const onRequestApproval = vi.fn(async () => {})
  render(<WorkloadLaunch initialIntent={scenario.plan.intent} onAnalyze={onAnalyze} onReview={onReview} onRequestApproval={onRequestApproval} />)
  return { scenario, onAnalyze, onReview, onRequestApproval }
}
async function analyze() {
  fireEvent.click(screen.getByRole('button', { name: 'Analyze source' }))
  await screen.findByRole('checkbox', { name: /api/ })
}
async function review() {
  fireEvent.click(screen.getByRole('button', { name: 'Review selected workloads' }))
  await screen.findByText('Ready')
}

describe('WorkloadLaunch', () => {
  it('requires review, distinguishes ready from verified, and submits approval only once', async () => {
    const { onRequestApproval } = setup()
    expect(screen.getByRole('button', { name: 'Request approval' })).toBeDisabled()
    await analyze()
    expect(screen.getByRole('button', { name: 'Request approval' })).toBeDisabled()
    await review()
    expect(screen.getByText('unknown')).toBeInTheDocument()
    const pending = deferred<void>()
    onRequestApproval.mockReturnValueOnce(pending.promise)
    const button = screen.getByRole('button', { name: 'Request approval' })
    fireEvent.click(button)
    fireEvent.click(button)
    expect(onRequestApproval).toHaveBeenCalledTimes(1)
    await act(async () => pending.resolve())
    expect(button).toBeDisabled()
    expect(screen.getByText('Approval requested; no deployment is implied.')).toBeInTheDocument()
  })

  it('invalidates review and clears supplied evidence after selection edits', async () => {
    const { onReview } = setup()
    await analyze()
    await review()
    fireEvent.click(screen.getByRole('checkbox', { name: /jobs/ }))
    expect(screen.queryByText('Ready')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Request approval' })).toBeDisabled()
    await review()
    const input = onReview.mock.calls[1][0]
    expect(input.plan.intent.workloads.map(w => w.name)).toEqual(['api'])
    expect(input.checks.results).toEqual({})
    expect(input.observations).toEqual([])
    expect(input.plan.specYaml).toBe('')
  })

  it('ignores out-of-order analysis responses after source edits', async () => {
    const { onAnalyze, scenario } = setup()
    const old = deferred<Scenario>()
    onAnalyze.mockReturnValueOnce(old.promise)
    fireEvent.click(screen.getByRole('button', { name: 'Analyze source' }))
    fireEvent.change(screen.getByLabelText('Source repository'), { target: { value: 'new/repository' } })
    const next = structuredClone(scenario)
    next.plan.intent.source = 'new/repository'
    next.discovery.workloads = [{ name: 'new-worker', kind: 'worker' }]
    next.plan.intent.workloads = next.discovery.workloads
    onAnalyze.mockResolvedValueOnce(next)
    fireEvent.click(screen.getByRole('button', { name: 'Analyze source' }))
    await screen.findByRole('checkbox', { name: /new-worker/ })
    await act(async () => old.resolve(scenario))
    expect(screen.getByRole('checkbox', { name: /new-worker/ })).toBeInTheDocument()
    expect(screen.queryByRole('checkbox', { name: /api/ })).not.toBeInTheDocument()
  })

  it('ignores stale review errors and prevents duplicate review calls', async () => {
    const { onReview } = setup()
    await analyze()
    const old = deferred<Scenario>()
    onReview.mockReturnValueOnce(old.promise)
    const button = screen.getByRole('button', { name: 'Review selected workloads' })
    fireEvent.click(button)
    fireEvent.click(button)
    expect(onReview).toHaveBeenCalledTimes(1)
    fireEvent.click(screen.getByRole('checkbox', { name: /jobs/ }))
    await act(async () => old.reject(new Error('old failure')))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.queryByText('Ready')).not.toBeInTheDocument()
  })

  it('offers retry after failure without exposing callback error details', async () => {
    const { onAnalyze } = setup()
    onAnalyze.mockRejectedValueOnce(new Error('sensitive callback detail'))
    fireEvent.click(screen.getByRole('button', { name: 'Analyze source' }))
    await screen.findByRole('alert')
    expect(screen.queryByText(/sensitive callback detail/)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Retry analyze' }))
    await screen.findByRole('checkbox', { name: /api/ })
  })

  it('shows empty discovery and blocks missing check evidence before approval', async () => {
    const { onAnalyze, onReview, scenario } = setup()
    const empty = structuredClone(scenario)
    empty.discovery.workloads = []
    empty.plan.intent.workloads = []
    onAnalyze.mockResolvedValueOnce(empty)
    fireEvent.click(screen.getByRole('button', { name: 'Analyze source' }))
    await screen.findByText('No workloads discovered. Check the source and analyze again.')
    await analyze()
    const blocked = structuredClone(scenario)
    delete blocked.checks.results.capacity
    onReview.mockResolvedValueOnce(blocked)
    fireEvent.click(screen.getByRole('button', { name: 'Review selected workloads' }))
    await screen.findByText('Blocked')
    expect(screen.getByText('Refresh the capacity check for this Git SHA and review again.', { selector: '.wl-next p' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Request approval' })).toBeDisabled()
  })

  it('rejects mismatched response intent and invalid lowercase SHA', async () => {
    const { scenario, onAnalyze } = setup()
    const bad = structuredClone(scenario)
    bad.plan.intent.environment = 'wrong'
    onAnalyze.mockResolvedValueOnce(bad)
    fireEvent.click(screen.getByRole('button', { name: 'Analyze source' }))
    await screen.findByRole('alert')
    fireEvent.change(screen.getByLabelText('Git SHA'), { target: { value: 'A'.repeat(40) } })
    expect(screen.getByLabelText('Git SHA')).toBeInvalid()
    expect(screen.getByText('Enter a full 40-character lowercase Git SHA.')).toBeInTheDocument()
  })

  it('invalidates stale approval completion after edits', async () => {
    const { onRequestApproval } = setup()
    await analyze()
    await review()
    const old = deferred<void>()
    onRequestApproval.mockReturnValueOnce(old.promise)
    fireEvent.click(screen.getByRole('button', { name: 'Request approval' }))
    fireEvent.change(screen.getByLabelText('Environment'), { target: { value: 'other' } })
    await act(async () => old.resolve())
    expect(screen.queryByText('Approval requested; no deployment is implied.')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Request approval' })).toBeDisabled()
  })

  it('invalidates a previous successful review when refresh fails', async () => {
    const { onReview } = setup()
    await analyze()
    await review()
    onReview.mockRejectedValueOnce(new Error('unavailable'))
    fireEvent.click(screen.getByRole('button', { name: 'Review selected workloads' }))
    await waitFor(() => expect(screen.getByRole('alert')).toBeInTheDocument())
    expect(screen.getByRole('button', { name: 'Request approval' })).toBeDisabled()
  })
})

describe('contract evidence guards', () => {
  it('blocks revision mismatch, missing keys and blocking findings in stable order', () => {
    const scenario = syntheticScenario()
    scenario.checks.revision = 'b'.repeat(40)
    scenario.checks.availableKeys = []
    scenario.plan.findings = [{ code: 'source.invalid', severity: 'block', message: 'Invalid source.', action: 'Fix source.' }]
    const findings = readinessFindings(scenario)
    expect(findings.filter(f => f.code.startsWith('launch.check.'))).toHaveLength(5)
    expect(findings.some(f => f.code === 'launch.secret.missing')).toBe(true)
    expect(findings.at(-1)?.code).toBe('source.invalid')
  })

  it('requires matching route and canary observations, and latest failures win', () => {
    const scenario = syntheticScenario()
    scenario.verification.status = 'verified'
    expect(verificationStatus(scenario)).toBe('unknown')
    scenario.observations = scenario.plan.intent.workloads.map(w => ({ name: w.name, revision: scenario.plan.intent.revision,
      signal: w.kind === 'endpoint' ? 'route' : 'canary', result: 'pass', observedAt: '2026-12-24T00:00:00Z' }))
    expect(verificationStatus(scenario)).toBe('verified')
    scenario.observations.push({ ...scenario.observations[0], result: 'fail', observedAt: '2026-12-24T01:00:00Z' })
    expect(verificationStatus(scenario)).toBe('failed')
    scenario.observations.pop()
    scenario.observations[1].signal = 'route'
    expect(verificationStatus(scenario)).toBe('unknown')
    scenario.observations[1].signal = 'canary'
    scenario.observations[1].revision = 'b'.repeat(40)
    expect(verificationStatus(scenario)).toBe('unknown')
  })

  it('rejects duplicate workload names', () => {
    const scenario = syntheticScenario()
    scenario.discovery.workloads.push(scenario.discovery.workloads[0])
    expect(() => assertResponse(scenario, scenario.plan.intent, false)).toThrow()
  })
})
