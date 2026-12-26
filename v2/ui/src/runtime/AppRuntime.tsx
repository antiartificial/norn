import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { ApiError, apiAuthority, apiFetch, apiSessionVersion, clearMemoryAccessToken, hasMemoryAccessToken, setMemoryAccessToken } from '../lib/api.ts'
import { supportsReleasePipeline } from '../lib/capabilities.ts'
import { clearDurableIntent, durableIntent } from '../lib/durableIntent.ts'
import { pollIngressOperation, validateIngressAcceptance } from '../lib/ingressOperation.ts'
import { appGroups } from '../lib/format.ts'
import { applyDurableOperationSnapshot, useDeployProgress } from '../hooks/useDeployProgress.ts'
import { useHubEvents } from '../hooks/useHubEvents.ts'
import { DeployPanel } from '../components/DeployPanel.tsx'
import { ScaleModal } from '../components/ScaleModal.tsx'
import { useToast } from '../components/ui/index.ts'
import type { AccessPattern, AccessPatternResponse, AppStatus, CapabilitiesResponse, Operation, ServiceManifest, VersionResponse } from '../types/index.ts'
import type { HubEvent } from '../types/ws.ts'

export type AppAction = 'preflight' | 'deploy' | 'restart'

export interface ActivityEntry { id: number; event: HubEvent; capturedAt: string }
interface AppActionAcceptance { sagaId?: string; operationId?: string; status?: string; replayed?: boolean; message?: string }

const acceptedStatuses = new Set(['queued', 'running', 'succeeded', 'failed', 'canceled'])

function validateAppActionAcceptance(value: AppActionAcceptance): AppActionAcceptance {
  if (!value.operationId || !value.status || !acceptedStatuses.has(value.status)) {
    throw new Error('Server returned an invalid durable operation acceptance')
  }
  return value
}

function isDefinitiveRejection(error: unknown): boolean {
  return error instanceof ApiError && [400, 401, 403, 404, 409, 422].includes(error.status)
}

export interface RuntimeContext {
  apps: AppStatus[]
  loading: boolean
  error: string | null
  refetch: () => void
  serviceManifest?: ServiceManifest
  accessPatterns: AccessPattern[]
  activeIngress: Set<string>
  activity: ActivityEntry[]
  deployState: ReturnType<typeof useDeployProgress>['deployState']
  setDeployState: ReturnType<typeof useDeployProgress>['setDeployState']
  mutations: ReturnType<typeof useAppMutations>
  toggleEndpoint: (appId: string, hostname: string, enabled: boolean) => void
  toggleDeployment: (appId: string, enabled: boolean) => Promise<void>
  fleetAvailable: boolean
  appRecoveryAvailable: boolean
  environment: { id: string; profile: string }
  releasePipelineAvailable: boolean
  authority: 'fleet-only' | 'full'
  runtimeAvailable: boolean
  operationsAvailable: boolean
  catalogWritable: boolean
  canFleetWrite: boolean
  authenticated: boolean
  hasRevocableAuthoritySession: boolean
  refreshAuthoritySession: () => void
  clearAuthoritySession: () => void
  revokeAuthoritySession: () => Promise<void>
  sessionEpoch?: number
  capabilities?: CapabilitiesResponse
}

const DeployProgressContext = createContext<ReturnType<typeof useDeployProgress> | null>(null)
const RuntimeContextObject = createContext<RuntimeContext | null>(null)

export function useDeployProgressContext() {
  const value = useContext(DeployProgressContext)
  if (!value) throw new Error('deploy progress unavailable')
  return value
}

export function useRuntimeContext() {
  const value = useContext(RuntimeContextObject)
  if (!value) throw new Error('runtime context unavailable')
  return value
}

function useAppsQuery(enabled: boolean) {
  return useQuery({
    queryKey: ['apps'],
    queryFn: () => apiFetch<AppStatus[]>('/api/v1/apps'),
    staleTime: 10_000,
    refetchInterval: 15_000,
    enabled,
  })
}

function useServiceManifestQuery(enabled: boolean) {
  return useQuery({
    queryKey: ['services', 'manifest'],
    queryFn: () => apiFetch<ServiceManifest>('/api/v1/services/manifest'),
    staleTime: 20_000,
    enabled,
  })
}

function useAccessPatternsQuery(enabled: boolean) {
  return useQuery({
    queryKey: ['access', 'patterns'],
    queryFn: () => apiFetch<AccessPatternResponse>('/api/access/patterns'),
    staleTime: 60_000,
    enabled,
  })
}

function localReviewOrigin() {
  const target = new URL(apiAuthority())
  return ['127.0.0.1', 'localhost', '[::1]'].includes(window.location.hostname) &&
    target.hostname === '127.0.0.1' && target.pathname === '/' &&
    ['http:', 'https:'].includes(target.protocol) && !target.username && !target.password
}

function LocalReviewAccess({ refresh }: {refresh: () => void}) {
  const [error, setError] = useState(false)
  const [checking, setChecking] = useState(false)
  const pending = useRef<AbortController | null>(null)
  useEffect(() => {
    clearMemoryAccessToken()
    return () => pending.current?.abort()
  }, [])
  async function signIn(input: HTMLInputElement) {
    if (pending.current || !localReviewOrigin()) return
    const token = input.value.trim()
    input.value = ''
    if (!token || token.length > 4096 || !/^[!-~]+$/.test(token)) { setError(true); return }
    const session = apiSessionVersion()
    const authority = apiAuthority()
    const controller = new AbortController()
    pending.current = controller
    setChecking(true)
    setError(false)
    try {
      const result = await apiFetch<CapabilitiesResponse>('/api/v1/capabilities', {
        headers: {Authorization: 'Bearer ' + token}, credentials: 'omit', signal: controller.signal,
      })
      const principal = result.auth?.principal
      if (result.mode !== 'local-review' || result.authority !== 'fleet-only' ||
          !principal?.authenticated || !principal.scopes.includes('api:read') ||
          !result.auth?.scopes.includes('api:read') || !principal.expiresAt || !(Date.parse(principal.expiresAt) > Date.now()) ||
          session !== apiSessionVersion() || authority !== apiAuthority() || controller.signal.aborted) throw new Error()
      setMemoryAccessToken(token)
      refresh()
    } catch {
      if (!controller.signal.aborted) setError(true)
    } finally {
      pending.current = null
      if (!controller.signal.aborted) setChecking(false)
    }
  }
  return <main className="fleet-page"><section className="panel">
    <h2>Open local lifecycle review</h2>
    <p>Use the operator token from this disposable installation. Confirm the address before continuing.</p>
    <code>{apiAuthority()}</code>
    <form onSubmit={event => {
      event.preventDefault()
      const field = event.currentTarget.querySelector('input')
      if (field) void signIn(field)
    }}>
      <label>Local review token<input type="password" autoComplete="off" required maxLength={4096} disabled={checking} /></label>
      <button type="submit" disabled={checking}>{checking ? 'Checking…' : 'Open review'}</button>
    </form>
    <p>The token stays in memory until you clear the session or reload.</p>
    {error && <p role="alert">Access could not be verified. Check the local address and use a current operator token.</p>}
  </section></main>
}

function useCapabilitiesQuery(sessionEpoch: number) {
  return useQuery({
    queryKey: ['capabilities', sessionEpoch],
    retry: false,
    queryFn: () => apiFetch<CapabilitiesResponse>('/api/v1/capabilities'),
    staleTime: 60_000,
  })
}

function runKey(event: HubEvent): string | null {
  if (event.type !== 'deploy.step' && event.type !== 'preflight.step') return null
  const payload = event.payload as { sagaId?: string }
  const operation = event.type.startsWith('preflight') ? 'preflight' : 'deploy'
  const appId = event.appId ?? ''
  return `${appId}:${operation}:${payload.sagaId ?? 'unknown'}`
}

function eventAppId(event: HubEvent): string | undefined {
  return event.appId ?? ('payload' in event && event.payload && typeof event.payload === 'object' ? (event.payload as Record<string, unknown>).appId as string | undefined : undefined)
}

function isTerminalRunEvent(event: HubEvent): boolean {
  return event.type === 'deploy.completed' || event.type === 'deploy.succeeded' || event.type === 'deploy.failed' || event.type === 'preflight.completed' || event.type === 'preflight.failed'
}

export function useAppMutations(onScale: (state: { appId: string; groups: { name: string; current: number }[] }) => void) {
  const queryClient = useQueryClient()
  const { toast } = useToast()
  const { setDeployState } = useDeployProgressContext()

  const invalidate = useCallback((appId: string) => {
    queryClient.invalidateQueries({ queryKey: ['apps'] })
    queryClient.invalidateQueries({ queryKey: ['app', appId] })
    queryClient.invalidateQueries({ queryKey: ['deployments'] })
  }, [queryClient])

  const runAppAction = useCallback(async (appId: string, action: AppAction) => {
    if (action === 'deploy' || action === 'preflight') {
      const body = { ref: 'HEAD' }
      const intent = durableIntent(`${apiAuthority()}:app-action:${appId}:${action}`, body)
      setDeployState({ appId, operation: action, steps: [], status: 'requesting', retryMode: 'same-intent' })
      try {
        const accepted = validateAppActionAcceptance(await apiFetch<AppActionAcceptance>(`/api/apps/${encodeURIComponent(appId)}/${action}`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'Idempotency-Key': intent.key },
          body: JSON.stringify(body),
        }))
        clearDurableIntent(intent)
        const terminalFailure = accepted.status === 'failed' || accepted.status === 'canceled'
        const terminalSuccess = accepted.status === 'succeeded'
        setDeployState({
          appId,
          operation: action,
          steps: [],
          status: terminalFailure ? 'failed' : terminalSuccess ? (action === 'deploy' ? 'deployed' : 'passed') : accepted.status ?? 'queued',
          sagaId: accepted.sagaId,
          operationId: accepted.operationId,
          replayed: accepted.replayed,
          retryMode: 'new-intent',
          error: terminalFailure ? accepted.message ?? `Accepted operation ${accepted.operationId ?? ''} ${accepted.status}`.trim() : undefined,
        })
        toast({
          kind: terminalFailure ? 'error' : terminalSuccess ? 'success' : 'info',
          title: terminalFailure ? `${action} ${accepted.status}` : terminalSuccess ? `${action} already complete` : `${action} accepted`,
          description: accepted.operationId ? `${appId} · operation ${accepted.operationId}` : appId,
        })
        invalidate(appId)
        return
      } catch (error) {
        const rejected = isDefinitiveRejection(error)
        const persistenceNote = intent.persistence === 'memory' ? ' Keep this tab open because browser storage is unavailable.' : ''
        setDeployState({
          appId,
          operation: action,
          steps: [],
          status: 'failed',
          retryMode: 'same-intent',
          error: rejected
            ? `Request rejected: ${error instanceof Error ? error.message : String(error)}. The same request key is retained because an earlier acceptance outcome may be unknown. Retry after resolving access or policy.${persistenceNote}`
            : `Acceptance outcome is unknown. Retry reuses the same request.${persistenceNote}`,
        })
        throw error
      }
    }
    await apiFetch(`/api/apps/${appId}/${action}`, {
      method: 'POST',
    })
    toast({ kind: 'info', title: 'Restart requested', description: appId })
    invalidate(appId)
  }, [invalidate, setDeployState, toast])

  const mutation = useMutation({
    mutationFn: ({ appId, action }: { appId: string; action: AppAction }) => runAppAction(appId, action),
    onError: (error, variables) => toast({ kind: 'error', title: `${variables.action} failed`, description: error instanceof Error ? error.message : variables.appId }),
  })

  return {
    run: (appId: string, action: AppAction) => mutation.mutate({ appId, action }),
    scale: (app: AppStatus) => onScale({ appId: app.spec.name, groups: appGroups(app) }),
    busy: mutation.isPending ? mutation.variables?.appId ?? null : null,
  }
}

function RuntimeInner({ children }: { children: (runtime: RuntimeContext & { connected: boolean; version: string }) => ReactNode }) {
  const queryClient = useQueryClient()
  const [sessionEpoch, setSessionEpoch] = useState(0)
  const capabilities = useCapabilitiesQuery(sessionEpoch)
  const authority = capabilities.data?.authority === 'fleet-only' ? 'fleet-only' : 'full'
  const reviewOnly = capabilities.data?.mode === 'local-review'
  const runtimeAvailable = capabilities.isSuccess && !reviewOnly && authority === 'full'
  const operationsAvailable = capabilities.isSuccess && !reviewOnly && Boolean(
    capabilities.data?.endpoints?.operations
    || capabilities.data?.endpoints?.operationList
    || capabilities.data?.endpoints?.activeOperations
    || authority === 'fleet-only',
  )
  const appsQuery = useAppsQuery(runtimeAvailable)
  const apps = appsQuery.data ?? []
  const serviceManifest = useServiceManifestQuery(runtimeAvailable).data
  const accessPatterns = useAccessPatternsQuery(runtimeAvailable).data?.patterns ?? []
  const version = useQuery({ queryKey: ['version'], queryFn: () => apiFetch<VersionResponse>('/api/version'), enabled: capabilities.isSuccess && !reviewOnly, staleTime: 60_000 })
  const ingress = useQuery({ queryKey: ['cloudflared', 'ingress'], queryFn: () => apiFetch<{ hostnames?: string[] }>('/api/cloudflared/ingress'), staleTime: 30_000, enabled: runtimeAvailable })
  const [scaleState, setScaleState] = useState<{ appId: string; groups: { name: string; current: number }[] } | null>(null)
  const [activity, setActivity] = useState<ActivityEntry[]>([])
  const activityId = useRef(0)
  const lastToastedRun = useRef<string | null>(null)
  const pendingIngress = useRef(new Set<string>())
  const { toast } = useToast()
  const { deployState, setDeployState, applyDeployEvent } = useDeployProgressContext()

  useEffect(() => {
    const operationId = deployState?.operationId
    if (!operationId || ['deployed', 'passed', 'failed'].includes(deployState.status)) return
    let cancelled = false
    let timer: number | undefined
    const poll = async () => {
      try {
        const operation = await apiFetch<Operation>(`/api/v1/operations/${encodeURIComponent(operationId)}`)
        if (!cancelled) setDeployState((current) => applyDurableOperationSnapshot(current, operation))
      } catch {
        if (!cancelled) setDeployState((current) => current?.operationId === operationId ? { ...current, pollError: 'Operation status is temporarily unavailable; retrying.' } : current)
      } finally {
        if (!cancelled) timer = window.setTimeout(poll, 2_000)
      }
    }
    void poll()
    return () => {
      cancelled = true
      if (timer !== undefined) window.clearTimeout(timer)
    }
  }, [deployState?.operationId, deployState?.status, setDeployState])

  const handleWsEvent = useCallback((event: HubEvent) => {
    setActivity((items) => [{ id: ++activityId.current, event, capturedAt: new Date().toISOString() }, ...items].slice(0, 20))
    if (event.type.startsWith('deploy.') || event.type.startsWith('preflight.')) applyDeployEvent(event)
    const appId = eventAppId(event)
    const key = runKey(event)
    if (key && key !== lastToastedRun.current) {
      lastToastedRun.current = key
      toast({ kind: 'info', title: event.type.startsWith('preflight') ? 'Preflight started' : 'Deploy started', description: appId })
    }
    if (event.type === 'deploy.completed' || event.type === 'deploy.succeeded') toast({ kind: 'success', title: 'Deploy succeeded', description: appId })
    if (event.type === 'deploy.failed') toast({ kind: 'error', title: 'Deploy failed', description: appId })
    if (isTerminalRunEvent(event)) lastToastedRun.current = null
    if (event.type === 'deploy.auto_rollback' || event.type.startsWith('rollback.')) toast({ kind: 'error', title: 'Rollback event', description: appId ?? event.type })
    if (event.type === 'canary.promoted') toast({ kind: 'success', title: 'Canary promoted', description: appId })
    if (event.type === 'beacon.event') {
      const payload = event.payload as { severity?: string; title?: string; body?: string; message?: string }
      if (payload.severity === 'critical') toast({ kind: 'error', title: payload.title ?? 'Critical incident', description: payload.body ?? payload.message })
    }
  }, [applyDeployEvent, toast])
  const { connected } = useHubEvents(handleWsEvent, runtimeAvailable)

  const mutations = useAppMutations(setScaleState)
  const activeIngress = useMemo(() => new Set(ingress.data?.hostnames ?? []), [ingress.data?.hostnames])
  const fleetAvailable = ['fleet-v1', 'fleet-inventory', 'durable-fleet-capacity-plans'].every((feature) => capabilities.data?.features.includes(feature))
  const appRecoveryAvailable = capabilities.data?.features.includes('durable-app-recovery-v1') === true
  const environment = capabilities.data?.environment ?? { id: 'development', profile: 'development' }
  const releasePipelineAvailable = supportsReleasePipeline(capabilities.data)
  const grantedScopes = capabilities.data?.auth?.principal?.scopes ?? []
  const catalogWritable = !capabilities.data?.features.includes('app-catalog-read-only-v1')
  // Fleet authority is intentionally scoped: only a write grant may expose
  // planning or runner-dispatch controls there. The full control plane keeps
  // its established operator behaviour while it migrates to scoped principals.
  const canFleetWrite = authority === 'full'
    || grantedScopes.includes('api:write')
    || grantedScopes.includes('admin')
  const authenticated = capabilities.data?.auth?.principal?.authenticated === true || hasMemoryAccessToken()
  const hasRevocableAuthoritySession = hasMemoryAccessToken()
  const refreshAuthoritySession = useCallback(() => {
    setSessionEpoch((epoch) => epoch + 1)
    queryClient.invalidateQueries()
  }, [queryClient])
  const clearAuthoritySession = useCallback(() => {
    clearMemoryAccessToken()
    queryClient.clear()
    setSessionEpoch((epoch) => epoch + 1)
  }, [queryClient])
  const revokeAuthoritySession = useCallback(async () => {
    try {
      await apiFetch('/api/v1/auth/revoke', { method: 'POST' })
    } finally {
      clearMemoryAccessToken()
      queryClient.clear()
      setSessionEpoch((epoch) => epoch + 1)
    }
  }, [queryClient])

  const toggleEndpoint = useCallback(async (appId: string, hostname: string, enabled: boolean) => {
    const pendingKey = `${appId}:${hostname}`
    if (pendingIngress.current.has(pendingKey)) return
    pendingIngress.current.add(pendingKey)
    const body = { hostname, enabled }
    const intent = durableIntent(`${apiAuthority()}:ingress:${appId}`, body)
    let accepted: Operation
    try {
      accepted = validateIngressAcceptance(await apiFetch<Operation>(`/api/apps/${encodeURIComponent(appId)}/endpoints/toggle`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', 'Idempotency-Key': intent.key },
        body: JSON.stringify(body),
      }))
      clearDurableIntent(intent)
    } catch (error) {
      pendingIngress.current.delete(pendingKey)
      toast({ kind: 'error', title: 'Ingress acceptance unknown', description: `${hostname}: retry uses the same request key. ${error instanceof Error ? error.message : String(error)}` })
      return
    }
    if (!accepted.id) {
      pendingIngress.current.delete(pendingKey)
      toast({ kind: 'info', title: `Ingress ${accepted.status}`, description: hostname })
      return
    }
    toast({ kind: 'info', title: 'Ingress change queued', description: `${hostname} · operation ${accepted.id}` })
    try {
      const result = await pollIngressOperation(accepted, (id) => apiFetch<Operation>(`/api/v1/operations/${encodeURIComponent(id)}`))
      if (result.status === 'succeeded') {
        await queryClient.invalidateQueries({ queryKey: ['cloudflared', 'ingress'] })
        toast({ kind: 'success', title: 'Ingress updated', description: hostname })
      } else if (result.status === 'failed' || result.status === 'canceled') {
        toast({ kind: 'error', title: `Ingress ${result.status}`, description: result.message ?? `Operation ${accepted.id}` })
      } else {
        toast({ kind: 'info', title: 'Ingress change still pending', description: `Check operation ${accepted.id}` })
      }
    } finally {
      pendingIngress.current.delete(pendingKey)
    }
  }, [queryClient, toast])
	const toggleDeployment = useCallback(async (appId: string, enabled: boolean) => {
		await apiFetch(`/api/v1/apps/${appId}/deployment`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ enabled }) })
		await queryClient.invalidateQueries({ queryKey: ['apps'] })
		toast({ kind: enabled ? 'success' : 'info', title: enabled ? 'Deployment enabled' : 'Deployment disabled', description: appId })
	}, [queryClient, toast])

  const runtime: RuntimeContext = {
    apps,
    loading: appsQuery.isLoading,
    error: appsQuery.error instanceof Error ? appsQuery.error.message : null,
    refetch: () => appsQuery.refetch(),
    serviceManifest,
    accessPatterns,
    activeIngress,
    activity,
    deployState,
    setDeployState,
    mutations,
    toggleEndpoint,
		toggleDeployment,
    fleetAvailable,
    appRecoveryAvailable,
    environment,
    releasePipelineAvailable,
    authority,
    runtimeAvailable,
    operationsAvailable,
    catalogWritable,
    canFleetWrite,
    authenticated,
    hasRevocableAuthoritySession,
    refreshAuthoritySession,
    clearAuthoritySession,
    revokeAuthoritySession,
    sessionEpoch,
    capabilities: capabilities.data,
  }

  const expiry = capabilities.data?.auth?.principal?.expiresAt
  useEffect(() => {
    if (!reviewOnly || !expiry) return
    const expires = Date.parse(expiry)
    const timer = window.setTimeout(clearAuthoritySession, Math.max(0, expires - Date.now()))
    return () => window.clearTimeout(timer)
  }, [reviewOnly, expiry, clearAuthoritySession])
  if (localReviewOrigin() && capabilities.error instanceof ApiError && [401, 403].includes(capabilities.error.status)) {
    return <LocalReviewAccess refresh={refreshAuthoritySession} />
  }

  if (capabilities.isError) {
    return <main className="fleet-page"><section className="panel">
      <h2>Authority unavailable</h2>
      <p role="alert">The connection or access permissions could not be verified. Controls are unavailable.</p>
      <button type="button" onClick={() => void capabilities.refetch()}>Retry connection</button>
      {hasRevocableAuthoritySession && <button type="button" onClick={clearAuthoritySession}>Clear local session</button>}
    </section></main>
  }
  // The general shell starts host health polling on mount. Wait until we
  // know which authority owns this session before mounting its children.
  if (capabilities.isPending) return <main role="status">Checking authority…</main>

  return (
    <RuntimeContextObject.Provider value={runtime}>
      {children({ ...runtime, connected, version: version.data?.version ?? 'dev' })}
      {deployState && (
        <DeployPanel
          appId={deployState.appId}
          operation={deployState.operation}
          steps={deployState.steps}
          status={deployState.status}
          error={deployState.error}
          sagaId={deployState.sagaId}
          operationId={deployState.operationId}
          replayed={deployState.replayed}
          retryMode={deployState.retryMode}
          pollError={deployState.pollError}
          onClose={() => setDeployState(null)}
          onRetry={() => {
            const { appId, operation } = deployState
            setDeployState(null)
            mutations.run(appId, operation)
          }}
        />
      )}
      {scaleState && (
        <ScaleModal
          appId={scaleState.appId}
          groups={scaleState.groups}
          onClose={() => setScaleState(null)}
          onScaled={() => {
            setScaleState(null)
            queryClient.invalidateQueries({ queryKey: ['apps'] })
          }}
        />
      )}
    </RuntimeContextObject.Provider>
  )
}

export function AppRuntimeProvider({ children }: { children: (runtime: RuntimeContext & { connected: boolean; version: string }) => ReactNode }) {
  const deployProgress = useDeployProgress()
  return (
    <DeployProgressContext.Provider value={deployProgress}>
      <RuntimeInner>{children}</RuntimeInner>
    </DeployProgressContext.Provider>
  )
}
