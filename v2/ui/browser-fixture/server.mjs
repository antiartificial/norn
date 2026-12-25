import { createServer } from 'node:http'
import { createHash } from 'node:crypto'
import { readFile, stat } from 'node:fs/promises'
import { dirname, extname, resolve, sep } from 'node:path'
import { fileURLToPath } from 'node:url'

const LOOPBACK = '127.0.0.1'
const FIXTURE_VERSION = 'norn.ui-retry-fixture/v1'
const DEFAULT_DIST = resolve(dirname(fileURLToPath(import.meta.url)), '..', 'dist')
const BODY_LIMIT = 64 * 1024
const LIFECYCLE_ID = '01234567-89ab-4cde-8123-456789abcdef'
const LIFECYCLE_TARGET = `tgt_${'b'.repeat(64)}`
const LIFECYCLE_SOURCE = 'a'.repeat(40)
const MARKER_CANDIDATE = '11234567-89ab-4cde-8123-456789abcdef'

const contentTypes = new Map([
  ['.css', 'text/css; charset=utf-8'],
  ['.html', 'text/html; charset=utf-8'],
  ['.js', 'text/javascript; charset=utf-8'],
  ['.json', 'application/json; charset=utf-8'],
  ['.svg', 'image/svg+xml'],
  ['.woff', 'font/woff'],
  ['.woff2', 'font/woff2'],
])

function freshState() {
  return {
    fixtureVersion: FIXTURE_VERSION,
    preflight: { attempts: 0, keys: [], keyMismatch: false },
    deploy: { attempts: 0, keys: [] },
    operationPolls: 0,
    lifecyclePolls: 0,
    lifecycleLaunchAttempts: 0,
    lifecycleLaunchAccepted: 0,
    lifecycleLaunchVisible: false,
    markerAttempts: 0,
    markerAccepted: false,
    markerChallenge: false,
    markerSelectionAttempts: 0,
    markerSelection: null,
    deployGroup: { attempts: 0, keys: [], keyMismatch: false },
    unexpectedApi: [],
  }
}

function sendJSON(response, status, value) {
  const body = JSON.stringify(value)
  response.writeHead(status, {
    'Cache-Control': 'no-store',
    'Content-Length': Buffer.byteLength(body),
    'Content-Type': 'application/json; charset=utf-8',
    'X-Norn-Fixture': FIXTURE_VERSION,
  })
  response.end(body)
}

async function readJSON(request) {
  const chunks = []
  let size = 0
  for await (const chunk of request) {
    size += chunk.length
    if (size > BODY_LIMIT) throw new Error('request body exceeds fixture limit')
    chunks.push(chunk)
  }
  const body = Buffer.concat(chunks).toString('utf8')
  return body ? JSON.parse(body) : {}
}

function idempotencyKey(request) {
  const value = request.headers['idempotency-key']
  return typeof value === 'string' ? value : ''
}

function syntheticApp() {
  return {
    spec: {
      name: 'api',
      deploy: true,
      processes: { web: { port: 8800, health: { path: '/health' } } },
      endpoints: [],
      repo: { url: 'git@github.com:fixture/api.git' },
    },
    nomadStatus: 'running',
    healthy: true,
    allocations: [{ id: 'fixture-allocation', taskGroup: 'web', status: 'running', lifecycle: 'active' }],
    allocationSummary: { running: 1, active: 1, retained: 0, total: 1 },
  }
}

function platformSummary() {
  return {
    generatedAt: '2026-09-22T12:00:00Z',
    networkMode: 'fixture',
    services: { total: 1, public: 0, private: 1, local: 0, internal: 0, byType: { web: 1 }, byStatus: { passing: 1 } },
    deployments: { recent: [], dirty: [], failed: 0, successful: 0 },
    access: { totalRecent: 0, byStatus: {}, byClientIp: {}, recent: [] },
    observability: { enabled: false, logsEnabled: false, logFormat: 'json' },
  }
}

function routeAPI(request, response, pathname, state, scenario) {
  const method = request.method ?? 'GET'

  if (scenario === 'marker') {
    const base=`/api/v1/fleet/lifecycle/operations/${LIFECYCLE_ID}/external-removal-marker-requests`
    const candidate={schemaVersion:'norn.external-removal-marker-request/v1',operationId:LIFECYCLE_ID,candidateId:MARKER_CANDIDATE,
      targetId:LIFECYCLE_TARGET,sourceCommit:LIFECYCLE_SOURCE,terminalEvidenceSha256:'c'.repeat(64),postStateSha256:'d'.repeat(64),
      postBackendVersionId:'fixture-v2',postLineage:'21234567-89ab-4cde-8123-456789abcdef',postSerial:2,
      requestedBy:'fixture-operator',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false,releasesFence:false}
    const review={schemaVersion:'norn.external-removal-marker-review/v1',operationId:LIFECYCLE_ID,candidateId:MARKER_CANDIDATE,targetId:LIFECYCLE_TARGET,
      account:'17f40050233d1cd4962b44050e82a0dd01f8dff7',stateBackend:'s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate',
      sourceCommit:LIFECYCLE_SOURCE,terminalEvidenceSha256:candidate.terminalEvidenceSha256,postStateSha256:candidate.postStateSha256,
      postBackendVersionId:candidate.postBackendVersionId,postLineage:candidate.postLineage,postSerial:2,fenceGeneration:1,authorityEpoch:1,
      evidence:{planSha256:'1'.repeat(64),planJsonSha256:'2'.repeat(64),markerIdSha256:'3'.repeat(64),outputs:[{name:'private',sensitive:true}]},
      reportedBy:'fixture-verifier',recordedAt:'2026-12-23T12:01:00Z',authorizesApply:false,releasesFence:false}
    const binding={schemaVersion:'norn.external-removal-marker-approval-binding/v1',operationId:LIFECYCLE_ID,candidateId:MARKER_CANDIDATE,review}
    const bindingJson=JSON.stringify(binding),bindingSha256=createHash('sha256').update(bindingJson).digest('hex')
    const challenge={schemaVersion:'norn.external-removal-marker-challenge/v1',binding,bindingJson,bindingSha256,requestedBy:'fixture-operator',requestedAt:'2026-12-23T12:02:00Z',requiresFreshStateVerification:true,requiresFreshContainmentVerification:true,approved:false,authorizesApply:false,releasesFence:false}
    if (method==='GET' && pathname==='/api/v1/capabilities') return sendJSON(response,200,{protocolVersion:1,serverVersion:'browser-fixture',
      features:['fleet-v1','fleet-inventory','durable-fleet-capacity-plans','fleet-external-removal-marker-request-v1','fleet-external-removal-marker-review-v1','fleet-external-removal-marker-challenge-v1','fleet-external-removal-marker-approval-observation-v1'],
      endpoints:{fleetExternalRemovalMarkerRequests:'/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests',fleetExternalRemovalMarkerReview:'/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests/{candidateID}/review',fleetExternalRemovalMarkerChallenge:'/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests/{candidateID}/approval-challenge',fleetExternalRemovalMarkerReviewSelection:'/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests/{candidateID}/review-selection',fleetExternalRemovalMarkerApprovalObservation:'/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests/{candidateID}/review-observation'},
      auth:{principal:{authenticated:true,subject:'fixture-operator',scopes:['api:read','platform:operate']}}})
    if (method==='GET' && pathname==='/api/v1/fleet/node-pools') return sendJSON(response,200,{configured:false,nodePools:{}})
    if (method==='POST' && pathname===base) {
      state.markerAttempts++
      if (idempotencyKey(request)!==MARKER_CANDIDATE) return sendJSON(response,400,{error:'exact fixture candidate required'})
      if (!state.markerAccepted) {state.markerAccepted=true;return sendJSON(response,503,{error:'synthetic response unavailable after acceptance'})}
      return sendJSON(response,200,candidate)
    }
    if (method==='GET' && pathname===`${base}/${MARKER_CANDIDATE}`) return state.markerAccepted ? sendJSON(response,200,candidate) : sendJSON(response,404,{error:'not found'})
    if (method==='GET' && pathname===`${base}/${MARKER_CANDIDATE}/review`) return state.markerAccepted ? sendJSON(response,200,review) : sendJSON(response,404,{error:'not found'})
    if (pathname===`${base}/${MARKER_CANDIDATE}/approval-challenge`) {
      if (!state.markerAccepted) return sendJSON(response,404,{error:'candidate missing'})
      if (method==='POST') {const existed=state.markerChallenge;state.markerChallenge=true;return sendJSON(response,existed?200:201,challenge)}
      if (method==='GET') return state.markerChallenge ? sendJSON(response,200,challenge) : sendJSON(response,404,{error:'not found'})
    }
    if (pathname===`${base}/${MARKER_CANDIDATE}/review-selection`) {
      if (method==='GET') return state.markerSelection ? sendJSON(response,200,state.markerSelection) : sendJSON(response,404,{error:'not found'})
      if (method==='POST') return readJSON(request).then(body=>{
        state.markerSelectionAttempts++
        if (!state.markerChallenge || body.reviewRunId!==42 || body.replacesReviewRunId!==0 || state.markerSelection) return sendJSON(response,409,{error:'fixture selection differs'})
        state.markerSelection={schemaVersion:'norn.external-removal-marker-review-selection/v1',operationId:LIFECYCLE_ID,candidateId:MARKER_CANDIDATE,targetId:LIFECYCLE_TARGET,challengeSha256:bindingSha256,reviewRunId:42,replacesReviewRunId:0,requestedBy:'fixture-operator',requestedAt:'2026-12-23T12:03:00Z',authorizesApply:false,releasesFence:false}
        return sendJSON(response,503,{error:'synthetic response unavailable after selection'})
      })
    }
    if (method==='GET' && pathname===`${base}/${MARKER_CANDIDATE}/review-observation`) return state.markerSelection ? sendJSON(response,200,{
      schemaVersion:'norn.external-removal-marker-approval-observation/v1',operationId:LIFECYCLE_ID,candidateId:MARKER_CANDIDATE,targetId:LIFECYCLE_TARGET,
      evidence:{challengeSha256:bindingSha256,reviewRunId:42,repositoryId:7,environmentId:10,reviewerId:9,workflowSha256:'8aa9139dca1be24cf1b4993478675594b10d015cf2977fbb450f285b63600978',workflowCommit:'e'.repeat(40),transcriptSha256:'f'.repeat(64),sourceCommit:LIFECYCLE_SOURCE,observedAt:'2026-12-23T12:04:00Z'},
      recordedAt:'2026-12-23T12:04:01Z',requiresFreshStateVerification:true,requiresFreshContainmentVerification:true,authorizesApply:false,releasesFence:false}) : sendJSON(response,404,{error:'not found'})
    if (method!=='GET') {state.unexpectedApi.push(`${method} ${pathname}`);return sendJSON(response,404,{error:'unsupported synthetic fixture endpoint'})}
  }

  if (scenario === 'lifecycle-pending') {
    if (method === 'GET' && pathname === '/api/v1/capabilities') return sendJSON(response,200,{
      protocolVersion:1,serverVersion:'browser-fixture',
      features:['fleet-v1','fleet-inventory','durable-fleet-capacity-plans','fleet-lifecycle-read-v1','fleet-lifecycle-request-v1','fleet-lifecycle-plan-launch-v1'],
      endpoints:{fleetLifecycleOperation:'/api/v1/fleet/lifecycle/operations/{operationID}',fleetLifecycleRequest:'/api/v1/fleet/lifecycle/requests',fleetLifecyclePlanLaunch:'/api/v1/fleet/lifecycle/operations/{operationID}/plan-launch'},
      auth:{principal:{authenticated:true,subject:'fixture-operator',scopes:['api:read','platform:operate']}}})
    if (method === 'GET' && pathname === '/api/v1/fleet/node-pools') return sendJSON(response,200,{configured:false,nodePools:{}})
    if (method === 'GET' && pathname === `/api/v1/fleet/targets/${LIFECYCLE_TARGET}`) return sendJSON(response,200,{
      targetId:LIFECYCLE_TARGET,provider:'digitalocean',providerAccount:'17f40050233d1cd4962b44050e82a0dd01f8dff7',
      stateBackend:'s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate'})
    if (method === 'GET' && pathname === `/api/v1/fleet/lifecycle/operations/${LIFECYCLE_ID}`) {
      state.lifecyclePolls++
      const launch={request:{schemaVersion:'norn.fleet-lifecycle-plan-launch-request/v1',operationId:LIFECYCLE_ID,targetId:LIFECYCLE_TARGET,
        action:'refresh',sourceCommit:LIFECYCLE_SOURCE,requestedBy:'fixture-operator',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false},
        status:'queued',authorizesApply:false}
      return sendJSON(response,200,{schemaVersion:'norn.fleet-lifecycle-operation/v1',id:LIFECYCLE_ID,targetId:LIFECYCLE_TARGET,
        action:'refresh',phase:'requested',revision:1,sourceCommit:LIFECYCLE_SOURCE,...(state.lifecycleLaunchVisible?{planLaunch:launch}:{})})
    }
    if (method === 'POST' && pathname === `/api/v1/fleet/lifecycle/operations/${LIFECYCLE_ID}/plan-launch`) {
      state.lifecycleLaunchAttempts++
      if (state.lifecycleLaunchAccepted === 0) {
        state.lifecycleLaunchAccepted = 1
        request.socket.destroy()
      } else sendJSON(response,503,{error:'synthetic launch readback withheld'})
      return
    }
    if (method !== 'GET') {
      state.unexpectedApi.push(`${method} ${pathname}`)
      return sendJSON(response,404,{error:'unsupported synthetic fixture endpoint',method,path:pathname})
    }
  }

  if (scenario === 'lifecycle' && method === 'GET') {
    if (pathname === '/api/v1/capabilities') return sendJSON(response, 200, {protocolVersion:1,serverVersion:'browser-fixture',
      features:['fleet-v1','fleet-inventory','durable-fleet-capacity-plans','fleet-lifecycle-read-v1','fleet-lifecycle-controller-poll-v1'],
      endpoints:{fleetLifecycleOperation:'/api/v1/fleet/lifecycle/operations/{operationID}',fleetLifecycleControllerPoll:'/api/v1/fleet/lifecycle/execution-controller/poll'}})
    if (pathname === '/api/v1/fleet/node-pools') return sendJSON(response,200,{configured:false,nodePools:{}})
    if (pathname === '/api/v1/fleet/lifecycle/execution-controller/poll') return sendJSON(response,200,{
      report:{schemaVersion:'norn.fleet-lifecycle-controller-poll/v1',status:'poll_failed',reportedBy:'fixture-controller',recordedAt:'2026-12-23T12:00:00Z',authorizesApply:false},
      recency:'stale',readiness:'not_checked',authorizesApply:false})
    if (pathname === '/api/v1/fleet/lifecycle/operations/'+LIFECYCLE_ID) {
      state.lifecyclePolls++
      const completed=state.lifecyclePolls>1
      const inspectionPending=state.lifecyclePolls>2
      return sendJSON(response,200,{schemaVersion:'norn.fleet-lifecycle-operation/v1',id:LIFECYCLE_ID,targetId:'fixture-target',
        action:'reconcile_external_removal',phase:'planned',revision:2,sourceCommit:'fixture',
        progress:{schemaVersion:'norn.fleet-lifecycle-progress/v1',code:inspectionPending?'inspection_attention':completed?'poststate_verified':'effect_outcome_unconfirmed',
          message:inspectionPending?'An interruption inspection is queued; its result and current state are unconfirmed. Any terminal evidence remains historical.':completed?'The terminal verifier recorded reconciled state and provider absence as verified. Current state is unconfirmed; this does not release a fence or establish protected teardown.':'An effect start was recorded; its outcome is unconfirmed. Inspect the operation and journal before any retry.',authorizesApply:false,releasesFence:false},
        effectStart:{status:completed?'poststate_verified':'outcome_unknown',recordedAt:'2026-12-23T12:01:00Z',fenceGeneration:3,authorityEpoch:2,preflightSha256:'fixture'},
        ...(completed?{terminalObservation:{recordedAt:'2026-12-23T12:02:00Z',postLineage:'fixture-lineage',postSerial:2,
          postBackendVersionId:'fixture-v2',postStateSha256:'fixture-state',terminalEvidenceSha256:'fixture-evidence',receiptReleasesFence:false,protectedDestroyPerformed:false}}:{})})
    }
  }

  if (method === 'POST' && pathname === '/api/apps/api/preflight') {
    return readJSON(request).then((body) => {
      const key = idempotencyKey(request)
      if (!key || body.ref !== 'HEAD') return sendJSON(response, 400, { error: 'fixture requires HEAD and Idempotency-Key' })
      state.preflight.attempts += 1
      state.preflight.keys.push(key)
      if (state.preflight.keys.some((candidate) => candidate !== state.preflight.keys[0])) {
        state.preflight.keyMismatch = true
        return sendJSON(response, 409, { error: 'fixture detected a changed preflight request key' })
      }
      if (state.preflight.attempts === 1) {
        // Model an accepted request whose response never reaches the browser.
        request.socket.destroy()
        return
      }
      if (state.preflight.attempts === 2) return sendJSON(response, 401, { error: 'fixture session expired after unknown outcome' })
      return sendJSON(response, 200, {
        sagaId: 'fixture-preflight-saga',
        operationId: 'fixture-preflight-operation',
        status: 'succeeded',
        replayed: true,
      })
    })
  }

  if (method === 'POST' && pathname === '/api/apps/api/deploy') {
    return readJSON(request).then((body) => {
      const key = idempotencyKey(request)
      if (!key || body.ref !== 'HEAD') return sendJSON(response, 400, { error: 'fixture requires HEAD and Idempotency-Key' })
      state.deploy.attempts += 1
      state.deploy.keys.push(key)
      return sendJSON(response, 202, {
        sagaId: 'fixture-deploy-saga',
        operationId: 'fixture-poll-operation',
        status: 'running',
      })
    })
  }

  if (method === 'GET' && pathname === '/api/v1/operations/fixture-poll-operation') {
    state.operationPolls += 1
    if (state.operationPolls === 1) return sendJSON(response, 503, { error: 'fixture transient poll failure' })
    return sendJSON(response, 200, { id: 'fixture-poll-operation', status: 'succeeded' })
  }

  if (method === 'POST' && pathname === '/api/deploy-groups/core/deploy') {
    return readJSON(request).then((body) => {
      const key = idempotencyKey(request)
      if (!key || body.ref !== 'HEAD') return sendJSON(response, 400, { error: 'fixture requires HEAD and Idempotency-Key' })
      state.deployGroup.attempts += 1
      state.deployGroup.keys.push(key)
      if (state.deployGroup.keys.some((candidate) => candidate !== state.deployGroup.keys[0])) {
        state.deployGroup.keyMismatch = true
        return sendJSON(response, 409, { error: 'fixture detected a changed parent request key' })
      }
      if (state.deployGroup.attempts === 1) {
        return sendJSON(response, 202, {
          group: 'core',
          operationId: 'fixture-group-operation',
          deploys: [
            { app: 'api', sagaId: 'fixture-group-api-saga', operationId: 'fixture-group-api-operation' },
            { app: 'worker', error: 'fixture worker unavailable' },
          ],
        })
      }
      return sendJSON(response, 200, {
        group: 'core',
        operationId: 'fixture-group-operation',
        replayed: true,
        deploys: [
          { app: 'api', sagaId: 'fixture-group-api-saga', operationId: 'fixture-group-api-operation', replayed: true },
          { app: 'worker', sagaId: 'fixture-group-worker-saga', operationId: 'fixture-group-worker-operation' },
        ],
      })
    })
  }

  if (method === 'GET' && pathname === '/api/apps') return sendJSON(response, 200, [syntheticApp()])
  if (method === 'GET' && pathname === '/api/apps/api/canary') return sendJSON(response, 200, null)
  if (method === 'GET' && pathname === '/api/services/manifest') return sendJSON(response, 200, { version: 1, generatedAt: '2026-09-22T12:00:00Z', networkMode: 'fixture', services: [] })
  if (method === 'GET' && pathname === '/api/access/patterns') return sendJSON(response, 200, { windowHours: 24, idleAfterHours: 72, patterns: [] })
  if (method === 'GET' && pathname === '/api/v1/capabilities') return sendJSON(response, 200, { protocolVersion: 1, serverVersion: 'browser-fixture', features: [] })
  if (method === 'GET' && pathname === '/api/cloudflared/ingress') return sendJSON(response, 200, { hostnames: [] })
  if (method === 'GET' && pathname === '/api/version') return sendJSON(response, 200, { version: 'browser-fixture' })
  if (method === 'GET' && pathname === '/api/health') return sendJSON(response, 200, { status: 'ok', services: { fixture: 'up' } })
  if (method === 'GET' && pathname === '/api/ops/platform') return sendJSON(response, 200, platformSummary())
  if (method === 'GET' && pathname === '/api/v1/releases') return sendJSON(response, 200, { current: 'fixture', releases: [] })
  if (method === 'GET' && pathname === '/api/deploy-groups') {
    return sendJSON(response, 200, { groups: [{ name: 'core', apps: [{ app: 'api' }, { app: 'worker', waitReady: true }] }] })
  }

  state.unexpectedApi.push(`${method} ${pathname}`)
  return sendJSON(response, 404, { error: 'unsupported synthetic fixture endpoint', method, path: pathname })
}

async function serveStatic(response, pathname, distDir) {
  let relativePath
  try {
    relativePath = decodeURIComponent(pathname).replace(/^\/+/, '')
  } catch {
    return sendJSON(response, 400, { error: 'invalid URL encoding' })
  }
  if (!relativePath || (!relativePath.startsWith('assets/') && extname(relativePath) === '')) relativePath = 'index.html'
  const candidate = resolve(distDir, relativePath)
  if (candidate !== distDir && !candidate.startsWith(`${distDir}${sep}`)) return sendJSON(response, 404, { error: 'fixture file not found' })
  try {
    const info = await stat(candidate)
    if (!info.isFile()) throw new Error('not a file')
    const body = await readFile(candidate)
    response.writeHead(200, {
      'Cache-Control': 'no-store',
      'Content-Length': body.length,
      'Content-Security-Policy': "default-src 'self'; connect-src 'self'; font-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'",
      'Content-Type': contentTypes.get(extname(candidate)) ?? 'application/octet-stream',
      'X-Content-Type-Options': 'nosniff',
      'X-Norn-Fixture': FIXTURE_VERSION,
    })
    response.end(body)
  } catch {
    sendJSON(response, 404, { error: 'fixture file not found' })
  }
}

export function createBrowserFixture({ distDir = DEFAULT_DIST, scenario = 'retry' } = {}) {
  if (!['retry','lifecycle','lifecycle-pending','marker'].includes(scenario)) throw new Error('unknown fixture scenario')
  let state = freshState()
  const server = createServer((request, response) => {
    const address = server.address()
    const expectedHost = address && typeof address === 'object' ? `${LOOPBACK}:${address.port}` : null
    if (!expectedHost || request.headers.host !== expectedHost) {
      return sendJSON(response, 421, { error: 'fixture accepts only its exact loopback authority' })
    }
    const expectedOrigin = `http://${expectedHost}`
    if (request.method === 'POST' && request.headers.origin && request.headers.origin !== expectedOrigin) {
      return sendJSON(response, 403, { error: 'fixture rejects cross-origin POST requests' })
    }

    const rawPath = (request.url ?? '/').split('?', 1)[0]
    try {
      if (decodeURIComponent(rawPath).split('/').includes('..')) return sendJSON(response, 400, { error: 'fixture rejects path traversal' })
    } catch {
      return sendJSON(response, 400, { error: 'invalid URL encoding' })
    }

    const url = new URL(request.url ?? '/', expectedOrigin)
    if (request.method === 'GET' && url.pathname === '/__fixture/state') return sendJSON(response, 200, state)
    if (request.method === 'POST' && url.pathname === '/__fixture/reset') {
      state = freshState()
      return sendJSON(response, 200, state)
    }
    if (scenario === 'lifecycle-pending' && request.method === 'POST' && url.pathname === '/__fixture/confirm-launch') {
      if (state.lifecycleLaunchAccepted !== 1) return sendJSON(response,409,{error:'one accepted synthetic launch required'})
      state.lifecycleLaunchVisible = true
      return sendJSON(response,200,{confirmed:true,authorizesApply:false})
    }
    if (url.pathname.startsWith('/api/')) {
      Promise.resolve(routeAPI(request, response, url.pathname, state, scenario)).catch((error) => {
        if (!response.headersSent) sendJSON(response, 400, { error: error instanceof Error ? error.message : String(error) })
      })
      return
    }
    if (request.method !== 'GET' && request.method !== 'HEAD') return sendJSON(response, 405, { error: 'method not allowed' })
    void serveStatic(response, url.pathname, resolve(distDir))
  })

  server.on('upgrade', (_request, socket) => socket.destroy())

  return {
    server,
    async listen(port = 0) {
      if (!Number.isInteger(port) || port < 0 || port > 65535) throw new Error('fixture port must be an integer from 0 through 65535')
      await new Promise((resolveListen, reject) => {
        server.once('error', reject)
        server.listen(port, LOOPBACK, () => {
          server.off('error', reject)
          resolveListen()
        })
      })
      const address = server.address()
      if (!address || typeof address === 'string' || address.address !== LOOPBACK) throw new Error('fixture failed to bind IPv4 loopback')
      return { host: LOOPBACK, port: address.port, url: `http://${LOOPBACK}:${address.port}` }
    },
    async close() {
      if (!server.listening) return
      await new Promise((resolveClose, reject) => server.close((error) => error ? reject(error) : resolveClose()))
    },
  }
}

function requestedPort(argv) {
  const index = argv.indexOf('--port')
  if (index === -1) return 0
  if (index === argv.length - 1 || !/^\d+$/.test(argv[index + 1])) throw new Error('--port requires a numeric value')
  return Number(argv[index + 1])
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const scenarioIndex=process.argv.indexOf('--scenario')
  if (scenarioIndex !== -1 && !process.argv[scenarioIndex+1]) throw new Error('--scenario requires a value')
  const fixture = createBrowserFixture({scenario:scenarioIndex === -1 ? 'retry' : process.argv[scenarioIndex+1]})
  const address = await fixture.listen(requestedPort(process.argv.slice(2)))
  process.stdout.write(`${JSON.stringify({ fixture: FIXTURE_VERSION, ...address })}\n`)
  const shutdown = async () => {
    await fixture.close()
    process.exit(0)
  }
  process.once('SIGINT', shutdown)
  process.once('SIGTERM', shutdown)
}
