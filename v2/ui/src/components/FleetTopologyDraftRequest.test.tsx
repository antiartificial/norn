import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FleetTopologyDraftRequest } from './FleetTopologyDraftRequest.tsx'
import { apiFetch } from '../lib/api.ts'

const session=vi.hoisted(()=>({version:1,authority:0}))
vi.mock('../lib/api.ts',()=>({apiFetch:vi.fn(),apiAuthority:()=> `https://draft-test-${session.authority}.example`,apiSessionVersion:()=>session.version}))
const fetcher=vi.mocked(apiFetch)
const op='01234567-89ab-4cde-8123-456789abcdef', id='11234567-89ab-4cde-8123-456789abcdef'
const binding={operationId:op,targetId:'tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801',sourceCommit:'b'.repeat(40)}
const actor={schemaVersion:'norn.fleet-lifecycle-request-actor/v1',actorSha256:'a'.repeat(64),authorizesApply:false}
const report={schemaVersion:'norn.fleet-lifecycle-topology-draft-request/v1',...binding,draftId:id,change:{pool:'app',desired:3},requestedBy:'operator',requestedAt:'2026-12-23T12:00:00Z',authorizesPlan:false,authorizesApply:false,releasesFence:false}
const select=vi.fn(), busy=vi.fn()
function fill(){fireEvent.change(screen.getByLabelText('Pool'),{target:{value:'app'}});fireEvent.change(screen.getByLabelText('Desired'),{target:{value:'3'}})}
function submit(){fireEvent.click(screen.getByRole('button',{name:'Record draft request'}))}
beforeEach(()=>{session.version=1;session.authority++;vi.spyOn(crypto,'randomUUID').mockReturnValue(id)})
afterEach(()=>{vi.restoreAllMocks();vi.clearAllMocks();localStorage.clear()})

describe('topology draft request',()=>{
  it('discovers a request from the authority and selects its draft ID',async()=>{
    fetcher.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-topology-draft-directory/v1',operationId:op,items:[report],nextCursor:'',authorizesPlan:false,authorizesApply:false,releasesFence:false})
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} directoryAvailable onSelect={select} onBusyChange={busy} />)
    fireEvent.click(screen.getByRole('button',{name:'Refresh request directory'}))
    expect(await screen.findByText(id)).toBeInTheDocument()
    expect(screen.getByText(/Pages are not a snapshot/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Use draft ID'}))
    expect(select).toHaveBeenCalledWith(id)
  })
  it('does not reuse directory entries after a session changes',async()=>{
    fetcher.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-topology-draft-directory/v1',operationId:op,items:[report],nextCursor:'',authorizesPlan:false,authorizesApply:false,releasesFence:false})
    const view=render(<FleetTopologyDraftRequest binding={binding} disabled={false} directoryAvailable onSelect={select} onBusyChange={busy} />)
    fireEvent.click(screen.getByRole('button',{name:'Refresh request directory'}))
    expect(await screen.findByText(id)).toBeInTheDocument()
    session.version++
    view.rerender(<FleetTopologyDraftRequest binding={binding} disabled={false} directoryAvailable onSelect={select} onBusyChange={busy} />)
    expect(screen.queryByText(id)).not.toBeInTheDocument()
  })
  it('rejects an authorizing or mismatched directory',async()=>{
    fetcher.mockResolvedValue({schemaVersion:'norn.fleet-lifecycle-topology-draft-directory/v1',operationId:op,items:[{...report,authorizesApply:true}],nextCursor:'',authorizesPlan:false,authorizesApply:false,releasesFence:false})
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} directoryAvailable onSelect={select} onBusyChange={busy} />)
    fireEvent.click(screen.getByRole('button',{name:'Refresh request directory'}))
    expect(await screen.findByRole('status')).toHaveTextContent('directory could not be confirmed')
    expect(screen.queryByText(id)).not.toBeInTheDocument()
  })
  it('persists the ID before submission and confirms the exact readback',async()=>{
    fetcher.mockImplementation(async(path,options)=>{
      if(path.endsWith('/request-actor')) return actor
      if(options?.method==='POST') {
        expect(localStorage.length).toBeGreaterThan(0)
        expect(options.headers).toEqual({'Content-Type':'application/json','X-Norn-Lifecycle-Request-Actor':actor.actorSha256})
        return {request:report,replayed:false}
      }
      return report
    })
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />);fill();submit()
    expect(await screen.findByRole('status')).toHaveTextContent('Verifier processing and draft availability are unconfirmed')
    expect(select).toHaveBeenCalledWith(id)
    expect(screen.getByRole('button',{name:'Inspect request'})).toBeInTheDocument()
  })
  it('recovers a lost response after reload without resending',async()=>{
    fetcher.mockImplementation(async(path,options)=>{if(path.endsWith('/request-actor')) return actor;if(options?.method==='POST') throw new Error('lost');return report})
    const page=render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />);fill();submit()
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    page.unmount();fetcher.mockClear()
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} canSubmit={false} onSelect={select} onBusyChange={busy} />)
    expect(screen.queryByRole('button',{name:'Record draft request'})).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Inspect request'}))
    expect(await screen.findByRole('status')).toHaveTextContent('is recorded')
    expect(fetcher.mock.calls.every(([,options])=>options?.method!=='POST')).toBe(true)
  })
  it('restores the same input for an actor-bound retry',async()=>{
    fetcher.mockImplementation(async(path,options)=>{if(path.endsWith('/request-actor')) return actor;if(options?.method==='POST') throw new Error('lost');return report})
    const page=render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />);fill();submit()
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    page.unmount();fetcher.mockClear()
    fetcher.mockImplementation(async(path,options)=>path.endsWith('/request-actor')?actor:options?.method==='POST'?{request:report,replayed:true}:report)
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />)
    fireEvent.click(screen.getByRole('button',{name:'Restore request details'}));submit()
    expect(await screen.findByRole('status')).toHaveTextContent('is recorded')
    expect(fetcher).toHaveBeenCalledWith(expect.stringContaining(id),expect.objectContaining({method:'POST'}))
  })
  it('does not retry retained input under a different actor',async()=>{
    fetcher.mockImplementation(async(path,options)=>{if(path.endsWith('/request-actor')) return actor;if(options?.method==='POST') throw new Error('lost');return report})
    const page=render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />);fill();submit()
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    page.unmount();fetcher.mockClear();fetcher.mockResolvedValue({...actor,actorSha256:'c'.repeat(64)})
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />)
    fireEvent.click(screen.getByRole('button',{name:'Restore request details'}));submit()
    expect(await screen.findByRole('status')).toHaveTextContent('No new request was sent')
    expect(fetcher.mock.calls.every(([,options])=>options?.method!=='POST')).toBe(true)
  })
  it('does not send when browser persistence fails',async()=>{
    vi.spyOn(Storage.prototype,'setItem').mockImplementation(()=>{throw new Error('denied')})
    fetcher.mockResolvedValue(actor)
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />);fill();submit()
    expect(await screen.findByRole('status')).toHaveTextContent('No new request was sent')
    expect(fetcher.mock.calls.every(([,options])=>options?.method!=='POST')).toBe(true)
  })
  it('shows a bound historical publication diagnostic without claiming current status',async()=>{
    const diagnostic={schemaVersion:'norn.fleet-lifecycle-topology-draft-diagnostic/v1',operationId:op,draftId:id,targetId:binding.targetId,code:'publication_unconfirmed',reportedBy:'verifier',recordedAt:'2026-12-23T12:01:00Z',authorizesPlan:false,authorizesApply:false,releasesFence:false}
    fetcher.mockImplementation(async(path,options)=>path.endsWith('/request-actor')?actor:path.endsWith('/diagnostic')?diagnostic:options?.method==='POST'?{request:report,replayed:false}:report)
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} diagnosticAvailable onSelect={select} onBusyChange={busy} />);fill();submit()
    expect(await screen.findByRole('status')).toHaveTextContent('is recorded')
    fireEvent.click(screen.getByRole('button',{name:'Inspect request'}))
    await waitFor(()=>expect(screen.getByRole('status')).toHaveTextContent('publication could not be confirmed'))
    expect(screen.getByRole('status')).toHaveTextContent('This is historical; a report may now exist')
  })
  it('does not send after a session change during actor lookup',async()=>{
    let finish!:(value:unknown)=>void
    fetcher.mockImplementation(()=>new Promise(resolve=>{finish=resolve}))
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />);fill();submit()
    session.version++;finish(actor)
    await waitFor(()=>expect(screen.getByRole('status')).toHaveTextContent('No new request was sent'))
    expect(fetcher.mock.calls.every(([,options])=>options?.method!=='POST')).toBe(true)
  })
  it('does not read back with a changed session after submission',async()=>{
    let finish!:(value:unknown)=>void
    fetcher.mockImplementation(async(path,options)=>{
      if(path.endsWith('/request-actor')) return actor
      if(options?.method==='POST') return new Promise(resolve=>{finish=resolve})
      throw new Error('unexpected readback')
    })
    render(<FleetTopologyDraftRequest binding={binding} disabled={false} onSelect={select} onBusyChange={busy} />);fill();submit()
    await waitFor(()=>expect(fetcher.mock.calls.some(([,options])=>options?.method==='POST')).toBe(true))
    session.version++;finish({request:report,replayed:false})
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    expect(fetcher.mock.calls).toHaveLength(2)
  })
})
