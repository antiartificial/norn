import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FleetDraftRevision } from './FleetDraftRevision.tsx'
import { apiFetch } from '../lib/api.ts'

const session=vi.hoisted(()=>({version:1}))
vi.mock('../lib/api.ts',()=>({apiFetch:vi.fn(),apiSessionVersion:()=>session.version}))
const fetcher=vi.mocked(apiFetch)
const op='01234567-89ab-4cde-8123-456789abcdef', draft='11234567-89ab-4cde-8123-456789abcdef', successor='21234567-89ab-4cde-8123-456789abcdef'
const targetId='tgt_'+'a'.repeat(64)
const binding={operationId:op,draftId:draft,targetId,sourceCommit:'a'.repeat(40),resultDigest:'sha256:'+'b'.repeat(64)}
const claim={schemaVersion:'norn.fleet-lifecycle-draft-revision/v1',predecessorId:op,draftId:draft,successorId:successor,targetId,sourceCommit:'c'.repeat(40),sourcePath:'environments/staging/nyc3/cluster.yaml',documentDigest:binding.resultDigest,reportedBy:'verifier',recordedAt:'2026-12-23T12:00:00Z',authorizesPlan:false,authorizesApply:false,releasesFence:false}
const operation={schemaVersion:'norn.fleet-lifecycle-operation/v1',id:successor,targetId,action:'change',sourceCommit:claim.sourceCommit}
function open(){fireEvent.change(screen.getByLabelText('Successor operation UUID'),{target:{value:successor}});fireEvent.click(screen.getByRole('button',{name:'Open revision report'}))}
beforeEach(()=>{session.version=1})
afterEach(()=>{vi.clearAllMocks()})

describe('draft revision readback',()=>{
  it('opens the exact historical claim and checks the successor',async()=>{
    fetcher.mockImplementation(async path=>String(path).endsWith('/revision-report')?claim:operation)
    render(<FleetDraftRevision binding={binding} />);open()
    expect(await screen.findByText(/Verifier report recorded/)).toHaveTextContent('verifier')
    expect(screen.getByText(/does not establish current protected main or GitHub review/)).toBeInTheDocument()
    expect(screen.getByText(/does not approve a plan/)).toBeInTheDocument()
    expect(fetcher).toHaveBeenCalledWith(`/api/v1/fleet/lifecycle/operations/${op}/topology-drafts/${draft}/successors/${successor}/revision-report`,{cache:'no-store'})
    expect(fetcher).toHaveBeenCalledWith(`/api/v1/fleet/lifecycle/operations/${successor}`,{cache:'no-store'})
  })
  it('rejects different bindings, authorizing flags and mismatched successor',async()=>{
    for (const [bad,other] of [[{...claim,documentDigest:'sha256:'+'0'.repeat(64)},operation],[{...claim,authorizesApply:true},operation],[{...claim,extra:true},operation],[claim,{...operation,sourceCommit:'d'.repeat(40)}],[claim,{...operation,action:'refresh'}]]) {
      fetcher.mockImplementation(async path=>String(path).endsWith('/revision-report')?bad:other)
      const view=render(<FleetDraftRevision binding={binding} />);open()
      expect(await screen.findByRole('status')).toHaveTextContent('could not be confirmed')
      expect(screen.queryByText(/Verifier report recorded/)).not.toBeInTheDocument()
      view.unmount()
    }
  })
  it('ignores a response from an earlier session',async()=>{
    const resolvers:((value:unknown)=>void)[]=[]
    fetcher.mockImplementation(()=>new Promise(done=>{resolvers.push(done)}))
    render(<FleetDraftRevision binding={binding} />);open();session.version++
    resolvers[0](claim);resolvers[1](operation)
    await waitFor(()=>expect(screen.getByRole('button',{name:'Open revision report'})).toBeEnabled())
    expect(screen.queryByText(/Verifier report recorded/)).not.toBeInTheDocument()
  })
  it('hides a previously read report after session change',async()=>{
    fetcher.mockImplementation(async path=>String(path).endsWith('/revision-report')?claim:operation)
    const view=render(<FleetDraftRevision binding={binding} />);open()
    expect(await screen.findByText(/Verifier report recorded/)).toBeInTheDocument()
    session.version++;view.rerender(<FleetDraftRevision binding={binding} />)
    expect(screen.queryByText(/Verifier report recorded/)).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('session changed')
  })
})
