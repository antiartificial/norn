import { fireEvent, render, screen, waitFor } from '@testing-library/react'
// @ts-expect-error The browser build intentionally excludes Node type declarations.
import { webcrypto } from 'node:crypto'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FleetTopologyDraft } from './FleetTopologyDraft.tsx'
import { apiFetch } from '../lib/api.ts'

const session=vi.hoisted(()=>({version:1}))
vi.mock('../lib/api.ts',()=>({apiFetch:vi.fn(),apiSessionVersion:()=>session.version}))
const fetcher=vi.mocked(apiFetch)
const op='01234567-89ab-4cde-8123-456789abcdef'
const id='11234567-89ab-4cde-8123-456789abcdef'
const targetId='tgt_db6f430350ca86311259b6d18fad75b5c90099ba06cc08961023039c8e0cc801'
const binding={operationId:op,targetId,sourceCommit:'b'.repeat(40)}
const report={schemaVersion:'norn.fleet-lifecycle-topology-draft/v1',...binding,draftId:id,repository:'antiartificial/norn-fleet',sourcePath:'environments/staging/nyc3/cluster.yaml',sourceDigest:'sha256:'+'a'.repeat(64),resultDigest:'sha256:'+'b'.repeat(64),source:btoa('original'),document:btoa('draft'),change:{pool:'app',desired:3},changes:[{field:'desired',before:2,after:3}],reportedBy:'verifier',recordedAt:'2026-12-23T12:00:00Z',requiresNewCommit:true,authorizesPlan:false,authorizesApply:false,releasesFence:false}
function open() {fireEvent.change(screen.getByLabelText('Draft UUID'),{target:{value:id}});fireEvent.click(screen.getByRole('button',{name:'Open draft'}))}
beforeEach(()=>{session.version=1;let count=0;vi.stubGlobal('crypto',{subtle:{digest:vi.fn(async()=>new Uint8Array(32).fill(count++%2===0?0xaa:0xbb).buffer)}})})
afterEach(()=>{vi.unstubAllGlobals();vi.clearAllMocks()})

describe('topology draft readback',()=>{
  it('offers revision readback only when explicitly available and draft is confirmed',async()=>{
    fetcher.mockResolvedValue(report)
    const view=render(<FleetTopologyDraft binding={binding} revisionAvailable />)
    expect(screen.queryByRole('heading',{name:'Draft revision evidence'})).not.toBeInTheDocument()
    open()
    expect(await screen.findByRole('heading',{name:'Draft revision evidence'})).toBeInTheDocument()
    view.rerender(<FleetTopologyDraft binding={binding} revisionAvailable={false} />)
    expect(screen.queryByRole('heading',{name:'Draft revision evidence'})).not.toBeInTheDocument()
  })
  it('shows exact changes without exposing document bytes or implying approval',async()=>{
    fetcher.mockResolvedValue(report)
    render(<FleetTopologyDraft binding={binding} />);open()
    expect(await screen.findByText('desired: 2 → 3')).toBeInTheDocument()
    expect(screen.getByText(/does not verify current protected main/)).toBeInTheDocument()
    expect(screen.queryByText(report.source)).not.toBeInTheDocument()
    expect(fetcher).toHaveBeenCalledWith(`/api/v1/fleet/lifecycle/operations/${op}/topology-drafts/${id}`,{cache:'no-store'})
  })
  it('prepares a new request only from a confirmed current-session report',async()=>{
    fetcher.mockResolvedValue(report)
    const prepare=vi.fn()
    const view=render(<FleetTopologyDraft binding={binding} onPrepareChange={prepare} />)
    expect(screen.queryByRole('button',{name:'Prepare new change request'})).not.toBeInTheDocument()
    open()
    fireEvent.click(await screen.findByRole('button',{name:'Prepare new change request'}))
    expect(prepare).toHaveBeenCalledOnce();expect(prepare).toHaveBeenCalledWith(binding)
    session.version++
    view.rerender(<FleetTopologyDraft binding={binding} onPrepareChange={prepare} />)
    expect(screen.queryByRole('button',{name:'Prepare new change request'})).not.toBeInTheDocument()
  })
  it('rejects authorizing or differently bound reports',async()=>{
    for (const bad of [{...report,authorizesApply:true},{...report,targetId:'tgt_'+'c'.repeat(64)},{...report,extra:'unexpected'}]) {
      fetcher.mockResolvedValueOnce(bad)
      const view=render(<FleetTopologyDraft binding={binding} />);open()
      expect(await screen.findByRole('status')).toHaveTextContent('could not be confirmed')
      expect(screen.queryByText('desired: 2 → 3')).not.toBeInTheDocument()
      view.unmount()
    }
  })
  it('downloads only the confirmed proposed document on request',async()=>{
    fetcher.mockResolvedValue(report)
    const create=vi.fn(()=> 'blob:fixture')
    vi.stubGlobal('URL',Object.assign(class extends URL {},{createObjectURL:create,revokeObjectURL:vi.fn()}))
    const click=vi.spyOn(HTMLAnchorElement.prototype,'click').mockImplementation(()=>{})
    render(<FleetTopologyDraft binding={binding} />);open()
    fireEvent.click(await screen.findByRole('button',{name:'Download proposed document'}))
    expect(create).toHaveBeenCalledOnce()
    expect((create.mock.calls[0] as unknown as [Blob])[0].type).toBe('application/yaml')
    expect(click).toHaveBeenCalledOnce()
  })
  it('rejects a document whose digest does not match',async()=>{
    fetcher.mockResolvedValue({...report,sourceDigest:'sha256:'+'c'.repeat(64)})
    render(<FleetTopologyDraft binding={binding} />);open()
    expect(await screen.findByRole('status')).toHaveTextContent('could not be confirmed')
    expect(screen.queryByText('desired: 2 → 3')).not.toBeInTheDocument()
  })
  it('checks document digests using the real SHA-256 implementation',async()=>{
    vi.stubGlobal('crypto',webcrypto)
    fetcher.mockResolvedValue({...report,sourceDigest:'sha256:0682c5f2076f099c34cfdd15a9e063849ed437a49677e6fcc5b4198c76575be5',resultDigest:'sha256:7743ce348d9284d677a185f33295b92266cc435a5b5f775029b300066d26693a'})
    render(<FleetTopologyDraft binding={binding} />);open()
    expect(await screen.findByText('desired: 2 → 3')).toBeInTheDocument()
  })
  it('does not accept a response from an earlier session',async()=>{
    let resolve!:(value:unknown)=>void
    fetcher.mockImplementation(()=>new Promise(done=>{resolve=done}))
    render(<FleetTopologyDraft binding={binding} />);open();session.version++
    resolve(report)
    await waitFor(()=>expect(screen.getByRole('button',{name:'Open draft'})).toBeEnabled())
    expect(screen.queryByText('desired: 2 → 3')).not.toBeInTheDocument()
  })
  it('hides an already displayed report after the session changes',async()=>{
    fetcher.mockResolvedValue(report)
    const view=render(<FleetTopologyDraft binding={binding} />);open()
    expect(await screen.findByText('desired: 2 → 3')).toBeInTheDocument()
    session.version++
    view.rerender(<FleetTopologyDraft binding={binding} />)
    expect(screen.queryByText('desired: 2 → 3')).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('session changed')
  })
})
