// This is a historical assertion. The application may have changed since the probe.
export type WorkloadObservation = {
  schemaVersion: string
  operationId: string
  targetId: string
  planDigest: string
  postStateSha256: string
  terminalEvidenceSha256: string
  contractSha256: string
  observationSha256: string
  nonceSha256: string
  responseSha256: string
  observedAt: string
  recordedAt: string
  applicationRequestVerified: boolean
  currentReadinessEstablished: boolean
  authorizesApply: boolean
  releasesFence: boolean
}

type Source = {
  id: string
  targetId: string
  action: string
  plan?: { digest: string }
  effectStart?: { status: string }
  scopedTerminalObservation?: {
    recordedAt: string
    postStateSha256: string
    terminalEvidenceSha256: string
    workloadReadiness: string
    releasesFence: boolean
  }
  workloadObservation?: WorkloadObservation
}

function utcNanos(value: string) {
  if (typeof value !== 'string') return null
  const match = /^(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z$/.exec(value)
  if (!match) return null
  const epoch = Date.parse(match[1] + 'Z')
  if (!Number.isFinite(epoch) || new Date(epoch).toISOString().slice(0, 19) !== match[1]) return null
  return BigInt(epoch) * 1_000_000n + BigInt((match[2] ?? '').padEnd(9, '0'))
}

export function validWorkloadObservation(record: Source) {
  const e = record.workloadObservation
  if (e === undefined) return true
  const t = record.scopedTerminalObservation
  if (!e || typeof e !== 'object' || Object.keys(e).length !== 16 ||
      e.schemaVersion !== 'norn.fleet-lifecycle-workload-observation/v1' ||
      !['install', 'change'].includes(record.action) || record.effectStart?.status !== 'scope_verified' ||
      !t || t.workloadReadiness !== 'not_checked' || t.releasesFence !== false ||
      !record.id || !record.targetId || e.operationId !== record.id || e.targetId !== record.targetId ||
      e.planDigest !== record.plan?.digest || e.postStateSha256 !== t.postStateSha256 ||
      e.terminalEvidenceSha256 !== t.terminalEvidenceSha256 || e.applicationRequestVerified !== true ||
      e.currentReadinessEstablished !== false || e.authorizesApply !== false || e.releasesFence !== false) return false

  const hashes = [e.planDigest, e.postStateSha256, e.terminalEvidenceSha256, e.contractSha256,
    e.observationSha256, e.nonceSha256, e.responseSha256]
  if (!hashes.every(h => typeof h === 'string' && /^[a-f0-9]{64}$/.test(h))) return false
  const terminal = utcNanos(t.recordedAt)
  const observed = utcNanos(e.observedAt)
  const recorded = utcNanos(e.recordedAt)
  return terminal !== null && observed !== null && recorded !== null &&
    terminal <= observed && observed <= recorded && recorded - observed <= 120_000_000_000n
}
