import assert from 'node:assert/strict'
import { mkdtemp, mkdir, writeFile } from 'node:fs/promises'
import { request as httpRequest } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { createBrowserFixture } from './server.mjs'

async function withFixture(run, options = {}) {
  const distDir = await mkdtemp(join(tmpdir(), 'norn-ui-fixture-'))
  await mkdir(join(distDir, 'assets'))
  await writeFile(join(distDir, 'index.html'), '<!doctype html><title>Norn fixture</title>')
  await writeFile(join(distDir, 'assets', 'fixture.js'), 'export {}')
  const fixture = createBrowserFixture({ distDir, ...options })
  const address = await fixture.listen()
  try {
    await run(address)
  } finally {
    await fixture.close()
  }
}

test('lifecycle fixture exposes only synthetic read-only progress', async () => {
  await withFixture(async ({url}) => {
    const capabilities=await fetch(`${url}/api/v1/capabilities`).then(r=>r.json())
    assert.ok(capabilities.features.includes('fleet-lifecycle-read-v1'))
    const path='/api/v1/fleet/lifecycle/operations/01234567-89ab-4cde-8123-456789abcdef'
    const first=await fetch(url+path).then(r=>r.json())
    const second=await fetch(url+path).then(r=>r.json())
    const third=await fetch(url+path).then(r=>r.json())
    assert.equal(first.effectStart.status,'outcome_unknown')
    assert.equal(first.progress.code,'effect_outcome_unconfirmed')
    assert.equal(first.terminalObservation,undefined)
    assert.equal(second.effectStart.status,'poststate_verified')
    assert.equal(second.terminalObservation.receiptReleasesFence,false)
    assert.equal(second.progress.code,'poststate_verified')
    assert.equal(third.progress.code,'inspection_attention')
    assert.equal(third.progress.authorizesApply,false)
    assert.equal(third.progress.releasesFence,false)
    assert.equal(third.terminalObservation.receiptReleasesFence,false)
    const poll=await fetch(`${url}/api/v1/fleet/lifecycle/execution-controller/poll`).then(r=>r.json())
    assert.equal(poll.report.status,'poll_failed');assert.equal(poll.recency,'stale')
    assert.equal((await post(url,path,'key',{})).status,404)
  },{scenario:'lifecycle'})
})

test('pending lifecycle fixture loses one launch reply until explicit readback', async () => {
  await withFixture(async ({url}) => {
    const path='/api/v1/fleet/lifecycle/operations/01234567-89ab-4cde-8123-456789abcdef'
    assert.equal((await fetch(url+path).then(r=>r.json())).planLaunch,undefined)
    assert.equal((await fetch(`${url}/__fixture/confirm-launch`,{method:'POST'})).status,409)
    await assert.rejects(post(url,path+'/plan-launch','fixture',{}))
    assert.equal((await fetch(url+path).then(r=>r.json())).planLaunch,undefined)
    assert.equal((await fetch(`${url}/__fixture/confirm-launch`,{method:'POST'})).status,200)
    const observed=await fetch(url+path).then(r=>r.json())
    assert.equal(observed.planLaunch.status,'queued')
    assert.equal(observed.planLaunch.authorizesApply,false)
    assert.equal((await post(url,'/api/apps/api/deploy','fixture')).status,404)
    const state=await fetch(`${url}/__fixture/state`).then(r=>r.json())
    assert.equal(state.lifecycleLaunchAttempts,1)
    assert.equal(state.lifecycleLaunchAccepted,1)
  },{scenario:'lifecycle-pending'})
})

test('marker fixture returns an uncertain request response and historical readback', async () => {
  await withFixture(async ({url})=>{
    const op='01234567-89ab-4cde-8123-456789abcdef',candidate='11234567-89ab-4cde-8123-456789abcdef'
    const base=`/api/v1/fleet/lifecycle/operations/${op}/external-removal-marker-requests`
    assert.equal((await fetch(`${url}${base}/${candidate}`)).status,404)
    assert.equal((await fetch(url+base,{method:'POST',headers:{'Idempotency-Key':candidate}})).status,503)
    const request=await fetch(`${url}${base}/${candidate}`).then(r=>r.json())
    const review=await fetch(`${url}${base}/${candidate}/review`).then(r=>r.json())
    assert.equal(request.candidateId,candidate);assert.equal(review.postStateSha256,request.postStateSha256)
    assert.equal(review.authorizesApply,false);assert.equal(review.releasesFence,false)
    assert.deepEqual(review.evidence.outputs,[{name:'private',sensitive:true}])
    assert.equal((await fetch(`${url}${base}/${candidate}/approval-challenge`,{method:'POST'})).status,201)
    const challenge=await fetch(`${url}${base}/${candidate}/approval-challenge`).then(r=>r.json())
    assert.equal(challenge.approved,false);assert.equal(challenge.authorizesApply,false)
    const selectionURL=`${url}${base}/${candidate}/review-selection`
    assert.equal((await fetch(selectionURL,{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({reviewRunId:42,replacesReviewRunId:0})})).status,503)
    const selection=await fetch(selectionURL).then(r=>r.json())
    const observation=await fetch(`${url}${base}/${candidate}/review-observation`).then(r=>r.json())
    assert.equal(selection.reviewRunId,42);assert.equal(selection.challengeSha256,challenge.bindingSha256)
    assert.equal(observation.evidence.reviewRunId,42);assert.equal(observation.requiresFreshContainmentVerification,true)
    assert.equal(observation.authorizesApply,false);assert.equal(observation.releasesFence,false)
    const state=await fetch(`${url}/__fixture/state`).then(r=>r.json())
    assert.equal(state.markerAttempts,1);assert.equal(state.markerAccepted,true);assert.equal(state.markerSelectionAttempts,1)
    assert.equal((await post(url,base+'/unexpected','fixture')).status,404)
  },{scenario:'marker'})
})

function post(url, path, key, body = { ref: 'HEAD' }) {
  return fetch(`${url}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'Idempotency-Key': key },
    body: JSON.stringify(body),
  })
}

function rawRequest(url, path, headers = {}) {
  const authority = new URL(url)
  return new Promise((resolve, reject) => {
    const request = httpRequest({
      host: authority.hostname,
      port: authority.port,
      path,
      headers,
    }, (response) => {
      response.resume()
      response.once('end', () => resolve(response.statusCode))
    })
    request.once('error', reject)
    request.end()
  })
}

test('binds only loopback, serves the SPA, and fails closed on unknown APIs', async () => {
  await withFixture(async ({ host, port, url }) => {
    assert.equal(host, '127.0.0.1')
    const document = await fetch(`${url}/apps`)
    assert.equal(document.status, 200)
    assert.match(await document.text(), /Norn fixture/)

    const unknown = await fetch(`${url}/api/not-supported`)
    assert.equal(unknown.status, 404)
    const state = await fetch(`${url}/__fixture/state`).then((response) => response.json())
    assert.deepEqual(state.unexpectedApi, ['GET /api/not-supported'])

    assert.equal(await rawRequest(url, '/', { Host: `localhost:${port}` }), 421)
    assert.equal(await rawRequest(url, '/%2e%2e/%2e%2e/etc/passwd', { Host: `127.0.0.1:${port}` }), 400)
    const crossOrigin = await fetch(`${url}/__fixture/reset`, { method: 'POST', headers: { Origin: 'https://example.invalid' } })
    assert.equal(crossOrigin.status, 403)

    const apps = await fetch(`${url}/api/apps`).then((response) => response.json())
    assert.equal(apps[0].spec.deploy, true)
    const health = await fetch(`${url}/api/health`).then((response) => response.json())
    assert.deepEqual(health, { status: 'ok', services: { fixture: 'up' } })
    const groups = await fetch(`${url}/api/deploy-groups`).then((response) => response.json())
    assert.deepEqual(groups.groups[0], { name: 'core', apps: [{ app: 'api' }, { app: 'worker', waitReady: true }] })
  })
})

test('models lost response, auth rejection, and terminal replay with one key', async () => {
  await withFixture(async ({ url }) => {
    const key = 'fixture-preflight-key'
    await assert.rejects(post(url, '/api/apps/api/preflight', key))
    assert.equal((await post(url, '/api/apps/api/preflight', key)).status, 401)
    const replay = await post(url, '/api/apps/api/preflight', key)
    assert.equal(replay.status, 200)
    assert.deepEqual(await replay.json(), {
      sagaId: 'fixture-preflight-saga',
      operationId: 'fixture-preflight-operation',
      status: 'succeeded',
      replayed: true,
    })
    assert.equal((await post(url, '/api/apps/api/preflight', 'different-key')).status, 409)
    const state = await fetch(`${url}/__fixture/state`).then((response) => response.json())
    assert.deepEqual(state.preflight.keys, [key, key, key, 'different-key'])
    assert.equal(state.preflight.keyMismatch, true)
  })
})

test('models partial group recovery and rejects a changed parent key', async () => {
  await withFixture(async ({ url }) => {
    const first = await post(url, '/api/deploy-groups/core/deploy', 'fixture-group-key')
    assert.equal(first.status, 202)
    assert.equal((await first.json()).deploys[1].error, 'fixture worker unavailable')

    const replay = await post(url, '/api/deploy-groups/core/deploy', 'fixture-group-key')
    assert.equal(replay.status, 200)
    const replayBody = await replay.json()
    assert.equal(replayBody.replayed, true)
    assert.equal(replayBody.deploys[0].operationId, 'fixture-group-api-operation')
    assert.equal(replayBody.deploys[1].operationId, 'fixture-group-worker-operation')

    const changed = await post(url, '/api/deploy-groups/core/deploy', 'different-key')
    assert.equal(changed.status, 409)
    const state = await fetch(`${url}/__fixture/state`).then((response) => response.json())
    assert.equal(state.deployGroup.keyMismatch, true)
    assert.deepEqual(state.deployGroup.keys, ['fixture-group-key', 'fixture-group-key', 'different-key'])
  })
})

test('models a transient durable-operation poll before terminal success', async () => {
  await withFixture(async ({ url }) => {
    const accepted = await post(url, '/api/apps/api/deploy', 'fixture-deploy-key')
    assert.equal(accepted.status, 202)
    assert.equal((await accepted.json()).status, 'running')
    assert.equal((await fetch(`${url}/api/v1/operations/fixture-poll-operation`)).status, 503)
    const terminal = await fetch(`${url}/api/v1/operations/fixture-poll-operation`)
    assert.equal(terminal.status, 200)
    assert.equal((await terminal.json()).status, 'succeeded')
  })
})
