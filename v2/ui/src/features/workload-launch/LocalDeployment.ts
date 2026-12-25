import { apiFetch } from '../../lib/api.ts'

export type LocalDeploymentAction = 'deploy' | 'recover'
export type LocalDeploymentStatus = 'ready' | 'running' | 'verified' | 'rolled-back' | 'blocked' | 'attention' | 'interrupted'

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
const statuses = new Set<string>(['ready', 'running', 'verified', 'rolled-back', 'blocked', 'attention', 'interrupted'])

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

  if (!reviewIdPattern.test(reviewId) || !digestPattern.test(digest) || !revisionPattern.test(revision) || !digestPattern.test(artifact)) throw invalidReceipt()
  if (target !== 'local-guest' || !isLocalDeploymentStatus(status)) throw invalidReceipt()
  if (activeRevision && !revisionPattern.test(activeRevision)) throw invalidReceipt()
  if (observedAt && (!observedAtPattern.test(observedAt) || Number.isNaN(Date.parse(observedAt)))) throw invalidReceipt()
  if (reason && !reasonPattern.test(reason)) throw invalidReceipt()
  if (reviewId !== expected.reviewId || digest !== expected.digest || revision !== expected.revision) {
    throw new Error('The local execution grant does not match the rehearsed review.')
  }

  return { reviewId, digest, revision, artifact, target, status, operationId, activeRevision, observedAt, reason, canDeploy, canRecover }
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

function isLocalDeploymentStatus(value: string): value is LocalDeploymentStatus {
  return statuses.has(value)
}

function invalidReceipt(): Error {
  return new Error('Server returned an invalid local execution receipt.')
}
