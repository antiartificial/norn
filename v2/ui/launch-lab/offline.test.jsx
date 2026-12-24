// Run explicitly with NORN_OFFLINE_LAUNCH pointing at the local Go binary.
import { execFileSync } from 'node:child_process'
import { render, screen, fireEvent, cleanup, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { WorkloadLaunch } from '../src/features/workload-launch/index.ts'

afterEach(cleanup)
const binary = process.env.NORN_OFFLINE_LAUNCH
it.runIf(binary).each(['pass', 'unknown'])('reviews a real offline report with %s admission', async admission => {
  const revision = 'a'.repeat(40)
  const initialIntent = { name: 'demo', source: 'https://github.com/example/demo.git', environment: 'local', revision, workloads: [] }
  const report = async intent => JSON.parse(execFileSync(binary, ['../api/internal/launchlab/testdata/go-http/repo'], {
    encoding: 'utf8',
    input: JSON.stringify({
      intent,
      checks: { revision, results: { source: 'pass', build: 'pass', capacity: 'pass', dependencies: 'pass', admission } },
      observations: [{ name: 'root-endpoint', revision, observedAt: new Date().toISOString(), signal: 'route', result: 'pass' }],
    }),
  }))
  const request = vi.fn(async () => {})
  render(<WorkloadLaunch initialIntent={initialIntent} onAnalyze={report} onReview={s => report(s.plan.intent)} onRequestApproval={request} />)
  fireEvent.click(screen.getByRole('button', { name: /analyze source/i }))
  const review = screen.getByRole('button', { name: /review selected/i })
  await waitFor(() => expect(review).toBeEnabled())
  fireEvent.click(review)
  const pass = admission === 'pass'
  await screen.findByText(pass ? 'Ready' : 'Blocked', {selector:'strong'})
  expect(screen.getByText(pass ? 'verified' : 'unknown', {selector:'strong'})).toBeTruthy()
  const button = screen.getByRole('button', { name: /request approval/i })
  expect(button.disabled).toBe(!pass)
  fireEvent.click(button)
  await waitFor(() => expect(request).toHaveBeenCalledTimes(pass ? 1 : 0))
})
