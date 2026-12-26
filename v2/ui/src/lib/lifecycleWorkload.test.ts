import { expect, it } from 'vitest'
import { validWorkloadObservation as valid } from './lifecycleWorkload'

const digest = 'a'.repeat(64)
const terminal = {
  recordedAt: '2026-01-01T00:00:00.000000001Z', postStateSha256: digest,
  terminalEvidenceSha256: digest, workloadReadiness: 'not_checked', releasesFence: false,
}
const source = {
  id: 'op', targetId: 'target', action: 'change', plan: { digest },
  effectStart: { status: 'scope_verified' }, scopedTerminalObservation: terminal,
}
const observation = {
  schemaVersion: 'norn.fleet-lifecycle-workload-observation/v1',
  operationId: source.id, targetId: source.targetId, planDigest: digest,
  postStateSha256: digest, terminalEvidenceSha256: digest, contractSha256: digest,
  observationSha256: digest, nonceSha256: digest, responseSha256: digest,
  observedAt: terminal.recordedAt, recordedAt: '2026-01-01T00:02:00.000000001Z',
  applicationRequestVerified: true, currentReadinessEstablished: false, authorizesApply: false, releasesFence: false,
}
it('accepts absent evidence and the precise 120 second boundary', () => {
  expect(valid(source)).toBe(true)
  expect(valid({ ...source, workloadObservation: observation })).toBe(true)
})
it('requires the scoped terminal for the same non-destructive operation', () => {
  for (const change of [{ action: 'teardown' }, { id: 'other' }, { targetId: 'other' },
    { scopedTerminalObservation: undefined }, { effectStart: undefined }, { plan: undefined }]) {
    expect(valid({ ...source, ...change, workloadObservation: observation })).toBe(false)
  }
})
it('rejects extra fields, authority claims, altered hashes and invalid times', () => {
  for (const change of [{ extra: true }, { currentReadinessEstablished: true }, { applicationRequestVerified: false },
    { releasesFence: true }, { authorizesApply: true }, { nonceSha256: '' }, { postStateSha256: 'b'.repeat(64) },
    { recordedAt: '2026-01-01T00:02:00.000000002Z' }, { observedAt: '2026-01-01T00:00:00Z' },
    { recordedAt: '2026-02-30T00:00:00Z' }, { recordedAt: '2026-01-01T00:00:00Z' }]) {
    expect(valid({ ...source, workloadObservation: { ...observation, ...change } })).toBe(false)
  }
})
