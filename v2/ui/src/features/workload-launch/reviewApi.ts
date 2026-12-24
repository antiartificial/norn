import { apiFetch } from '../../lib/api.ts'
import type { Checks, Discovery, Finding, Intent, Observation, Plan, Result, Scenario, Workload } from './types.ts'

export interface LaunchReviewRequest {
  intent: Omit<Intent, 'revision'> & { revision?: string }
  ref: string
  mappings: Record<string, string>
}

export interface LaunchReview {
  id: string
  digest: string
  scenario: Scenario
  candidates: string[]
}

export type LaunchReviewAction = 'request' | 'approve' | 'reject' | 'submit'
export type LaunchReviewStatus = 'pending' | 'approved' | 'rejected' | 'rehearsed'

export interface LaunchReviewReceipt {
  reviewId: string
  digest: string
  status: LaunchReviewStatus
  requester: string
  decider?: string
  operationId?: string
  updatedAt: string
}

export async function createLaunchReview(request: LaunchReviewRequest): Promise<LaunchReview> {
  const value = await apiFetch<unknown>('/api/v1/launch/reviews', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(request),
  })
  return parseLaunchReview(value)
}

export async function getLaunchReview(id: string): Promise<LaunchReview> {
  const value = await apiFetch<unknown>(`/api/v1/launch/reviews/${encodeURIComponent(id)}`)
  return parseLaunchReview(value)
}

export async function actOnLaunchReview(id: string, action: LaunchReviewAction, digest: string, idempotencyKey: string): Promise<LaunchReviewReceipt> {
  const value = await apiFetch<unknown>(`/api/v1/launch/reviews/${encodeURIComponent(id)}/actions`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Idempotency-Key': idempotencyKey },
    body: JSON.stringify({ action, digest }),
  })
  const receipt = parseLaunchReviewReceipt(value)
  if (receipt.reviewId !== id || receipt.digest !== digest) throw new Error('The approval receipt did not match the reviewed launch.')
  return receipt
}

export async function getLaunchReviewStatus(id: string): Promise<LaunchReviewReceipt> {
  const value = await apiFetch<unknown>(`/api/v1/launch/reviews/${encodeURIComponent(id)}/status`)
  const receipt = parseLaunchReviewReceipt(value)
  if (receipt.reviewId !== id) throw new Error('The approval receipt did not match the requested review.')
  return receipt
}

function parseLaunchReview(value: unknown): LaunchReview {
  const record = expectRecord(value, 'review')
  const scenario = parseScenario(record.scenario)
  if (!/^[a-f0-9]{40}$/.test(scenario.plan.intent.revision)) {
    throw new Error('The launch review did not include a full resolved revision.')
  }
  return {
    id: expectString(record.id, 'review id'),
    digest: expectString(record.digest, 'review digest'),
    scenario,
    candidates: expectStringArray(record.candidates, 'Dockerfile candidates'),
  }
}

function parseLaunchReviewReceipt(value: unknown): LaunchReviewReceipt {
  const record = expectRecord(value, 'approval receipt')
  const status = expectString(record.status, 'approval status')
  if (status !== 'pending' && status !== 'approved' && status !== 'rejected' && status !== 'rehearsed') {
    throw new Error('The launch review returned an invalid approval status.')
  }
  const updatedAt = expectString(record.updatedAt, 'approval update time')
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/.test(updatedAt) || Number.isNaN(Date.parse(updatedAt))) {
    throw new Error('The launch review returned a non-RFC3339 approval update time.')
  }
  return {
    reviewId: expectString(record.reviewId, 'approval review id'),
    digest: expectString(record.digest, 'approval digest'),
    status,
    requester: expectString(record.requester, 'approval requester'),
    ...optionalString(record, 'decider', 'approval decider'),
    ...optionalString(record, 'operationId', 'rehearsal operation id'),
    updatedAt,
  }
}

function optionalString(record: Record<string, unknown>, key: 'decider' | 'operationId', label: string): Partial<Pick<LaunchReviewReceipt, 'decider' | 'operationId'>> {
  const value = record[key]
  if (value === undefined) return {}
  return { [key]: expectString(value, label) }
}

function parseScenario(value: unknown): Scenario {
  const record = expectRecord(value, 'scenario')
  const version = expectString(record.version, 'scenario version')
  if (version !== 'norn.launch/v1') throw new Error('The launch review returned an unsupported scenario version.')
  return {
    version,
    discovery: parseDiscovery(record.discovery),
    plan: parsePlan(record.plan),
    checks: parseChecks(record.checks),
    observations: expectArray(record.observations, 'observations').map(parseObservation),
    readiness: parseReadiness(record.readiness),
    verification: parseVerification(record.verification),
  }
}

function parseDiscovery(value: unknown): Discovery {
  const record = expectRecord(value, 'discovery')
  return {
    workloads: expectArray(record.workloads, 'discovered workloads').map(parseWorkload),
    secretKeys: expectStringArray(record.secretKeys, 'secret keys'),
    evidence: expectStringArray(record.evidence, 'discovery evidence'),
    findings: expectArray(record.findings, 'discovery findings').map(parseFinding),
  }
}

function parsePlan(value: unknown): Plan {
  const record = expectRecord(value, 'plan')
  return {
    intent: parseIntent(record.intent),
    specYaml: expectString(record.specYaml, 'proposed specification', true),
    secretKeys: expectStringArray(record.secretKeys, 'plan secret keys'),
    findings: expectArray(record.findings, 'plan findings').map(parseFinding),
  }
}

function parseIntent(value: unknown): Intent {
  const record = expectRecord(value, 'intent')
  return {
    name: expectString(record.name, 'intent name'),
    source: expectString(record.source, 'intent source'),
    revision: expectString(record.revision, 'intent revision'),
    environment: expectString(record.environment, 'intent environment'),
    workloads: expectArray(record.workloads, 'intent workloads').map(parseWorkload),
  }
}

function parseWorkload(value: unknown): Workload {
  const record = expectRecord(value, 'workload')
  const kind = expectString(record.kind, 'workload kind')
  if (kind !== 'endpoint' && kind !== 'worker') throw new Error('The launch review returned an invalid workload kind.')
  const port = record.port
  const dockerfile = record.dockerfile
  if (port !== undefined && (typeof port !== 'number' || !Number.isInteger(port))) throw new Error('The launch review returned an invalid workload port.')
  if (dockerfile !== undefined && typeof dockerfile !== 'string') throw new Error('The launch review returned an invalid Dockerfile path.')
  return { name: expectString(record.name, 'workload name'), kind, ...(port === undefined ? {} : { port }), ...(dockerfile === undefined ? {} : { dockerfile }) }
}

function parseFinding(value: unknown): Finding {
  const record = expectRecord(value, 'finding')
  const severity = expectString(record.severity, 'finding severity')
  if (severity !== 'block' && severity !== 'warn' && severity !== 'info') throw new Error('The launch review returned an invalid finding severity.')
  return {
    code: expectString(record.code, 'finding code'),
    severity,
    message: expectString(record.message, 'finding message'),
    action: expectString(record.action, 'finding action'),
  }
}

function parseChecks(value: unknown): Checks {
  const record = expectRecord(value, 'checks')
  const resultsRecord = expectRecord(record.results, 'check results')
  const results: Record<string, Result> = {}
  for (const [key, result] of Object.entries(resultsRecord)) {
    if (result !== 'pass' && result !== 'fail' && result !== 'unknown') throw new Error('The launch review returned an invalid check result.')
    results[key] = result
  }
  return {
    revision: expectString(record.revision, 'checks revision', true),
    results,
    availableKeys: expectStringArray(record.availableKeys, 'available keys'),
  }
}

function parseObservation(value: unknown): Observation {
  const record = expectRecord(value, 'observation')
  const signal = expectString(record.signal, 'observation signal')
  const result = expectString(record.result, 'observation result')
  if (signal !== 'route' && signal !== 'canary') throw new Error('The launch review returned an invalid observation signal.')
  if (result !== 'pass' && result !== 'fail' && result !== 'unknown') throw new Error('The launch review returned an invalid observation result.')
  return {
    name: expectString(record.name, 'observation name'),
    revision: expectString(record.revision, 'observation revision'),
    observedAt: expectString(record.observedAt, 'observation time'),
    signal,
    result,
  }
}

function parseReadiness(value: unknown): Scenario['readiness'] {
  const record = expectRecord(value, 'report')
  const status = expectString(record.status, 'readiness status')
  if (status !== 'ready' && status !== 'blocked') throw new Error('The launch review returned an invalid readiness status.')
  return {
    status,
    findings: expectArray(record.findings, 'report findings').map(parseFinding),
  }
}

function parseVerification(value: unknown): Scenario['verification'] {
  const record = expectRecord(value, 'report')
  const status = expectString(record.status, 'verification status')
  if (status !== 'verified' && status !== 'failed' && status !== 'unknown') throw new Error('The launch review returned an invalid verification status.')
  return {
    status,
    findings: expectArray(record.findings, 'report findings').map(parseFinding),
  }
}

function expectRecord(value: unknown, label: string): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error(`The launch review returned an invalid ${label}.`)
  return Object.fromEntries(Object.entries(value))
}

function expectArray(value: unknown, label: string): unknown[] {
  if (!Array.isArray(value)) throw new Error(`The launch review returned invalid ${label}.`)
  return value
}

function expectStringArray(value: unknown, label: string): string[] {
  return expectArray(value, label).map((item) => expectString(item, label))
}

function expectString(value: unknown, label: string, allowEmpty = false): string {
  if (typeof value !== 'string' || (!allowEmpty && !value.trim())) throw new Error(`The launch review returned an invalid ${label}.`)
  return value
}
