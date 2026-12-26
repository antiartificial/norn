import { useEffect, useRef, useState, type FormEvent } from 'react'
import { useMutation, useMutationState, useQuery, useQueryClient } from '@tanstack/react-query'
import { apiAuthority, apiFetch, apiSessionVersion } from '../lib/api.ts'
import { clearDurableIntent, durableIntent, retainedDurableIntents, type DurableIntent } from '../lib/durableIntent.ts'
import { clearLifecyclePending, lifecyclePending, markLifecyclePending, type LifecyclePendingKind } from '../lib/lifecyclePending.ts'
import { validDenialAttestation } from '../lib/lifecycleDenial.ts'
import { validWorkloadObservation, type WorkloadObservation } from '../lib/lifecycleWorkload.ts'
import { FleetTopologyDraft } from './FleetTopologyDraft.tsx'

type LifecycleRecord = {
  workloadObservation?: WorkloadObservation
  schemaVersion: string; id: string; targetId: string; action: string; phase: string; revision: number; sourceCommit: string
  requestActorSha256?: string
  progress?: {schemaVersion:string; code:string; message:string; authorizesApply:boolean; releasesFence:boolean}
  plan?: { digest: string; account: string; resourceReviewSha256?: string; databaseScopeSha256?: string; sourceManifestSha256?: string; teardownOverlaySha256?: string; sourceCommit?: string; state: { absent?: boolean; lineage: string; serial: number; backendVersion: string; snapshotSha256?: string } }
  planReview?: { schemaVersion: string; reviewSha256: string; resources: { address: string; type: string; id: string; change: string }[]; outputs: { name: string; sensitive: boolean; beforeJson?: string; afterJson?: string }[]; databaseAddresses: string[] }
  planSelection?: { schemaVersion: string; operationId: string; targetId: string; action: string; sourceCommit: string; planRunId: number; requestedBy: string; requestedAt: string; authorizesApply: boolean }
  planLaunch?: { request: {schemaVersion:string; operationId:string; targetId:string; action:string; sourceCommit:string; requestedBy:string; requestedAt:string; authorizesApply:boolean}; claim?: {schemaVersion:string; operationId:string; attemptId:string; claimedBy:string; claimedAt:string; authorizesApply:boolean}; report?: {schemaVersion:string; operationId:string; attemptId:string; runId:number; reportedBy:string; reportedAt:string; independentlyVerified:boolean; authorizesApply:boolean}; status:'queued'|'dispatch_unconfirmed'|'dispatch_reported'|'run_selected'; authorizesApply:boolean }
  planVerification?: { request: { schemaVersion: string; operationId: string; targetId: string; planRunId: number; requestedBy: string; requestedAt: string; authorizesApply: boolean }; claim?: { schemaVersion: string; operationId: string; planRunId: number; attemptId?: string; generation?: number; claimedBy: string; claimedAt: string; authorizesApply: boolean }; retry?: { schemaVersion: string; operationId: string; planRunId: number; generation: number; previousAttemptId: string; requestedBy: string; requestedAt: string; authorizesApply: boolean }; claimedRetry?: { schemaVersion: string; operationId: string; planRunId: number; generation: number; previousAttemptId: string; requestedBy: string; requestedAt: string; authorizesApply: boolean }; diagnostic?: {schemaVersion:string;operationId:string;planRunId:number;attemptId:string;generation:number;code:string;reportedBy:string;recordedAt:string;authorizesApply:boolean}; status: 'queued' | 'retry_queued' | 'dispatch_unconfirmed' | 'review_recorded'; authorizesApply: boolean }
  executionRequest?: { request:{schemaVersion:string;operationId:string;targetId:string;action:string;planDigest:string;challengeSha256:string;reviewRunId:number;requestedBy:string;requestedAt:string;authorizesApply:boolean}; claim?:{schemaVersion:string;operationId:string;attemptId:string;claimedBy:string;claimedAt:string;authorizesApply:boolean}; retiredClaim?:{schemaVersion:string;operationId:string;attemptId:string;claimedBy:string;claimedAt:string;authorizesApply:boolean}; withdrawal?:{schemaVersion:string;operationId:string;targetId:string;challengeSha256:string;reviewRunId:number;withdrawnBy:string;withdrawnAt:string;retiredClaimSha256?:string;authorizesApply:boolean};status:'queued'|'dispatch_unconfirmed'|'review_superseded'|'withdrawn';reviewCurrent:boolean;authorizesApply:boolean }
  externalRemovalExecutionRequest?: {schemaVersion:string;operationId:string;targetId:string;planDigest:string;bindingSha256:string;writerGeneration:number;writerHolder:string;requestedBy:string;requestedAt:string;authorizesApply:boolean}
  externalRemovalExecutionWithdrawal?: {schemaVersion:string;operationId:string;targetId:string;planDigest:string;bindingSha256:string;writerGeneration:number;writerHolder:string;withdrawnBy:string;withdrawnAt:string;authorizesApply:boolean;releasesFence:boolean}
  externalRemovalExecutionDispatch?: {schemaVersion:string;operationId:string;targetId:string;planDigest:string;bindingSha256:string;writerGeneration:number;writerHolder:string;dispatchId:string;recordedBy:string;recordedAt:string;deliveryConfirmed:boolean;authorizesApply:boolean}
  externalRemovalExecutionPreflight?: {schemaVersion:string;operationId:string;targetId:string;bindingSha256:string;writerGeneration:number;code:'authority_unconfirmed'|'admission_expired'|'containment_unavailable'|'containment_unconfirmed'|'executor_unavailable'|'executor_not_ready';reportedBy:string;recordedAt:string;authorizesApply:boolean}
  terminalDiagnostic?: {schemaVersion:string;operationId:string;targetId:string;attemptId:string;bindingSha256:string;writerGeneration:number;code:string;reportedBy:string;recordedAt:string;releasesFence:boolean;authorizesApply:boolean}
  executionReturned?: {schemaVersion:string;operationId:string;targetId:string;attemptId:string;planDigest:string;bindingSha256:string;writerGeneration:number;reportedBy:string;recordedAt:string;scopeVerified:boolean;workloadReadiness:string;releasesFence:boolean;authorizesApply:boolean}
  executionDispatch?: {schemaVersion:string;operationId:string;targetId:string;attemptId:string;planDigest:string;bindingSha256:string;writerGeneration:number;recordedBy:string;recordedAt:string;deliveryConfirmed:boolean;authorizesApply:boolean}
  executionPreflight?: {schemaVersion:string;operationId:string;targetId:string;challengeSha256:string;reviewRunId:number;code:'review_unconfirmed'|'broker_unavailable'|'containment_unavailable'|'containment_unconfirmed'|'isolation_unconfirmed'|'protected_scope_unconfirmed'|'executor_unavailable'|'executor_not_ready'|'source_unconfirmed'|'state_unconfirmed'|'authority_changed';detail?:'containment_unavailable'|'containment_unconfirmed'|'load_balancer_vpc_unknown'|'load_balancer_vpc_protected';reportedBy:string;recordedAt:string;authorizesApply:boolean}
  lifecyclePlanReview?: { schemaVersion: string; reviewSha256: string; action: string; planRunId: number; verificationAttemptId?: string; outcome: 'no_changes' | 'changes' | 'unknown'; resources: { address: string; type: string; change: string; beforeId?: string; afterId?: string; topologyDetails?: { field: string; beforeJson: string; afterJson?: string; afterUnknown?: boolean }[] }[]; outputs: { name: string; sensitive: boolean; beforeJson?: string; afterJson?: string; afterUnknown?: boolean }[]; databaseAddresses: string[] }
  reservationObservation?: { status: 'held' | 'unconfirmed'; observedAt?: string; fenceGeneration?: number; authorityEpoch?: number; authorizesApply: boolean }
  approvalRequest?: { schemaVersion: string; operationId: string; binding: { operationId: string; targetId: string; accountId?: string; backend?: string; stateBackendURI?: string; sourceCommit?: string; planBinarySHA256: string; planJSONSHA256?: string; hostId: string; invocationId: string; spacesWriterKeySHA256?: string; sourceManifestSHA256?: string }; approvalBindingSHA256: string; recordedAt: string; authorizesApply: boolean; requiresFreshVerification: boolean }
  admissionObservation?: { recordedAt: string; journalAdmittedAt: string; journalExpiresAt: string; observedAt: string; writerGeneration: number; backendFenceHeldAtObservation: boolean; expired: boolean; authorizesApply: boolean }
  stageRequests?: { request: { operationId: string; targetId: string; stage: string; requestedAt: string; authorizesApply: boolean }; claim?: { operationId: string; stage: string; claimedAt: string; authorizesApply: boolean }; observation?: { operationId: string; stage: string; code: string; recordedAt: string; authorizesApply: boolean }; waitObservation?: {schemaVersion:string; operationId:string; stage:string; code:string; reportedBy:string; recordedAt:string; authorizesApply:boolean}; progress?: {schemaVersion:string; operationId:string; stage:string; reportedBy:string; recordedAt:string; authorizesApply:boolean}; progressRecent?:boolean; status: string; authorizesApply: boolean }[]
  approvalObservation?: { recordedAt: string; expiresAt: string; githubRunUrl: string; ownerApprovalSha256: string; githubReviewSha256: string; expired: boolean; authorizesApply: boolean }
  approvalSha256?: string; approvalExpiresAt?: string; attemptId?: string; evidenceSha256?: string
  effectStart?: { status: string; recordedAt: string; fenceGeneration: number; authorityEpoch: number; preflightSha256: string }
  terminalObservation?: { recordedAt: string; postLineage: string; postSerial: number; postVersion?:number; postBackendVersionId: string; postStateSha256: string; firstProviderZeroSha256?:string; secondProviderZeroSha256?:string; terminalEvidenceSha256: string; receiptReleasesFence: boolean; protectedDestroyPerformed: boolean; contractReport?: {status:string;planJsonSha256:string;postStateSha256:string;instanceCount:number} }
  scopedTerminalObservation?: { recordedAt:string; postLineage:string; postSerial:number; postBackendVersionId:string; postStateSha256:string; terminalEvidenceSha256:string; workloadReadiness:string; releasesFence:boolean }
  approvalReviewSelection?: { schemaVersion:string; operationId:string; targetId:string; challengeSha256:string; reviewRunId:number; replacesReviewRunId:number; requestedBy:string; requestedAt:string; authorizesApply:boolean }
  approvalDenial?: {
    containedAttestation?: string
    schemaVersion: string; operationId: string; targetId: string; recordedAt: string
    authorizesApply: boolean; releasesFence: boolean
    evidence: {
      decision: string; challengeSha256: string; reviewRunId: number; requestRunId: number
      repositoryId: number; environmentId: number; reviewerId: number; workflowSha256: string
      transcriptSha256: string; sourceCommit: string; observedAt: string
    }
  }
  approvalReview?: { challengeSha256:string; reviewRunId:number; githubRunUrl:string; observedAt:string; recordedAt:string; requiresFreshStateVerification:boolean; authorizesApply:boolean }
  approvalChallenge?: { schemaVersion: string; binding: { schemaVersion: string; operationId: string; targetId: string; target: {provider:string;providerAccount:string;stateBackend:string}; action: string; sourceCommit: string; planRunId: number; verificationAttemptId: string; plan: {digest:string;account:string;sourceCommit:string;resourceReviewSha256:string;databaseScopeSha256:string;sourceManifestSha256?:string;teardownOverlaySha256?:string;state:{absent?:boolean;lineage:string;serial:number;backendVersion:string;snapshotSha256:string}} }; bindingJson:string; bindingSha256:string; requestedBy:string; requestedAt:string; requiresFreshStateVerification:boolean; approved:boolean; authorizesApply:boolean }
  inspection?: { request: { schemaVersion: string; operationId: string; targetId: string; attemptId: string; replacesAttemptId: string; writerGeneration: number; requestedBy: string; requestedAt: string; authorizesRelease: boolean }; claim?: { schemaVersion: string; operationId: string; attemptId: string; claimedBy: string; claimedAt: string; authorizesRelease: boolean }; failure?: { operationId: string; attemptId: string; code: string; reportedBy: string; recordedAt: string; authorizesRelease: boolean }; status: 'queued' | 'inspection_unconfirmed' | 'inspection_failed' | 'publication_unconfirmed' | 'observed'; authorizesRelease: boolean }
  interruptionInspection?: { request:{schemaVersion:string;operationId:string;targetId:string;attemptId:string;replacesAttemptId:string;writerGeneration:number;requestedBy:string;requestedAt:string;authorizesRelease:boolean};claim?:{schemaVersion:string;operationId:string;attemptId:string;claimedBy:string;claimedAt:string;authorizesRelease:boolean};failure?:{operationId:string;attemptId:string;code:string;reportedBy:string;recordedAt:string;authorizesRelease:boolean};status:'queued'|'inspection_unconfirmed'|'inspection_failed'|'publication_unconfirmed'|'observed';authorizesRelease:boolean }
  interruptionObservation?: {schemaVersion:string;operationId:string;targetId:string;fenceGeneration:number;authorityEpoch:number;planDigest:string;inspectedBy:string;recordedAt:string;authorizesApply:boolean;authorizesRetry:boolean;releasesFence:boolean;providerAbsenceEstablished:boolean;protectedDestroyPerformed:boolean;evidence:{attemptId:string;bindingSha256:string;writerGeneration:number;writerHolder:string;authorityStartObserved:boolean;journalStartObserved:boolean;authorityTerminalObserved:boolean;journalCompletionObserved:boolean;observationsConsistent:boolean;stateRelation:string;observedStateSha256:string;observedBackendVersionId:string;nextAction:string;targetFenceHeld:boolean;backendFenceHeld:boolean;observedAt:string}}
  lifecycleInterruptionInspection?: LifecycleRecord['interruptionInspection']
  lifecycleInterruptionObservation?: Omit<NonNullable<LifecycleRecord['interruptionObservation']>, 'providerAbsenceEstablished' | 'protectedDestroyPerformed'> & {workloadReadiness:string}
  releasePreflightObservation?: { visibleWritableKeyCount?: number; attemptId: string; observedAt: string; recordedAt: string; writerGeneration: number; executorIsolatedAtObservation: boolean; writerKeyAbsentAtObservation: boolean; nativeLockAbsentAtObservation: boolean; backendFenceHeldAtObservation: boolean; targetFenceHeldAtObservation: boolean; credentialsRevoked: boolean; authorizesRelease: boolean }
  handoffObservation?: { inspectionAttemptId: string; handoffAttemptId: string; handoffIntentSha256: string; observedAt: string; recordedAt: string; writerGeneration: number; backendFenceHeldAtObservation: boolean; authorizesRelease: boolean; authorizesApply: boolean }
  backendObservation?: { recordedAt: string; journalCompletedAt: string; writerGeneration: number; backendFenceHeldAtObservation: boolean; receiptReleasesFence: boolean }
}

type ContainedBotRequest = {
  operationId: string
  targetId: string
  challengeSha256: string
  requestRunId: number
  observedUnixMicros: number
  signature: string
}

function validContainedBotRequest(value: unknown, expected: {operationId:string; targetId:string; challengeSha256:string}): value is ContainedBotRequest {
  if (!value || typeof value !== 'object') return false
  const fields = Object.keys(value)
  if (fields.length !== 6 || fields.some(field => !['operationId','targetId','challengeSha256','requestRunId','observedUnixMicros','signature'].includes(field))) return false
  const operationId=Reflect.get(value,'operationId'), targetId=Reflect.get(value,'targetId'), challengeSha256=Reflect.get(value,'challengeSha256')
  const requestRunId=Reflect.get(value,'requestRunId'), observedUnixMicros=Reflect.get(value,'observedUnixMicros'), signature=Reflect.get(value,'signature')
  return operationId === expected.operationId && targetId === expected.targetId && challengeSha256 === expected.challengeSha256 &&
    Number.isSafeInteger(requestRunId) && Number(requestRunId) > 0 && Number.isSafeInteger(observedUnixMicros) && Number(observedUnixMicros) > 0 &&
    typeof signature === 'string' && /^[0-9a-f]{128}$/.test(signature)
}

type ContainedStartHistory = {
  schemaVersion: string
  operationId: string
  admission: Record<string, unknown>
  start?: Record<string, unknown>
  observed?: Record<string, unknown>
  authorizesApply: false
  releasesFence: false
}

const uuidV4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
const sha256 = /^[0-9a-f]{64}$/
const targetID = /^tgt_[0-9a-f]{64}$/

function exactObject(value: unknown, fields: string[]): value is Record<string, unknown> {
  return !!value && typeof value === 'object' && !Array.isArray(value) &&
    Object.keys(value).length === fields.length && fields.every(field => Object.hasOwn(value, field))
}

function validTime(value: unknown): value is string {
  return typeof value === 'string' && value.length > 0 && Number.isFinite(Date.parse(value))
}

function validContainedStartHistory(value: unknown, expected: {
  stateBackend: string
  operationId: string; targetId: string; sourceCommit: string; planDigest: string
  challengeSha256: string; reviewRunId: number
}): value is ContainedStartHistory {
  const historyFields = ['schemaVersion','operationId','admission','authorizesApply','releasesFence']
  if (!exactObject(value, [...historyFields, ...('start' in (value && typeof value === 'object' ? value : {}) ? ['start'] : []), ...('observed' in (value && typeof value === 'object' ? value : {}) ? ['observed'] : [])]) ||
      value.schemaVersion !== 'norn.contained-lifecycle-start-history/v1' || value.operationId !== expected.operationId ||
      value.authorizesApply !== false || value.releasesFence !== false || (value.observed !== undefined && value.start === undefined)) return false

  const phases = [value.admission, value.start, value.observed].filter((phase): phase is unknown => phase !== undefined)
  const schemas = ['norn.contained-lifecycle-admission/v1','norn.contained-lifecycle-start/v1','norn.contained-lifecycle-start-observation/v1']
  let attemptJSON = ''
  let previousRecorded = 0
  let admittedAt = ''
  let expiresAt = ''
  for (let index = 0; index < phases.length; index += 1) {
    const phase = phases[index]
    if (!exactObject(phase, ['gateway','grantSha256','schemaVersion','attempt','bindingSha256','recordedAt','authorizesApply','releasesFence']) ||
        phase.schemaVersion !== schemas[index] || !sha256.test(String(phase.grantSha256)) || !sha256.test(String(phase.bindingSha256)) ||
        phase.authorizesApply !== false || phase.releasesFence !== false || !validTime(phase.recordedAt)) return false
    if (!exactObject(phase.attempt, ['binding','invocationId','executorId','gatewayGeneration','gatewayHolder','preflightSha256','gatewaySha256','expiresAt']) ||
        !uuidV4.test(String(phase.attempt.invocationId)) || !uuidV4.test(String(phase.attempt.executorId)) || !uuidV4.test(String(phase.attempt.gatewayHolder)) ||
        !Number.isSafeInteger(phase.attempt.gatewayGeneration) || Number(phase.attempt.gatewayGeneration) < 1 || !sha256.test(String(phase.attempt.preflightSha256)) ||
        !sha256.test(String(phase.attempt.gatewaySha256)) || !validTime(phase.attempt.expiresAt)) return false
    const binding = phase.attempt.binding
    if (!exactObject(binding, ['operationId','targetId','backend','stateBackend','sourceCommit','planDigest','challengeSha256','reviewRunId','fenceGeneration','authorityEpoch']) ||
        binding.stateBackend !== expected.stateBackend || binding.operationId !== expected.operationId || binding.targetId !== expected.targetId || binding.backend !== `contained://${expected.targetId}` ||
        !/^contained:\/\/qualification\/[0-9a-f-]{36}$/.test(String(binding.stateBackend)) || binding.sourceCommit !== expected.sourceCommit ||
        binding.planDigest !== expected.planDigest || binding.challengeSha256 !== expected.challengeSha256 || binding.reviewRunId !== expected.reviewRunId ||
        !Number.isSafeInteger(binding.fenceGeneration) || Number(binding.fenceGeneration) < 1 || !Number.isSafeInteger(binding.authorityEpoch) || Number(binding.authorityEpoch) < 1) return false
    const gateway = phase.gateway
    if (!exactObject(gateway, ['grant','revision','admittedAt','expiresAt','observedAt','startedAt']) || gateway.revision !== 0 ||
        !validTime(gateway.admittedAt) || !validTime(gateway.expiresAt) || !validTime(gateway.observedAt) || !validTime(gateway.startedAt)) return false
    const grant = gateway.grant
    if (!exactObject(grant, ['targetId','operationId','generation','holder','grantSha256']) || grant.targetId !== expected.targetId ||
        grant.operationId !== expected.operationId || !Number.isSafeInteger(grant.generation) || Number(grant.generation) < 1 ||
        grant.generation !== phase.attempt.gatewayGeneration || grant.holder !== phase.attempt.gatewayHolder || grant.grantSha256 !== phase.grantSha256 ||
        !targetID.test(String(grant.targetId)) || !uuidV4.test(String(grant.holder))) return false
    const currentAttempt = JSON.stringify(phase.attempt)
    const recorded = Date.parse(phase.recordedAt)
    const gatewayAdmitted = Date.parse(gateway.admittedAt)
    const gatewayExpires = Date.parse(gateway.expiresAt)
    const gatewayObserved = Date.parse(gateway.observedAt)
    const gatewayStarted = Date.parse(gateway.startedAt)
    if ((index > 0 && currentAttempt !== attemptJSON) || recorded <= previousRecorded ||
        gatewayAdmitted > gatewayObserved || gatewayExpires < Date.parse(phase.attempt.expiresAt) ||
        (index < 2 && gateway.startedAt !== '0001-01-01T00:00:00Z') ||
        (index === 1 && gatewayObserved <= previousRecorded) ||
        (index === 2 && (gatewayStarted < previousRecorded || gatewayStarted > gatewayObserved)) ||
        (index > 0 && (gateway.admittedAt !== admittedAt || gateway.expiresAt !== expiresAt))) return false
    attemptJSON = currentAttempt
    previousRecorded = recorded
    admittedAt = String(gateway.admittedAt)
    expiresAt = String(gateway.expiresAt)
  }
  return phases.length >= 1
}

function safeTargetBackend(value: unknown): boolean {
  if (typeof value !== 'string' || !value) return false
  try { const url = new URL(value); return !!url.host && !url.username && !url.password && !url.search && !url.hash }
  catch { return false }
}

const workStagingAccount = '17f40050233d1cd4962b44050e82a0dd01f8dff7'
const workStagingBackend = 's3://norn-work-fleet-state/staging/nyc3/terraform.tfstate'

function validEvidence(record: LifecycleRecord, retrySupported: boolean): boolean {
  if (!record || !validWorkloadObservation(record)) return false
  if (record.progress && (record.progress.schemaVersion!=='norn.fleet-lifecycle-progress/v1' || !/^[a-z][a-z0-9_]{0,63}$/.test(record.progress.code) || typeof record.progress.message!=='string' || !record.progress.message || record.progress.message.length>512 || record.progress.authorizesApply!==false || record.progress.releasesFence!==false)) return false
  if (record.plan?.teardownOverlaySha256 !== undefined && (record.action !== 'teardown' || !/^[0-9a-f]{64}$/.test(record.plan.teardownOverlaySha256))) return false
  if (record.plan?.sourceManifestSha256 !== undefined && !/^[0-9a-f]{64}$/.test(record.plan.sourceManifestSha256)) return false
  const execution=record.executionRequest
  if (execution && (!record.plan || !record.approvalChallenge || execution.request?.schemaVersion!=='norn.fleet-lifecycle-execution-request/v1' || execution.request.operationId!==record.id || execution.request.targetId!==record.targetId || execution.request.action!==record.action || execution.request.planDigest!==record.plan.digest || execution.request.challengeSha256!==record.approvalChallenge.bindingSha256 || !Number.isSafeInteger(execution.request.reviewRunId) || execution.request.reviewRunId<1 || !execution.request.requestedBy || !execution.request.requestedAt || execution.request.authorizesApply!==false || execution.authorizesApply!==false || typeof execution.reviewCurrent!=='boolean' || !['queued','dispatch_unconfirmed','review_superseded','withdrawn'].includes(execution.status) || (execution.status==='queued' && (!execution.reviewCurrent || !!execution.claim)) || (execution.status==='review_superseded' && (execution.reviewCurrent || !!execution.claim)) || (execution.status==='dispatch_unconfirmed' && !execution.claim) || (execution.reviewCurrent && execution.request.reviewRunId!==record.approvalReviewSelection?.reviewRunId) || (execution.claim && (execution.claim.schemaVersion!=='norn.fleet-lifecycle-execution-claim/v1' || execution.claim.operationId!==record.id || !/^[0-9a-f-]{36}$/.test(execution.claim.attemptId) || !execution.claim.claimedBy || !execution.claim.claimedAt || execution.claim.authorizesApply!==false)))) return false
  if (execution && ((execution.status==='withdrawn')!==!!execution.withdrawal || (execution.withdrawal && (execution.claim || record.effectStart || record.admissionObservation || execution.withdrawal.schemaVersion!=='norn.fleet-lifecycle-execution-withdrawal/v1' || execution.withdrawal.operationId!==record.id || execution.withdrawal.targetId!==record.targetId || execution.withdrawal.challengeSha256!==execution.request.challengeSha256 || execution.withdrawal.reviewRunId!==execution.request.reviewRunId || !execution.withdrawal.withdrawnBy || !execution.withdrawal.withdrawnAt || execution.withdrawal.authorizesApply!==false)))) return false
  if (execution) {
    const retired=execution.retiredClaim, digest=execution.withdrawal?.retiredClaimSha256
    if (!!retired !== !!digest || (retired && (execution.status!=='withdrawn' || !!record.reservationObservation || !!record.executionDispatch || retired.schemaVersion!=='norn.fleet-lifecycle-execution-claim/v1' || retired.operationId!==record.id || !/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(retired.attemptId) || !retired.claimedBy || !retired.claimedAt || retired.authorizesApply!==false || !/^[0-9a-f]{64}$/.test(digest ?? '')))) return false
  }
  const dispatch=record.executionDispatch
  if (dispatch && (!execution?.claim || dispatch.schemaVersion!=='norn.fleet-lifecycle-execution-dispatch/v1' || dispatch.operationId!==record.id || dispatch.targetId!==record.targetId || dispatch.attemptId!==execution.claim.attemptId || dispatch.recordedBy!==execution.claim.claimedBy || dispatch.planDigest!==execution.request.planDigest || !/^[0-9a-f]{64}$/.test(dispatch.bindingSha256) || !Number.isSafeInteger(dispatch.writerGeneration) || dispatch.writerGeneration<1 || !dispatch.recordedAt || dispatch.deliveryConfirmed!==false || dispatch.authorizesApply!==false)) return false
  const returned=record.executionReturned
  if (returned && (!dispatch || returned.schemaVersion!=='norn.fleet-lifecycle-execution-returned/v1' || returned.operationId!==record.id || returned.targetId!==record.targetId || returned.attemptId!==dispatch.attemptId || returned.planDigest!==dispatch.planDigest || returned.bindingSha256!==dispatch.bindingSha256 || returned.writerGeneration!==dispatch.writerGeneration || returned.reportedBy!==dispatch.recordedBy || !returned.recordedAt || returned.scopeVerified!==false || returned.workloadReadiness!=='not_checked' || returned.releasesFence!==false || returned.authorizesApply!==false)) return false
  const diagnostic=record.terminalDiagnostic
  if (diagnostic && (!returned || diagnostic.schemaVersion!=='norn.fleet-lifecycle-terminal-diagnostic/v1' || diagnostic.operationId!==record.id || diagnostic.targetId!==record.targetId || diagnostic.attemptId!==returned.attemptId || diagnostic.bindingSha256!==returned.bindingSha256 || diagnostic.writerGeneration!==returned.writerGeneration || diagnostic.code!=='verification_unconfirmed' || !diagnostic.reportedBy || !diagnostic.recordedAt || diagnostic.releasesFence!==false || diagnostic.authorizesApply!==false)) return false
  const executionCheck=record.executionPreflight
  if (executionCheck && (!execution || executionCheck.schemaVersion!=='norn.fleet-lifecycle-execution-preflight/v1' || executionCheck.operationId!==record.id || executionCheck.targetId!==record.targetId || executionCheck.challengeSha256!==execution.request.challengeSha256 || executionCheck.reviewRunId!==execution.request.reviewRunId || !['review_unconfirmed','broker_unavailable','containment_unavailable','containment_unconfirmed','isolation_unconfirmed','protected_scope_unconfirmed','executor_unavailable','executor_not_ready','source_unconfirmed','state_unconfirmed','authority_changed'].includes(executionCheck.code) || (executionCheck.detail !== undefined && !((executionCheck.code === 'isolation_unconfirmed' && ['containment_unavailable','containment_unconfirmed'].includes(executionCheck.detail)) || (executionCheck.code === 'protected_scope_unconfirmed' && ['load_balancer_vpc_unknown','load_balancer_vpc_protected'].includes(executionCheck.detail)))) || !executionCheck.reportedBy || !executionCheck.recordedAt || executionCheck.authorizesApply!==false)) return false
  const state = record.plan?.state
  if (state?.absent && (record.action !== 'install' || state.lineage !== '' || state.serial !== 0 || state.backendVersion !== '' || (state.snapshotSha256 ?? '') !== '')) return false
  const selection = record.planSelection
  const launch = record.planLaunch
  if (launch && (launch.request?.schemaVersion !== 'norn.fleet-lifecycle-plan-launch-request/v1' || launch.request.operationId !== record.id || launch.request.targetId !== record.targetId || launch.request.action !== record.action || launch.request.sourceCommit !== record.sourceCommit || !launch.request.requestedAt || !launch.request.requestedBy || launch.request.authorizesApply !== false || launch.authorizesApply !== false || !['queued','dispatch_unconfirmed','dispatch_reported','run_selected'].includes(launch.status) || (launch.status === 'queued' && (!!launch.claim || !!launch.report)) || (launch.status === 'dispatch_unconfirmed' && (!launch.claim || !!launch.report)) || (launch.status === 'dispatch_reported' && !launch.report) || (launch.status === 'run_selected' && !selection) || (launch.claim && (launch.claim.schemaVersion !== 'norn.fleet-lifecycle-plan-launch-claim/v1' || launch.claim.operationId !== record.id || !/^[0-9a-f-]{36}$/.test(launch.claim.attemptId) || !launch.claim.claimedBy || !launch.claim.claimedAt || launch.claim.authorizesApply !== false)) || (launch.report && (!launch.claim || launch.report.schemaVersion !== 'norn.fleet-lifecycle-plan-launch-report/v1' || launch.report.operationId !== record.id || launch.report.attemptId !== launch.claim.attemptId || launch.report.reportedBy !== launch.claim.claimedBy || !Number.isSafeInteger(launch.report.runId) || launch.report.runId < 1 || !launch.report.reportedAt || launch.report.independentlyVerified !== false || launch.report.authorizesApply !== false)))) return false
  if (selection && (selection.schemaVersion !== 'norn.fleet-lifecycle-plan-selection/v1' || selection.operationId !== record.id || selection.targetId !== record.targetId || selection.action !== record.action || selection.sourceCommit !== record.sourceCommit || !Number.isSafeInteger(selection.planRunId) || selection.planRunId < 1 || !selection.requestedAt || !selection.requestedBy || selection.authorizesApply !== false)) return false
  const verification=record.planVerification
  if (verification && (!selection || verification.request?.schemaVersion !== 'norn.fleet-lifecycle-plan-verification-request/v1' || verification.request.operationId !== record.id || verification.request.targetId !== record.targetId || verification.request.planRunId !== selection.planRunId || !verification.request.requestedBy || !verification.request.requestedAt || verification.request.authorizesApply !== false || verification.authorizesApply !== false || !['queued','retry_queued','dispatch_unconfirmed','review_recorded'].includes(verification.status) || (verification.status === 'queued' && !!verification.claim) || (verification.status !== 'queued' && (!verification.claim || verification.claim.schemaVersion !== 'norn.fleet-lifecycle-plan-verification-claim/v1' || verification.claim.operationId !== record.id || verification.claim.planRunId !== selection.planRunId || ((retrySupported || verification.claim.attemptId !== undefined || verification.claim.generation !== undefined) && (!verification.claim.attemptId || !/^[0-9a-f-]{36}$/.test(verification.claim.attemptId) || !Number.isSafeInteger(verification.claim.generation) || (verification.claim.generation ?? 0) < 1)) || !verification.claim.claimedBy || !verification.claim.claimedAt || verification.claim.authorizesApply !== false)) || (verification.status === 'review_recorded' && !record.lifecyclePlanReview))) return false
  if (verification?.diagnostic && (!verification.claim || verification.status==='review_recorded' || verification.diagnostic.schemaVersion!=='norn.fleet-lifecycle-plan-verification-diagnostic/v1' || verification.diagnostic.operationId!==record.id || verification.diagnostic.planRunId!==selection?.planRunId || verification.diagnostic.attemptId!==verification.claim.attemptId || verification.diagnostic.generation!==verification.claim.generation || !['plan_checks_unqualified','plan_state_review_required','plan_inputs_changed'].includes(verification.diagnostic.code) || verification.diagnostic.reportedBy!==verification.claim.claimedBy || !verification.diagnostic.recordedAt || verification.diagnostic.authorizesApply!==false)) return false
  if (verification?.claimedRetry && (!verification.claim || verification.status === 'queued' || verification.claimedRetry.schemaVersion !== 'norn.fleet-lifecycle-plan-verification-retry/v1' || verification.claimedRetry.operationId !== record.id || verification.claimedRetry.planRunId !== selection?.planRunId || verification.claimedRetry.generation !== verification.claim.generation || (verification.claim.generation ?? 0) < 2 || !/^[0-9a-f-]{36}$/.test(verification.claimedRetry.previousAttemptId) || verification.claimedRetry.previousAttemptId === verification.claim.attemptId || !verification.claimedRetry.requestedBy || !verification.claimedRetry.requestedAt || verification.claimedRetry.authorizesApply !== false)) return false
  if (verification?.status === 'retry_queued' && (!verification.claim || !verification.retry || verification.retry.schemaVersion !== 'norn.fleet-lifecycle-plan-verification-retry/v1' || verification.retry.operationId !== record.id || verification.retry.planRunId !== selection?.planRunId || verification.retry.generation !== (verification.claim.generation ?? 0) + 1 || verification.retry.previousAttemptId !== verification.claim.attemptId || !verification.retry.requestedBy || !verification.retry.requestedAt || verification.retry.authorizesApply !== false)) return false
  const general = record.lifecyclePlanReview
  if (general) {
    if (verification && (verification.status !== 'review_recorded' || ((verification.claim?.attemptId || general.verificationAttemptId) && verification.claim?.attemptId !== general.verificationAttemptId))) return false
    if (!record.plan || !selection || general.planRunId !== selection.planRunId || record.action === 'reconcile_external_removal' || general.schemaVersion !== 'norn.fleet-lifecycle-plan-review/v1' || general.reviewSha256 !== record.plan.resourceReviewSha256 || general.action !== record.action || !Array.isArray(general.resources) || !Array.isArray(general.outputs) || !Array.isArray(general.databaseAddresses)) return false
    if (general.resources.some(row => !row.address || !row.type || !['create','update','delete','replace','unknown'].includes(row.change))) return false
    const fields: Record<string, string[]> = {
      digitalocean_droplet: ['backups','image','ipv6','monitoring','name','region','size'],
      digitalocean_database_cluster: ['engine','name','node_count','region','size','version'],
      digitalocean_loadbalancer: ['algorithm','name','region','size_unit'],
    }
    const scalar = (raw: unknown) => {
      if (typeof raw !== 'string' || !raw.length || new TextEncoder().encode(raw).length > 512) return false
      try { const value: unknown = JSON.parse(raw); return value === null || ['string','number','boolean'].includes(typeof value) && (typeof value !== 'number' || Number.isFinite(value)) } catch { return false }
    }
    for (const row of general.resources) {
      if (row.topologyDetails !== undefined && (!Array.isArray(row.topologyDetails) || row.topologyDetails.length > 16)) return false
      let previous = ''
      for (const detail of row.topologyDetails ?? []) {
        if (!detail || !fields[row.type]?.includes(detail.field) || (previous && previous >= detail.field) || !scalar(detail.beforeJson) || (detail.afterUnknown !== undefined && typeof detail.afterUnknown !== 'boolean') || (detail.afterUnknown ? detail.afterJson !== undefined : !scalar(detail.afterJson))) return false
        previous = detail.field
      }
    }
    const databaseTypes = new Set(['digitalocean_database_cluster','digitalocean_database_db','digitalocean_database_firewall'])
    const databases = general.resources.filter(row => databaseTypes.has(row.type)).map(row => row.address)
    if (databases.length !== general.databaseAddresses.length || databases.some((address,index) => address !== general.databaseAddresses[index])) return false
    const expected = general.resources.some(row => row.change === 'unknown') || general.outputs.some(output => output.afterUnknown === true) ? 'unknown' : general.resources.length === 0 && general.outputs.length === 0 ? 'no_changes' : 'changes'
    if (general.outcome !== expected || (record.action === 'refresh' && general.resources.some(row => row.change !== 'unknown')) || (record.action === 'install' && general.resources.some(row => ['delete','replace'].includes(row.change))) || (record.action === 'teardown' && general.resources.some(row => !['delete','unknown'].includes(row.change)))) return false
    for (const output of general.outputs) {
      if (!output.name || typeof output.sensitive !== 'boolean' || (output.afterUnknown !== undefined && typeof output.afterUnknown !== 'boolean')) return false
      if (output.sensitive) { if (output.beforeJson !== undefined || output.afterJson !== undefined) return false }
      else { if (typeof output.beforeJson !== 'string' || (output.afterUnknown ? output.afterJson !== undefined : typeof output.afterJson !== 'string')) return false; try { JSON.parse(output.beforeJson); if (!output.afterUnknown) JSON.parse(output.afterJson!) } catch { return false } }
    }
  }
  const review = record.planReview
  if (review) {
    if (!record.plan || record.action !== 'reconcile_external_removal' || review.schemaVersion !== 'norn.external-removal-plan-review/v1' || review.reviewSha256 !== record.plan.resourceReviewSha256 || !Array.isArray(review.resources) || review.resources.length === 0 || !Array.isArray(review.outputs) || !Array.isArray(review.databaseAddresses)) return false
    if (review.resources.some(row => !row.address || !row.type || !row.id || row.change !== 'state_forget_external_absence')) return false
    const databaseTypes = new Set(['digitalocean_database_cluster', 'digitalocean_database_db', 'digitalocean_database_firewall'])
    const expectedDatabases = review.resources.filter(row => databaseTypes.has(row.type)).map(row => row.address)
    if (expectedDatabases.length !== review.databaseAddresses.length || expectedDatabases.some((address, index) => address !== review.databaseAddresses[index])) return false
    for (const output of review.outputs) {
      if (!output.name || typeof output.sensitive !== 'boolean') return false
      if (output.sensitive) { if (output.beforeJson !== undefined || output.afterJson !== undefined) return false }
      else {
        if (typeof output.beforeJson !== 'string' || typeof output.afterJson !== 'string') return false
        try { JSON.parse(output.beforeJson); JSON.parse(output.afterJson) } catch { return false }
      }
    }
  }
  const challenge = record.approvalChallenge
  if (challenge) {
    const b = challenge.binding
    if (!record.plan || !record.lifecyclePlanReview || !record.planSelection || !record.planVerification?.claim || challenge.schemaVersion !== 'norn.fleet-lifecycle-approval-challenge/v1' || b?.schemaVersion !== 'norn.fleet-lifecycle-approval-binding/v1' || b.operationId !== record.id || b.targetId !== record.targetId || b.action !== record.action || b.sourceCommit !== record.sourceCommit || !Number.isSafeInteger(b.planRunId) || !Number.isSafeInteger(b.plan?.state?.serial) || b.planRunId !== record.planSelection.planRunId || b.verificationAttemptId !== record.planVerification.claim.attemptId || JSON.stringify(b.plan) !== JSON.stringify(record.plan) || b.plan?.account !== record.plan.account || record.planVerification.status !== 'review_recorded' || record.lifecyclePlanReview.resources.some(row => row.change === 'unknown') || !b.target?.stateBackend || b.target.providerAccount !== record.plan.account || !/^[0-9a-f]{64}$/.test(challenge.bindingSha256) || !challenge.requestedBy || !challenge.requestedAt || challenge.requiresFreshStateVerification !== true || challenge.approved !== false || challenge.authorizesApply !== false) return false
    try { if (JSON.stringify(JSON.parse(challenge.bindingJson)) !== JSON.stringify(b)) return false } catch { return false }
  }
  const selectedReview = record.approvalReviewSelection
  if (selectedReview && (!challenge || selectedReview.schemaVersion !== 'norn.fleet-lifecycle-approval-review-selection/v1' || selectedReview.operationId !== record.id || selectedReview.targetId !== record.targetId || selectedReview.challengeSha256 !== challenge.bindingSha256 || !Number.isSafeInteger(selectedReview.reviewRunId) || selectedReview.reviewRunId < 1 || !Number.isSafeInteger(selectedReview.replacesReviewRunId) || selectedReview.replacesReviewRunId < 0 || selectedReview.reviewRunId === selectedReview.replacesReviewRunId || !selectedReview.requestedBy || !selectedReview.requestedAt || selectedReview.authorizesApply !== false)) return false
  const denial = record.approvalDenial
  if (denial !== undefined) {
    const evidence = denial?.evidence
    if (!denial || !evidence || !selectedReview || !challenge ||
        !validDenialAttestation(record.id, challenge.binding.target, denial) ||
        record.phase !== 'planned' || record.approvalReview ||
        record.executionRequest || record.reservationObservation || record.admissionObservation || record.effectStart ||
        denial.schemaVersion !== 'norn.fleet-lifecycle-approval-denial/v1' ||
        denial.operationId !== record.id || denial.targetId !== record.targetId ||
        denial.authorizesApply !== false || denial.releasesFence !== false ||
        evidence.decision !== 'deny' || evidence.sourceCommit !== record.sourceCommit ||
        evidence.challengeSha256 !== selectedReview.challengeSha256 || evidence.reviewRunId !== selectedReview.reviewRunId ||
        !Number.isSafeInteger(evidence.requestRunId) || evidence.requestRunId < 1 || evidence.requestRunId === evidence.reviewRunId ||
        evidence.repositoryId !== 1344250967 || evidence.environmentId !== 24542354162 || evidence.reviewerId !== 3674118 ||
        evidence.workflowSha256 !== '95971883e5e1904ae6ed00077b279d4e8c08a881a0fbfb785f9242fe45748ad7' ||
        !/^[a-f0-9]{64}$/.test(evidence.transcriptSha256) || !Number.isFinite(Date.parse(evidence.observedAt)) ||
        !Number.isFinite(Date.parse(denial.recordedAt))) return false
  }
  const verifiedReview = record.approvalReview
  if (verifiedReview && (!selectedReview || verifiedReview.challengeSha256 !== selectedReview.challengeSha256 || verifiedReview.reviewRunId !== selectedReview.reviewRunId || verifiedReview.githubRunUrl !== `https://github.com/antiartificial/norn-fleet/actions/runs/${selectedReview.reviewRunId}` || !verifiedReview.observedAt || !verifiedReview.recordedAt || verifiedReview.requiresFreshStateVerification !== true || verifiedReview.authorizesApply !== false)) return false
  const reservation = record.reservationObservation
  if (reservation && (!record.plan || reservation.authorizesApply !== false || !['held', 'unconfirmed'].includes(reservation.status) || (reservation.status === 'held' && (!reservation.observedAt || !Number.isSafeInteger(reservation.fenceGeneration) || (reservation.fenceGeneration ?? 0) < 1 || !Number.isSafeInteger(reservation.authorityEpoch) || (reservation.authorityEpoch ?? 0) < 1)))) return false
  const request = record.approvalRequest
  if (request && (!record.planReview || !record.plan || request.schemaVersion !== 'norn.external-removal-approval-request/v1' || request.operationId !== record.id || request.binding?.operationId !== record.id || request.binding.targetId !== record.targetId || request.binding.planBinarySHA256 !== record.plan.digest || !request.binding.hostId || !request.binding.invocationId || (request.binding.spacesWriterKeySHA256 !== undefined && !/^[0-9a-f]{64}$/.test(request.binding.spacesWriterKeySHA256)) || (request.binding.sourceManifestSHA256 !== undefined && !/^[0-9a-f]{64}$/.test(request.binding.sourceManifestSHA256)) || !/^[0-9a-f]{64}$/.test(request.approvalBindingSHA256) || !request.recordedAt || request.authorizesApply !== false || request.requiresFreshVerification !== true)) return false
  const admission = record.admissionObservation
  if (admission && ((record.action === 'reconcile_external_removal' ? !request : !verifiedReview) || !admission.recordedAt || !admission.journalAdmittedAt || !admission.journalExpiresAt || !admission.observedAt || !Number.isSafeInteger(admission.writerGeneration) || admission.writerGeneration < 1 || typeof admission.backendFenceHeldAtObservation !== 'boolean' || typeof admission.expired !== 'boolean' || admission.authorizesApply !== false)) return false
  const externalExecution = record.externalRemovalExecutionRequest
  if (externalExecution && (!admission || !record.plan || record.action !== 'reconcile_external_removal' || externalExecution.schemaVersion !== 'norn.external-removal-execution-request/v1' || externalExecution.operationId !== record.id || externalExecution.targetId !== record.targetId || externalExecution.planDigest !== record.plan.digest || !/^[0-9a-f]{64}$/.test(externalExecution.bindingSha256) || externalExecution.writerGeneration !== admission.writerGeneration || !/^[0-9a-f-]{36}$/.test(externalExecution.writerHolder) || !externalExecution.requestedBy || !externalExecution.requestedAt || externalExecution.authorizesApply !== false)) return false
  const externalDispatch = record.externalRemovalExecutionDispatch
  const externalWithdrawal = record.externalRemovalExecutionWithdrawal
  if (externalWithdrawal && (!externalExecution || externalDispatch || record.effectStart || externalWithdrawal.schemaVersion!=='norn.external-removal-execution-withdrawal/v1' || externalWithdrawal.operationId!==record.id || externalWithdrawal.targetId!==record.targetId || externalWithdrawal.planDigest!==externalExecution.planDigest || externalWithdrawal.bindingSha256!==externalExecution.bindingSha256 || externalWithdrawal.writerGeneration!==externalExecution.writerGeneration || externalWithdrawal.writerHolder!==externalExecution.writerHolder || !externalWithdrawal.withdrawnBy || !externalWithdrawal.withdrawnAt || externalWithdrawal.authorizesApply!==false || externalWithdrawal.releasesFence!==false)) return false
  if (externalDispatch && (!externalExecution || externalDispatch.schemaVersion !== 'norn.external-removal-execution-dispatch/v1' || externalDispatch.operationId !== record.id || externalDispatch.targetId !== record.targetId || externalDispatch.planDigest !== externalExecution.planDigest || externalDispatch.bindingSha256 !== externalExecution.bindingSha256 || externalDispatch.writerGeneration !== externalExecution.writerGeneration || externalDispatch.writerHolder !== externalExecution.writerHolder || !/^[0-9a-f-]{36}$/.test(externalDispatch.dispatchId) || !externalDispatch.recordedBy || !externalDispatch.recordedAt || externalDispatch.deliveryConfirmed !== false || externalDispatch.authorizesApply !== false)) return false
  const externalPreflight = record.externalRemovalExecutionPreflight
  if (externalPreflight && (!externalExecution || externalPreflight.schemaVersion !== 'norn.external-removal-execution-preflight/v1' || externalPreflight.operationId !== record.id || externalPreflight.targetId !== record.targetId || externalPreflight.bindingSha256 !== externalExecution.bindingSha256 || externalPreflight.writerGeneration !== externalExecution.writerGeneration || !['authority_unconfirmed','admission_expired','containment_unavailable','containment_unconfirmed','executor_unavailable','executor_not_ready'].includes(externalPreflight.code) || !externalPreflight.reportedBy || !externalPreflight.recordedAt || externalPreflight.authorizesApply !== false)) return false
  if (record.stageRequests && (!Array.isArray(record.stageRequests) || record.stageRequests.some(item => !item.request || item.request.operationId !== record.id || item.request.targetId !== record.targetId || !['refresh-inputs','plan','reserve','approval-request','admit'].includes(item.request.stage) || !item.request.requestedAt || item.request.authorizesApply !== false || item.authorizesApply !== false || !['queued','dispatch_unconfirmed','evidence_unconfirmed','evidence_recorded'].includes(item.status) || (item.claim && (item.claim.operationId !== record.id || item.claim.stage !== item.request.stage || !item.claim.claimedAt || item.claim.authorizesApply !== false)) || (item.observation && (!item.claim || item.observation.operationId !== record.id || item.observation.stage !== item.request.stage || !item.observation.recordedAt || item.observation.authorizesApply !== false || (!['broker_auth_rejected','broker_credential_unavailable','broker_transport_unconfirmed','broker_response_unconfirmed','refresh_inputs_reported'].includes(item.observation.code) || (item.observation.code==='refresh_inputs_reported' && item.request.stage!=='refresh-inputs'))))))) return false
  if (record.stageRequests?.some(item => item.progress ? (item.request.stage!=='plan' || !item.claim || item.progress.schemaVersion!=='norn.external-removal-stage-progress/v1' || item.progress.operationId!==record.id || item.progress.stage!=='plan' || !item.progress.reportedBy || !item.progress.recordedAt || item.progress.authorizesApply!==false || typeof item.progressRecent!=='boolean') : item.progressRecent===true)) return false
  if (record.stageRequests?.some(item => item.request.stage==='refresh-inputs' && item.status==='evidence_recorded' && item.observation?.code!=='refresh_inputs_reported')) return false
  if (record.stageRequests?.some(item => item.waitObservation && (!['admit','refresh-inputs','plan'].includes(item.request.stage) || item.waitObservation.schemaVersion !== 'norn.external-removal-stage-wait/v1' || item.waitObservation.operationId !== record.id || item.waitObservation.stage !== item.request.stage || (!['implementation_unavailable','implementation_unconfirmed'].includes(item.waitObservation.code) && !(item.request.stage==='plan' && ['broker_auth_rejected','broker_credential_unavailable'].includes(item.waitObservation.code))) || !item.waitObservation.reportedBy || !item.waitObservation.recordedAt || item.waitObservation.authorizesApply !== false))) return false
  const approval = record.approvalObservation
  if (approval && (!record.planReview || !approval.recordedAt || !approval.expiresAt || !/^https:\/\/github\.com\/antiartificial\/norn-fleet\/actions\/runs\/[1-9][0-9]*$/.test(approval.githubRunUrl) || !approval.ownerApprovalSha256 || !approval.githubReviewSha256 || typeof approval.expired !== 'boolean' || approval.authorizesApply !== false)) return false
  const start = record.effectStart
  const terminal = record.terminalObservation
  if (terminal && (terminal.postVersion !== undefined || terminal.firstProviderZeroSha256 !== undefined || terminal.secondProviderZeroSha256 !== undefined) && (!Number.isSafeInteger(terminal.postVersion) || (terminal.postVersion ?? 0) < 1 || typeof terminal.firstProviderZeroSha256 !== 'string' || !/^[0-9a-f]{64}$/.test(terminal.firstProviderZeroSha256) || typeof terminal.secondProviderZeroSha256 !== 'string' || !/^[0-9a-f]{64}$/.test(terminal.secondProviderZeroSha256) || terminal.firstProviderZeroSha256 === terminal.secondProviderZeroSha256)) return false
  const contract = terminal?.contractReport
  if (contract && (contract.status !== 'reported_passed' || !/^[0-9a-f]{64}$/.test(contract.planJsonSha256) || contract.planJsonSha256 !== record.approvalRequest?.binding.planJSONSHA256 || !/^[0-9a-f]{64}$/.test(contract.postStateSha256) || contract.postStateSha256 !== terminal?.postStateSha256 || !Number.isInteger(contract.instanceCount) || contract.instanceCount < 1 || contract.instanceCount > 256)) return false
  const scopedTerminal = record.scopedTerminalObservation
  const backend = record.backendObservation
  if (backend && (!terminal || !backend.recordedAt || !backend.journalCompletedAt || !Number.isSafeInteger(backend.writerGeneration) || backend.writerGeneration < 1 || backend.backendFenceHeldAtObservation !== true || backend.receiptReleasesFence !== false)) return false
  const inspection = record.inspection
  if (inspection && (!backend || inspection.request?.schemaVersion !== 'norn.external-removal-inspection-request/v1' || inspection.request.operationId !== record.id || inspection.request.targetId !== record.targetId || !/^[0-9a-f-]{36}$/.test(inspection.request.attemptId) || inspection.request.writerGeneration !== backend.writerGeneration || !inspection.request.requestedBy || !inspection.request.requestedAt || inspection.request.authorizesRelease !== false || inspection.authorizesRelease !== false || !['queued','inspection_unconfirmed','inspection_failed','publication_unconfirmed','observed'].includes(inspection.status) || (inspection.status === 'queued' && !!inspection.claim) || (inspection.status !== 'queued' && (!inspection.claim || inspection.claim.schemaVersion !== 'norn.external-removal-inspection-claim/v1' || inspection.claim.operationId !== record.id || inspection.claim.attemptId !== inspection.request.attemptId || !inspection.claim.claimedBy || !inspection.claim.claimedAt || inspection.claim.authorizesRelease !== false)) || (inspection.status === 'observed' && record.releasePreflightObservation?.attemptId !== inspection.request.attemptId))) return false
  if (inspection) {
    const failed = inspection.status === 'inspection_failed' || inspection.status === 'publication_unconfirmed'
    if (failed !== !!inspection.failure || (inspection.failure && (inspection.failure.operationId !== record.id || inspection.failure.attemptId !== inspection.request.attemptId || inspection.failure.code !== inspection.status || !inspection.failure.reportedBy || !inspection.failure.recordedAt || inspection.failure.authorizesRelease !== false))) return false
  }
  const interruption=record.interruptionInspection, interruptionReceipt=record.interruptionObservation
  if (interruption) {
    const req=interruption.request, claim=interruption.claim, failed=interruption.status==='inspection_failed'||interruption.status==='publication_unconfirmed'
    if (!admission || req?.schemaVersion!=='norn.external-removal-interruption-inspection-request/v1' || req.operationId!==record.id || req.targetId!==record.targetId || !/^[0-9a-f-]{36}$/.test(req.attemptId) || req.writerGeneration!==admission.writerGeneration || !req.requestedBy || !req.requestedAt || req.authorizesRelease!==false || interruption.authorizesRelease!==false || !['queued','inspection_unconfirmed','inspection_failed','publication_unconfirmed','observed'].includes(interruption.status) || (interruption.status==='queued' && !!claim) || (interruption.status!=='queued' && (!claim || claim.schemaVersion!=='norn.external-removal-interruption-inspection-claim/v1' || claim.operationId!==record.id || claim.attemptId!==req.attemptId || !claim.claimedBy || !claim.claimedAt || claim.authorizesRelease!==false)) || failed!==!!interruption.failure || (interruption.failure && (interruption.failure.operationId!==record.id || interruption.failure.attemptId!==req.attemptId || interruption.failure.code!==interruption.status || !interruption.failure.reportedBy || !interruption.failure.recordedAt || interruption.failure.authorizesRelease!==false)) || (interruption.status==='observed')!==!!interruptionReceipt) return false
  } else if (interruptionReceipt) return false
  if (interruptionReceipt) {
    const e=interruptionReceipt.evidence, req=interruption!.request
    if (interruptionReceipt.schemaVersion!=='norn.external-removal-interruption-observation/v1' || interruptionReceipt.operationId!==record.id || interruptionReceipt.targetId!==record.targetId || interruptionReceipt.planDigest!==record.plan?.digest || interruptionReceipt.fenceGeneration<1 || interruptionReceipt.authorityEpoch<1 || interruptionReceipt.inspectedBy!==interruption!.claim?.claimedBy || !interruptionReceipt.recordedAt || interruptionReceipt.authorizesApply!==false || interruptionReceipt.authorizesRetry!==false || interruptionReceipt.releasesFence!==false || interruptionReceipt.providerAbsenceEstablished!==false || interruptionReceipt.protectedDestroyPerformed!==false || !e || e.attemptId!==req.attemptId || e.writerGeneration!==req.writerGeneration || !/^[0-9a-f]{64}$/.test(e.bindingSha256) || !/^[0-9a-f]{64}$/.test(e.observedStateSha256) || !e.writerHolder || !e.observedBackendVersionId || !e.observedAt || !['matches_authority_terminal','matches_reviewed_state','same_bytes_different_version','different_state'].includes(e.stateRelation) || !['inspect_unconfirmed_start','inspect_interrupted_effect','inspect_terminal_and_journal','investigate_conflicting_records','investigate_current_state','review_held_fence_recovery'].includes(e.nextAction) || [e.authorityStartObserved,e.journalStartObserved,e.authorityTerminalObserved,e.journalCompletionObserved,e.observationsConsistent].some(v=>typeof v!=='boolean') || e.targetFenceHeld!==true || e.backendFenceHeld!==true) return false
  }
  const lifecycleInterruption=record.lifecycleInterruptionInspection, lifecycleReceipt=record.lifecycleInterruptionObservation
  if (lifecycleInterruption) {
    const req=lifecycleInterruption.request, claim=lifecycleInterruption.claim, failed=lifecycleInterruption.status==='inspection_failed'||lifecycleInterruption.status==='publication_unconfirmed'
    if (record.action==='reconcile_external_removal' || !admission || req?.schemaVersion!=='norn.reviewed-lifecycle-interruption-inspection-request/v1' || req.operationId!==record.id || req.targetId!==record.targetId || !/^[0-9a-f-]{36}$/.test(req.attemptId) || req.writerGeneration!==admission.writerGeneration || !req.requestedBy || !req.requestedAt || req.authorizesRelease!==false || lifecycleInterruption.authorizesRelease!==false || !['queued','inspection_unconfirmed','inspection_failed','publication_unconfirmed','observed'].includes(lifecycleInterruption.status) || (lifecycleInterruption.status==='queued' && !!claim) || (lifecycleInterruption.status!=='queued' && (!claim || claim.schemaVersion!=='norn.reviewed-lifecycle-interruption-inspection-claim/v1' || claim.operationId!==record.id || claim.attemptId!==req.attemptId || !claim.claimedBy || !claim.claimedAt || claim.authorizesRelease!==false)) || failed!==!!lifecycleInterruption.failure || (lifecycleInterruption.failure && (lifecycleInterruption.failure.operationId!==record.id || lifecycleInterruption.failure.attemptId!==req.attemptId || lifecycleInterruption.failure.code!==lifecycleInterruption.status || !lifecycleInterruption.failure.reportedBy || !lifecycleInterruption.failure.recordedAt || lifecycleInterruption.failure.authorizesRelease!==false)) || (lifecycleInterruption.status==='observed')!==!!lifecycleReceipt) return false
  } else if (lifecycleReceipt) return false
  if (lifecycleReceipt) {
    const e=lifecycleReceipt.evidence, req=lifecycleInterruption!.request
    if (lifecycleReceipt.schemaVersion!=='norn.reviewed-lifecycle-interruption-observation/v1' || lifecycleReceipt.operationId!==record.id || lifecycleReceipt.targetId!==record.targetId || lifecycleReceipt.planDigest!==record.plan?.digest || !Number.isSafeInteger(lifecycleReceipt.fenceGeneration) || lifecycleReceipt.fenceGeneration<1 || !Number.isSafeInteger(lifecycleReceipt.authorityEpoch) || lifecycleReceipt.authorityEpoch<1 || lifecycleReceipt.inspectedBy!==lifecycleInterruption!.claim?.claimedBy || !lifecycleReceipt.recordedAt || lifecycleReceipt.authorizesApply!==false || lifecycleReceipt.authorizesRetry!==false || lifecycleReceipt.releasesFence!==false || lifecycleReceipt.workloadReadiness!=='not_checked' || !e || e.attemptId!==req.attemptId || e.writerGeneration!==req.writerGeneration || !/^[0-9a-f]{64}$/.test(e.bindingSha256) || !e.writerHolder || !e.observedAt || !['matches_authority_terminal','matches_reviewed_state','same_bytes_different_version','different_state','state_absent'].includes(e.stateRelation) || !['inspect_unconfirmed_start','inspect_interrupted_effect','inspect_terminal_and_journal','investigate_conflicting_records','investigate_current_state','review_held_fence_recovery'].includes(e.nextAction) || [e.authorityStartObserved,e.journalStartObserved,e.authorityTerminalObserved,e.journalCompletionObserved,e.observationsConsistent].some(v=>typeof v!=='boolean') || e.targetFenceHeld!==true || e.backendFenceHeld!==true || ((e.observedStateSha256==='' || e.observedBackendVersionId==='') ? e.observedStateSha256!=='' || e.observedBackendVersionId!=='' : !/^[0-9a-f]{64}$/.test(e.observedStateSha256))) return false
  }
  const preflight = record.releasePreflightObservation
  if (preflight && ((preflight.visibleWritableKeyCount !== undefined && (!Number.isInteger(preflight.visibleWritableKeyCount) || preflight.visibleWritableKeyCount < 0 || preflight.visibleWritableKeyCount > 20000)) || !backend || !/^[0-9a-f-]{36}$/.test(preflight.attemptId) || !preflight.observedAt || !preflight.recordedAt || preflight.writerGeneration !== backend.writerGeneration || preflight.executorIsolatedAtObservation !== true || preflight.writerKeyAbsentAtObservation !== true || preflight.nativeLockAbsentAtObservation !== true || preflight.backendFenceHeldAtObservation !== true || preflight.targetFenceHeldAtObservation !== true || preflight.credentialsRevoked !== false || preflight.authorizesRelease !== false)) return false
  const handoff = record.handoffObservation
  if (handoff && (!backend || !/^[0-9a-f-]{36}$/.test(handoff.inspectionAttemptId) || !/^[0-9a-f-]{36}$/.test(handoff.handoffAttemptId) || !/^[0-9a-f]{64}$/.test(handoff.handoffIntentSha256) || !handoff.observedAt || !handoff.recordedAt || !Number.isSafeInteger(handoff.writerGeneration) || handoff.writerGeneration !== backend.writerGeneration || handoff.backendFenceHeldAtObservation !== true || handoff.authorizesRelease !== false || handoff.authorizesApply !== false)) return false
  if (!start) return !terminal && !scopedTerminal
  if (!start.recordedAt || !Number.isSafeInteger(start.fenceGeneration) || start.fenceGeneration < 1 || !Number.isSafeInteger(start.authorityEpoch) || start.authorityEpoch < 1) return false
  if (start.status === 'outcome_unknown') return !terminal && !scopedTerminal
  if (start.status === 'scope_verified') return record.action !== 'reconcile_external_removal' && !!verifiedReview && !!admission && !terminal && !!scopedTerminal && !!scopedTerminal.recordedAt && !!scopedTerminal.postLineage && Number.isSafeInteger(scopedTerminal.postSerial) && scopedTerminal.postSerial >= 0 && !!scopedTerminal.postBackendVersionId && !!scopedTerminal.postStateSha256 && !!scopedTerminal.terminalEvidenceSha256 && scopedTerminal.workloadReadiness === 'not_checked' && scopedTerminal.releasesFence === false
  return start.status === 'poststate_verified' && !scopedTerminal && !!terminal && !!terminal.recordedAt && !!terminal.postLineage && !!terminal.postBackendVersionId && !!terminal.postStateSha256 && !!terminal.terminalEvidenceSha256 && terminal.receiptReleasesFence === false && terminal.protectedDestroyPerformed === false
}

function interruptionConflict(e: {authorityTerminalObserved:boolean; journalStartObserved:boolean}): boolean {
  return e.authorityTerminalObserved && !e.journalStartObserved
}

function interruptionNext(e: {authorityTerminalObserved:boolean; journalStartObserved:boolean; nextAction:string; stateRelation:string}): string {
  const action = interruptionConflict(e) ? 'investigate_conflicting_records' :
    e.nextAction === 'inspect_unconfirmed_start' && e.stateRelation !== 'matches_reviewed_state' ? 'investigate_current_state' : e.nextAction
  const guidance: Record<string,string> = {
    inspect_unconfirmed_start:'inspect the authority and execution journal for a possible start',
    inspect_interrupted_effect:'inspect the execution journal, executor and current state before recovery',
    inspect_terminal_and_journal:'compare terminal evidence with the execution journal',
    review_held_fence_recovery:'review terminal evidence and held fences using the recovery procedure',
    investigate_current_state:'investigate current state and version against the reviewed plan and terminal evidence',
    investigate_conflicting_records:'investigate conflicting records by comparing authority and journal evidence',
  }
  return guidance[action] ?? 'inspect the operation and journal; recorded guidance is unrecognized'
}

export function FleetLifecycleLookup({ canBrowse = false, canBrowseTargets = false, canRequest = false, canBindRequestActor = false, canRegisterTarget = false, canBindTargetActor = false, canRequestStages = false, canRequestRefreshInputs = false, canRequestExecution = false, canWithdrawExecution = false, canRetireClaim = false, canRequestExternalExecution = false, canWithdrawExternalExecution = false, canLaunchPlan = false, canSelectPlan = false, canVerifyPlan = false, canRetryPlan = false, canInspect = false, canInspectInterruption = false, canInspectLifecycleInterruption = false, canChallenge = false, canReadContainedBotRequest = false, canReadContainedStartHistory = false, canSelectReview = false, canReadTopologyDraft = false, canRequestTopologyDraft = false, canReadTopologyRequests = false, topologyDiagnosticAvailable = false, topologyDirectoryAvailable = false, topologyRevisionAvailable = false, topologyRevisionRequestAvailable = false, canRequestTopologyRevision = false }: { canBrowse?: boolean; canBrowseTargets?: boolean; canRequest?: boolean; canBindRequestActor?: boolean; canRegisterTarget?: boolean; canBindTargetActor?: boolean; canRequestStages?: boolean; canRequestRefreshInputs?: boolean; canRequestExecution?: boolean; canWithdrawExecution?: boolean; canRetireClaim?: boolean; canRequestExternalExecution?: boolean; canWithdrawExternalExecution?: boolean; canLaunchPlan?: boolean; canSelectPlan?: boolean; canVerifyPlan?: boolean; canRetryPlan?: boolean; canInspect?: boolean; canInspectInterruption?: boolean; canInspectLifecycleInterruption?: boolean; canChallenge?: boolean; canReadContainedBotRequest?: boolean; canReadContainedStartHistory?: boolean; canSelectReview?: boolean; canReadTopologyDraft?: boolean; canRequestTopologyDraft?: boolean; canReadTopologyRequests?: boolean; topologyDiagnosticAvailable?: boolean; topologyDirectoryAvailable?: boolean; topologyRevisionAvailable?: boolean; topologyRevisionRequestAvailable?: boolean; canRequestTopologyRevision?: boolean }) {
  const queryClient = useQueryClient()
  const [, setPendingVersion] = useState(0)
  const [pendingStorageFailure, setPendingStorageFailure] = useState(false)
  useEffect(() => {
    const changed = () => setPendingVersion(value => value + 1)
    window.addEventListener('storage', changed)
    return () => window.removeEventListener('storage', changed)
  }, [])
  const [target, setTarget] = useState('')
  const [providerAccount, setProviderAccount] = useState('')
  const [stateBackend, setStateBackend] = useState('')
  const [targetAlias, setTargetAlias] = useState('')
  const [targetPersistence, setTargetPersistence] = useState<'local' | 'memory'>('local')
  const [targetInputError, setTargetInputError] = useState('')
  const [targetFormOpen, setTargetFormOpen] = useState(false)
  const [action, setAction] = useState('refresh')
  const [source, setSource] = useState('')
  const [draftHandoff, setDraftHandoff] = useState<{operationId:string; targetId:string; sourceCommit:string; session:number; authority:string}|null>(null)
  const draftHandoffCurrent = !draftHandoff || (draftHandoff.session===apiSessionVersion() && draftHandoff.authority===apiAuthority())
  const sourceInput = useRef<HTMLInputElement>(null)
  const [persistence, setPersistence] = useState<'local' | 'memory'>('local')
  const [directoryCursor, setDirectoryCursor] = useState('')
  const [directoryHistory, setDirectoryHistory] = useState<string[]>([])
  const [targetCursor, setTargetCursor] = useState('')
  const [targetHistory, setTargetHistory] = useState<string[]>([])
  const [input, setInput] = useState('')
  const [selected, setSelected] = useState('')
  const [planDraft, setPlanDraft] = useState<{key:string; value:string}>()
  const [reviewDraft, setReviewDraft] = useState<{key:string; value:string}>()
  type TargetEntry = {targetId:string; provider:string; providerAccount:string; stateBackend:string; aliases:string[]; createdAt:string}
  const authority = apiAuthority()
  const sessionVersion = apiSessionVersion()
  const sameSession = () => authority === apiAuthority() && sessionVersion === apiSessionVersion()
  const localContainedPlanning = canSelectPlan && canVerifyPlan && canChallenge && !canRequest
  const checkReadSession = () => {
    if (!sameSession()) throw new Error('Session changed. Reopen the lifecycle request.')
  }
  const targets = useQuery({
    queryKey:['fleet','targets-directory',authority, sessionVersion,targetCursor], enabled:canBrowseTargets, retry:false,
    queryFn:async () => {
      const page=await apiFetch<{schemaVersion:string;items:TargetEntry[];nextCursor:string}>(`/api/v1/fleet/targets${targetCursor ? `?cursor=${encodeURIComponent(targetCursor)}` : ''}`)
      if(page.schemaVersion!=='norn.fleet-target-directory/v1' || !Array.isArray(page.items) || page.items.length>50 || typeof page.nextCursor!=='string' || (page.nextCursor!=='' && (page.items.length!==50 || !/^[A-Za-z0-9_-]{1,256}$/.test(page.nextCursor))) || new Set(page.items.map(item=>item.targetId)).size!==page.items.length || page.items.some(item=>!/^tgt_[0-9a-f]{64}$/.test(item.targetId) || !item.provider || !item.providerAccount || !safeTargetBackend(item.stateBackend) || !item.createdAt || !Array.isArray(item.aliases) || new Set(item.aliases).size!==item.aliases.length || item.aliases.some(alias=>typeof alias!=='string' || !/^(cluster|environment):.+/.test(alias)))) throw new Error('The authority returned an invalid target directory.')
      checkReadSession()
      return page
    },
  })
  const selectTarget = useMutation({
    mutationFn:async (item:TargetEntry) => {
      const current=await apiFetch<TargetEntry>(`/api/v1/fleet/targets/${encodeURIComponent(item.targetId)}`)
      if(current.targetId!==item.targetId || current.provider!==item.provider || current.providerAccount!==item.providerAccount || current.stateBackend!==item.stateBackend || !Array.isArray(current.aliases) || item.aliases.some(alias=>!current.aliases.includes(alias))) throw new Error('The target identity could not be confirmed.')
      checkReadSession()
      return current
    },
    onSuccess:current=>{ if (!sameSession()) return; registerTarget.reset(); setDraftHandoff(null); setTarget(current.targetId) },
  })
  const directory = useQuery({
    queryKey: ['fleet', 'lifecycle-directory', authority, sessionVersion, directoryCursor], enabled: canBrowse, retry: false,
    queryFn: async () => {
      const page = await apiFetch<{schemaVersion:string; items:{id:string; targetId:string; action:string; createdAt:string}[]; nextCursor:string}>(`/api/v1/fleet/lifecycle/operations${directoryCursor ? `?cursor=${encodeURIComponent(directoryCursor)}` : ''}`)
      if (page.schemaVersion !== 'norn.fleet-lifecycle-directory/v1' || !Array.isArray(page.items) || page.items.length > 50 || new Set(page.items.map(item => item.id)).size !== page.items.length || typeof page.nextCursor !== 'string' || (page.nextCursor !== '' && (page.items.length !== 50 || page.nextCursor !== page.items[page.items.length-1].id)) || page.items.some(item => !/^[0-9a-f-]{36}$/.test(item.id) || !/^tgt_[0-9a-f]{64}$/.test(item.targetId) || !['install','change','refresh','teardown','reconcile_external_removal'].includes(item.action) || !item.createdAt)) throw new Error('The authority returned an invalid operation directory.')
      checkReadSession()
      return page
    },
  })
  const result = useQuery({
    queryKey: ['fleet', 'lifecycle', authority, sessionVersion, selected], enabled: selected.length > 0, retry: false, refetchInterval: 5000,
    queryFn: async () => {
      const record = await apiFetch<LifecycleRecord>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(selected)}`)
      if (record.schemaVersion !== 'norn.fleet-lifecycle-operation/v1' || record.id !== selected || !record.phase || !record.revision) throw new Error('The authority returned an invalid lifecycle record.')
      if (!validEvidence(record, canRetryPlan)) throw new Error('The authority returned invalid lifecycle evidence.')
      if (record.approvalChallenge) {
        if (!globalThis.crypto?.subtle) throw new Error('Approval challenge digest verification is unavailable.')
        const digest = await globalThis.crypto.subtle.digest('SHA-256', new TextEncoder().encode(record.approvalChallenge.bindingJson))
        const hex = Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, '0')).join('')
        if (hex !== record.approvalChallenge.bindingSha256) throw new Error('The authority returned an invalid approval challenge digest.')
      }
      checkReadSession()
      return record
    },
  })
  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (request.isPending) return
    const id = input.trim()
    if (id === selected) void result.refetch()
    else setSelected(id)
  }
  const request = useMutation({
    mutationFn: async (body: { targetId: string; action: string; sourceCommit: string }) => {
      const session = apiSessionVersion()
      const requireSession = () => { if (apiSessionVersion() !== session) throw new Error('The browser session changed; inspect the original authority before retrying.') }
      let actorBinding: string | undefined
      if (canBindRequestActor) {
        const actor = await apiFetch<{schemaVersion:string; actorSha256:string; authorizesApply:boolean}>('/api/v1/fleet/lifecycle/request-actor')
        if (actor.schemaVersion !== 'norn.fleet-lifecycle-request-actor/v1' || !/^[0-9a-f]{64}$/.test(actor.actorSha256) || actor.authorizesApply !== false) throw new Error('The request identity could not be confirmed.')
        actorBinding = actor.actorSha256
      }
      requireSession()
      const intent = durableIntent(`${apiAuthority()}:fleet-lifecycle-request:${body.targetId}`, body, actorBinding)
      setPersistence(intent.persistence)
      const headers: Record<string,string> = { 'Content-Type': 'application/json', 'Idempotency-Key': intent.key }
      if (actorBinding) headers['X-Norn-Lifecycle-Request-Actor'] = actorBinding
      const record = await apiFetch<LifecycleRecord>('/api/v1/fleet/lifecycle/requests', {
        method: 'POST', headers, body: JSON.stringify(body),
      })
      requireSession()
      if (record.schemaVersion !== 'norn.fleet-lifecycle-operation/v1' || !record.id || record.targetId !== body.targetId || record.action !== body.action || record.sourceCommit !== body.sourceCommit || !record.phase || !record.revision || (actorBinding !== undefined && record.requestActorSha256 !== actorBinding)) throw new Error('The response did not match the request; retain the retry key and inspect the authority.')
      return {record, intent, session}
    },
    onSuccess: ({record, intent, session}) => {
      if (apiSessionVersion() !== session) return
      clearDurableIntent(intent)
      setDraftHandoff(null)
      setInput(record.id)
      if (selected === record.id) void result.refetch()
      else setSelected(record.id)
      if (canBrowse) { setDirectoryHistory([]); setDirectoryCursor(''); if (directoryCursor === '') void directory.refetch() }
    },
  })
  const registerTarget = useMutation({
    mutationFn: async (body: { provider: string; providerAccount: string; stateBackend: string; aliases: string[] }) => {
      const session = apiSessionVersion()
      const requireSession = () => { if (apiSessionVersion() !== session) throw new Error('The browser session changed; inspect the original authority before retrying.') }
      let actorBinding: string | undefined
      if (canBindTargetActor) {
        const actor = await apiFetch<{schemaVersion:string; actorSha256:string; authorizesApply:boolean}>('/api/v1/fleet/target-registration-actor')
        if (actor.schemaVersion !== 'norn.fleet-target-registration-actor/v1' || !/^[0-9a-f]{64}$/.test(actor.actorSha256) || actor.authorizesApply !== false) throw new Error('The registration identity could not be confirmed.')
        actorBinding = actor.actorSha256
      }
      requireSession()
      const intent = durableIntent(`${apiAuthority()}:fleet-target-registration`, body, actorBinding)
      setTargetPersistence(intent.persistence)
      const headers: Record<string,string> = { 'Content-Type': 'application/json', 'Idempotency-Key': intent.key }
      if (actorBinding) headers['X-Norn-Target-Registration-Actor'] = actorBinding
      const receipt = await apiFetch<{ id: string; kind: string; status: string; ref: string; targetActorSha256?: string }>('/api/v1/fleet/targets', { method: 'POST', headers, body: JSON.stringify(body) })
      requireSession()
      if (!receipt.id || receipt.kind !== 'fleet.target.register' || receipt.status !== 'succeeded' || !/^tgt_[0-9a-f]{64}$/.test(receipt.ref) || (actorBinding !== undefined && receipt.targetActorSha256 !== actorBinding)) throw new Error('Registration receipt did not identify a completed target and verified actor.')
      const observed = await apiFetch<{ targetId: string; provider: string; providerAccount: string; stateBackend: string; aliases: string[] }>(`/api/v1/fleet/targets/${encodeURIComponent(receipt.ref)}`)
      requireSession()
      if (observed.targetId !== receipt.ref || observed.provider !== body.provider || observed.providerAccount !== body.providerAccount || observed.stateBackend !== body.stateBackend || !Array.isArray(observed.aliases) || !observed.aliases.includes(body.aliases[0])) throw new Error('Registered target did not match the submitted identity.')
      return {observed, intent, session}
    },
    onSuccess: ({observed, intent, session}) => { if (apiSessionVersion() !== session) return; clearDurableIntent(intent); selectTarget.reset(); setDraftHandoff(null); setTarget(observed.targetId); if(canBrowseTargets){setTargetHistory([]);if(targetCursor==='') void targets.refetch();else setTargetCursor('')} },
  })
  const stageRequest = useMutation({
    mutationFn: async ({ id, stage }: { id: string; stage: string }) => {
      const response = await apiFetch<{ request: { operationId: string; stage: string }; authorizesApply: boolean }>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/external-removal-stages/${encodeURIComponent(stage)}`, { method:'POST' })
      if (response.request?.operationId !== id || response.request.stage !== stage || response.authorizesApply !== false) throw new Error('The stage response did not match the request.')
    },
    onSettled: () => { void result.refetch() },
  })
  const inspectionRequest = useMutation({
    mutationFn: async ({ id, prior, intent }: { id: string; prior: string; intent: DurableIntent }) => {
      const attempt = intent.key.replace(/^norn-web-/, '')
      const response = await apiFetch<NonNullable<LifecycleRecord['inspection']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/external-removal-inspection`, { method:'POST', headers:{'Content-Type':'application/json','Idempotency-Key':attempt}, body:JSON.stringify({replacesAttemptId:prior}) })
      if (response.request?.operationId !== id || response.request.attemptId !== attempt || response.request.replacesAttemptId !== prior || response.authorizesRelease !== false) throw new Error('Inspection response did not match the request.')
    },
    onSuccess: (_, variables) => clearDurableIntent(variables.intent),
    onSettled: () => { void result.refetch() },
  })
  const interruptionRequest = useMutation({
    mutationFn: async ({ id, prior, intent }: { id:string; prior:string; intent:DurableIntent }) => {
      const attempt=intent.key.replace(/^norn-web-/,'')
      const response=await apiFetch<NonNullable<LifecycleRecord['interruptionInspection']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/external-removal-interruption-inspection`,{method:'POST',headers:{'Content-Type':'application/json','Idempotency-Key':attempt},body:JSON.stringify({replacesAttemptId:prior})})
      if (response.request?.schemaVersion!=='norn.external-removal-interruption-inspection-request/v1' || response.request.operationId!==id || response.request.attemptId!==attempt || response.request.replacesAttemptId!==prior || response.authorizesRelease!==false) throw new Error('Interruption inspection response did not match the request.')
    },
    onSuccess:(_,variables)=>clearDurableIntent(variables.intent),
    onSettled:()=>{void result.refetch()},
  })
  const lifecycleInterruptionRequest = useMutation({
    mutationFn: async ({ id, prior, intent }: { id:string; prior:string; intent:DurableIntent }) => {
      const attempt=intent.key.replace(/^norn-web-/,'')
      const response=await apiFetch<NonNullable<LifecycleRecord['lifecycleInterruptionInspection']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/interruption-inspection`,{method:'POST',headers:{'Content-Type':'application/json','Idempotency-Key':attempt},body:JSON.stringify({replacesAttemptId:prior})})
      if (response.request?.schemaVersion!=='norn.reviewed-lifecycle-interruption-inspection-request/v1' || response.request.operationId!==id || response.request.attemptId!==attempt || response.request.replacesAttemptId!==prior || response.authorizesRelease!==false) throw new Error('Interruption inspection response did not match the request.')
    },
    onSuccess:(_,variables)=>clearDurableIntent(variables.intent),
    onSettled:()=>{void result.refetch()},
  })
  const reviewSelection = useMutation({
    mutationFn: async ({id,run,prior}:{id:string;run:number;prior:number}) => {
      const response=await apiFetch<NonNullable<LifecycleRecord['approvalReviewSelection']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/approval-review-selection`,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({reviewRunId:run,replacesReviewRunId:prior})})
      if(response.operationId!==id || response.reviewRunId!==run || response.replacesReviewRunId!==prior || response.authorizesApply!==false) throw new Error('Review selection did not match the request.')
    },
    onSuccess:()=>setReviewDraft(undefined),
    onSettled:()=>{void result.refetch()},
  })
  const challengeRequest = useMutation({
    mutationFn: async (id:string) => {
      checkReadSession()
      const response=await apiFetch<NonNullable<LifecycleRecord['approvalChallenge']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/approval-challenge`,{method:'POST'})
      checkReadSession()
      if (response.binding?.operationId!==id || response.approved!==false || response.authorizesApply!==false || response.requiresFreshStateVerification!==true) throw new Error('Approval challenge did not match the operation.')
    },
    onSettled: () => { void result.refetch() },
  })
  const containedBotStatus = useMutation({
    mutationFn: async (expected: {operationId:string; targetId:string; challengeSha256:string; session:number; authority:string}) => {
      const response: unknown = await apiFetch(`/api/v1/fleet/lifecycle/contained/operations/${encodeURIComponent(expected.operationId)}/bot-request`)
      if (apiSessionVersion() !== expected.session || apiAuthority() !== expected.authority || !validContainedBotRequest(response, expected)) throw new Error('The bot request status did not match this approval handoff.')
      return {requestRunId:response.requestRunId}
    },
  })
  const containedStartHistory = useMutation({
    mutationFn: async (expected: {stateBackend:string; operationId:string; targetId:string; sourceCommit:string; planDigest:string; challengeSha256:string; reviewRunId:number; session:number; authority:string}) => {
      const response: unknown = await apiFetch(`/api/v1/fleet/lifecycle/contained/operations/${encodeURIComponent(expected.operationId)}/start-history`)
      if (apiSessionVersion() !== expected.session || apiAuthority() !== expected.authority || !validContainedStartHistory(response, expected)) throw new Error('The contained start history did not match this reviewed operation.')
      return response
    },
  })
  const executionRequest = useMutation({
    mutationKey:['fleet-lifecycle',apiAuthority(),'execution-request'], gcTime:Infinity,
    mutationFn: async (current: LifecycleRecord) => {
      const response=await apiFetch<NonNullable<LifecycleRecord['executionRequest']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(current.id)}/execution-request`,{method:'POST'})
      if (!validEvidence({...current,executionRequest:response},canRetryPlan)) throw new Error('The execution request did not match the reviewed operation.')
      return response
    },
    onSettled: () => { void result.refetch() },
  })
  const externalExecutionRequest = useMutation({
    mutationKey:['fleet-lifecycle',apiAuthority(),'external-execution-request'], gcTime:Infinity,
    mutationFn: async (current: LifecycleRecord) => {
      const response = await apiFetch<NonNullable<LifecycleRecord['externalRemovalExecutionRequest']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(current.id)}/external-removal-execution-request`, {method:'POST'})
      if (!validEvidence({...current,externalRemovalExecutionRequest:response},canRetryPlan)) throw new Error('The request did not match the admitted operation.')
      return response
    },
    onSettled: () => { void result.refetch() },
  })
  const withdrawExecution = useMutation({
    mutationFn: async (current: LifecycleRecord) => {
      const response=await apiFetch<NonNullable<LifecycleRecord['executionRequest']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(current.id)}/execution-request/withdraw`,{method:'POST'})
      const expected=current.executionRequest?.request, actual=response.request
      if (response.status!=='withdrawn' || !expected || !actual || (Object.keys(expected) as (keyof typeof expected)[]).some(key=>expected[key]!==actual[key]) || !validEvidence({...current,executionRequest:response},canRetryPlan)) throw new Error('Withdrawal did not match the operation.')
    },
    onSettled:()=>{void result.refetch()},
  })
  const retireClaim = useMutation({
    retry: false,
    mutationFn: async (current: LifecycleRecord) => {
      const claim=current.executionRequest?.claim, expected=current.executionRequest?.request
      if (!claim || !expected || current.executionRequest?.status!=='dispatch_unconfirmed' || current.reservationObservation || current.admissionObservation || current.executionDispatch || current.effectStart) throw new Error('The claim is not eligible for retirement.')
      const response=await apiFetch<NonNullable<LifecycleRecord['executionRequest']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(current.id)}/execution-request/retire-claim`,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({attemptId:claim.attemptId})})
      if (response.status!=='withdrawn' || !response.retiredClaim || (Object.keys(claim) as (keyof typeof claim)[]).some(key=>claim[key]!==response.retiredClaim?.[key]) || (Object.keys(expected) as (keyof typeof expected)[]).some(key=>expected[key]!==response.request?.[key]) || !validEvidence({...current,executionRequest:response},canRetryPlan)) throw new Error('Retirement did not match the observed claim.')
    },
    onSettled:()=>{void result.refetch()},
  })
  const withdrawExternalExecution = useMutation({
    mutationFn: async (current: LifecycleRecord) => {
      const response=await apiFetch<NonNullable<LifecycleRecord['externalRemovalExecutionWithdrawal']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(current.id)}/external-removal-execution-request/withdraw`,{method:'POST'})
      if (!validEvidence({...current,externalRemovalExecutionWithdrawal:response},canRetryPlan)) throw new Error('Withdrawal did not match the operation.')
    },
    onSettled:()=>{void result.refetch()},
  })
  const planLaunch = useMutation({
    mutationKey:['fleet-lifecycle',apiAuthority(),'plan-launch'], gcTime:Infinity,
    mutationFn: async (current: LifecycleRecord) => {
      const response = await apiFetch<NonNullable<LifecycleRecord['planLaunch']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(current.id)}/plan-launch`, {method:'POST'})
      if (!validEvidence({...current,planLaunch:response},canRetryPlan)) throw new Error('The launch response did not match the operation.')
      return response
    },
    onSettled: () => { void result.refetch() },
  })
  const planSelection = useMutation({
    mutationFn: async ({ id, runId }: { id: string; runId: number }) => {
      checkReadSession()
      const response = await apiFetch<NonNullable<LifecycleRecord['planSelection']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/plan-selection`, { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({planRunId:runId}) })
      checkReadSession()
      if (response.operationId !== id || response.planRunId !== runId || response.authorizesApply !== false) throw new Error('Selection response did not match the request.')
    },
    onSettled: () => { void result.refetch() },
  })
  const planVerification = useMutation({
    mutationFn: async (id: string) => {
      checkReadSession()
      const response=await apiFetch<NonNullable<LifecycleRecord['planVerification']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/plan-verification`,{method:'POST'})
      checkReadSession()
      if (response.request?.operationId!==id || response.authorizesApply!==false) throw new Error('Verification response did not match the request.')
    },
    onSettled: () => { void result.refetch() },
  })
  const planRetry = useMutation({
    mutationFn: async ({ id, attemptId }: { id: string; attemptId: string }) => {
      const response = await apiFetch<NonNullable<LifecycleRecord['planVerification']>>(`/api/v1/fleet/lifecycle/operations/${encodeURIComponent(id)}/plan-verification/retry`, { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({attemptId}) })
      if (response.request?.operationId !== id || response.authorizesApply !== false || response.status !== 'retry_queued' || response.retry?.previousAttemptId !== attemptId) throw new Error('Retry response did not match the attempt.')
    },
    onSettled: () => { void result.refetch() },
  })
  const submitRequest = (event: FormEvent) => {
    event.preventDefault()
    if (!canRequest || request.isPending || selectTarget.isPending || registerTarget.isPending) return
    const body = { targetId: target.trim(), action, sourceCommit: source.trim() }
    if (!draftHandoffCurrent || !/^tgt_[0-9a-f]{64}$/.test(body.targetId) || !/^[0-9a-f]{40}$/.test(body.sourceCommit) || (draftHandoff && body.targetId===draftHandoff.targetId && body.action==='change' && body.sourceCommit===draftHandoff.sourceCommit)) return
    request.mutate(body)
  }
  const submitTarget = (event: FormEvent) => {
    event.preventDefault()
    if (!canRegisterTarget || registerTarget.isPending || selectTarget.isPending || request.isPending) return
    const account = providerAccount.trim().toLowerCase()
    const alias = targetAlias.trim()
    const rawBackend = stateBackend.trim()
    const parts = /^s3:\/\/([^/?#]+)(\/[^?#]*)?$/i.exec(rawBackend)
    let backend: URL
    try { backend = new URL(rawBackend) } catch { setTargetInputError('Enter an absolute s3:// state URI without credentials, query, or fragment.'); return }
    if (!account || !parts || parts[1].includes('@') || backend.protocol !== 's3:' || !backend.host || backend.username || backend.password || backend.search || backend.hash || (parts[2] ?? '') !== backend.pathname || !/^(cluster|environment):\S+$/.test(alias)) { setTargetInputError('Enter an account, an exact s3:// state URI without credentials or path normalization, and a cluster: or environment: alias.'); return }
    const body = { provider: 'digitalocean', providerAccount: account, stateBackend: `s3://${backend.host}${backend.pathname.replace(/\/$/, '')}`, aliases: [alias] }
    setTargetInputError(''); registerTarget.mutate(body)
  }
  const record = result.data
  const reportedRun = record?.planLaunch?.status === 'dispatch_reported' ? record.planLaunch.report?.runId : undefined
  const planKey = JSON.stringify([record?.id, record?.planLaunch?.claim?.attemptId, reportedRun])
  const planRun = planDraft?.key === planKey ? planDraft.value : String(reportedRun ?? '')
  useEffect(() => { containedBotStatus.reset(); containedStartHistory.reset() }, [authority, sessionVersion, selected, record?.approvalChallenge?.bindingSha256, canReadContainedBotRequest, canReadContainedStartHistory])
  const reviewKey = JSON.stringify([record?.id, record?.approvalChallenge?.bindingSha256, record?.approvalReviewSelection?.reviewRunId])
  const reviewRun = reviewDraft?.key === reviewKey ? reviewDraft.value : ''
  const planTarget = useQuery({
    queryKey: ['fleet', 'manual-plan-target', apiAuthority(), record?.id, record?.targetId],
    enabled: !localContainedPlanning && !!record && (canSelectPlan || canLaunchPlan) && record.action !== 'reconcile_external_removal' && record.phase === 'requested' && !record.planSelection && !record.planLaunch &&
      /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(record.id) &&
      /^tgt_[0-9a-f]{64}$/.test(record.targetId),
    retry: false,
    queryFn: async () => {
      const target = await apiFetch<{targetId:string;provider:string;providerAccount:string;stateBackend:string}>(`/api/v1/fleet/targets/${encodeURIComponent(record!.targetId)}`)
      if (target.targetId !== record!.targetId) throw new Error('Target identity differs.')
      return target
    },
  })
  const manualStagingTarget = !!record && !planTarget.isFetching && !planTarget.isError &&
    planTarget.data?.targetId === record.targetId && planTarget.data.provider === 'digitalocean' &&
    planTarget.data.providerAccount === workStagingAccount && planTarget.data.stateBackend === workStagingBackend
  const reviewBinding = record?.approvalChallenge?.binding
  const stagingReview = !!record && !!reviewBinding && reviewBinding.targetId === record.targetId &&
    reviewBinding.target.provider === 'digitalocean' && reviewBinding.target.providerAccount === workStagingAccount &&
    reviewBinding.target.stateBackend === workStagingBackend && /^[0-9a-f]{40}$/.test(reviewBinding.sourceCommit)
  const containedQualification = (!!record && !!reviewBinding && record.action === 'install' &&
    reviewBinding.operationId === record.id && reviewBinding.targetId === record.targetId &&
    reviewBinding.target.provider === 'none' && reviewBinding.target.providerAccount === 'isolated-loopback' &&
    /^contained:\/\/qualification\/[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(reviewBinding.target.stateBackend) &&
    record.phase === 'planned' &&
    /^[0-9a-f]{64}$/.test(record.approvalChallenge?.bindingSha256 ?? '') && !record.approvalReviewSelection)
  const containedBotExpected = !result.isError && containedQualification && record?.approvalChallenge ? {
    session: apiSessionVersion(), authority: apiAuthority(), operationId: record.id,
    targetId: record.targetId, challengeSha256: record.approvalChallenge.bindingSha256,
  } : undefined
  const containedBotForRecord = !!record && containedBotStatus.variables?.operationId === record.id &&
    containedBotStatus.variables.session === apiSessionVersion() && containedBotStatus.variables.authority === apiAuthority() && containedBotStatus.variables.targetId === record.targetId && containedBotStatus.variables.challengeSha256 === record.approvalChallenge?.bindingSha256
  const containedHistoryExpected = !result.isError && record && reviewBinding && record.plan && record.approvalChallenge && record.approvalReviewSelection && record.approvalReview && !record.approvalDenial &&
    record.action === 'install' && record.phase === 'planned' && reviewBinding.operationId === record.id && reviewBinding.targetId === record.targetId &&
    reviewBinding.target.provider === 'none' && reviewBinding.target.providerAccount === 'isolated-loopback' &&
    /^contained:\/\/qualification\/[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(reviewBinding.target.stateBackend) &&
    reviewBinding.sourceCommit === record.sourceCommit && reviewBinding.plan.digest === record.plan.digest && reviewBinding.plan.sourceCommit === record.sourceCommit &&
    record.approvalReviewSelection.operationId === record.id && record.approvalReviewSelection.targetId === record.targetId &&
    record.approvalReviewSelection.challengeSha256 === record.approvalChallenge.bindingSha256 && record.approvalReviewSelection.replacesReviewRunId === 0 &&
    record.approvalReviewSelection.reviewRunId === record.approvalReview.reviewRunId && record.approvalReview.challengeSha256 === record.approvalChallenge.bindingSha256 &&
    record.approvalReview.authorizesApply === false && record.approvalReview.requiresFreshStateVerification === true ? {
      session: apiSessionVersion(), authority: apiAuthority(), operationId: record.id, targetId: record.targetId,
      sourceCommit: record.sourceCommit, planDigest: record.plan.digest, challengeSha256: record.approvalChallenge.bindingSha256,
      reviewRunId: record.approvalReview.reviewRunId, stateBackend: reviewBinding.target.stateBackend,
    } : undefined
  const containedHistoryForRecord = !!record && containedStartHistory.variables?.operationId === record.id &&
    containedStartHistory.variables.session === apiSessionVersion() && containedStartHistory.variables.authority === apiAuthority() &&
    containedStartHistory.variables.stateBackend === reviewBinding?.target.stateBackend && containedStartHistory.variables.targetId === record.targetId && containedStartHistory.variables.sourceCommit === record.sourceCommit &&
    containedStartHistory.variables.planDigest === record.plan?.digest && containedStartHistory.variables.challengeSha256 === record.approvalChallenge?.bindingSha256 &&
    containedStartHistory.variables.reviewRunId === record.approvalReview?.reviewRunId
  const externalReview = record?.approvalRequest?.binding
  const stagingExternalReview = !!record && !!externalReview && externalReview.targetId === record.targetId &&
    externalReview.accountId === workStagingAccount && record.plan?.account === workStagingAccount &&
    externalReview.backend === 'norn-work-fleet-state/staging/nyc3/terraform.tfstate' &&
    externalReview.stateBackendURI === workStagingBackend && externalReview.sourceCommit === record.sourceCommit &&
    /^[0-9a-f]{40}$/.test(record.sourceCommit)
  // Mutation results belong to the operation that submitted them, even when
  // the operator navigates to another record while a request is in flight.
  const stageForRecord = !!record && stageRequest.variables?.id === record.id
  const inspectionForRecord = !!record && inspectionRequest.variables?.id === record.id
  const interruptionForRecord = !!record && interruptionRequest.variables?.id === record.id
  const lifecycleInterruptionForRecord = !!record && lifecycleInterruptionRequest.variables?.id === record.id
  const reviewForRecord = !!record && reviewSelection.variables?.id === record.id
  const challengeForRecord = !!record && challengeRequest.variables === record.id
  const executionHistory = useMutationState({filters:{mutationKey:['fleet-lifecycle',apiAuthority(),'execution-request'],exact:true},select:mutation=>mutation.state})
  const externalExecutionHistory = useMutationState({filters:{mutationKey:['fleet-lifecycle',apiAuthority(),'external-execution-request'],exact:true},select:mutation=>mutation.state})
  const launchHistory = useMutationState({filters:{mutationKey:['fleet-lifecycle',apiAuthority(),'plan-launch'],exact:true},select:mutation=>mutation.state})
  const statusForRecord = (history: typeof launchHistory) => history.filter(entry => (entry.variables as LifecycleRecord | undefined)?.id === record?.id).at(-1)?.status
  const executionStatus = statusForRecord(executionHistory)
  const withdrawalForRecord = !!record && withdrawExecution.variables?.id === record.id
  const retirementForRecord = !!record && retireClaim.variables?.id === record.id
  const externalWithdrawalForRecord = !!record && withdrawExternalExecution.variables?.id === record.id
  const externalExecutionStatus = statusForRecord(externalExecutionHistory)
  const launchStatus = statusForRecord(launchHistory)
  const selectionForRecord = !!record && planSelection.variables?.id === record.id
  const verificationForRecord = !!record && planVerification.variables === record.id
  const retryForRecord = !!record && planRetry.variables?.id === record.id
  const stages = record?.stageRequests ?? []
  const diagnostics: Record<string, string> = {broker_auth_rejected:'The local broker returned an authentication rejection.',broker_credential_unavailable:'The broker credential could not be read.',broker_transport_unconfirmed:'The local verifier connection was not confirmed.',broker_response_unconfirmed:'The local verifier response could not be confirmed.'}
  const alreadyRequested = (stage: string) => stages.some(item => item.request.stage === stage)
  const offeredStages: { stage: string; label: string }[] = []
  if (canRequestStages && record?.action === 'reconcile_external_removal') {
    if (canRequestRefreshInputs && record.phase === 'requested' && !alreadyRequested('refresh-inputs')) offeredStages.push({stage:'refresh-inputs',label:'Prepare refresh inputs'})
    if (record.phase === 'requested' && !alreadyRequested('plan')) offeredStages.push({stage:'plan',label:'Request plan preparation'})
    if (record.phase === 'planned' && record.planReview && !record.reservationObservation && !alreadyRequested('reserve')) offeredStages.push({stage:'reserve',label:'Request target reservation'})
    if (record.reservationObservation?.status === 'held' && !record.approvalRequest && !alreadyRequested('approval-request')) offeredStages.push({stage:'approval-request',label:'Request approval preparation'})
    if (record.reservationObservation?.status === 'held' && record.approvalRequest?.binding.spacesWriterKeySHA256 && record.approvalRequest?.binding.sourceManifestSHA256 && !record.admissionObservation && !alreadyRequested('admit')) offeredStages.push({stage:'admit',label:'Request admission check'})
  }
  type RetainedSetup = {scope:string; key:string; request:string} & ({kind:'target'; account:string; backend:string; alias:string} | {kind:'operation'; targetId:string; action:string; source:string})
  const retainedSetup = retainedDurableIntents(`${authority}:fleet-`).flatMap<RetainedSetup>(item => {
    try {
      const body: unknown = JSON.parse(item.request)
      if (!body || typeof body !== 'object' || Array.isArray(body)) return []
      const value = body as Record<string, unknown>
      if (item.scope === `${authority}:fleet-target-registration` && value.provider === 'digitalocean' &&
          typeof value.providerAccount === 'string' && !!value.providerAccount && typeof value.stateBackend === 'string' && safeTargetBackend(value.stateBackend) &&
          Array.isArray(value.aliases) && value.aliases.length === 1 && typeof value.aliases[0] === 'string' && /^(cluster|environment):\S+$/.test(value.aliases[0]) &&
          JSON.stringify({provider:value.provider,providerAccount:value.providerAccount,stateBackend:value.stateBackend,aliases:value.aliases}) === item.request) {
        return [{ ...item, kind: 'target' as const, account: value.providerAccount, backend: value.stateBackend, alias: value.aliases[0] }]
      }
      if (typeof value.targetId === 'string' && /^tgt_[0-9a-f]{64}$/.test(value.targetId) && item.scope === `${authority}:fleet-lifecycle-request:${value.targetId}` &&
          typeof value.action === 'string' && ['install','change','refresh','teardown','reconcile_external_removal'].includes(value.action) &&
          typeof value.sourceCommit === 'string' && /^[0-9a-f]{40}$/.test(value.sourceCommit) &&
          JSON.stringify({targetId:value.targetId,action:value.action,sourceCommit:value.sourceCommit}) === item.request) {
        return [{ ...item, kind: 'operation' as const, targetId: value.targetId, action: value.action, source: value.sourceCommit }]
      }
      return []
    } catch { return [] }
  })
  const launchPending = record ? lifecyclePending(authority, record.id, 'plan-launch') : 'clear'
  const executionPending = record ? lifecyclePending(authority, record.id, 'execution') : 'clear'
  const externalPending = record ? lifecyclePending(authority, record.id, 'external-execution') : 'clear'
  useEffect(() => {
    if (!record || result.isError) return
    let changed = false
    for (const [kind, observed] of [['plan-launch', record.planLaunch], ['execution', record.executionRequest], ['external-execution', record.externalRemovalExecutionRequest]] as const) {
      if (observed && lifecyclePending(authority, record.id, kind) === 'pending' && clearLifecyclePending(authority, record.id, kind)) changed = true
    }
    if (changed) setPendingVersion(value => value + 1)
  }, [authority, record, result.isError])
  const startTracked = (kind: LifecyclePendingKind, current: LifecycleRecord, send: () => void) => {
    if (result.isFetching || result.isError || current.id !== selected || !markLifecyclePending(authority, current.id, kind)) {
      setPendingStorageFailure(true)
      setPendingVersion(value => value + 1)
      return
    }
    setPendingStorageFailure(false)
    setPendingVersion(value => value + 1)
    send()
  }
  const dismissTracked = (kind: LifecyclePendingKind, current: LifecycleRecord) => {
    if (!window.confirm('Inspect the authority, controller, and relevant journal or GitHub run first. Clearing this browser warning does not cancel a request or establish that retry is safe. Clear it?')) return
    if (!clearLifecyclePending(authority, current.id, kind)) { setPendingStorageFailure(true); return }
    const name = kind === 'plan-launch' ? 'plan-launch' : kind === 'execution' ? 'execution-request' : 'external-execution-request'
    for (const mutation of queryClient.getMutationCache().findAll({mutationKey:['fleet-lifecycle',authority,name],exact:true})) {
      if ((mutation.state.variables as LifecycleRecord | undefined)?.id === current.id && mutation.state.status !== 'pending') queryClient.getMutationCache().remove(mutation)
    }
    setPendingStorageFailure(false)
    setPendingVersion(value => value + 1)
  }
  return <section className="panel" aria-labelledby="fleet-lifecycle-title">
    <h2 id="fleet-lifecycle-title">Reopen a lifecycle operation</h2>
    <p className="panel-intro">Open a retained request to read its current evidence from this authority.</p>
    {retainedSetup.some(item => item.kind === 'target' ? canRegisterTarget : canRequest) && <div>
      <h3>Unconfirmed setup requests on this browser</h3>
      <p>These requests may already have succeeded. Inspect the authority or restore the exact details and retry with the same credential. Restoring details does not send a request.</p>
      <ul>{retainedSetup.map(item => item.kind === 'target' ? (canRegisterTarget && <li key={`${item.scope}:${item.key}`}>
        Target registration · {item.account} · {item.backend} · {item.alias}{' '}
        <button type="button" disabled={registerTarget.isPending || selectTarget.isPending || request.isPending} onClick={() => { registerTarget.reset(); setTargetInputError(''); setProviderAccount(item.account); setStateBackend(item.backend); setTargetAlias(item.alias); setTargetFormOpen(true) }}>Restore target details</button>
        {' '}<button type="button" disabled={registerTarget.isPending} onClick={() => {
          if (!window.confirm('Inspect the original authority first. The target may have been registered. Clearing this browser warning does not cancel it. Clear the warning?')) return
          clearDurableIntent({key:item.key,request:item.request,storageKey:`norn:durable-intent:v1:${encodeURIComponent(item.scope)}`,persistence:'local'})
          setPendingVersion(value => value + 1)
        }}>Clear local registration warning…</button>
      </li>) : (canRequest && <li key={`${item.scope}:${item.key}`}>
        {item.action} · {item.targetId} · {item.source}{' '}
        <button type="button" disabled={registerTarget.isPending || selectTarget.isPending || request.isPending} onClick={() => { request.reset(); setDraftHandoff(null); setTarget(item.targetId); setAction(item.action); setSource(item.source) }}>Restore request details</button>
        {' '}<button type="button" disabled={request.isPending} onClick={() => {
          if (!window.confirm('Inspect the original authority first. The request may have been recorded. Clearing this browser warning does not cancel it. Clear the warning?')) return
          clearDurableIntent({key:item.key,request:item.request,storageKey:`norn:durable-intent:v1:${encodeURIComponent(item.scope)}`,persistence:'local'})
          setPendingVersion(value => value + 1)
        }}>Clear local request warning…</button>
      </li>))}</ul>
    </div>}
    {canBrowse && <div>
      <h3>Retained requests</h3>
      <p>These are request identities; open one to see its current progress and evidence.</p>
      <button type="button" onClick={() => void directory.refetch()} disabled={directory.isFetching}>Refresh requests</button>
      {directory.isLoading && <p role="status">Loading requests…</p>}
      {directory.isError && <p role="alert">Requests could not be verified. Retry or enter an operation ID below.</p>}
      {directory.data && <>
        {directory.data.items.length === 0 ? <p>No requests on this page.</p> : <ul>{directory.data.items.map(item => <li key={item.id}><button type="button" disabled={request.isPending} onClick={() => { setInput(item.id); if (selected === item.id) void result.refetch(); else setSelected(item.id) }}>{item.action} · {item.createdAt} · {item.targetId} · {item.id}</button></li>)}</ul>}
        <button type="button" disabled={!directoryHistory.length || directory.isFetching} onClick={() => { const prior = directoryHistory[directoryHistory.length-1]; setDirectoryHistory(directoryHistory.slice(0,-1)); setDirectoryCursor(prior) }}>Newer requests</button>{' '}
        <button type="button" disabled={!directory.data.nextCursor || directory.isFetching} onClick={() => { setDirectoryHistory([...directoryHistory,directoryCursor]); setDirectoryCursor(directory.data.nextCursor) }}>Older requests</button>
      </>}
    </div>}
    {canBrowseTargets && <div><h3>Registered environments</h3><p>Registered identities are not proof that infrastructure is online. Select one to confirm its current identity before requesting an action.</p>
      <button type="button" disabled={targets.isFetching} onClick={()=>{setTargetHistory([]);if(targetCursor==='') void targets.refetch();else setTargetCursor('')}}>Refresh environments</button>
      {targets.isError && <p role="alert">Environments could not be read. Refresh to restart the listing.</p>}
      {targets.data && <>{targets.data.items.length===0 && <p>No registered environments on this page.</p>}<ul>{targets.data.items.map(item=><li key={item.targetId}><strong>{item.aliases.join(', ') || 'Unlabeled target'}</strong> · {item.provider} · {item.providerAccount} · {item.stateBackend} {canRequest && <button type="button" disabled={selectTarget.isPending || registerTarget.isPending || request.isPending || targets.isError} onClick={()=>selectTarget.mutate(item)}>Use environment</button>}</li>)}</ul>
        <button type="button" disabled={targets.isFetching || targetHistory.length===0} onClick={()=>{const prior=targetHistory[targetHistory.length-1];setTargetHistory(targetHistory.slice(0,-1));setTargetCursor(prior)}}>Previous environments</button>{' '}
        <button type="button" disabled={targets.isFetching || !targets.data.nextCursor} onClick={()=>{setTargetHistory([...targetHistory,targetCursor]);setTargetCursor(targets.data.nextCursor)}}>More environments</button></>}
      {selectTarget.isError && <p role="alert">The selected target could not be confirmed. Refresh the directory before trying again.</p>}
      {selectTarget.isSuccess && <p role="status">Target identity confirmed. Review the action and source below.</p>}
    </div>}
    {canRegisterTarget && <details open={targetFormOpen} onToggle={event => setTargetFormOpen(event.currentTarget.open)}><summary>Register an environment target</summary><form onSubmit={submitTarget} aria-busy={registerTarget.isPending}>
      <p>Register a DigitalOcean account, state location and alias. The identity and alias are retained; this does not create infrastructure.</p>
      <label>Provider account <input disabled={registerTarget.isPending} value={providerAccount} onChange={event => setProviderAccount(event.currentTarget.value)} required autoComplete="off" /></label>{' '}
      <label>State backend URI <input disabled={registerTarget.isPending} value={stateBackend} onChange={event => setStateBackend(event.currentTarget.value)} required placeholder="s3://bucket/path/to/state" autoComplete="off" /></label>{' '}
      <label>Target alias <input disabled={registerTarget.isPending} value={targetAlias} onChange={event => setTargetAlias(event.currentTarget.value)} required placeholder="environment:staging/nyc3" autoComplete="off" /></label>{' '}
      <button type="submit" disabled={registerTarget.isPending || selectTarget.isPending || request.isPending}>{registerTarget.isPending ? 'Registering…' : 'Register target'}</button>
      {targetInputError && <p role="alert">{targetInputError}</p>}
      {registerTarget.isError && <p role="alert">Registration or its readback could not be confirmed. {registerTarget.error instanceof Error && /request identity|registration identity/.test(registerTarget.error.message) ? registerTarget.error.message : 'Retry the same details with the same credential, or inspect the authority before changing them.'}</p>}
      {targetPersistence === 'memory' && registerTarget.isError && <p role="status">This browser could not save the retry key; keep this tab open while resolving registration.</p>}
      {registerTarget.isSuccess && <p role="status">Target registered and identity confirmed: <code>{registerTarget.data.observed.targetId}</code>. Review the target ID in the request below.</p>}
    </form></details>}
    {canRequest && <form onSubmit={submitRequest} aria-busy={request.isPending}>
      <h3>Record a lifecycle request</h3>
      <p>This records an intent only. It does not create a plan or change infrastructure.</p>
      <label>Registered target ID <input value={target} onChange={event => { selectTarget.reset(); registerTarget.reset(); setDraftHandoff(null); setTarget(event.currentTarget.value) }} disabled={selectTarget.isPending || registerTarget.isPending || request.isPending} required pattern="tgt_[0-9a-f]{64}" /></label>{' '}
      <label>Action <select disabled={request.isPending} value={action} onChange={event => {setDraftHandoff(null);setAction(event.currentTarget.value)}}>
        <option value="install">Install</option><option value="change">Change</option><option value="refresh">Refresh</option><option value="teardown">Teardown</option><option value="reconcile_external_removal">Reconcile external removal</option>
      </select></label>{' '}
      <label>Source commit <input ref={sourceInput} disabled={request.isPending} value={source} onChange={event => setSource(event.currentTarget.value)} required pattern="[0-9a-f]{40}" /></label>{' '}
      {draftHandoff && <p role="status">Preparing a new change for the draft from operation <code>{draftHandoff.operationId}</code>. Review and merge the proposed document, then enter the resulting commit. The earlier operation remains bound to <code>{draftHandoff.sourceCommit}</code>. Preparing this form does not send a request.</p>}
      {!draftHandoffCurrent && <p role="alert">The session or authority changed. Reopen the draft before preparing this request, or choose the target again.</p>}
      {draftHandoff && source.trim()===draftHandoff.sourceCommit && <p role="alert">Enter the new reviewed commit containing the proposal, not the earlier operation’s source commit.</p>}
      {action === 'change' && <div><p>Prepare the topology or configuration change in the Fleet repository, then enter its reviewed commit. This form records the request; it does not edit configuration. Work-staging planning requires that revision on protected main when the plan is dispatched.</p><p><a href="/fleet-builder" target="_blank" rel="noopener noreferrer">Open Fleet Builder in a new tab</a> for a design preview. It does not load this environment or create a repository commit; adapt and review any export against the existing Fleet configuration before using it.</p></div>}
      <button type="submit" disabled={request.isPending || selectTarget.isPending || registerTarget.isPending || !draftHandoffCurrent || (!!draftHandoff && source.trim()===draftHandoff.sourceCommit)}>{request.isPending ? 'Recording…' : 'Record request'}</button>
      {request.isError && <p role="alert">The request could not be confirmed. {request.error instanceof Error && /request identity/.test(request.error.message) ? request.error.message : 'Retry the exact request with the same credential, or inspect the authority before changing credentials.'}</p>}
      {persistence === 'memory' && request.isError && <p role="status">This browser could not save the retry key; keep this tab open while resolving the request.</p>}
    </form>}
    <form onSubmit={submit}>
      <label htmlFor="fleet-lifecycle-id">Operation ID</label>{' '}
      <input id="fleet-lifecycle-id" disabled={request.isPending} value={input} onChange={event => setInput(event.currentTarget.value)} autoComplete="off" />{' '}
      <button type="submit" disabled={!input.trim() || request.isPending}>Open operation</button>
    </form>
    {selected && <p>While this page is active and online, the open operation is checked periodically.{' '}
      <button type="button" disabled={result.isFetching} onClick={() => void result.refetch()}>{result.isFetching ? 'Refreshing…' : 'Refresh open operation'}</button>
      {' '}This refreshes <code>{selected}</code>, even if the operation ID field has been changed.
    </p>}
    {result.isFetching && !record && <p role="status">Loading operation…</p>}
    {result.isFetching && record && <p role="status">Refreshing operation evidence; controls remain unavailable until the read is confirmed.</p>}
    {result.isError && <p className="fleet-change-warning" role="alert">The operation could not be {record ? 'refreshed; the displayed record may be out of date' : 'loaded'}. {result.error instanceof Error ? result.error.message : ''}</p>}
    {pendingStorageFailure && <p role="alert">The browser could not retain or clear the request warning. Check browser storage and inspect the authority before another action.</p>}
    {record && (['unavailable','invalid'].includes(launchPending) || ['unavailable','invalid'].includes(executionPending) || ['unavailable','invalid'].includes(externalPending)) && <p role="status">A browser request warning could not be verified. Request controls remain unavailable until storage is repaired or the warning is reviewed.</p>}
    {record && ([['plan-launch',launchPending,launchStatus,record.planLaunch,'plan launch'],['execution',executionPending,executionStatus,record.executionRequest,'execution'],['external-execution',externalPending,externalExecutionStatus,record.externalRemovalExecutionRequest,'reconciliation execution']] as const).map(([kind,state,status,observed,label]) =>
      (state === 'invalid' || (state === 'pending' && !observed)) ? <div key={kind}>
        <p role="status">{state === 'invalid' ? `The stored ${label} warning is invalid.` : `A ${label} request is retained as unconfirmed in this browser.`} Reopen the operation and inspect the authority and {kind === 'plan-launch' ? 'GitHub' : 'journal'} before another action.</p>
        <button type="button" disabled={status === 'pending' || result.isFetching} onClick={() => dismissTracked(kind,record)}>Clear local {label} warning…</button>
      </div> : null)}
    {record && result.dataUpdatedAt > 0 && <p>Last read from the authority: <time dateTime={new Date(result.dataUpdatedAt).toISOString()}>{new Date(result.dataUpdatedAt).toLocaleString()}</time>. Individual observations may be older.</p>}
    {record && <div>
      {record.progress && <p role="status"><strong>At this authority read:</strong> {record.progress.message}</p>}
      <p>Request record phase: <strong>{record.phase}</strong> · {record.action} · revision {record.revision}</p>
      {canReadTopologyDraft && record.action==='change' && record.targetId==='tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801' && <FleetTopologyDraft key={`${record.id}:${record.targetId}:${record.sourceCommit}`} binding={{operationId:record.id,targetId:record.targetId,sourceCommit:record.sourceCommit}} diagnosticAvailable={topologyDiagnosticAvailable} directoryAvailable={topologyDirectoryAvailable} revisionAvailable={topologyRevisionAvailable} revisionRequestAvailable={topologyRevisionRequestAvailable} canRequestRevision={canRequestTopologyRevision} canReadRequests={canReadTopologyRequests} canRequest={canRequestTopologyDraft && record.phase==='requested' && record.revision===1 && !record.planSelection} disabled={result.isFetching || result.isError || request.isPending || selectTarget.isPending || registerTarget.isPending} onPrepareChange={canRequest ? binding=>{request.reset();selectTarget.reset();registerTarget.reset();setTarget(binding.targetId);setAction('change');setSource('');setDraftHandoff({...binding,session:apiSessionVersion(),authority:apiAuthority()});sourceInput.current?.focus()} : undefined} />}
        {record.plan?.teardownOverlaySha256 && !record.executionRequest && !record.effectStart && <p role="status">Execution with this teardown source overlay is not yet qualified.</p>}
      {canChallenge && record.phase === 'planned' && record.lifecyclePlanReview && !record.lifecyclePlanReview.resources.some(row => row.change === 'unknown') && !record.approvalChallenge && <button type="button" disabled={(challengeForRecord && challengeRequest.isPending) || result.isError || result.isFetching} onClick={() => challengeRequest.mutate(record.id)}>{(challengeForRecord && challengeRequest.isPending) ? 'Requesting…' : localContainedPlanning ? 'Request local approval challenge' : 'Prepare approval handoff'}</button>}
      {localContainedPlanning && record.approvalChallenge && !record.effectStart && <p>This is disposable local review evidence only. It is not approval, does not identify or launch a protected GitHub run, and does not enable execution.</p>}
      {(challengeForRecord && challengeRequest.isError) && <p role="alert">The approval handoff could not be confirmed. Reopen the operation before retrying.</p>}
      {record.approvalChallenge && <div><h4>Approval handoff</h4><p>Challenge <code>{record.approvalChallenge.bindingSha256}</code> binds this plan and state to the selected account and backend. {record.effectStart ? 'This is the historical review binding for the recorded start.' : 'The challenge itself is not approval; state must be checked again before execution.'}</p>{!record.effectStart && !record.approvalDenial && !localContainedPlanning && !containedQualification && (stagingReview ? <p>When the existing enable variables allow it, use two separate <code>workflow_dispatch</code> runs of the <a href="https://github.com/antiartificial/norn-fleet/actions/workflows/work-staging-lifecycle-review.yml" target="_blank" rel="noreferrer">protected GitHub review</a> in <code>antiartificial/norn-fleet</code> (repository ID <code>1344250967</code>). Both runs must target protected main at the same SHA <code>{record.approvalChallenge.binding.sourceCommit}</code>; this client has not verified main. First, <code>norn-work-staging-fleet[bot]</code> (ID <code>343804920</code>) dispatches required lowercase hex64 <code>binding_sha256={record.approvalChallenge.bindingSha256}</code>, <code>decision=request</code>, and <code>request_run_id=0</code>. Require attempt 1, a successful <code>validate</code> job, matching bot actor and triggering_actor, and run name <code>lifecycle-review-request-0-{record.approvalChallenge.bindingSha256}</code>. Then <code>antiartificial</code> (ID <code>3674118</code>) must independently and manually dispatch the same workflow with the same digest, <code>decision=approve</code> or <code>deny</code>, and <code>request_run_id</code> set to the positive decimal bot request run ID. Require attempt 1, a successful <code>validate</code> job, matching human actor and triggering_actor, the same main SHA, and run name <code>lifecycle-review-&lt;decision&gt;-&lt;bot-request-run-id&gt;-{record.approvalChallenge.bindingSha256}</code>. Submit only the human decision run ID below; never submit the bot request run. This is not an environment approval and does not execute anything.</p> : <p>Work-staging review guidance is unavailable for this target or source revision. Confirm the appropriate protected review path.</p>)}
        {canReadContainedBotRequest && containedBotExpected && !record.effectStart && !record.approvalDenial && <div><h5>Review request</h5><p>Check whether the bot requested review for this local installation.</p><button type="button" disabled={(containedBotForRecord && containedBotStatus.isPending) || result.isFetching || result.isError} onClick={() => containedBotStatus.mutate(containedBotExpected)}>{containedBotForRecord && containedBotStatus.isPending ? 'Refreshing bot request…' : 'Refresh bot request status'}</button>{containedBotForRecord && containedBotStatus.isError && <p role="alert">The bot request could not be confirmed for this operation and challenge. No human decision is shown.</p>}{containedBotForRecord && containedBotStatus.isSuccess && <p role="status">Bot request run <code>{containedBotStatus.data.requestRunId}</code> was confirmed by the API for this operation and signed challenge. It is waiting for an independent human decision. A request is not approval and does not authorize execution.</p>}</div>}
        {canReadContainedStartHistory && containedHistoryExpected && <div><h5>Local start history</h5><p>Read independently verified historical start observations for this exact contained attempt.</p><button type="button" disabled={(containedHistoryForRecord && containedStartHistory.isPending) || result.isFetching || result.isError} onClick={() => containedStartHistory.mutate(containedHistoryExpected)}>{containedHistoryForRecord && containedStartHistory.isPending ? 'Checking local start history…' : 'Check local start history'}</button>{containedHistoryForRecord && containedStartHistory.isError && <p role="alert">Local start history could not be verified for this active reviewed operation. No start observation is shown.</p>}{containedHistoryForRecord && containedStartHistory.isSuccess && <p role="status">Historical-only independent observation: admission recorded{containedStartHistory.data.start ? ', start recorded' : ''}{containedStartHistory.data.observed ? ', post-start observation recorded' : ''}. This does not authorize apply, prove completion, establish workload readiness, or release a fence.</p>}</div>}
        {record.approvalReviewSelection && <p role="status">Review run <a href={`https://github.com/antiartificial/norn-fleet/actions/runs/${record.approvalReviewSelection.reviewRunId}`} target="_blank" rel="noreferrer">{record.approvalReviewSelection.reviewRunId}</a>: {record.approvalDenial ? `Denied at ${record.approvalDenial.evidence.observedAt}. Execution is blocked. Start a new operation for a revised plan.` : record.approvalReview ? `independently verified at ${record.approvalReview.observedAt}.${record.effectStart?.status === 'scope_verified' ? ' The reviewed scope was verified. Current workload health is unknown.' : record.effectStart ? ' The start outcome is unconfirmed.' : ' This does not authorize execution; fresh state verification is required.'}` : 'selected; independent verification is not yet recorded. Check the GitHub review and verifier.'}</p>}
        {canRequestExecution && record.phase === 'planned' && record.approvalReview && record.plan?.sourceManifestSha256 && !record.plan?.teardownOverlaySha256 && !record.executionRequest && !record.effectStart && <><button type="button" disabled={(executionStatus === 'pending') || (executionStatus === 'success') || (executionStatus === 'error') || executionPending !== 'clear' || externalPending !== 'clear' || result.isFetching || result.isError} onClick={() => startTracked('execution',record,() => executionRequest.mutate(record))}>{(executionStatus === 'pending') ? 'Requesting…' : 'Request execution'}</button><p>This queues a controller request for this reviewed plan. Fresh state checks, protected admission and fencing are still required before any effect.</p></>}
        {canRequestExecution && record.approvalReview && !record.plan?.sourceManifestSha256 && !record.executionRequest && !record.effectStart && <p role="status">This review lacks an initialized source manifest. Inspect any held fences before creating a new operation and approval.</p>}
        {(executionStatus === 'success') && !record.executionRequest && <p role="status">Execution request returned; waiting for authority readback. Reopen the operation if it does not appear.</p>}
        {(executionStatus === 'error') && !record.executionRequest && <p role="alert">The execution request could not be confirmed. Reopen the operation before retrying.</p>}
        {record.executionRequest && <p role="status">{record.executionRequest.status==='queued' ? 'Execution request queued; controller activity is unconfirmed. Any recorded check is historical.' : record.executionRequest.status==='withdrawn' ? `Execution request withdrawn at ${record.executionRequest.withdrawal?.withdrawnAt}${record.executionRequest.retiredClaim ? ` after retiring unreserved claim ${record.executionRequest.retiredClaim.attemptId}` : ' before claim'}. No effect was cancelled and no fence was released; create a new operation for another execution request.` : record.executionRequest.status==='review_superseded' ? 'The reviewed approval was replaced before this request was claimed. Create a new operation for the current review.' : record.effectStart ? 'The controller claimed execution; the start evidence is shown below.' : record.admissionObservation ? 'The controller claimed execution and backend admission was recorded. No effect start is recorded; inspect the admission and fence evidence before the next action.' : record.reservationObservation?.status === 'held' ? 'The controller claimed execution and the target reservation was observed held. Admission is not recorded; inspect the operation and journal before any retry.' : 'The controller claimed execution; dispatch is unconfirmed. Inspect the operation and journal before any retry.'}{!record.executionRequest.reviewCurrent && record.executionRequest.claim && ' The selected review has changed; the claim remains unconfirmed.'}{record.executionRequest.claim && <> Attempt <code>{record.executionRequest.claim.attemptId}</code>.</>}</p>}
        {canWithdrawExecution && ['queued','review_superseded'].includes(record.executionRequest?.status ?? '') && <><button type="button" disabled={(withdrawalForRecord && withdrawExecution.isPending) || result.isFetching || result.isError} onClick={()=>withdrawExecution.mutate(record)}>{(withdrawalForRecord && withdrawExecution.isPending) ? 'Withdrawing…' : 'Withdraw execution request'}</button><p>Withdrawal is accepted only before the controller claims this request. It does not stop an effect or release a fence.</p></>}
        {canRetireClaim && record.executionRequest?.status==='dispatch_unconfirmed' && record.executionRequest.claim && !record.reservationObservation && !record.admissionObservation && !record.executionDispatch && !record.effectStart && <><button type="button" disabled={(retirementForRecord && retireClaim.isPending) || result.isFetching || result.isError} onClick={()=>retireClaim.mutate(record)}>{(retirementForRecord && retireClaim.isPending) ? 'Retiring claim…' : 'Retire unreserved claim'}</button><p>The authority atomically checks for a reservation, admission, dispatch or start. A concurrent reservation can win. This does not stop an effect or release a fence.</p></>}
        {(retirementForRecord && retireClaim.isError) && record.executionRequest?.status!=='withdrawn' && <p role="alert">Claim retirement could not be confirmed. Reopen the operation and inspect its evidence.</p>}
        {(withdrawalForRecord && withdrawExecution.isError) && record.executionRequest?.status!=='withdrawn' && <p role="alert">Withdrawal could not be confirmed. The request may have been claimed; reopen the operation and inspect its evidence.</p>}
        {record.terminalDiagnostic && !record.scopedTerminalObservation && <p role="status">Terminal verification could not be confirmed at {record.terminalDiagnostic.recordedAt}. Check the verifier, credentials, state and provider evidence; reopen the operation. Do not repeat the effect based on this diagnostic.</p>}
        {record.executionReturned && !record.scopedTerminalObservation && <p role="status">The controller reported the effect returned at {record.executionReturned.recordedAt}. Infrastructure scope has not been independently verified, workload readiness has not been checked. This report does not release a fence.</p>}
        {record.executionDispatch && !record.effectStart && <p role="status">Dispatch prepared at {record.executionDispatch.recordedAt}; delivery and effect are unconfirmed. Inspect the executor and journal before any recovery. Do not resend.</p>}
        {record.executionRequest?.status === 'queued' && record.executionPreflight && <p role="status">Last controller check at {record.executionPreflight.recordedAt}: {({review_unconfirmed:'the reviewed approval could not be verified',broker_unavailable:'the admission listener could not be reached',containment_unavailable:'the verifier reported that continuous writer and credential-issuer containment is unavailable',containment_unconfirmed:'the controller could not confirm whether the containment implementation is available',isolation_unconfirmed:'executor identity and writer isolation could not be confirmed',load_balancer_vpc_unknown:'the verifier reported a load balancer VPC association was unknown or missing; inspect the reviewed plan and its source',load_balancer_vpc_protected:'the verifier reported a load balancer association with a protected VPC; inspect the reviewed plan and management scope',protected_scope_unconfirmed:'protected management resources could not be verified against the plan; inspect management-scope evidence and the plan\'s VPC and tag associations; the cause was not reported',executor_unavailable:'executor readiness could not be confirmed; check the executor listener and its readiness checks',executor_not_ready:'the executor reported it was not ready; check its runtime and containment readiness',source_unconfirmed:'the protected source could not be verified',state_unconfirmed:'the reviewed state could not be verified',authority_changed:'the authority or registered target could not be confirmed against the controller configuration, or changed during the check'})[record.executionPreflight.detail ?? record.executionPreflight.code]}. This is a historical observation; reopen the operation for current progress.</p>}
        {record.reservationObservation && !record.effectStart && <p>Review selection is locked while the target reservation exists or cannot be confirmed.</p>}
        {canSelectReview && stagingReview && !record.approvalDenial && !record.effectStart && !record.reservationObservation && <form onSubmit={event=>{event.preventDefault();const run=Number(reviewRun);const prior=record.approvalReviewSelection?.reviewRunId ?? 0;if(Number.isSafeInteger(run) && run>0 && run!==prior) reviewSelection.mutate({id:record.id,run,prior})}}><label>GitHub review run ID <input inputMode="numeric" pattern="[0-9]+" value={reviewRun} onChange={event=>setReviewDraft({key:reviewKey, value:event.currentTarget.value})} required /></label>{' '}<button type="submit" disabled={(reviewForRecord && reviewSelection.isPending) || result.isError || result.isFetching}>{(reviewForRecord && reviewSelection.isPending) ? 'Selecting…' : record.approvalReviewSelection ? 'Select replacement review' : 'Select review run'}</button><p>Selection queues read-only verification. A replacement names the current run and fences its late result.</p></form>}
        {(reviewForRecord && reviewSelection.isError) && <p role="alert">The review selection could not be confirmed. Reopen the operation before retrying.</p>}
      </div>}
      {record.planSelection && <p role="status">{localContainedPlanning ? <>Local run <code>{record.planSelection.planRunId}</code></> : <>Protected plan run <a href={`https://github.com/antiartificial/norn-fleet/actions/runs/${record.planSelection.planRunId}`} target="_blank" rel="noreferrer">{record.planSelection.planRunId}</a></>} selected at {record.planSelection.requestedAt}. {record.lifecyclePlanReview ? 'The review is recorded below.' : record.planVerification ? 'Verification status is shown below.' : 'Selection is recorded; verification has not been requested.'} {localContainedPlanning ? 'This irreversible selection records disposable local evidence only; it does not approve, execute, or identify a protected GitHub run.' : 'This does not approve or apply the plan.'}</p>}
      {canLaunchPlan && record.action !== 'reconcile_external_removal' && record.phase === 'requested' && !record.planSelection && !record.planLaunch && (manualStagingTarget ? <button type="button" disabled={(launchStatus === 'pending') || (launchStatus === 'success') || (launchStatus === 'error') || launchPending !== 'clear' || result.isError || result.isFetching} onClick={() => startTracked('plan-launch',record,() => planLaunch.mutate(record))}>{(launchStatus === 'pending') ? 'Requesting…' : 'Request plan launch'}</button> : <p>{planTarget.isFetching ? 'Checking the registered target for plan launch…' : 'Plan launch is unavailable until the work-staging target is confirmed.'}</p>)}
      {!localContainedPlanning && (canLaunchPlan || canSelectPlan) && record.action !== 'reconcile_external_removal' && record.phase === 'requested' && !record.planSelection && !record.planLaunch && !manualStagingTarget && !planTarget.isFetching && /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/.test(record.id) && /^tgt_[0-9a-f]{64}$/.test(record.targetId) && <button type="button" onClick={() => void planTarget.refetch()}>Recheck registered target</button>}
      {(launchStatus === 'success') && !record.planLaunch && <p role="status">Launch request returned; waiting for authority readback. Reopen the operation if it does not appear.</p>}
      {(launchStatus === 'error') && !record.planLaunch && <p role="alert">The plan launch request could not be confirmed. Reopen the operation before retrying.</p>}
      {record.planLaunch && <p role="status">{record.planLaunch.status === 'queued' ? 'Plan launch queued; waiting for the controller.' : record.planLaunch.status === 'dispatch_unconfirmed' ? 'Plan launch claimed; dispatch is unconfirmed. Check GitHub and the controller before starting another run.' : record.planLaunch.status === 'dispatch_reported' ? 'The launcher reported a GitHub run; independent verification is still required.' : 'A plan run has been selected; selection alone does not establish which dispatch created it.'}{record.planLaunch.report && <> Reported run <a href={`https://github.com/antiartificial/norn-fleet/actions/runs/${record.planLaunch.report.runId}`} target="_blank" rel="noreferrer">{record.planLaunch.report.runId}</a>.</>}{record.planLaunch.claim && <> Attempt <code>{record.planLaunch.claim.attemptId}</code>.</>}</p>}
      {record.planVerification?.diagnostic && <p role="status">At {record.planVerification.diagnostic.recordedAt}, {record.planVerification.diagnostic.code === 'plan_state_review_required' ? 'the verifier reported a state change requiring separate review, such as drift, an import, a resource move or a deposed instance. Full source and state verification did not complete. No plan review or approval was recorded; inspect the protected plan. This report does not authorize a state change.' : record.planVerification.diagnostic.code === 'plan_inputs_changed' ? 'the verifier reported that an input changed during plan verification. No plan review or approval was recorded. Inspect the operation, target, source and current state before preparing another plan.' : 'the verifier reported that the candidate has failed, unresolved or unsupported checks. Full source and state verification did not complete. Inspect the protected plan and create a new operation with a corrected plan; this is not approval.'}</p>}
      {record.planVerification && <p role="status">{record.planVerification.status === 'queued' ? 'Plan verification queued; waiting for the verifier.' : record.planVerification.status === 'retry_queued' ? 'Retry queued; the previous verification attempt is fenced.' : record.planVerification.status === 'review_recorded' ? 'Verified plan review recorded.' : record.planVerification.diagnostic ? 'No verified plan review was recorded.' : 'Verifier claimed the request; dispatch or review is unconfirmed. Reopen this operation and inspect the verifier before retrying.'}</p>}
      {canVerifyPlan && record.planSelection && !record.planVerification && record.phase === 'requested' && <button type="button" disabled={(verificationForRecord && planVerification.isPending) || result.isError || result.isFetching} onClick={() => planVerification.mutate(record.id)}>{(verificationForRecord && planVerification.isPending) ? 'Requesting…' : localContainedPlanning ? 'Request local plan verification' : 'Request plan verification'}</button>}
      {record.planVerification?.claim?.attemptId && <p>Verification attempt {record.planVerification.claim.generation}: <code>{record.planVerification.claim.attemptId}</code></p>}
      {canRetryPlan && record.planVerification?.status === 'dispatch_unconfirmed' && !record.planVerification.diagnostic && record.planVerification.claim?.attemptId && <button type="button" disabled={(retryForRecord && planRetry.isPending) || result.isError || result.isFetching} onClick={() => planRetry.mutate({id:record.id, attemptId:record.planVerification!.claim!.attemptId!})}>{(retryForRecord && planRetry.isPending) ? 'Requesting retry…' : 'Retry plan verification'}</button>}
      {(retryForRecord && planRetry.isError && !(record.planVerification?.status === 'retry_queued' && record.planVerification.retry?.previousAttemptId === planRetry.variables?.attemptId) && record.planVerification?.claimedRetry?.previousAttemptId !== planRetry.variables?.attemptId) && <p role="alert">The retry could not be confirmed. Reopen the operation before taking another action.</p>}
      {(verificationForRecord && planVerification.isError) && <p role="alert">The verification request could not be confirmed. Reopen the operation before retrying.</p>}
      {canSelectPlan && record.action !== 'reconcile_external_removal' && record.phase === 'requested' && !record.planSelection && <div>
        <h4>Prepare a plan</h4>
        {!localContainedPlanning && !record.planLaunch && launchPending === 'clear' && !(launchStatus === 'pending') && !(launchStatus === 'success') && !(launchStatus === 'error') && !result.isError && !result.isFetching && (planTarget.isFetching ? <p>Checking the registered target for plan guidance…</p> : manualStagingTarget && /^[0-9a-f]{40}$/.test(record.sourceCommit) && ['install','change','refresh','teardown'].includes(record.action) ? <p>No plan has been selected or dispatched by Norn. For this confirmed work-staging target, once the protected workflow is published and configured, open the <a href="https://github.com/antiartificial/norn-fleet/actions/workflows/plan.yml" target="_blank" rel="noreferrer">GitHub plan workflow</a>. Run it only if protected main currently points to source revision <code>{record.sourceCommit}</code>; this client has not verified main. Set <code>fleet_environment</code> to <code>staging/nyc3</code>, <code>lifecycle_operation_id</code> to <code>{record.id}</code>, and <code>lifecycle_action</code> to <code>{record.action}</code>. If main has moved, inspect the operation before creating a request for the intended revision.</p> : <p>Plan creation guidance is unavailable for this operation. Confirm its identity and target with the authority.</p>)}
        <p>{localContainedPlanning ? 'Enter a positive safe integer local run ID. Selection is irreversible for this operation, while all resulting evidence remains disposable and local; it does not launch, approve, or execute anything.' : <>{reportedRun ? 'Check that the reported run succeeded in GitHub. Its ID is filled in below.' : 'After the run succeeds, enter its run ID below.'} Selection is permanent for this operation. Request independent verification next.</>}</p>
        <form onSubmit={event => { event.preventDefault(); const id=Number(planRun); if (Number.isSafeInteger(id) && id>0) planSelection.mutate({id:record.id,runId:id}) }}><label>{localContainedPlanning ? 'Local run ID' : 'Protected plan run ID'} <input inputMode="numeric" pattern="[0-9]+" value={planRun} onChange={event => setPlanDraft({key:planKey, value:event.currentTarget.value})} required /></label>{' '}<button type="submit" disabled={(selectionForRecord && planSelection.isPending) || result.isError || result.isFetching}>{(selectionForRecord && planSelection.isPending) ? 'Recording…' : localContainedPlanning ? 'Select local plan run' : 'Select plan run'}</button><p>{localContainedPlanning ? 'This records disposable local evidence and cannot be changed for this operation. It does not dispatch, approve, enable execution, or identify a protected GitHub run.' : 'This fixes the run for this operation. It does not dispatch, approve, or apply it.'}</p></form>
      </div>}
      {(selectionForRecord && planSelection.isError) && <p role="alert">The selection could not be confirmed. Reopen the operation before retrying; a different run requires a new operation.</p>}
      {record.reservationObservation?.status === 'held' && <p role="status">Target fence observed held at {record.reservationObservation.observedAt} · generation {record.reservationObservation.fenceGeneration} · authority epoch {record.reservationObservation.authorityEpoch}. This check does not authorize an apply.</p>}
      {record.reservationObservation?.status === 'unconfirmed' && <p className="fleet-change-warning" role="status">The current target reservation could not be verified. Inspect the fence before any action.</p>}
      {stages.length > 0 && <div><h4>Requested stages</h4><ul>{stages.map(item => <li key={item.request.stage}><strong>{item.request.stage}</strong> · {item.status === 'queued' ? item.request.stage === 'admit' ? <>{item.waitObservation ? <>At {item.waitObservation.recordedAt}, the verifier {item.waitObservation.code === 'implementation_unavailable' ? 'reported the containment implementation unavailable' : 'could not confirm containment implementation availability'}. This is historical; current readiness is unconfirmed.</> : 'Queued; verifier and containment implementation availability are not confirmed by this record.'}</> : item.request.stage === 'refresh-inputs' ? (item.waitObservation ? `At ${item.waitObservation.recordedAt}, refresh input preparation was unavailable or could not be confirmed. Current readiness is unknown.` : 'Queued; refresh input preparation readiness is not confirmed.') : item.request.stage === 'plan' ? (item.waitObservation ? `At ${item.waitObservation.recordedAt}, ${item.waitObservation.code === 'broker_auth_rejected' ? 'the verifier broker rejected its credential' : item.waitObservation.code === 'broker_credential_unavailable' ? 'the verifier broker credential could not be read' : item.waitObservation.code === 'implementation_unavailable' ? 'plan inputs, a candidate, or an enabled planner were unavailable' : 'plan readiness could not be confirmed'}. This is historical; current readiness is unknown.` : 'Queued; waiting for the verifier and confirmed plan readiness.') : 'Queued; waiting for the verifier.' : item.status === 'evidence_recorded' ? (item.request.stage === 'refresh-inputs' ? 'The verifier reported private refresh inputs prepared. This historical report does not approve a plan or establish current state. Request plan preparation next. The verifier checks that a saved candidate or enabled planner is ready before dispatch.' : 'Stage evidence recorded.') : item.status === 'dispatch_unconfirmed' && item.progress && !item.observation ? `At ${item.progress.recordedAt}, the controller reported monitoring the broker request. ${item.progressRecent ? 'The heartbeat was recent when this record was read.' : 'Current controller activity is unconfirmed.'} Broker acceptance and plan completion remain unconfirmed.` : <>{diagnostics[item.observation?.code ?? ''] ?? ''} Dispatch or evidence is unconfirmed; inspect the operation and journal before any retry.</>}</li>)}</ul></div>}
      {offeredStages.length > 0 && <div><h4>Preparation controls</h4><p>These requests queue a verifier check. They do not approve or apply a plan. Admission requires the independent owner signature and protected GitHub review.</p>{offeredStages.map(item => <button key={item.stage} type="button" disabled={(stageForRecord && stageRequest.isPending) || result.isError || result.isFetching} onClick={() => stageRequest.mutate({id:record.id,stage:item.stage})}>{item.label}</button>)}</div>}
      {(stageForRecord && stageRequest.isError && !stages.some(item=>item.request.stage===stageRequest.variables?.stage)) && <p role="alert">The stage request could not be confirmed. Refresh this operation and inspect its stage and evidence before retrying.</p>}
      {record.interruptionInspection && <p role="status">Interruption inspection <code>{record.interruptionInspection.request.attemptId}</code>: {record.interruptionInspection.status==='queued' ? 'queued; waiting for the inspector.' : record.interruptionInspection.status==='observed' ? 'historical observation recorded.' : record.interruptionInspection.status==='inspection_failed' ? 'inspection failed; review the inspector and request a replacement.' : record.interruptionInspection.status==='publication_unconfirmed' ? 'publication is unconfirmed; reopen before requesting a replacement.' : 'claimed; observation is unconfirmed.'}</p>}
      {record.interruptionObservation && <div><p>At {record.interruptionObservation.evidence.observedAt}, the inspector observed {record.interruptionObservation.evidence.authorityStartObserved ? 'an authority start' : 'no authority start'} and {record.interruptionObservation.evidence.journalStartObserved ? 'a journal start' : 'no journal start'}. State: {record.interruptionObservation.evidence.stateRelation.replaceAll('_',' ')}; records {interruptionConflict(record.interruptionObservation.evidence) ? 'conflict: terminal recorded without a journal start' : record.interruptionObservation.evidence.observationsConsistent ? 'were consistent' : 'conflicted'} at that observation.</p><p>Next inspection: {interruptionNext(record.interruptionObservation.evidence)}. This historical observation does not authorize a retry or release either fence, and does not establish provider absence.</p></div>}
      {canInspectInterruption && record.action==='reconcile_external_removal' && record.admissionObservation && record.reservationObservation?.status==='held' && record.interruptionInspection?.status!=='queued' && <button type="button" disabled={(interruptionForRecord && interruptionRequest.isPending) || result.isError || result.isFetching} onClick={()=>{const prior=record.interruptionInspection?.request.attemptId??'';const intent=durableIntent(`${apiAuthority()}:fleet-interruption-inspection:${record.id}`,{prior});interruptionRequest.mutate({id:record.id,prior,intent})}}>{(interruptionForRecord && interruptionRequest.isPending)?'Requesting inspection…':record.interruptionInspection?'Request another interruption inspection':'Inspect interrupted reconciliation'}</button>}
      {(interruptionForRecord && interruptionRequest.isError && record.interruptionInspection?.request.attemptId!==interruptionRequest.variables?.intent.key.replace(/^norn-web-/,'')) && <p role="alert">The interruption inspection request could not be confirmed. Reopen the operation; retrying the same request keeps its attempt ID.</p>}
      {record.lifecycleInterruptionInspection && <p role="status">Lifecycle interruption inspection <code>{record.lifecycleInterruptionInspection.request.attemptId}</code>: {record.lifecycleInterruptionInspection.status==='queued' ? 'queued; waiting for the inspector.' : record.lifecycleInterruptionInspection.status==='observed' ? 'historical observation recorded.' : record.lifecycleInterruptionInspection.status==='inspection_failed' ? 'inspection failed; review the inspector and request a replacement.' : record.lifecycleInterruptionInspection.status==='publication_unconfirmed' ? 'publication is unconfirmed; reopen before requesting a replacement.' : 'claimed; observation is unconfirmed.'}</p>}
      {record.lifecycleInterruptionObservation && <div><p>At {record.lifecycleInterruptionObservation.evidence.observedAt}, the inspector observed {record.lifecycleInterruptionObservation.evidence.authorityStartObserved ? 'an authority start' : 'no authority start'} and {record.lifecycleInterruptionObservation.evidence.journalStartObserved ? 'a journal start' : 'no journal start'}. State: {record.lifecycleInterruptionObservation.evidence.stateRelation.replaceAll('_',' ')}; records {interruptionConflict(record.lifecycleInterruptionObservation.evidence) ? 'conflict: terminal recorded without a journal start' : record.lifecycleInterruptionObservation.evidence.observationsConsistent ? 'were consistent' : 'conflicted'} at that observation.</p><p>Next inspection: {interruptionNext(record.lifecycleInterruptionObservation.evidence)}. This historical observation does not authorize a retry or release either fence. Workload readiness was not checked.</p></div>}
      {canInspectLifecycleInterruption && record.action!=='reconcile_external_removal' && record.admissionObservation && record.reservationObservation?.status==='held' && record.lifecycleInterruptionInspection?.status!=='queued' && <button type="button" disabled={(lifecycleInterruptionForRecord && lifecycleInterruptionRequest.isPending) || result.isError || result.isFetching} onClick={()=>{const prior=record.lifecycleInterruptionInspection?.request.attemptId??'';const intent=durableIntent(`${apiAuthority()}:fleet-lifecycle-interruption-inspection:${record.id}`,{prior});lifecycleInterruptionRequest.mutate({id:record.id,prior,intent})}}>{(lifecycleInterruptionForRecord && lifecycleInterruptionRequest.isPending)?'Requesting inspection…':record.lifecycleInterruptionInspection?'Request another interruption inspection':'Inspect interrupted lifecycle operation'}</button>}
      {(lifecycleInterruptionForRecord && lifecycleInterruptionRequest.isError && record.lifecycleInterruptionInspection?.request.attemptId!==lifecycleInterruptionRequest.variables?.intent.key.replace(/^norn-web-/,'')) && <p role="alert">The lifecycle interruption inspection request could not be confirmed. Reopen the operation; retrying the same request keeps its attempt ID.</p>}
      {record.inspection && <p role="status">Inspection attempt <code>{record.inspection.request.attemptId}</code>: {record.inspection.status === 'queued' ? 'queued; waiting for the inspector.' : record.inspection.status === 'observed' ? 'observation recorded.' : record.inspection.status === 'inspection_failed' ? 'inspection failed; check the inspector and request a replacement.' : record.inspection.status === 'publication_unconfirmed' ? 'publication could not be confirmed; inspect the attempt before requesting a replacement.' : 'claimed; the outcome is unconfirmed. Reopen this operation or request a replacement inspection.'}</p>}
      {canInspect && record.backendObservation && record.reservationObservation?.status === 'held' && record.inspection?.status !== 'queued' && <button type="button" disabled={(inspectionForRecord && inspectionRequest.isPending) || result.isError || result.isFetching} onClick={() => { const prior = record.inspection?.request.attemptId ?? ''; const intent = durableIntent(`${apiAuthority()}:fleet-inspection:${record.id}`, { prior }); inspectionRequest.mutate({id:record.id, prior, intent}) }}>{(inspectionForRecord && inspectionRequest.isPending) ? 'Requesting inspection…' : record.inspection ? 'Request another inspection' : 'Request release preflight'}</button>}
      {(inspectionForRecord && inspectionRequest.isError && record.inspection?.request.attemptId!==inspectionRequest.variables?.intent.key.replace(/^norn-web-/,'')) && <p role="alert">The inspection request could not be confirmed. Reopen the operation; retrying the same request keeps its attempt ID.</p>}
      {record.effectStart?.status === 'outcome_unknown' && <p className="fleet-change-warning" role="status"><strong>Start recorded; effect outcome unknown.</strong> Inspect the journal, fence, provider and state evidence before any retry.</p>}
      {record.effectStart?.status === 'scope_verified' && <p role="status"><strong>Reviewed state and provider scope verified at the terminal observation; current state may have changed.</strong> {record.workloadObservation
        ? <>The application answered a verified request at <time dateTime={record.workloadObservation.observedAt}>{record.workloadObservation.observedAt}</time>. Current health is unknown. Both fences require separate release.</>
        : <>Workload readiness has not been checked. This observation does not release either fence.</>}</p>}
      {record.effectStart?.status === 'poststate_verified' && <p role="status"><strong>Post-state and provider absence verified at the terminal observation; current state may have changed.</strong> {record.terminalObservation?.contractReport ? 'The terminal verifier reported the Fleet contract check passed for the reviewed plan and post-state.' : 'This receipt does not record whether the Fleet contract check was verified.'} It does not release the fence or prove protected destroy.</p>}
      <dl><div><dt>Operation</dt><dd><code>{record.id}</code></dd></div><div><dt>Target</dt><dd><code>{record.targetId}</code></dd></div><div><dt>Source revision</dt><dd><code>{record.sourceCommit}</code></dd></div>
        {record.plan && <><div><dt>Plan digest</dt><dd><code>{record.plan.digest}</code></dd></div>{record.plan.teardownOverlaySha256 && <div><dt>Teardown source overlay</dt><dd><code>{record.plan.teardownOverlaySha256}</code> · Execution is not yet qualified.</dd></div>}{record.plan.sourceManifestSha256 && <div><dt>Initialized source manifest</dt><dd><code>{record.plan.sourceManifestSha256}</code> · Execution binding requires separate verification.</dd></div>}<div><dt>Provider account</dt><dd>{record.plan.account}</dd></div><div><dt>State</dt><dd>{record.plan.state.absent ? 'No prior state object' : <>{record.plan.state.lineage} · serial {record.plan.state.serial} · version {record.plan.state.backendVersion}</>}</dd></div></>}
        {record.approvalSha256 && <div><dt>Approval</dt><dd><code>{record.approvalSha256}</code> · expires {record.approvalExpiresAt || 'time unavailable'}</dd></div>}
        {record.attemptId && <div><dt>Attempt</dt><dd><code>{record.attemptId}</code></dd></div>}
        {record.evidenceSha256 && <div><dt>Terminal evidence</dt><dd><code>{record.evidenceSha256}</code></dd></div>}
        {record.effectStart && <div><dt>Start recorded</dt><dd>{record.effectStart.recordedAt} · fence generation {record.effectStart.fenceGeneration} · authority epoch {record.effectStart.authorityEpoch}</dd></div>}
        {record.terminalObservation && <><div><dt>Post-state</dt><dd>{record.terminalObservation.postLineage} · serial {record.terminalObservation.postSerial} · version {record.terminalObservation.postBackendVersionId}</dd></div><div><dt>Terminal evidence</dt><dd><code>{record.terminalObservation.terminalEvidenceSha256}</code></dd></div>{record.terminalObservation.postVersion !== undefined && <><div><dt>State format version</dt><dd>{record.terminalObservation.postVersion}</dd></div><div><dt>Provider absence observation digests</dt><dd><code>{record.terminalObservation.firstProviderZeroSha256}</code><br /><code>{record.terminalObservation.secondProviderZeroSha256}</code></dd></div></>}</>}
        {record.terminalObservation && record.terminalObservation.postVersion === undefined && <div><dt>Recovery evidence</dt><dd>State format and provider observation digests are unavailable; the locked recovery read requires a newer authority.</dd></div>}
        {record.scopedTerminalObservation && <><div><dt>Verified post-state</dt><dd>{record.scopedTerminalObservation.postLineage} · serial {record.scopedTerminalObservation.postSerial} · version {record.scopedTerminalObservation.postBackendVersionId}</dd></div><div><dt>Terminal evidence</dt><dd><code>{record.scopedTerminalObservation.terminalEvidenceSha256}</code></dd></div></>}
        {record.backendObservation && <div><dt>Backend journal</dt><dd>Recorded {record.backendObservation.journalCompletedAt}. Fence held when observed {record.backendObservation.recordedAt} · generation {record.backendObservation.writerGeneration}. This is not a current fence status.</dd></div>}
        {record.releasePreflightObservation && <div><dt>Release preflight</dt><dd>Observed {record.releasePreflightObservation.observedAt} · recorded {record.releasePreflightObservation.recordedAt} · attempt <code>{record.releasePreflightObservation.attemptId}</code>. The inspector reported the executor isolated, the selected writer key and native lock absent, and both fences held. {record.releasePreflightObservation.visibleWritableKeyCount !== undefined && <> The account census found {record.releasePreflightObservation.visibleWritableKeyCount} visible write-capable key(s).</>} Credential issuance, in-flight writes and current conditions remain unconfirmed; this does not authorize release.</dd></div>}
        {record.handoffObservation && <div><dt>Handoff intent</dt><dd>Observed {record.handoffObservation.observedAt} · recorded {record.handoffObservation.recordedAt} · attempt <code>{record.handoffObservation.handoffAttemptId}</code>. The inspector reported the backend fence held during the observation. Current conditions are unconfirmed; this does not release a fence or authorize an effect. Inspect the current fences and journal before recovery.</dd></div>}
      </dl>
      {record.planReview && <div>
        <h4>Reviewed resources</h4>
        <p>These resources were reported externally absent; the plan removes their state entries.</p>
        <ul>{record.planReview.resources.map(resource => <li key={resource.address}><code>{resource.address}</code> · {resource.type} · {resource.id}</li>)}</ul>
        <h4>Database scope</h4>
        {record.planReview.databaseAddresses.length === 0 ? <p>No database resources in this review.</p> : <ul>{record.planReview.databaseAddresses.map(address => <li key={address}><code>{address}</code></li>)}</ul>}
        {record.planReview.outputs.length > 0 && <><h4>Output changes</h4><ul>{record.planReview.outputs.map(output => <li key={output.name}><code>{output.name}</code>: {output.sensitive ? 'Sensitive values redacted' : <><code>{output.beforeJson}</code> → <code>{output.afterJson}</code></>}</li>)}</ul></>}
      </div>}
      {record.lifecyclePlanReview && <div>
        <h4>Lifecycle plan review</h4>
        <p>{record.lifecyclePlanReview.outcome === 'no_changes' ? 'The verified plan reports no changes.' : record.lifecyclePlanReview.outcome === 'unknown' ? 'The plan contains unknown details; inspect them before approval.' : 'The plan contains the changes below.'}</p>
        <p>Selected topology fields are shown below; review the protected plan for the complete provider diff.</p>
        {record.lifecyclePlanReview.resources.length > 0 && <ul>{record.lifecyclePlanReview.resources.map(resource => <li key={resource.address}><code>{resource.address}</code> · {resource.type} · {resource.change}{resource.beforeId ? <> · before {resource.beforeId}</> : null}{resource.afterId ? <> · after {resource.afterId}</> : ['create','replace'].includes(resource.change) ? ' · after identity unknown' : null}{!!resource.topologyDetails?.length && <ul>{resource.topologyDetails.map(detail => <li key={detail.field}><code>{detail.field}</code>: <code>{detail.beforeJson}</code> → <code>{detail.afterUnknown ? 'unknown until execution' : detail.afterJson}</code></li>)}</ul>}</li>)}</ul>}
        <h4>Database scope</h4>{record.lifecyclePlanReview.databaseAddresses.length === 0 ? <p>No database resources in this review.</p> : <ul>{record.lifecyclePlanReview.databaseAddresses.map(address => <li key={address}><code>{address}</code></li>)}</ul>}
        {record.lifecyclePlanReview.outputs.length > 0 && <><h4>Output changes</h4><ul>{record.lifecyclePlanReview.outputs.map(output => <li key={output.name}><code>{output.name}</code>: {output.sensitive ? 'Sensitive values redacted' : <><code>{output.beforeJson}</code> → <code>{output.afterUnknown ? 'unknown until execution' : output.afterJson}</code></>}{output.sensitive && output.afterUnknown ? ' · after value unknown' : null}</li>)}</ul></>}
      </div>}
      {record.approvalObservation && <p role="status">Independent human decision run observed {record.approvalObservation.recordedAt}; this observation is valid until {record.approvalObservation.expiresAt}. {record.approvalObservation.expired ? 'This observation has expired.' : 'Fresh protected checks are required before any new effect.'} <a href={record.approvalObservation.githubRunUrl} target="_blank" rel="noreferrer">Open GitHub decision run</a></p>}
      {record.approvalRequest && <div><h4>Approval request</h4><p>Recorded {record.approvalRequest.recordedAt}. {record.approvalObservation || record.admissionObservation ? 'Fresh verification is required before any new effect.' : 'No admission observation is recorded here. An explicit independent human decision run from the two-dispatch protected workflow is required before admission; the bot request run is never approval. If admission was attempted, inspect the backend journal before retrying.'}</p><dl><div><dt>Review binding</dt><dd><code>{record.approvalRequest.approvalBindingSHA256}</code></dd></div><div><dt>Executor</dt><dd>{record.approvalRequest.binding.hostId} · {record.approvalRequest.binding.invocationId}</dd></div><div><dt>Spaces writer key ID digest</dt><dd>{record.approvalRequest.binding.spacesWriterKeySHA256 ? <code>{record.approvalRequest.binding.spacesWriterKeySHA256}</code> : 'Not recorded; create a new reconciliation operation to prepare a new approval.'}</dd></div><div><dt>Initialized source manifest digest</dt><dd>{record.approvalRequest.binding.sourceManifestSHA256 ? <code>{record.approvalRequest.binding.sourceManifestSHA256}</code> : 'Not recorded; inspect any held fences before creating a new reconciliation operation and approval.'}</dd></div></dl></div>}
      {record.approvalRequest && <p>Independent writer and credential-issuer containment is required for admission and throughout execution. This record does not establish current containment readiness.</p>}
      {record.approvalRequest?.binding.spacesWriterKeySHA256 && record.approvalRequest?.binding.sourceManifestSHA256 && !record.admissionObservation && !record.approvalObservation && (stagingExternalReview ? <p>When the existing enable variables allow it, use two separate <code>workflow_dispatch</code> runs of the <a href="https://github.com/antiartificial/norn-fleet/actions/workflows/work-staging-external-removal-review.yml" target="_blank" rel="noreferrer">protected external-removal review</a> in <code>antiartificial/norn-fleet</code> (repository ID <code>1344250967</code>). Both runs must target protected main at the same SHA <code>{record.sourceCommit}</code>; this client has not verified main. First, <code>norn-work-staging-fleet[bot]</code> (ID <code>343804920</code>) dispatches required lowercase hex64 <code>binding_sha256={record.approvalRequest.approvalBindingSHA256}</code>, <code>decision=request</code>, and <code>request_run_id=0</code>. Require attempt 1, a successful <code>validate</code> job, matching bot actor and triggering_actor, and run name <code>external-removal-review-request-0-{record.approvalRequest.approvalBindingSHA256}</code>. Then <code>antiartificial</code> (ID <code>3674118</code>) must independently and manually dispatch the same workflow with the same digest, <code>decision=approve</code> or <code>deny</code>, and <code>request_run_id</code> set to the positive decimal bot request run ID. Require attempt 1, a successful <code>validate</code> job, matching human actor and triggering_actor, the same main SHA, and run name <code>external-removal-review-&lt;decision&gt;-&lt;bot-request-run-id&gt;-{record.approvalRequest.approvalBindingSHA256}</code>. Submit only the human decision run ID to Norn as the review ID; never submit the bot request run. This is not an environment approval and does not execute anything.</p> : <p>Work-staging reconciliation review guidance is unavailable for this target or source revision. Confirm the appropriate protected review path.</p>)}
      {record.admissionObservation && <p role="status">Backend admission recorded {record.admissionObservation.journalAdmittedAt} · generation {record.admissionObservation.writerGeneration} · {record.admissionObservation.expired ? 'admission expired' : `expires ${record.admissionObservation.journalExpiresAt}`}. Fence {record.admissionObservation.backendFenceHeldAtObservation ? 'was held' : 'was not confirmed held'} when observed {record.admissionObservation.observedAt}; current fence state is not established by this record.</p>}
      {canRequestExternalExecution && record.action === 'reconcile_external_removal' && record.phase === 'planned' && record.approvalRequest?.binding.sourceManifestSHA256 && record.admissionObservation && !record.admissionObservation.expired && record.admissionObservation.backendFenceHeldAtObservation && record.reservationObservation?.status === 'held' && !record.externalRemovalExecutionRequest && !record.effectStart && <><button type="button" disabled={(externalExecutionStatus === 'pending') || (externalExecutionStatus === 'success') || (externalExecutionStatus === 'error') || executionPending !== 'clear' || externalPending !== 'clear' || result.isFetching || result.isError} onClick={() => startTracked('external-execution',record,() => externalExecutionRequest.mutate(record))}>{(externalExecutionStatus === 'pending') ? 'Recording…' : 'Record reconciliation execution request'}</button><p>This records a request only. A separately configured verifier must prepare dispatch; protected checks and executor isolation remain required.</p></>}
      {(externalExecutionStatus === 'error') && !record.externalRemovalExecutionRequest && <p role="alert">The request could not be confirmed. Reopen the operation before taking another action.</p>}
      {record.externalRemovalExecutionWithdrawal && <p role="status">Reconciliation execution request withdrawn at {record.externalRemovalExecutionWithdrawal.withdrawnAt} before dispatch and start. Withdrawal does not release fences; inspect their current status and recover separately.</p>}
      {canWithdrawExternalExecution && record.externalRemovalExecutionRequest && !record.externalRemovalExecutionWithdrawal && !record.externalRemovalExecutionDispatch && !record.effectStart && <><button type="button" disabled={(externalWithdrawalForRecord && withdrawExternalExecution.isPending) || result.isFetching || result.isError} onClick={()=>withdrawExternalExecution.mutate(record)}>{externalWithdrawalForRecord && withdrawExternalExecution.isPending ? 'Withdrawing…' : 'Withdraw reconciliation request'}</button><p>Withdrawal does not release fences. A dispatch or start that wins the race cannot be withdrawn.</p></>}
      {externalWithdrawalForRecord && withdrawExternalExecution.isError && !record.externalRemovalExecutionWithdrawal && <p role="alert">Withdrawal could not be confirmed. Dispatch or start may exist; reopen the operation and inspect both fences.</p>}
      {record.externalRemovalExecutionRequest && !record.externalRemovalExecutionWithdrawal && !record.externalRemovalExecutionDispatch && <p role="status">Reconciliation execution requested at {record.externalRemovalExecutionRequest.requestedAt}. No dispatch is recorded; {record.externalRemovalExecutionPreflight ? 'the latest controller observation is shown below.' : 'a separately configured verifier is required.'}</p>}
      {record.externalRemovalExecutionPreflight && !record.externalRemovalExecutionWithdrawal && !record.externalRemovalExecutionDispatch && <p role="status">At {record.externalRemovalExecutionPreflight.recordedAt}, the controller reported {({authority_unconfirmed:'the operation or reservation could not be confirmed',admission_expired:'the backend admission had expired',containment_unavailable:'the writer and credential-issuer containment implementation was unavailable',containment_unconfirmed:'writer and credential-issuer containment could not be confirmed',executor_unavailable:'executor readiness could not be confirmed; check the executor listener and its readiness checks',executor_not_ready:'the executor reported it was not ready; check its runtime and containment readiness'})[record.externalRemovalExecutionPreflight.code]}. This is a historical observation; current readiness remains unconfirmed.</p>}
      {record.externalRemovalExecutionDispatch && !record.effectStart && <p role="status">Reconciliation dispatch recorded at {record.externalRemovalExecutionDispatch.recordedAt}; delivery and effect remain unconfirmed. Inspect the executor and journal before recovery. Do not resend.</p>}
      {record.phase === 'requested' && <p>A request is recorded. No plan or provider effect is implied.</p>}
      {record.phase === 'planned' && !record.effectStart && !record.approvalObservation && !record.approvalRequest && !record.approvalChallenge && <p>Plan recorded. Approval has not been recorded.</p>}
      {record.phase === 'uncertain' && <p role="status">Inspect the attempt, fence, provider and state evidence before any retry.</p>}
    </div>}
  </section>
}
