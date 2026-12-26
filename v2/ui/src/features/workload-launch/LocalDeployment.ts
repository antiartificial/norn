import { apiFetch } from '../../lib/api.ts'

export type LocalDeploymentAction = 'deploy' | 'recover'
export type LocalDeploymentStatus = 'ready' | 'running' | 'verified' | 'rolled-back' | 'blocked' | 'attention' | 'interrupted'
export type LocalDeploymentTimelineStage = 'starting' | 'verifying' | 'promoting' | 'verified' | 'rolled-back' | 'blocked' | 'attention' | 'interrupted'
export type LocalDeploymentHealth = 'healthy' | 'unhealthy' | 'unknown' | 'idle'
export type LocalDeploymentRepair = 'manual' | 'enabled' | 'paused' | 'unknown'
export type LocalDeploymentAlert = 'none' | 'verified' | 'rollback' | 'attention' | 'blocked' | 'unhealthy' | 'repair-paused' | 'unavailable'

export interface LocalDeploymentDiagnostics {
  health?: LocalDeploymentHealth
  checkedAt?: string
  repair?: LocalDeploymentRepair
  alert?: LocalDeploymentAlert
}

export interface LocalDeploymentTimelineItem {
  operationId: string
  stage: LocalDeploymentTimelineStage
  observedAt: string
  reason: string
}

export interface LocalDeploymentReceipt {
  reviewId: string
  digest: string
  revision: string
  artifact: string
  target: 'local-guest'
  status: LocalDeploymentStatus
  operationId: string
  activeRevision: string
  observedAt: string
  reason: string
  canDeploy: boolean
  canRecover: boolean
  diagnostics?: LocalDeploymentDiagnostics
  timeline: LocalDeploymentTimelineItem[]
}

interface ExpectedReview {
  reviewId: string
  digest: string
  revision: string
}

interface LocalDeploymentRequest extends ExpectedReview {
  action: LocalDeploymentAction
  artifact: string
  target: 'local-guest'
  idempotencyKey: string
}

const reviewIdPattern = /^[0-9a-f]{32}$/
const digestPattern = /^sha256:[0-9a-f]{64}$/
const revisionPattern = /^[0-9a-f]{40}$/
const observedAtPattern = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/
const reasonPattern = /^[a-z0-9]+(?:[._-][a-z0-9]+)*$/
const operationIdPattern = /^[A-Za-z0-9._:-]{1,128}$/
const statuses = new Set<string>(['ready', 'running', 'verified', 'rolled-back', 'blocked', 'attention', 'interrupted'])
const timelineStages = new Set<string>(['starting', 'verifying', 'promoting', 'verified', 'rolled-back', 'blocked', 'attention', 'interrupted'])
const healthValues = new Set<string>(['healthy', 'unhealthy', 'unknown', 'idle'])
const repairValues = new Set<string>(['manual', 'enabled', 'paused', 'unknown'])
const alertValues = new Set<string>(['none', 'verified', 'rollback', 'attention', 'blocked', 'unhealthy', 'repair-paused', 'unavailable'])

export async function getLocalDeployment(expected: ExpectedReview): Promise<LocalDeploymentReceipt> {
  const response = await apiFetch<unknown>(deploymentPath(expected.reviewId))
  return parseLocalDeploymentReceipt(response, expected)
}

export async function actOnLocalDeployment(request: LocalDeploymentRequest): Promise<LocalDeploymentReceipt> {
  const response = await apiFetch<unknown>(deploymentPath(request.reviewId), {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Idempotency-Key': request.idempotencyKey },
    body: JSON.stringify({
      action: request.action,
      digest: request.digest,
      revision: request.revision,
      artifact: request.artifact,
      target: request.target,
    }),
  })
  return parseLocalDeploymentReceipt(response, request)
}

export function parseLocalDeploymentReceipt(value: unknown, expected: ExpectedReview): LocalDeploymentReceipt {
  if (!isRecord(value)) throw invalidReceipt()

  const reviewId = requiredString(value, 'reviewId')
  const digest = requiredString(value, 'digest')
  const revision = requiredString(value, 'revision')
  const artifact = requiredString(value, 'artifact')
  const target = requiredString(value, 'target')
  const status = requiredString(value, 'status')
  const operationId = requiredString(value, 'operationId')
  const activeRevision = requiredString(value, 'activeRevision', true)
  const observedAt = requiredString(value, 'observedAt', true)
  const reason = requiredString(value, 'reason', true)
  const canDeploy = requiredBoolean(value, 'canDeploy')
  const canRecover = requiredBoolean(value, 'canRecover')
  const diagnostics = parseDiagnostics(value.diagnostics)
  const timeline = parseTimeline(value.timeline)

  if (!reviewIdPattern.test(reviewId) || !digestPattern.test(digest) || !revisionPattern.test(revision) || !digestPattern.test(artifact)) throw invalidReceipt()
  if (target !== 'local-guest' || !isLocalDeploymentStatus(status)) throw invalidReceipt()
  if (activeRevision && !revisionPattern.test(activeRevision)) throw invalidReceipt()
  if (observedAt && !isUTCObservedAt(observedAt)) throw invalidReceipt()
  if (reason && !reasonPattern.test(reason)) throw invalidReceipt()
  if (reviewId !== expected.reviewId || digest !== expected.digest || revision !== expected.revision) {
    throw new Error('The local execution grant does not match the rehearsed review.')
  }

  return { reviewId, digest, revision, artifact, target, status, operationId, activeRevision, observedAt, reason, canDeploy, canRecover, diagnostics, timeline }
}

function parseDiagnostics(value: unknown): LocalDeploymentDiagnostics | undefined {
  if (value === undefined) return undefined
  if (!isRecord(value)) throw invalidReceipt()

  const health = optionalEnum(value, 'health', healthValues) as LocalDeploymentHealth | undefined
  const checkedAt = optionalString(value, 'checkedAt')
  const repair = optionalEnum(value, 'repair', repairValues) as LocalDeploymentRepair | undefined
  const alert = optionalEnum(value, 'alert', alertValues) as LocalDeploymentAlert | undefined
  if (checkedAt !== undefined && !isUTCObservedAt(checkedAt)) throw invalidReceipt()

  return { health, checkedAt, repair, alert }
}

function parseTimeline(value: unknown): LocalDeploymentTimelineItem[] {
  if (!Array.isArray(value)) return []
  return value.flatMap((item): LocalDeploymentTimelineItem[] => {
    if (!isRecord(item)) return []
    const { operationId, stage, observedAt, reason } = item
    if (typeof operationId !== 'string' || !operationIdPattern.test(operationId)) return []
    if (typeof stage !== 'string' || !timelineStages.has(stage)) return []
    if (typeof observedAt !== 'string' || !isUTCObservedAt(observedAt)) return []
    if (typeof reason !== 'string' || (reason !== '' && !reasonPattern.test(reason))) return []
    return [{ operationId, stage: stage as LocalDeploymentTimelineStage, observedAt, reason }]
  }).sort((left, right) => right.observedAt.localeCompare(left.observedAt)).slice(0, 32)
}

function isUTCObservedAt(value: string): boolean {
  if (!observedAtPattern.test(value)) return false
  const parts = value.slice(0, 19).split(/[-T:]/).map(Number)
  const parsed = Date.parse(value)
  if (parts.length !== 6 || Number.isNaN(parsed)) return false
  const date = new Date(parsed)
  return date.getUTCFullYear() === parts[0]
    && date.getUTCMonth() + 1 === parts[1]
    && date.getUTCDate() === parts[2]
    && date.getUTCHours() === parts[3]
    && date.getUTCMinutes() === parts[4]
    && date.getUTCSeconds() === parts[5]
}

function deploymentPath(reviewId: string): string {
  return `/api/v1/launch/reviews/${encodeURIComponent(reviewId)}/deployment`
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null
}

function requiredString(value: Record<string, unknown>, key: string, emptyAllowed = false): string {
  const field = value[key]
  if (typeof field !== 'string' || (!emptyAllowed && !field)) throw invalidReceipt()
  return field
}

function requiredBoolean(value: Record<string, unknown>, key: string): boolean {
  const field = value[key]
  if (typeof field !== 'boolean') throw invalidReceipt()
  return field
}

function optionalString(value: Record<string, unknown>, key: string): string | undefined {
  const field = value[key]
  if (field === undefined) return undefined
  if (typeof field !== 'string' || !field) throw invalidReceipt()
  return field
}

function optionalEnum(value: Record<string, unknown>, key: string, allowed: Set<string>): string | undefined {
  const field = optionalString(value, key)
  if (field !== undefined && !allowed.has(field)) throw invalidReceipt()
  return field
}

function isLocalDeploymentStatus(value: string): value is LocalDeploymentStatus {
  return statuses.has(value)
}

function invalidReceipt(): Error {
  return new Error('Server returned an invalid local execution receipt.')
}
