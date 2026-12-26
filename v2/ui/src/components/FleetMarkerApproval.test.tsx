import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { FleetMarkerApproval } from './FleetMarkerApproval.tsx'
import { ApiError, apiFetch } from '../lib/api.ts'

vi.mock('../lib/api.ts',()=>({apiFetch:vi.fn(),apiAuthority:()=> 'https://authority.example',ApiError:class extends Error {constructor(public status:number,message:string){super(message)}}}))
const mocked=vi.mocked(apiFetch)
const op='01234567-89ab-4cde-8123-456789abcdef',candidate='11234567-89ab-4cde-8123-456789abcdef'
const review={schemaVersion:'norn.external-removal-marker-review/v1',operationId:op,candidateId:candidate,targetId:'tgt_'+'a'.repeat(64),account:'17f40050233d1cd4962b44050e82a0dd01f8dff7',stateBackend:'s3://norn-work-fleet-state/staging/nyc3/terraform.tfstate',sourceCommit:'b'.repeat(40),terminalEvidenceSha256:'c'.repeat(64),postStateSha256:'d'.repeat(64),postBackendVersionId:'v2',postLineage:'21234567-89ab-4cde-8123-456789abcdef',postSerial:2,fenceGeneration:1,authorityEpoch:1,evidence:{planSha256:'1'.repeat(64),planJsonSha256:'2'.repeat(64),markerIdSha256:'3'.repeat(64),outputs:[{name:'private',sensitive:true}]},reportedBy:'verifier',recordedAt:'2026-12-23T12:01:00Z',authorizesApply:false,releasesFence:false}
const binding={schemaVersion:'norn.external-removal-marker-approval-binding/v1',operationId:op,candidateId:candidate,review}
const bindingJson=JSON.stringify(binding),digest='d6f4ac70cba782fb0bddb5c085a85de9ec2657cb60d37c4590593292da2119cd'
const challenge={schemaVersion:'norn.external-removal-marker-challenge/v1',binding,bindingJson,bindingSha256:digest,requestedBy:'operator',requestedAt:'2026-12-23T12:02:00Z',requiresFreshStateVerification:true,requiresFreshContainmentVerification:true,approved:false,authorizesApply:false,releasesFence:false}
const selection={schemaVersion:'norn.external-removal-marker-review-selection/v1',operationId:op,candidateId:candidate,targetId:review.targetId,challengeSha256:digest,reviewRunId:42,replacesReviewRunId:0,requestedBy:'operator',requestedAt:'2026-12-23T12:03:00Z',authorizesApply:false,releasesFence:false}
const observation={schemaVersion:'norn.external-removal-marker-approval-observation/v1',operationId:op,candidateId:candidate,targetId:review.targetId,evidence:{challengeSha256:digest,reviewRunId:42,repositoryId:7,environmentId:10,reviewerId:9,workflowSha256:'8aa9139dca1be24cf1b4993478675594b10d015cf2977fbb450f285b63600978',workflowCommit:'e'.repeat(40),transcriptSha256:'f'.repeat(64),sourceCommit:review.sourceCommit,observedAt:'2026-12-23T12:04:00Z'},recordedAt:'2026-12-23T12:04:01Z',requiresFreshStateVerification:true,requiresFreshContainmentVerification:true,authorizesApply:false,releasesFence:false}
beforeEach(()=>{vi.stubGlobal('crypto',{subtle:{digest:async (_algorithm:string,bytes:Uint8Array)=>{
  if (new TextDecoder().decode(bytes)!==bindingJson) throw new Error('unexpected challenge bytes')
  return Uint8Array.from(digest.match(/../g)!,part=>parseInt(part,16)).buffer
}}})})
afterEach(()=>{vi.restoreAllMocks();vi.unstubAllGlobals();vi.clearAllMocks();localStorage.clear()})

describe('protected marker review handoff',()=>{
  it('retains a lost selection response and reopens the exact review without a second POST',async()=>{
    let posts=0
    mocked.mockImplementation(async (path,options)=>{
      if(path.endsWith('/approval-challenge')) return challenge
      if(path.endsWith('/review-selection') && options?.method==='POST') {posts++;throw new Error('lost committed reply')}
      if(path.endsWith('/review-selection')) return selection
      if(path.endsWith('/review-observation')) return observation
      throw new Error('unexpected route')
    })
    const page=render(<FleetMarkerApproval review={review} canOperate selectionAvailable />)
    fireEvent.click(screen.getByRole('button',{name:'Prepare review challenge'}))
    expect(await screen.findByText(/Challenge SHA-256/)).toHaveTextContent(digest)
    expect(screen.getByRole('link',{name:'the protected marker workflow'})).toHaveAttribute('href','https://github.com/antiartificial/norn-fleet/actions/workflows/work-staging-marker-review.yml')
    expect(screen.getByText(/use two separate/)).toHaveTextContent('challenge_sha256='+digest)
    expect(screen.getByText(/use two separate/)).toHaveTextContent('marker-review-request-0-'+digest)
    expect(screen.getByText(/use two separate/)).toHaveTextContent('Enter only the human decision run ID')
    expect(screen.getByText(/use two separate/)).toHaveTextContent('never enter the bot request run')
    fireEvent.change(screen.getByLabelText('Review run ID'),{target:{value:'42'}})
    fireEvent.click(screen.getByRole('button',{name:'Select review run'}))
    expect(await screen.findByText(/Selection may have been recorded/)).toBeInTheDocument()
    expect(screen.getByText(/Unconfirmed selection retained: run 42/)).toBeInTheDocument()
    page.unmount()
    render(<FleetMarkerApproval review={review} canOperate selectionAvailable />)
    expect(screen.getByText(/Unconfirmed selection retained: run 42/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Reopen review status'}))
    expect(await screen.findByText(/Historical independent review recorded:/)).toHaveTextContent('reviewer ID 9')
    expect(screen.queryByText(/Unconfirmed selection retained/)).not.toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('Current state and containment remain unconfirmed')
    expect(posts).toBe(1)
  })
  it('rejects a forged challenge before offering a selection',async()=>{
    mocked.mockResolvedValue({...challenge,bindingSha256:'0'.repeat(64)})
    render(<FleetMarkerApproval review={review} canOperate selectionAvailable />)
    fireEvent.click(screen.getByRole('button',{name:'Prepare review challenge'}))
    expect(await screen.findByRole('status')).toHaveTextContent('may have been recorded')
    expect(screen.queryByRole('button',{name:'Select review run'})).not.toBeInTheDocument()
  })
  it('allows an explicit retry of the exact retained first selection after a 404 readback',async()=>{
    const sent:string[]=[]
    mocked.mockImplementation(async (path,options)=>{
      if(path.endsWith('/approval-challenge')) return challenge
      if(path.endsWith('/review-selection') && options?.method==='POST') {
        sent.push(String(options.body))
        if(sent.length===1) throw new Error('connection failed before response')
        return selection
      }
      if(path.endsWith('/review-selection')) throw new ApiError(404,'not found')
      throw new Error('unexpected route')
    })
    render(<FleetMarkerApproval review={review} canOperate selectionAvailable />)
    fireEvent.click(screen.getByRole('button',{name:'Prepare review challenge'}))
    await screen.findByLabelText('Review run ID')
    fireEvent.change(screen.getByLabelText('Review run ID'),{target:{value:'42'}})
    fireEvent.click(screen.getByRole('button',{name:'Select review run'}))
    expect(await screen.findByText(/Selection may have been recorded/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Reopen review status'}))
    expect(await screen.findByText(/No selection was found at this read/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Retry exact retained selection'}))
    expect(await screen.findByText(/Review run selected/)).toBeInTheDocument()
    expect(sent).toHaveLength(2);expect(sent[1]).toBe(sent[0])
    expect(screen.queryByText(/Unconfirmed selection retained/)).not.toBeInTheDocument()
  })
  it('allows replacement retry only while the expected prior run is still selected',async()=>{
    const saved={operationId:op,candidateId:candidate,challengeSha256:digest,reviewRunId:43,replacesReviewRunId:42}
    localStorage.setItem(`norn:marker-review-selection:v1:${encodeURIComponent('https://authority.example')}:${op}:${candidate}`,JSON.stringify(saved))
    const sent:string[]=[]
    mocked.mockImplementation(async (path,options)=>{
      if(path.endsWith('/approval-challenge')) return challenge
      if(path.endsWith('/review-selection') && options?.method==='POST') {sent.push(String(options.body));return {...selection,reviewRunId:43,replacesReviewRunId:42}}
      if(path.endsWith('/review-selection')) return selection
      if(path.endsWith('/review-observation')) throw new ApiError(404,'not found')
      throw new Error('unexpected route')
    })
    render(<FleetMarkerApproval review={review} canOperate selectionAvailable />)
    fireEvent.click(screen.getByRole('button',{name:'Reopen review status'}))
    expect(await screen.findByRole('button',{name:'Retry exact retained selection'})).toBeEnabled()
    fireEvent.click(screen.getByRole('button',{name:'Retry exact retained selection'}))
    expect(await screen.findByText(/Review run selected/)).toBeInTheDocument()
    expect(sent).toEqual([JSON.stringify({reviewRunId:43,replacesReviewRunId:42})])
  })
  it('does not present an observation when the selected run changes during readback',async()=>{
    let reads=0
    mocked.mockImplementation(async path=>{
      if(path.endsWith('/approval-challenge')) return challenge
      if(path.endsWith('/review-selection')) {reads++;return reads===1?selection:{...selection,reviewRunId:43,replacesReviewRunId:42}}
      if(path.endsWith('/review-observation')) return observation
      throw new Error('unexpected route')
    })
    render(<FleetMarkerApproval review={review} canOperate selectionAvailable />)
    fireEvent.click(screen.getByRole('button',{name:'Reopen review status'}))
    expect(await screen.findByRole('status')).toHaveTextContent('current status is unconfirmed')
    expect(screen.queryByText(/Historical independent review recorded:/)).not.toBeInTheDocument()
  })
  it('keeps selection disabled if retained data is unreadable',async()=>{
    localStorage.setItem(`norn:marker-review-selection:v1:${encodeURIComponent('https://authority.example')}:${op}:${candidate}`,'corrupt')
    mocked.mockResolvedValue(challenge)
    render(<FleetMarkerApproval review={review} canOperate selectionAvailable />)
    expect(screen.getByText(/retained selection could not be read/)).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button',{name:'Prepare review challenge'}))
    await waitFor(()=>expect(screen.getByRole('button',{name:'Select review run'})).toBeDisabled())
  })
  it('limits controls to the advertised selection capability and work-staging scope',async()=>{
    mocked.mockResolvedValue(challenge)
    const page=render(<FleetMarkerApproval review={review} canOperate={false} selectionAvailable />)
    expect(screen.queryByRole('button',{name:'Prepare review challenge'})).not.toBeInTheDocument()
    page.unmount()
    render(<FleetMarkerApproval review={{...review,account:'other'}} canOperate selectionAvailable={false} />)
    expect(screen.getByText(/Work-staging review is unavailable/)).toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Prepare review challenge'})).not.toBeInTheDocument()
    expect(screen.queryByRole('button',{name:'Select review run'})).not.toBeInTheDocument()
  })
})
