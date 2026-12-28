// Opt-in cross-client test against the disposable controller. No fetch mock.
import { readFileSync } from 'node:fs'
import { render, screen, fireEvent, within, cleanup } from '@testing-library/react'
import { it, expect } from 'vitest'
import { setMemoryAccessToken, clearMemoryAccessToken, apiFetch } from '../src/lib/api.ts'
import { GuidedLaunch } from '../src/features/workload-launch/GuidedLaunch.tsx'

const file = process.env.NORN_LAB_SESSION
it.runIf(file)('deploys the baseline or retries the rolled-back local candidate', async () => {
  const info = JSON.parse(readFileSync(file, 'utf8'))
  const mode = process.env.NORN_LAB_RETRY
  const candidate = mode !== '0'
  const recovery = mode === 'recover'
  const review = candidate ? info.candidate : info.combined
  const revision = candidate ? info.candidateRevision : info.combinedRevision
  expect(info.url).toMatch(/^http:\/\/127\.0\.0\.1:\d+$/)
  expect(import.meta.env.VITE_API_URL).toBe(info.url)
  setMemoryAccessToken(info.token)
  try {
    const caps = await apiFetch('/api/v1/capabilities')
    expect(caps.features).toContain('launch-executor-local-v1')
    render(<GuidedLaunch initialReviewId={review} executorEnabled />)
    if (mode === 'paused' || mode === 'paused-verified') {
      if (mode === 'paused-verified') expect(await screen.findByText('verified', {selector: 'header span'}, {timeout: 10000})).toBeTruthy()
      await screen.findByText(/^Unhealthy/i, {selector: 'small'}, {timeout: 10000})
      expect(screen.queryByText(/No further action/i)).toBeNull()
      if (mode === 'paused-verified') expect(screen.getByText('Check active revision health')).toBeTruthy()
      expect(screen.queryByRole('button', {name: 'Deploy to local guest'})).toBeNull()
      return
    }
    if (mode === 'repair-paused') {
      await screen.findByText('Repair is paused', {}, {timeout: 10000})
      const saved = await apiFetch('/api/v1/launch/reviews/' + review + '/deployment')
      expect(saved.status).toBe('ready')
      expect(saved.activeRevision).toBe(info.combinedRevision)
      expect(saved.diagnostics.health).toBe('healthy')
      expect(saved.diagnostics.alert).toBe('repair-paused')
      expect(screen.queryByRole('button', {name: 'Deploy to local guest'})).toBeNull()
      expect(screen.queryByRole('button', {name: 'Recover local guest'})).toBeNull()
      return
    }
    if (mode === 'reopen') {
      const history = await screen.findByRole('heading', { name: 'Execution history' }, { timeout: 10000 })
      expect(history.closest("section").textContent).toContain('Interrupted Attempt')
      expect(history.closest("section").textContent).toContain('Worker Canary Failed')
      expect(screen.queryByRole('button', { name: 'Deploy to local guest' })).toBeNull()
      expect(screen.queryByRole('button', { name: 'Recover local guest' })).toBeNull()
      expect(screen.getByText(/Deployment verified. No further action/i)).toBeTruthy()
      const saved = await apiFetch('/api/v1/launch/reviews/' + review + '/deployment')
      const starts = saved.timeline.filter(item => item.stage === 'starting')
      expect(starts).toHaveLength(3)
      const startingOperationIds = new Set(starts.map(item => item.operationId))
      const terminalEvents = saved.timeline
        .filter(item => item.stage === 'verified' || item.stage === 'rolled-back')
      expect(startingOperationIds.size).toBe(3)
      expect(new Set(terminalEvents.map(item => item.operationId))).toEqual(startingOperationIds)
      expect(terminalEvents.map(item => ({stage: item.stage, reason: item.reason}))).toEqual([
        {stage: 'verified', reason: ''},
        {stage: 'rolled-back', reason: 'interrupted_attempt'},
        {stage: 'rolled-back', reason: 'worker_canary_failed'},
      ])
      expect(saved.status).toBe('verified')
      expect(saved.activeRevision).toBe(info.candidateRevision)
      expect(saved.canDeploy).toBe(false)
      expect(saved.canRecover).toBe(false)
      expect(saved.diagnostics.health).toBe('healthy')
      return
    }
    const button = await screen.findByRole('button', { name: recovery ? 'Recover local guest' : candidate ? 'Review and retry' : 'Deploy to local guest' }, { timeout: 10000 })
    const panel = within(button.closest('article'))
    expect(panel.getByText(recovery ? 'attention' : candidate ? 'Rolled back' : 'ready', { selector: 'header span' })).toBeTruthy()
    if (candidate) {
      expect(panel.getByText('Execution history')).toBeTruthy()
      expect(panel.getByText(info.combinedRevision)).toBeTruthy()
    }
    fireEvent.click(button)
    const dialog = screen.getByRole('dialog', { name: recovery ? 'Recover local guest?' : 'Deploy to local guest?' })
    fireEvent.click(within(dialog).getByRole('button', { name: recovery ? 'Confirm recovery' : 'Confirm local deployment' }))
    if (mode === 'crash') {
      await screen.findByRole('button', { name: 'Retry same attempt' }, { timeout: 45000 })
      return
    }
    await panel.findByText(recovery ? 'Rolled back' : 'verified', { selector: 'header span' }, { timeout: 45000 })
    if (mode === 'lost') await screen.findByText(/reply was lost/i)
    const saved = await apiFetch('/api/v1/launch/reviews/' + review + '/deployment')
    expect(saved.timeline[0].stage).toBe(saved.status)
    if (recovery) {
      expect(saved.activeRevision).toBe(info.combinedRevision)
      expect(saved.canRecover).toBe(false)
      expect(saved.canDeploy).toBe(true)
      expect(saved.reason).toBe('interrupted_attempt')
      return
    }
    expect(saved.status).toBe('verified')
    expect(saved.activeRevision).toBe(revision)
    expect(saved.canDeploy).toBe(false)
  } finally {
    cleanup()
    clearMemoryAccessToken()
  }
}, 60000)
