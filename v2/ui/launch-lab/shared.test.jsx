// Opt-in cross-client test against the disposable controller. No fetch mock.
import { readFileSync } from 'node:fs'
import { render, screen, fireEvent, within, cleanup } from '@testing-library/react'
import { it, expect } from 'vitest'
import { setMemoryAccessToken, clearMemoryAccessToken, apiFetch } from '../src/lib/api.ts'
import { GuidedLaunch } from '../src/features/workload-launch/GuidedLaunch.tsx'

const file = process.env.NORN_LAB_SESSION
it.runIf(file)('deploys the baseline or retries the rolled-back local candidate', async () => {
  const info = JSON.parse(readFileSync(file, 'utf8'))
  const candidate = process.env.NORN_LAB_RETRY === '1'
  const review = candidate ? info.candidate : info.combined
  const revision = candidate ? info.candidateRevision : info.combinedRevision
  expect(info.url).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/)
  expect(import.meta.env.VITE_API_URL).toBe(info.url)
  setMemoryAccessToken(info.token)
  try {
    const caps = await apiFetch('/api/v1/capabilities')
    expect(caps.features).toContain('launch-executor-local-v1')
    render(<GuidedLaunch initialReviewId={review} executorEnabled />)
    const button = await screen.findByRole('button', { name: 'Deploy to local guest' }, { timeout: 10000 })
    const panel = within(button.closest('article'))
    expect(panel.getByText(candidate ? 'rolled-back' : 'ready')).toBeTruthy()
    if (candidate) {
      expect(panel.getByText('worker_canary_failed')).toBeTruthy()
      expect(panel.getByText(info.combinedRevision)).toBeTruthy()
    }
    fireEvent.click(button)
    const dialog = screen.getByRole('dialog', { name: 'Deploy to local guest?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm local deployment' }))
    await panel.findByText('verified', {}, { timeout: 45000 })
    const saved = await apiFetch('/api/v1/launch/reviews/' + review + '/deployment')
    expect(saved.status).toBe('verified')
    expect(saved.activeRevision).toBe(revision)
    expect(saved.canDeploy).toBe(false)
  } finally {
    cleanup()
    clearMemoryAccessToken()
  }
}, 60000)
