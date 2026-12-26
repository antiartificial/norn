import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FleetDraftRevisionRequest } from './FleetDraftRevisionRequest.tsx'
import { apiFetch } from '../lib/api.ts'

const session=vi.hoisted(()=>({version:1,authority:'https://fleet.example.test'}))
vi.mock('../lib/api.ts',()=>({apiFetch:vi.fn(),apiSessionVersion:()=>session.version,apiAuthority:()=>session.authority}))
const fetcher=vi.mocked(apiFetch)
const old='01234567-89ab-4cde-8123-456789abcdef',draft='11234567-89ab-4cde-8123-456789abcdef'
const targetId='tgt_'+'a'.repeat(64), binding={operationId:old,draftId:draft,targetId,sourceCommit:'a'.repeat(40),resultDigest:'sha256:'+'b'.repeat(64)}
const actor={schemaVersion:'norn.fleet-lifecycle-request-actor/v1',actorSha256:'a'.repeat(64),authorizesApply:false}
function operation(id:string){return {schemaVersion:'norn.fleet-lifecycle-operation/v1',id,targetId,action:'change',phase:'requested',revision:1,sourceCommit:'c'.repeat(40)}}
function request(id:string){return {schemaVersion:'norn.fleet-lifecycle-draft-revision-request/v1',predecessorId:old,draftId:draft,successorId:id,targetId,sourceCommit:'c'.repeat(40),documentDigest:binding.resultDigest,requestedBy:'operator',requestedAt:'2026-12-23T12:00:00Z',authorizesPlan:false,authorizesApply:false,releasesFence:false}}
beforeEach(()=>{session.version=1;localStorage.clear();vi.spyOn(crypto,'randomUUID').mockReturnValue('31234567-89ab-4cde-8123-456789abcdef')})
afterEach(()=>{vi.restoreAllMocks();vi.clearAllMocks();localStorage.clear()})

describe('draft revision verification request',()=>{
  it('retains identity before sending and confirms exact readback',async()=>{
    const id='21234567-89ab-4cde-8123-456789abcdef', value=request(id)
    fetcher.mockImplementation(async (path,init)=>{
      if (String(path).endsWith('/request-actor')) return actor
      if (String(path).endsWith('/revision-request')) {
        if (init?.method==='POST') {expect(localStorage.length).toBeGreaterThan(0);expect((init.headers as Record<string,string>)['X-Norn-Lifecycle-Request-Actor']).toBe(actor.actorSha256);return {request:value,replayed:false}}
        return value
      }
      return operation(id)
    })
    render(<FleetDraftRevisionRequest binding={binding} successor={id} disabled={false} canSubmit />)
    fireEvent.click(screen.getByRole('button',{name:'Request revision verification'}))
    expect(await screen.findByRole('status')).toHaveTextContent('Verifier processing and report availability are unconfirmed')
    expect(localStorage.length).toBe(0)
  })
  it('preserves a lost request and refuses retry under a different actor',async()=>{
    const id='41234567-89ab-4cde-8123-456789abcdef'
    let identity=actor.actorSha256, posts=0
    fetcher.mockImplementation(async (path,init)=>{
      if (String(path).endsWith('/request-actor')) return {...actor,actorSha256:identity}
      if (String(path).endsWith('/revision-request') && init?.method==='POST') {posts++;throw new Error('lost')}
      return operation(id)
    })
    const view=render(<FleetDraftRevisionRequest binding={binding} successor={id} disabled={false} canSubmit />)
    fireEvent.click(screen.getByRole('button',{name:'Request revision verification'}))
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    expect(screen.getByText(/request identity is retained/)).toBeInTheDocument()
    view.unmount();identity='d'.repeat(64)
    render(<FleetDraftRevisionRequest binding={binding} successor={id} disabled={false} canSubmit />)
    fireEvent.click(screen.getByRole('button',{name:'Request revision verification'}))
    await waitFor(()=>expect(screen.getByRole('status')).toHaveTextContent('No new request was sent'))
    expect(posts).toBe(1)
  })
  it('inspects an existing request without granting approval',async()=>{
    const id='51234567-89ab-4cde-8123-456789abcdef'
    fetcher.mockImplementation(async path=>String(path).endsWith('/revision-request')?request(id):operation(id))
    render(<FleetDraftRevisionRequest binding={binding} successor={id} disabled={false} canSubmit={false} />)
    expect(screen.queryByRole('button',{name:'Request revision verification'})).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Inspect verification request'}))
    expect(await screen.findByRole('status')).toHaveTextContent('Verifier processing and report availability are unconfirmed')
    expect(fetcher.mock.calls.every(([,init])=>init?.method!=='POST')).toBe(true)
  })
})
