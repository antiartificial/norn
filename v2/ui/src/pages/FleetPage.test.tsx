import { describe, expect, it } from 'vitest'
import type { CapabilitiesResponse } from '../types/index.ts'
import { fleetLifecycleAccess } from './FleetPage.tsx'

const operationPath = '/api/v1/fleet/lifecycle/operations/{operationID}'
const directoryPath = '/api/v1/fleet/lifecycle/operations'
const botPath = '/api/v1/fleet/lifecycle/contained/operations/{operationID}/bot-request'

function capabilities({
  authority = 'full',
  mode = authority === 'fleet-only' ? 'local-review' : 'normal',
  authenticated = true,
  advertisedScopes = ['api:read'],
  principalScopes = advertisedScopes,
  operation = operationPath,
  directory = directoryPath,
  bot = botPath,
}: {
  mode?: string
  authority?: string
  authenticated?: boolean
  advertisedScopes?: string[]
  principalScopes?: string[]
  operation?: string
  directory?: string
  bot?: string
} = {}): CapabilitiesResponse {
  return {
    protocolVersion: 1,
    serverVersion: 'test',
    authority, mode,
    features: ['fleet-lifecycle-read-v1', 'fleet-lifecycle-directory-v1', 'fleet-lifecycle-contained-bot-request-v1'],
    endpoints: {
      fleetLifecycleOperation: operation,
      fleetLifecycleDirectory: directory,
      fleetLifecycleContainedBotRequest: bot,
    },
    auth: {
      scopes: advertisedScopes,
      principal: { authenticated, subject: 'operator', scopes: principalScopes },
    },
  }
}

function containedPlanningCapabilities(): CapabilitiesResponse {
  const value = capabilities({ authority: 'fleet-only', advertisedScopes: ['api:read', 'platform:operate'], principalScopes: ['api:read', 'platform:operate'] })
  value.features.push('fleet-lifecycle-contained-planning-v1', 'fleet-lifecycle-plan-selection-v1', 'fleet-lifecycle-plan-verification-v1', 'fleet-lifecycle-approval-challenge-v1')
  value.endpoints = {
    ...value.endpoints,
    fleetLifecyclePlanSelection: `${operationPath}/plan-selection`,
    fleetLifecyclePlanVerification: `${operationPath}/plan-verification`,
    fleetLifecycleApprovalChallenge: `${operationPath}/approval-challenge`,
  }
  return value
}

describe('fleet lifecycle capability authorization', () => {
  it.each([
    { name: 'unauthenticated principal', value: capabilities({ authenticated: false }), allowed: false },
    { name: 'principal scope missing from advertisement', value: capabilities({ advertisedScopes: [], principalScopes: ['api:read'] }), allowed: false },
    { name: 'advertised scope missing from principal', value: capabilities({ advertisedScopes: ['api:read'], principalScopes: [] }), allowed: false },
    { name: 'mismatched operation route', value: capabilities({ operation: '/unexpected' }), allowed: false },
    { name: 'reader principal', value: capabilities(), allowed: true },
    { name: 'ordinary admin principal', value: capabilities({ advertisedScopes: ['admin'], principalScopes: ['admin'] }), allowed: true },
  ])('requires authenticated matching scope and the exact read route: $name', ({ value, allowed }) => {
    expect(fleetLifecycleAccess(value).lifecycleRead).toBe(allowed)
  })

  it.each([
    { name: 'unrecognized Fleet mode', value: capabilities({ authority: 'fleet-only', mode: 'unknown' }), allowed: false },
    { name: 'normal Fleet reader', value: capabilities({ authority: 'fleet-only', mode: 'normal-fleet' }), allowed: true },
    { name: 'ordinary reader', value: capabilities(), allowed: true },
    { name: 'ordinary admin', value: capabilities({ advertisedScopes: ['admin'], principalScopes: ['admin'] }), allowed: true },
    { name: 'mismatched directory route', value: capabilities({ directory: '/unexpected' }), allowed: false },
    { name: 'contained reader without operator permission', value: capabilities({ authority: 'fleet-only' }), allowed: false },
    { name: 'contained operator', value: capabilities({ authority: 'fleet-only', advertisedScopes: ['api:read', 'platform:operate'], principalScopes: ['api:read', 'platform:operate'] }), allowed: true },
    { name: 'contained admin without operator permission', value: capabilities({ authority: 'fleet-only', advertisedScopes: ['admin'], principalScopes: ['admin'] }), allowed: false },
  ])('authorizes lifecycle directory access according to the served router: $name', ({ value, allowed }) => {
    expect(fleetLifecycleAccess(value).lifecycleDirectory).toBe(allowed)
  })

  it.each([
    { name: 'normal Fleet operator', value: capabilities({ authority: 'fleet-only', mode: 'normal-fleet', advertisedScopes: ['api:read','platform:operate'] }), allowed: false },
    { name: 'reader only', value: capabilities(), allowed: false },
    { name: 'admin only', value: capabilities({ advertisedScopes: ['admin'], principalScopes: ['admin'] }), allowed: false },
    { name: 'operator without read permission', value: capabilities({ advertisedScopes: ['platform:operate'], principalScopes: ['platform:operate'] }), allowed: false },
    { name: 'operator scopes missing from advertisement', value: capabilities({ advertisedScopes: ['api:read'], principalScopes: ['api:read', 'platform:operate'] }), allowed: false },
    { name: 'ordinary authority with operator scopes', value: capabilities({ advertisedScopes: ['api:read', 'platform:operate'], principalScopes: ['api:read', 'platform:operate'] }), allowed: false },
    { name: 'mismatched bot route', value: capabilities({ authority: 'fleet-only', advertisedScopes: ['api:read', 'platform:operate'], bot: '/unexpected' }), allowed: false },
    { name: 'contained operator', value: capabilities({ authority: 'fleet-only', advertisedScopes: ['api:read', 'platform:operate'], principalScopes: ['api:read', 'platform:operate'] }), allowed: true },
  ])('requires contained operator permissions and the exact bot status route: $name', ({ value, allowed }) => {
    expect(fleetLifecycleAccess(value).containedBotRead).toBe(allowed)
  })

  it('requires the contained feature, every exact standard route, and the authenticated managed operator', () => {
    const allowed = containedPlanningCapabilities()
    expect(fleetLifecycleAccess(allowed).containedPlanning).toBe(true)

    for (const feature of ['fleet-lifecycle-contained-planning-v1', 'fleet-lifecycle-plan-selection-v1', 'fleet-lifecycle-plan-verification-v1', 'fleet-lifecycle-approval-challenge-v1']) {
      expect(fleetLifecycleAccess({ ...allowed, features: allowed.features.filter(value => value !== feature) }).containedPlanning).toBe(false)
    }
    for (const endpoint of ['fleetLifecyclePlanSelection', 'fleetLifecyclePlanVerification', 'fleetLifecycleApprovalChallenge']) {
      expect(fleetLifecycleAccess({ ...allowed, endpoints: { ...allowed.endpoints, [endpoint]: '/unexpected' } }).containedPlanning).toBe(false)
    }
    expect(fleetLifecycleAccess({ ...allowed, mode: 'normal-fleet' }).containedPlanning).toBe(false)
    expect(fleetLifecycleAccess({ ...allowed, auth: { scopes: ["api:read", "platform:operate"], principal: { ...allowed.auth?.principal, authenticated: false, subject: 'operator', scopes: ['api:read', 'platform:operate'] } } }).containedPlanning).toBe(false)
    expect(fleetLifecycleAccess({ ...allowed, auth: { scopes: ["api:read", "platform:operate"], principal: { ...allowed.auth?.principal, authenticated: true, subject: ' ', scopes: ['api:read', 'platform:operate'] } } }).containedPlanning).toBe(false)
    expect(fleetLifecycleAccess({ ...allowed, auth: { scopes: ['api:read'], principal: { authenticated: true, subject: 'operator', scopes: ['api:read', 'platform:operate'] } } }).containedPlanning).toBe(false)
  })
})
