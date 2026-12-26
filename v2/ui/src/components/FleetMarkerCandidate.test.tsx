import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { FleetMarkerCandidate } from './FleetMarkerCandidate.tsx'
import { apiFetch } from '../lib/api.ts'

vi.mock('../lib/api.ts',()=>({apiFetch:vi.fn(),apiAuthority:()=> 'https://authority.example',ApiError:class extends Error {constructor(public status:number,message:string){super(message)}}}))
const mocked=vi.mocked(apiFetch)
const op='01234567-89ab-4cde-8123-456789abcdef'
const candidate='11234567-89ab-4cde-8123-456789abcdef'
const request={schemaVersion:'norn.external-removal-marker-request/v1',operationId:op,candidateId:candidate,targetId:'tgt_'+'a'.repeat(64),sourceCommit:'b'.repeat(40),terminalEvidenceSha256:'c'.repeat(64),postStateSha256:'d'.repeat(64),postBackendVersionId:'v2',postLineage:'21234567-89ab-4cde-8123-456789abcdef',postSerial:2,requestedBy:'operator',requestedAt:'2026-12-23T12:00:00Z',authorizesApply:false,releasesFence:false}
const review={schemaVersion:'norn.external-removal-marker-review/v1',operationId:op,candidateId:candidate,targetId:request.targetId,account:'account',stateBackend:'s3://fixture/state',sourceCommit:request.sourceCommit,terminalEvidenceSha256:request.terminalEvidenceSha256,postStateSha256:request.postStateSha256,postBackendVersionId:'v2',postLineage:request.postLineage,postSerial:2,fenceGeneration:1,authorityEpoch:1,evidence:{planSha256:'1'.repeat(64),planJsonSha256:'2'.repeat(64),markerIdSha256:'3'.repeat(64),outputs:[{name:'private',sensitive:true}]},reportedBy:'verifier',recordedAt:'2026-12-23T12:01:00Z',authorizesApply:false,releasesFence:false}
function fill() {
  fireEvent.change(screen.getByLabelText('Reconciliation operation UUID'),{target:{value:op}})
  fireEvent.change(screen.getByLabelText('Marker candidate UUID'),{target:{value:candidate}})
}
afterEach(()=>{vi.restoreAllMocks();vi.clearAllMocks();localStorage.clear()})

describe('marker candidate',()=>{
  it('generates a candidate without sending a request',()=>{
    vi.spyOn(crypto,'randomUUID').mockReturnValue(candidate)
    render(<FleetMarkerCandidate canRequest />)
    fireEvent.click(screen.getByRole('button',{name:'Generate candidate UUID'}))
    expect(screen.getByLabelText('Marker candidate UUID')).toHaveValue(candidate)
    expect(mocked).not.toHaveBeenCalled()
  })
  it('records an inert identity and shows the bound historical review',async()=>{
    mocked.mockImplementation(async (path,options)=>options?.method==='POST' ? request : path.endsWith('/review') ? review : request)
    render(<FleetMarkerCandidate canRequest />);fill()
    fireEvent.click(screen.getByRole('button',{name:'Record candidate'}))
    expect(await screen.findByText(/Historical verifier report:/)).toBeInTheDocument()
    expect(screen.getByText(/private \(sensitive; value withheld\)/)).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('Current state and fence ownership remain unconfirmed')
    expect(mocked).toHaveBeenCalledWith(expect.stringContaining('/external-removal-marker-requests'),expect.objectContaining({method:'POST',headers:{'Idempotency-Key':candidate}}))
    expect(screen.getByText('This review is not approval and does not authorize an apply or fence release.')).toBeInTheDocument()
  })
  it('retains an uncertain candidate and reopens it after reload without resending',async()=>{
    mocked.mockRejectedValueOnce(new Error('lost response'))
    const page=render(<FleetMarkerCandidate canRequest />);fill()
    fireEvent.click(screen.getByRole('button',{name:'Record candidate'}))
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    page.unmount();mocked.mockClear()
    mocked.mockImplementation(async path=>{if(path.endsWith('/review')) throw new Error('unavailable');return request})
    render(<FleetMarkerCandidate canRequest />)
    fireEvent.click(screen.getByRole('button',{name:'Restore identity'}))
    expect(mocked).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button',{name:'Open candidate'}))
    await waitFor(()=>expect(screen.getByRole('status')).toHaveTextContent('review status is unconfirmed'))
    expect(mocked.mock.calls.every(([,options])=>options?.method!=='POST')).toBe(true)
  })
  it('rejects a mismatched or authorizing review',async()=>{
    mocked.mockImplementation(async path=>path.endsWith('/review') ? {...review,postStateSha256:'e'.repeat(64),authorizesApply:true} : request)
    render(<FleetMarkerCandidate />);fill()
    expect(screen.queryByRole('button',{name:'Record candidate'})).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Open candidate'}))
    expect(await screen.findByRole('status')).toHaveTextContent('review status is unconfirmed')
    expect(screen.queryByText(/Historical verifier report:/)).not.toBeInTheDocument()
  })
  it('rejects review fields outside the shared contract',async()=>{
    mocked.mockImplementation(async path=>path.endsWith('/review') ? {...review,unreviewedField:'unexpected'} : request)
    render(<FleetMarkerCandidate challengeAvailable />);fill()
    fireEvent.click(screen.getByRole('button',{name:'Open candidate'}))
    expect(await screen.findByRole('status')).toHaveTextContent('review status is unconfirmed')
    expect(screen.queryByRole('heading',{name:'Protected marker review'})).not.toBeInTheDocument()
  })
  it('does not send when the candidate identity cannot be retained',async()=>{
    vi.spyOn(Storage.prototype,'setItem').mockImplementation(()=>{throw new Error('storage denied')})
    render(<FleetMarkerCandidate canRequest />);fill()
    fireEvent.click(screen.getByRole('button',{name:'Record candidate'}))
    expect(await screen.findByRole('status')).toHaveTextContent('No request was sent')
    expect(mocked).not.toHaveBeenCalled()
  })
})
